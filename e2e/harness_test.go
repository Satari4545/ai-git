package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// TestMain sandboxes the home directory and strips real agent CLIs from
// PATH before any test runs, and lets fake agent CLIs (copies of this test
// binary) act as those CLIs when agit runs them.
func TestMain(m *testing.M) {
	testutil.Main(m)
}

// testVersion is stamped into the binary under test.
const testVersion = "v0.0.0-e2e"

// cmdTimeout bounds every subprocess so a hang fails the test instead of
// the whole run.
const cmdTimeout = 90 * time.Second

var (
	buildOnce sync.Once
	builtAgit string
	buildErr  error
)

// agitBin builds ./cmd/agit once per test run, into a directory whose name
// has a space (like "Program Files"), and returns the binary's path.
func agitBin(t *testing.T) string {
	t.Helper()

	buildOnce.Do(func() {
		root, err := filepath.Abs("..")
		if err != nil {
			buildErr = err
			return
		}
		dir := filepath.Join(testutil.SandboxDir(t), "agit bin")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			buildErr = err
			return
		}
		// The long, symlink-free spelling, which is what the binary sees
		// as os.Executable() and writes into hooks and MCP configs.
		if canonical, err := filepath.EvalSymlinks(dir); err == nil {
			dir = canonical
		}
		name := "agit"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		out := filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-ldflags", "-X main.version="+testVersion, "-o", out, "./cmd/agit")
		cmd.Dir = root
		if combined, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("go build ./cmd/agit: %v\n%s", err, combined)
			return
		}
		builtAgit = out
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return builtAgit
}

// user is one person on one machine: their own home directory, git
// identity, and fake agent CLIs. Commands get the environment explicitly
// instead of through t.Setenv, so tests can run in parallel.
type user struct {
	t     *testing.T
	name  string
	home  string
	fakes string // fake agent CLIs, first on PATH
	env   []string
}

func newUser(t *testing.T, name string) *user {
	t.Helper()

	u := &user{t: t, name: name, home: tempDir(t), fakes: tempDir(t)}
	testutil.WriteFile(t, filepath.Join(u.home, ".gitconfig"), fmt.Sprintf(`[user]
	name = %s
	email = %s@example.com
[init]
	defaultBranch = main
[core]
	autocrlf = false
[commit]
	gpgsign = false
[advice]
	detachedHead = false
`, name, strings.ToLower(name)))
	return u
}

// tempDir is t.TempDir in the spelling git reports (no 8.3 short names on
// Windows, no symlinked /tmp on macOS), so paths compare cleanly.
func tempDir(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	if canonical, err := filepath.EvalSymlinks(dir); err == nil {
		dir = canonical
	}
	return dir
}

// environ is the environment of every process the user runs: the
// sandboxed process environment minus inherited git and agit settings,
// plus the user's home, git config, and PATH (fake CLIs, then agit).
func (u *user) environ() []string {
	var env []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(key)
		switch {
		case upper == "PATH",
			strings.HasPrefix(upper, "GIT_"),
			strings.HasPrefix(upper, "AGIT_") && upper != "AGIT_TEST_SANDBOX":
			continue
		}
		env = append(env, kv)
	}
	env = testutil.EnvWithHome(env, u.home)

	path := []string{u.fakes, filepath.Dir(agitBin(u.t)), os.Getenv("PATH")}
	if runtime.GOOS == "windows" {
		// agit runs agit.contextCommand through PowerShell on Windows.
		path = append(path, filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0"))
	}
	env = append(env,
		"PATH="+strings.Join(path, string(os.PathListSeparator)),
		"GIT_CONFIG_GLOBAL="+filepath.Join(u.home, ".gitconfig"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_EDITOR=true",
		"GIT_PAGER=cat",
	)
	return append(env, u.env...)
}

type result struct {
	stdout string
	stderr string
	code   int
}

func (r result) String() string {
	return fmt.Sprintf("exit %d\n--- stdout ---\n%s--- stderr ---\n%s", r.code, r.stdout, r.stderr)
}

// run runs name in dir with stdin and the user's environment.
func (u *user) run(dir, stdin, name string, args ...string) result {
	u.t.Helper()

	if dir == "" {
		u.t.Fatalf("run %s %q: no directory given", name, args)
	}
	ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = u.environ()
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	err := cmd.Run()
	if ctx.Err() != nil {
		u.t.Fatalf("%s %q timed out after %s\n%s%s", name, args, cmdTimeout, stdout.String(), stderr.String())
	}
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			u.t.Fatalf("%s %q: %v", name, args, err)
		}
		code = exitErr.ExitCode()
	}
	return result{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

func (u *user) agit(dir string, args ...string) result {
	u.t.Helper()
	return u.run(dir, "", agitBin(u.t), args...)
}

func (u *user) mustAgit(dir string, args ...string) result {
	u.t.Helper()

	r := u.agit(dir, args...)
	if r.code != 0 {
		u.t.Fatalf("agit %q in %s failed:\n%s", args, dir, r)
	}
	return r
}

// failAgit runs agit expecting a non-zero exit.
func (u *user) failAgit(dir string, args ...string) result {
	u.t.Helper()

	r := u.agit(dir, args...)
	if r.code == 0 {
		u.t.Fatalf("agit %q in %s: want failure, got success:\n%s", args, dir, r)
	}
	return r
}

// git runs git and returns its trimmed stdout, failing the test on error.
func (u *user) git(dir string, args ...string) string {
	u.t.Helper()

	r := u.run(dir, "", "git", args...)
	if r.code != 0 {
		u.t.Fatalf("git %q in %s failed:\n%s", args, dir, r)
	}
	return strings.TrimSpace(r.stdout)
}

// fake installs a fake agent CLI for this user and returns its args file.
func (u *user) fake(name string, cli testutil.FakeCLI) string {
	u.t.Helper()
	return testutil.InstallFakeCLI(u.t, u.fakes, name, cli)
}

// bareRemote creates a bare repository standing in for GitHub.
func (u *user) bareRemote(dir string) string {
	u.t.Helper()

	remote := filepath.Join(dir, "origin.git")
	u.git(dir, "init", "-q", "--bare", remote)
	return remote
}

func (u *user) clone(remote, dir string) string {
	u.t.Helper()

	u.git(filepath.Dir(dir), "clone", "-q", remote, dir)
	return dir
}

// initRepo creates a repository with no remote.
func (u *user) initRepo(dir string) string {
	u.t.Helper()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		u.t.Fatal(err)
	}
	u.git(dir, "init", "-q")
	return dir
}

// commitFile writes, stages and commits one file with plain git.
func (u *user) commitFile(repo, path, content, message string) string {
	u.t.Helper()

	testutil.WriteFile(u.t, filepath.Join(repo, filepath.FromSlash(path)), content)
	u.git(repo, "add", "--", path)
	u.git(repo, "commit", "-q", "-m", message)
	return u.git(repo, "rev-parse", "HEAD")
}

// recordContext records agent context through the CLI twin of the MCP
// record_context tool (same code path), for setup steps whose MCP side is
// covered elsewhere.
func (u *user) recordContext(repo string, fields map[string]string) {
	u.t.Helper()

	args := []string{"mcp", "record-context"}
	for _, flag := range []string{"provider", "intent", "message", "files", "decisions", "risks", "next-steps", "planned", "actual", "task-id", "repo", "branch", "base-commit"} {
		if v, ok := fields[flag]; ok {
			args = append(args, "--"+flag, v)
		}
	}
	u.mustAgit(repo, args...)
}

// noteJSON returns the AGIT note on rev, which must be one JSON object.
func (u *user) noteJSON(repo, rev string) map[string]any {
	u.t.Helper()

	raw := u.git(repo, "notes", "--ref=agit", "show", rev)
	var note map[string]any
	if err := json.Unmarshal([]byte(raw), &note); err != nil {
		u.t.Fatalf("note on %s is not one JSON object: %v\n%s", rev, err, raw)
	}
	return note
}

// hasNote reports whether rev has an AGIT note in repo.
func (u *user) hasNote(repo, rev string) bool {
	u.t.Helper()
	return u.run(repo, "", "git", "notes", "--ref=agit", "list", rev).code == 0
}

func readFile(t *testing.T, path string) string {
	t.Helper()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// field walks a decoded JSON value by object keys and array indexes.
func field(t *testing.T, v any, path ...any) any {
	t.Helper()

	cur := v
	for _, p := range path {
		switch key := p.(type) {
		case string:
			obj, ok := cur.(map[string]any)
			if !ok {
				t.Fatalf("at %v: want object for key %q, got %T", path, key, cur)
			}
			cur = obj[key]
		case int:
			arr, ok := cur.([]any)
			if !ok || key >= len(arr) {
				t.Fatalf("at %v: want array with index %d, got %v", path, key, cur)
			}
			cur = arr[key]
		}
	}
	return cur
}

func str(t *testing.T, v any, path ...any) string {
	t.Helper()

	s, ok := field(t, v, path...).(string)
	if !ok {
		t.Fatalf("at %v: want string, got %v", path, field(t, v, path...))
	}
	return s
}

func strs(t *testing.T, v any, path ...any) []string {
	t.Helper()

	raw := field(t, v, path...)
	if raw == nil {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok {
		t.Fatalf("at %v: want array, got %T", path, raw)
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		s, ok := item.(string)
		if !ok {
			t.Fatalf("at %v: want string items, got %T", path, item)
		}
		out = append(out, s)
	}
	return out
}

func decodeJSON(t *testing.T, raw string) any {
	t.Helper()

	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, raw)
	}
	return v
}

func mustContain(t *testing.T, what, got string, wants ...string) {
	t.Helper()

	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("%s: missing %q in:\n%s", what, want, got)
		}
	}
}

func mustNotContain(t *testing.T, what, got string, unwanted ...string) {
	t.Helper()

	for _, bad := range unwanted {
		if strings.Contains(got, bad) {
			t.Errorf("%s: must not contain %q, got:\n%s", what, bad, got)
		}
	}
}
