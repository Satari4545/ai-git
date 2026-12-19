package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// pluginSessionStartCommand reads the shell-form SessionStart command from
// the Claude Code plugin's hooks file.
func pluginSessionStartCommand(t *testing.T) string {
	t.Helper()

	hooks := decodeJSON(t, readFile(t, filepath.Join("..", "plugins", "agit", "hooks", "hooks.json")))
	command := str(t, hooks, "hooks", "SessionStart", 0, "hooks", 0, "command")
	if command == "" {
		t.Fatal("plugin hooks.json has no SessionStart command")
	}
	return command
}

// hookShells are the shells Claude Code runs a shell-form hook in: sh -c on
// macOS and Linux and Git Bash on Windows, or PowerShell on Windows when Git
// Bash isn't installed.
func hookShells(t *testing.T) map[string][]string {
	t.Helper()

	shells := map[string][]string{}
	if sh, err := exec.LookPath("sh"); err == nil {
		shells["sh"] = []string{sh, "-c"}
	}
	if runtime.GOOS == "windows" {
		ps := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		if _, err := os.Stat(ps); err == nil {
			shells["powershell"] = []string{ps, "-NoProfile", "-NonInteractive", "-Command"}
		}
	}
	if len(shells) == 0 {
		t.Skip("no sh or PowerShell to run the hook command")
	}
	return shells
}

// TestClaudeCodePluginHook runs the plugin's SessionStart command the way
// Claude Code runs it: it injects the restored context, stays silent while
// the native bridge hook is registered (no double injection), and exits 0
// with no output when agit isn't on PATH (no failed hook, no stale text).
func TestClaudeCodePluginHook(t *testing.T) {
	t.Parallel()

	command := pluginSessionStartCommand(t)
	shells := hookShells(t)

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")
	u.commitFile(repo, "README.md", "readme\n", "seed")
	u.recordContext(repo, map[string]string{
		"provider":  "claude-code",
		"intent":    "Add retry to uploads",
		"files":     "upload.go",
		"decisions": "exponential backoff",
	})
	testutil.WriteFile(t, filepath.Join(repo, "upload.go"), "package upload\n")
	u.git(repo, "add", "upload.go")
	u.mustAgit(repo, "commit", "-m", "Add retry to uploads")
	u.mustAgit(repo, "checkout", "--no-feed-context", "main")

	for name, argv := range shells {
		t.Logf("running the plugin hook command through %s", name)
		runHook := func(u *user, cwd string) result {
			t.Helper()
			r := u.run(cwd, sessionStartInput(t, cwd), argv[0], append(argv[1:], command)...)
			if r.code != 0 {
				t.Fatalf("%s: plugin SessionStart hook exited %d (Claude Code reports a failed hook):\n%s", name, r.code, r)
			}
			return r
		}

		context := checkSessionStartOutput(t, runHook(u, repo).stdout)
		mustContain(t, name+": plugin SessionStart context", context, "ai-git restored checkout context", "Add retry to uploads", "exponential backoff")
		if r := runHook(u, tempDir(t)); strings.TrimSpace(r.stdout) != "" {
			t.Errorf("%s: plugin hook outside a repo must print nothing, got:\n%s", name, r.stdout)
		}

		// agit not installed: exit 0, nothing injected.
		missing := newUser(t, "Bob")
		missing.env = []string{"PATH=" + testutil.GitOnlyPATH(t)}
		if r := runHook(missing, repo); strings.TrimSpace(r.stdout) != "" {
			t.Errorf("%s: plugin hook without agit must print nothing, got:\n%s", name, r)
		}
	}

	// With the native hook from `agit bridge claude-code install` too, the
	// plugin's copy steps aside and the native one injects the context.
	u.mustAgit(repo, "bridge", "claude-code", "install")
	for name, argv := range shells {
		r := u.run(repo, sessionStartInput(t, repo), argv[0], append(argv[1:], command)...)
		if r.code != 0 || strings.TrimSpace(r.stdout) != "" {
			t.Errorf("%s: plugin hook with the native hook registered must exit 0 silently, got:\n%s", name, r)
		}
	}
	native := u.run(repo, sessionStartInput(t, repo), agitBin(t), "bridge", "claude-code", "hook")
	mustContain(t, "native SessionStart context", checkSessionStartOutput(t, native.stdout), "Add retry to uploads")
}
