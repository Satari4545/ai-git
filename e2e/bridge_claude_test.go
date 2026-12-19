package e2e

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// claudeHookOutputCap is Claude Code's limit on context a hook injects
// (plain stdout or additionalContext): 10,000 characters.
const claudeHookOutputCap = 10000

// sessionStartInput is the JSON Claude Code writes to a SessionStart
// hook's stdin.
func sessionStartInput(t *testing.T, cwd string) string {
	t.Helper()

	raw, err := json.Marshal(map[string]any{
		"session_id":      "0b5f3c7e-e2e0-4c1d-9d8a-6f0e2a1b9c55",
		"transcript_path": filepath.Join(cwd, "transcript.jsonl"),
		"cwd":             cwd,
		"hook_event_name": "SessionStart",
		"source":          "startup",
		"model":           "claude-opus-5",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// checkSessionStartOutput validates hook stdout the way Claude Code reads
// it: one JSON object is hook JSON (additionalContext under
// hookSpecificOutput); anything not starting with "{" is plain-text
// context. It returns the context Claude would see.
func checkSessionStartOutput(t *testing.T, stdout string) string {
	t.Helper()

	trimmed := strings.TrimSpace(stdout)
	if !strings.HasPrefix(trimmed, "{") {
		return stdout
	}
	var hook struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(trimmed), &hook); err != nil {
		t.Fatalf("hook stdout starts with '{' but is not valid hook JSON (Claude Code reports a parse failure): %v\n%s", err, stdout)
	}
	if hook.HookSpecificOutput.HookEventName != "SessionStart" {
		t.Errorf("hookSpecificOutput.hookEventName = %q, want SessionStart", hook.HookSpecificOutput.HookEventName)
	}
	return hook.HookSpecificOutput.AdditionalContext
}

// TestClaudeCodeBridge: install writes the SessionStart hook into the
// user's ~/.claude/settings.json without clobbering it, checkout feeds the
// context, and the hook, run as Claude Code runs it, injects the restored
// context.
func TestClaudeCodeBridge(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")
	settingsPath := filepath.Join(u.home, ".claude", "settings.json")
	testutil.WriteFile(t, settingsPath, `{"theme":"dark","hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo pre"}]}]}}`)

	mustContain(t, "bridge install", u.mustAgit(repo, "bridge", "claude-code", "install").stdout, "Claude Code context provider configured")
	u.mustAgit(repo, "bridge", "claude-code", "install")

	raw := readFile(t, settingsPath)
	if n := strings.Count(raw, "agit bridge claude-code hook"); n != 1 {
		t.Errorf("settings.json registers the hook %d times, want once:\n%s", n, raw)
	}
	settings := decodeJSON(t, raw)
	if str(t, settings, "theme") != "dark" || str(t, settings, "hooks", "PreToolUse", 0, "hooks", 0, "command") != "echo pre" {
		t.Errorf("install must keep existing settings:\n%s", raw)
	}
	hookType := str(t, settings, "hooks", "SessionStart", 0, "hooks", 0, "type")
	hookCommand := str(t, settings, "hooks", "SessionStart", 0, "hooks", 0, "command")
	if hookType != "command" || hookCommand != "agit bridge claude-code hook" {
		t.Fatalf("SessionStart hook = %s %q", hookType, hookCommand)
	}
	if got := u.git(repo, "config", "--get", "agit.bridge"); got != "claude-code" {
		t.Errorf("agit.bridge = %q", got)
	}

	// The settings command is "agit bridge claude-code hook"; agit is the
	// binary under test, on the user's PATH.
	hookArgs := strings.Fields(hookCommand)[1:]
	runHook := func(cwd string) result {
		t.Helper()
		r := u.run(cwd, sessionStartInput(t, cwd), agitBin(t), hookArgs...)
		if r.code != 0 {
			t.Fatalf("SessionStart hook in %s exited %d (Claude Code shows stderr, injects nothing):\n%s", cwd, r.code, r)
		}
		return r
	}

	// Nothing restored yet, or not a repo at all: inject nothing.
	if r := runHook(repo); strings.TrimSpace(r.stdout) != "" {
		t.Errorf("hook with no restored context must print nothing, got:\n%s", r.stdout)
	}
	if r := runHook(tempDir(t)); strings.TrimSpace(r.stdout) != "" {
		t.Errorf("hook outside a repo must print nothing, got:\n%s", r.stdout)
	}

	// agit commit asks Claude Code (fake) for context: `claude -p
	// --output-format json` returns the answer in the envelope's result.
	claudeArgs := u.fake("claude", testutil.FakeCLI{
		Stdout: `{"type":"result","subtype":"success","is_error":false,"result":"{\"intent\":\"Add retry to uploads\",\"files\":[\"upload.go\"],\"decisions\":[\"exponential backoff\"],\"risks\":[\"duplicate uploads\"]}"}`,
	})
	testutil.WriteFile(t, filepath.Join(repo, "upload.go"), "package upload\n")
	u.git(repo, "add", "upload.go")
	mustContain(t, "agit commit via the Claude Code provider", u.mustAgit(repo, "commit", "-m", "Add retry to uploads").stdout, "refreshed agent context from provider")
	if args := testutil.ReadFakeCLIArgs(t, claudeArgs); len(args) < 3 || args[0] != "-p" || args[1] != "--output-format" || args[2] != "json" {
		t.Errorf("claude provider args = %q", args)
	}
	if got := str(t, u.noteJSON(repo, "HEAD"), "agentContext", "provider"); got != "claude-code" {
		t.Errorf("provider note: provider %q, want claude-code", got)
	}
	out := u.mustAgit(repo, "checkout", "main").stdout
	mustContain(t, "checkout with the claude-code bridge", out, "restored checkout context from HEAD", "checkout context written to .agit/state/claude-code-feed.md")
	mustContain(t, "claude-code-feed.md", readFile(t, filepath.Join(repo, ".agit", "state", "claude-code-feed.md")), "Add retry to uploads")

	for _, cwd := range []string{repo, filepath.Join(repo, "web")} {
		if cwd != repo {
			// Claude Code started in a subdirectory of the project.
			testutil.WriteFile(t, filepath.Join(cwd, "keep"), "")
		}
		r := runHook(cwd)
		context := checkSessionStartOutput(t, r.stdout)
		mustContain(t, "SessionStart context from "+cwd, context, "ai-git restored checkout context", "Add retry to uploads", "exponential backoff", "duplicate uploads")
		if n := len([]rune(context)); n > claudeHookOutputCap {
			t.Errorf("SessionStart context is %d characters; Claude Code caps hook context at %d", n, claudeHookOutputCap)
		}
	}
}

// TestClaudeCodeHookFitsLargeContext: the SessionStart hook output must
// fit Claude Code's 10,000-character cap even for a context at agit's own
// size limits; past the cap Claude sees only a file path and a preview.
func TestClaudeCodeHookFitsLargeContext(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")
	u.commitFile(repo, "README.md", "readme\n", "seed")

	var list []string
	for i := range 20 {
		list = append(list, strings.Repeat("x", 190)+string(rune('a'+i)))
	}
	s := u.startMCP(repo)
	s.initialize("2025-06-18")
	s.tool("record_context", map[string]any{
		"provider":  "claude-code",
		"intent":    strings.Repeat("i", 480),
		"planned":   strings.Repeat("p", 1900),
		"actual":    strings.Repeat("a", 1900),
		"files":     strings.Join(list, ","),
		"decisions": strings.Join(list, ","),
		"risks":     strings.Join(list, ","),
		"nextSteps": strings.Join(list, ","),
	})
	testutil.WriteFile(t, filepath.Join(repo, "big.go"), "package big\n")
	u.git(repo, "add", "big.go")
	u.mustAgit(repo, "commit", "-m", "big context")
	u.mustAgit(repo, "checkout", "--no-feed-context", "main")

	r := u.run(repo, sessionStartInput(t, repo), agitBin(t), "bridge", "claude-code", "hook")
	if r.code != 0 {
		t.Fatalf("hook failed:\n%s", r)
	}
	context := checkSessionStartOutput(t, r.stdout)
	// Claude Code is a JavaScript host: count UTF-16 code units.
	if n := len(utf16.Encode([]rune(context))); n > claudeHookOutputCap {
		t.Fatalf("SessionStart hook prints %d characters for a max-size context; Claude Code caps hook context at %d", n, claudeHookOutputCap)
	}
	// A compact summary, not the raw note: the intent and decisions come
	// first, logicState and the deltas never appear, and it says where the
	// full context is.
	mustContain(t, "large SessionStart context", context,
		"ai-git restored checkout context", "Intent: iiii", "## Decisions", "MCP get_context")
	for _, raw := range []string{"logicState", "diffStat", strings.Repeat("p", 100), strings.Repeat("a", 100)} {
		if strings.Contains(context, raw) {
			t.Errorf("SessionStart context must not include %.20q (raw note content)", raw)
		}
	}
}

// TestClaudeCodeProviderCLIMissing: with the Claude Code bridge installed
// but no claude CLI on PATH, agit commit uses fresh context the agent
// recorded through MCP (with a one-line warning), and fails as before when
// there is none.
func TestClaudeCodeProviderCLIMissing(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")
	u.commitFile(repo, "README.md", "readme\n", "seed")
	u.mustAgit(repo, "bridge", "claude-code", "install")

	testutil.WriteFile(t, filepath.Join(repo, "upload.go"), "package upload\n")
	u.git(repo, "add", "upload.go")
	r := u.agit(repo, "commit", "-m", "Add retry to uploads")
	if r.code == 0 || !strings.Contains(r.stderr, "Claude Code CLI") || !strings.Contains(r.stderr, "record_context") {
		t.Fatalf("commit without claude and without recorded context must fail naming the CLI, got exit %d:\n%s", r.code, r)
	}

	u.recordContext(repo, map[string]string{"provider": "claude-code", "intent": "Add retry to uploads", "files": "upload.go"})
	r = u.mustAgit(repo, "commit", "-m", "Add retry to uploads")
	if !strings.Contains(r.stderr, "warning") || !strings.Contains(r.stderr, "Claude Code CLI") || strings.Count(strings.TrimSpace(r.stderr), "\n") != 0 {
		t.Errorf("want one warning line about the missing CLI, got stderr:\n%s", r.stderr)
	}
	if got := str(t, u.noteJSON(repo, "HEAD"), "agentContext", "intentSummary"); got != "Add retry to uploads" {
		t.Errorf("note intent = %q, want the recorded context", got)
	}
}
