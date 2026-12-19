package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// TestNoRemote: agit works in a repo that has never had a remote, and the
// remote-dependent commands fail or skip with clear messages.
func TestNoRemote(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := filepath.Join(tempDir(t), "solo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	out := u.mustAgit(repo, "init").stdout
	mustContain(t, "agit init outside a repo", out, "no git repo here, running git init", "no remotes, skipping notes refspec")

	u.recordContext(repo, map[string]string{"provider": "codex", "intent": "solo work", "files": "a.go"})
	testutil.WriteFile(t, filepath.Join(repo, "a.go"), "package a\n")
	u.git(repo, "add", "a.go")
	u.mustAgit(repo, "commit", "-m", "solo work")
	if repoField, ok := u.noteJSON(repo, "HEAD")["agentContext"].(map[string]any)["repo"]; ok && repoField != "" {
		t.Errorf("no remote: context repo must be empty, got %v", repoField)
	}

	mustContain(t, "agit push without a remote", u.failAgit(repo, "push").stderr, "No configured push destination")
	mustContain(t, "agit fetch without a remote", u.mustAgit(repo, "fetch").stdout, "no 'origin' remote configured, skipping logic notes")
	doctor := u.mustAgit(repo, "doctor").stdout
	mustContain(t, "doctor without a remote", doctor, "[PASS] agit init (notes refspec)", "no remotes configured")

	s := u.startMCP(repo)
	s.initialize("2025-06-18")
	state := s.toolJSON("get_git_state", nil)
	for _, key := range []string{"repo", "remoteHead"} {
		if v, ok := field(t, state).(map[string]any)[key]; ok && v != "" {
			t.Errorf("no remote: get_git_state %s must be empty, got %v", key, v)
		}
	}
}

// TestDetachedHEAD: checkout, record, commit and history all work with a
// detached HEAD.
func TestDetachedHEAD(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")
	first := u.commitFile(repo, "a.go", "package a\n", "seed")
	u.recordContext(repo, map[string]string{"provider": "codex", "intent": "Add b", "files": "b.go"})
	testutil.WriteFile(t, filepath.Join(repo, "b.go"), "package a\n")
	u.git(repo, "add", "b.go")
	u.mustAgit(repo, "commit", "-m", "Add b")
	second := u.git(repo, "rev-parse", "HEAD")

	mustContain(t, "checkout of a commit without a note", u.mustAgit(repo, "checkout", "--no-feed-context", "--detach", first).stdout, "no AGIT context note found on HEAD")
	if fileExists(filepath.Join(repo, ".agit", "state", "checkout.json")) {
		t.Error("checkout of a commit without a note must clear the restored context")
	}
	mustContain(t, "checkout of a noted commit", u.mustAgit(repo, "checkout", "--no-feed-context", second).stdout, "restored checkout context from HEAD")
	restored := decodeJSON(t, readFile(t, filepath.Join(repo, ".agit", "state", "checkout.json")))
	if str(t, restored, "commit") != second {
		t.Errorf("checkout.json commit = %v", restored)
	}
	if b, ok := field(t, restored).(map[string]any)["branch"]; ok && b != "" {
		t.Errorf("detached checkout must not name a branch, got %v", b)
	}
	mustContain(t, "context status detached", u.mustAgit(repo, "context", "status").stdout, "Branch: detached-or-unknown")

	s := u.startMCP(repo)
	s.initialize("2025-06-18")
	s.tool("record_context", map[string]any{"provider": "claude", "intent": "Detached fix", "files": "c.go"})
	status := s.toolJSON("get_context_status", nil)
	if b, ok := field(t, status, "activeContext").(map[string]any)["branch"]; ok && b != "" {
		t.Errorf("detached: recorded branch must be empty, got %v", b)
	}
	testutil.WriteFile(t, filepath.Join(repo, "c.go"), "package a\n")
	u.git(repo, "add", "c.go")
	u.mustAgit(repo, "commit", "-m", "Detached fix")
	history := s.toolJSON("get_history", map[string]any{})
	if got := str(t, history, 0, "intent"); got != "Detached fix" {
		t.Errorf("get_history on a detached HEAD: newest intent %q", got)
	}
	state := s.toolJSON("get_git_state", nil)
	if b, ok := field(t, state).(map[string]any)["branch"]; ok && b != "" {
		t.Errorf("detached: get_git_state branch must be empty, got %v", b)
	}
}

// TestEmptyRepo: a repository with no commits yet.
func TestEmptyRepo(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")
	u.mustAgit(repo, "doctor")
	mustContain(t, "context status", u.mustAgit(repo, "context", "status").stdout, "HEAD: unknown")
	mustContain(t, "context log", u.mustAgit(repo, "context", "log").stdout, "No commits found.")
	mustContain(t, "why", u.failAgit(repo, "why", "README.md").stderr, "no such path")

	s := u.startMCP(repo)
	s.initialize("2025-06-18")
	state := s.toolJSON("get_git_state", nil)
	for _, key := range []string{"head", "remoteHead"} {
		if v, ok := field(t, state).(map[string]any)[key]; ok && v != "" {
			t.Errorf("empty repo: get_git_state %s must be empty, got %q", key, v)
		}
	}
	if got := strings.TrimSpace(s.tool("get_history", map[string]any{})); got != "[]" {
		t.Errorf("empty repo: get_history = %s, want []", got)
	}
	why := s.toolJSON("get_context_for_files", map[string]any{"paths": []string{"README.md"}})
	mustContain(t, "get_context_for_files", str(t, why, "results", 0, "error"), "no such path")

	s.tool("record_context", map[string]any{"provider": "claude", "intent": "Bootstrap the repo", "files": "README.md"})
	status := s.toolJSON("get_context_status", nil)
	if bc, ok := field(t, status, "activeContext").(map[string]any)["baseCommit"]; ok && bc != "" {
		t.Errorf("empty repo: recorded baseCommit must be empty, got %q", bc)
	}

	// The root commit through agit commit.
	testutil.WriteFile(t, filepath.Join(repo, "README.md"), "# new\n")
	u.git(repo, "add", "README.md")
	u.mustAgit(repo, "commit", "-m", "Bootstrap the repo")
	if got := str(t, u.noteJSON(repo, "HEAD"), "agentContext", "intentSummary"); got != "Bootstrap the repo" {
		t.Errorf("root commit note intent = %q", got)
	}
	u.trailerID(repo, "HEAD")
}

// TestPathsWithSpacesAndUnicode: file names with spaces and non-ASCII
// characters round-trip through capture, notes, why, log and MCP.
func TestPathsWithSpacesAndUnicode(t *testing.T) {
	t.Parallel()

	const spaced, unicode = "docs/design notes.md", "src/ünïcødé/日本語.go"
	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")
	u.commitFile(repo, "README.md", "readme\n", "seed")

	u.recordContext(repo, map[string]string{"provider": "codex", "intent": "Document the unicode module", "files": spaced + "," + unicode, "decisions": "keep unicode file names"})
	testutil.WriteFile(t, filepath.Join(repo, filepath.FromSlash(spaced)), "# Design\n")
	testutil.WriteFile(t, filepath.Join(repo, filepath.FromSlash(unicode)), "package mod\n")
	u.git(repo, "add", "-A")
	u.mustAgit(repo, "commit", "-m", "Document the unicode module")

	note := u.noteJSON(repo, "HEAD")
	captured := strs(t, note, "logicState", "codeReality", "activeFiles")
	if !slices.Contains(captured, spaced) || !slices.Contains(captured, unicode) {
		t.Errorf("captured activeFiles must hold the real file names, got %q", captured)
	}
	if got := str(t, note, "logicState", "mcp", "resources", 1, "name"); got != spaced && got != unicode {
		t.Errorf("captured resource name %q is not a real file name", got)
	}

	for _, spec := range []string{spaced, unicode, unicode + ":1", spaced + ":1"} {
		out := u.mustAgit(repo, "why", spec).stdout
		mustContain(t, "why "+spec, out, "keep unicode file names", unicode)
		mustNotContain(t, "why "+spec, out, `\303`)
	}
	mustContain(t, "context log -- path", u.mustAgit(repo, "context", "log", "--", unicode).stdout, "Document the unicode module")

	s := u.startMCP(repo)
	s.initialize("2025-06-18")
	why := s.toolJSON("get_context_for_files", map[string]any{"paths": []string{unicode, spaced + ":1"}})
	for i, want := range []string{unicode, spaced} {
		if got := str(t, why, "results", i, "path"); got != want {
			t.Errorf("get_context_for_files path = %q, want %q", got, want)
		}
		if got := strs(t, why, "results", i, "commits", 0, "decisions"); !slices.Contains(got, "keep unicode file names") {
			t.Errorf("get_context_for_files %s decisions = %q", want, got)
		}
	}
	history := s.toolJSON("get_history", map[string]any{"n": 1})
	if got := strs(t, history, 0, "files"); !slices.Contains(got, unicode) {
		t.Errorf("get_history files = %q, want %q among them", got, unicode)
	}
	testutil.WriteFile(t, filepath.Join(repo, filepath.FromSlash(unicode)), "package mod\n\n// edited\n")
	state := s.toolJSON("get_git_state", nil)
	if got := strs(t, state, "unstaged"); !slices.Contains(got, unicode) {
		t.Errorf("get_git_state unstaged = %q, want %q", got, unicode)
	}
}

// TestBackslashPaths: Windows-style paths (backslashes, absolute, from a
// subdirectory) resolve to the same repo file in why and MCP.
func TestBackslashPaths(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")
	u.recordContext(repo, map[string]string{"provider": "codex", "intent": "Add session", "files": `src\auth\session.go`, "decisions": "sessions are signed"})
	testutil.WriteFile(t, filepath.Join(repo, "src", "auth", "session.go"), "package auth\n\nfunc Sign() {}\n")
	u.git(repo, "add", "-A")
	u.mustAgit(repo, "commit", "-m", "Add session")

	abs := filepath.Join(repo, "src", "auth", "session.go")
	specs := []string{`src\auth\session.go`, `src\auth\session.go:3`, abs, abs + ":1-3"}
	if runtime.GOOS == "windows" {
		specs = append(specs, filepath.ToSlash(abs)) // C:/Users/... form
	}
	for _, spec := range specs {
		out := u.mustAgit(repo, "why", spec).stdout
		mustContain(t, "why "+spec, out, "src/auth/session.go", "sessions are signed")
	}
	sub := filepath.Join(repo, "src")
	mustContain(t, "why from a subdirectory", u.mustAgit(sub, "why", `auth\session.go:3`).stdout, "src/auth/session.go:3", "sessions are signed")

	s := u.startMCP(repo)
	s.initialize("2025-06-18")
	why := s.toolJSON("get_context_for_files", map[string]any{"paths": []string{`src\auth\session.go`, abs + ":3"}})
	for i := range 2 {
		if got := str(t, why, "results", i, "path"); got != "src/auth/session.go" {
			t.Errorf("get_context_for_files result %d path = %q", i, got)
		}
		if n := len(field(t, why, "results", i, "commits").([]any)); n != 1 {
			t.Errorf("get_context_for_files result %d: %d commits, want 1", i, n)
		}
	}
}

// TestHugeContextIsCapped: a multi-megabyte record_context call over MCP
// is accepted and stored within agit's size caps.
func TestHugeContextIsCapped(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")
	u.commitFile(repo, "README.md", "readme\n", "seed")

	var decisions, files []string
	for i := range 100 {
		decisions = append(decisions, "decision "+strings.Repeat("d", 1000)+string(rune('a'+i%26)))
		files = append(files, "pkg/file"+strings.Repeat("f", 300)+".go")
	}
	s := u.startMCP(repo)
	s.initialize("2025-06-18")
	s.tool("record_context", map[string]any{
		"provider":  "claude",
		"intent":    "huge " + strings.Repeat("i", 300*1024),
		"planned":   strings.Repeat("p", 1024*1024),
		"actual":    strings.Repeat("ä", 512*1024),
		"decisions": strings.Join(decisions, ","),
		"files":     strings.Join(files, ","),
	})

	raw := readFile(t, filepath.Join(repo, ".agit", "state", "current.json"))
	var stored map[string]any
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatal(err)
	}
	compact, _ := json.Marshal(stored)
	if len(compact) > 32*1024 {
		t.Errorf("stored context is %d bytes, cap is 32KB", len(compact))
	}
	if n := len([]rune(str(t, stored, "intentSummary"))); n > 500 {
		t.Errorf("intent is %d runes, cap is 500", n)
	}
	for _, key := range []string{"plannedDelta", "actualDelta"} {
		if n := len([]rune(str(t, stored, key))); n > 2000 {
			t.Errorf("%s is %d runes, cap is 2000", key, n)
		}
	}
	for _, key := range []string{"decisions", "activeFiles"} {
		items := strs(t, stored, key)
		if len(items) > 21 || !strings.HasPrefix(items[len(items)-1], "+") {
			t.Errorf("%s: want at most 20 items plus a \"+N more\" marker, got %d", key, len(items))
		}
		for _, item := range items {
			if len([]rune(item)) > 200 {
				t.Errorf("%s item is %d runes, cap is 200", key, len([]rune(item)))
			}
		}
	}

	testutil.WriteFile(t, filepath.Join(repo, "big.go"), "package big\n")
	u.git(repo, "add", "big.go")
	u.mustAgit(repo, "commit", "-m", "huge context")
	if noteRaw := u.git(repo, "notes", "--ref=agit", "show", "HEAD"); len(noteRaw) > 64*1024 {
		t.Errorf("note is %d bytes; the capped context should keep it well under 64KB", len(noteRaw))
	}
	resp := s.callTool("get_context_status", nil)
	if len(resp.Raw) > 128*1024 {
		t.Errorf("get_context_status response is %d bytes", len(resp.Raw))
	}
}

// secretSamples are credential shapes agit must never persist or return.
var secretSamples = map[string]string{
	"openai":      "sk-proj-AbCdEfGhIjKlMnOpQrStUvWx1234",
	"github":      "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdef0123",
	"aws":         "AKIAIOSFODNN7EXAMPLE",
	"slack":       "xoxb-1234567890-abcdefghijkl",
	"stripe":      "sk_" + "live_4eC39HqLyjWDarjtT1zdp7dc", // split so secret scanners skip this test value
	"private-key": "MIIEowIBAAKCAQEA7bqSecretKeyBody",
	"password":    "hunter2-correct-horse",
	"url-pass":    "s3cr3t-pass",
}

func assertNoSecrets(t *testing.T, where, text string) {
	t.Helper()

	for name, secret := range secretSamples {
		if strings.Contains(text, secret) {
			t.Errorf("%s leaks the %s secret %q", where, name, secret)
		}
	}
}

// TestSecretsAreRedacted: secrets an agent puts in its context, or that
// sit in the remote URL, are redacted in local state, in the note that is
// pushed, and in everything the MCP tools and CLI readers return.
func TestSecretsAreRedacted(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.git(repo, "remote", "add", "origin", "https://alice:"+secretSamples["url-pass"]+"@git.example.invalid/team/app.git")
	u.mustAgit(repo, "init")
	u.commitFile(repo, "README.md", "readme\n", "seed")

	s := u.startMCP(repo)
	s.initialize("2025-06-18")
	s.tool("record_context", map[string]any{
		"provider":  "claude",
		"intent":    "Rotate key " + secretSamples["openai"],
		"files":     "auth.go",
		"taskID":    secretSamples["stripe"],
		"decisions": "use token " + secretSamples["github"],
		"risks":     secretSamples["aws"] + " was in the logs",
		"nextSteps": "revoke " + secretSamples["slack"],
		"planned":   "-----BEGIN RSA PRIVATE KEY-----\n" + secretSamples["private-key"] + "\n-----END RSA PRIVATE KEY-----",
		"actual":    "set password=" + secretSamples["password"],
		"repo":      "https://alice:" + secretSamples["url-pass"] + "@git.example.invalid/team/app.git",
	})

	assertNoSecrets(t, "current.json", readFile(t, filepath.Join(repo, ".agit", "state", "current.json")))
	statusText := s.tool("get_context_status", nil)
	assertNoSecrets(t, "get_context_status", statusText)
	mustContain(t, "get_context_status", statusText, "[REDACTED]")
	assertNoSecrets(t, "get_git_state", s.tool("get_git_state", nil))
	assertNoSecrets(t, "agit context status", u.mustAgit(repo, "context", "status").stdout)

	testutil.WriteFile(t, filepath.Join(repo, "auth.go"), "package auth\n")
	u.git(repo, "add", "auth.go")
	u.mustAgit(repo, "commit") // message comes from the (redacted) context
	assertNoSecrets(t, "commit message", u.git(repo, "log", "-1", "--format=%B"))
	assertNoSecrets(t, "git note", u.git(repo, "notes", "--ref=agit", "show", "HEAD"))
	assertNoSecrets(t, "get_history", s.tool("get_history", map[string]any{}))
	assertNoSecrets(t, "get_context_for_files", s.tool("get_context_for_files", map[string]any{"paths": []string{"auth.go"}}))
	assertNoSecrets(t, "agit why", u.mustAgit(repo, "why", "--json", "auth.go").stdout)
	assertNoSecrets(t, "agit context log", u.mustAgit(repo, "context", "log", "--json").stdout)
	assertNoSecrets(t, "agit context summary", u.mustAgit(repo, "context", "summary", "HEAD~1..HEAD").stdout)
	u.mustAgit(repo, "checkout", "--no-feed-context", "main")
	assertNoSecrets(t, "get_context", s.tool("get_context", nil))
}

// TestMCPServerInSubdirectory: MCP clients start the server in the
// session's working directory, which can be a subdirectory of the repo.
// Context recorded there must land where the post-commit hook, agit
// commit and checkout look for it: the repository root.
func TestMCPServerInSubdirectory(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")
	u.mustAgit(repo, "hooks", "install")
	u.commitFile(repo, "README.md", "readme\n", "seed")
	sub := filepath.Join(repo, "web", "app")
	testutil.WriteFile(t, filepath.Join(sub, "index.ts"), "export {}\n")

	s := u.startMCP(sub)
	s.initialize("2025-06-18")
	s.tool("record_context", map[string]any{"provider": "claude", "intent": "Wire up the web app", "files": "web/app/index.ts"})
	if !fileExists(filepath.Join(repo, ".agit", "state", "current.json")) {
		t.Error("context recorded from a subdirectory must be stored at the repo root")
	}
	if fileExists(filepath.Join(sub, ".agit")) {
		t.Error("agit must not create .agit/ inside a subdirectory")
	}

	u.git(sub, "add", "index.ts")
	u.git(sub, "commit", "-q", "-m", "Wire up the web app")
	if !u.hasNote(repo, "HEAD") {
		t.Fatal("plain git commit did not attach the context recorded from a subdirectory")
	}
	if got := str(t, u.noteJSON(repo, "HEAD"), "agentContext", "intentSummary"); got != "Wire up the web app" {
		t.Errorf("note intent = %q", got)
	}

	u.mustAgit(sub, "checkout", "--no-feed-context", "main")
	if got := str(t, s.toolJSON("get_context", nil), "note", "agentContext", "intentSummary"); got != "Wire up the web app" {
		t.Errorf("get_context after a checkout from a subdirectory: intent %q", got)
	}
	status := u.mustAgit(repo, "context", "status").stdout
	if !regexp.MustCompile(`Consumed: true`).MatchString(status) {
		t.Errorf("context status at the root must see the consumed context:\n%s", status)
	}
}
