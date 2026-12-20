package e2e

import (
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// TestOnboarding walks a new user through the first minutes: help and
// version, agit init (twice), doctor, hooks, bridge and MCP install, and
// the MCP server started exactly as the installed Codex config says.
func TestOnboarding(t *testing.T) {
	t.Parallel()

	root := tempDir(t)
	u := newUser(t, "Alice")
	remote := u.bareRemote(root)
	repo := u.clone(remote, filepath.Join(root, "app"))

	help := u.mustAgit(repo, "--help").stdout
	mustContain(t, "agit --help", help, "agit init", "agit why", "agit mcp serve", "agit hooks install", "passed through to git")
	for _, args := range [][]string{{"-h"}, {"help"}, {}} {
		if got := u.mustAgit(repo, args...).stdout; got != help {
			t.Errorf("agit %q must print the same help as --help", args)
		}
	}
	for _, flag := range []string{"--version", "-v", "version"} {
		if got := u.mustAgit(repo, flag).stdout; got != "agit "+testVersion+"\n" {
			t.Errorf("agit %s = %q", flag, got)
		}
	}
	if got := strings.TrimSpace(u.mustAgit(repo, "rev-parse", "--is-inside-work-tree").stdout); got != "true" {
		t.Errorf("unknown commands must pass through to git, got %q", got)
	}

	// agit init, then again: idempotent.
	out := u.mustAgit(repo, "init").stdout
	mustContain(t, "agit init", out,
		"configured 'origin' so plain git fetch brings teammates' agit notes into refs/notes/remotes/origin/agit",
		"configured notes.rewriteRef so amend/rebase keep agit notes",
		"added .agit/ to .git/info/exclude",
		"agit is ready.",
		"Plain git commits:   agit hooks install",
	)
	out = u.mustAgit(repo, "init").stdout
	mustContain(t, "second agit init", out, "notes refspec already configured for 'origin'", "notes.rewriteRef already covers agit notes")
	mustNotContain(t, "second agit init", out, "added .agit/")
	if got := u.git(repo, "config", "--get-all", "remote.origin.fetch"); strings.Count(got, "+refs/notes/agit*:refs/notes/remotes/origin/agit*") != 1 || strings.Contains(got, "+refs/notes/agit:refs/notes/agit") {
		t.Errorf("notes refspec must be configured exactly once:\n%s", got)
	}
	if got := u.git(repo, "config", "--get-all", "notes.rewriteRef"); got != "refs/notes/agit" {
		t.Errorf("notes.rewriteRef = %q", got)
	}
	if n := strings.Count(readFile(t, filepath.Join(repo, ".git", "info", "exclude")), "\n.agit/\n"); n != 1 {
		t.Errorf(".git/info/exclude lists .agit/ %d times, want once", n)
	}

	// Local agent state never gets staged.
	u.recordContext(repo, map[string]string{"provider": "codex", "intent": "Try agit"})
	u.git(repo, "add", "-A")
	if staged := u.git(repo, "status", "--porcelain"); strings.Contains(staged, ".agit") {
		t.Errorf("git add -A staged agit state:\n%s", staged)
	}

	// doctor before any agent setup: WARNs, no FAIL, exit 0.
	doctor := u.mustAgit(repo, "doctor").stdout
	mustContain(t, "doctor before setup", doctor,
		"[PASS] git repository",
		"[PASS] agit init (notes refspec)",
		"[PASS] notes survive amend/rebase",
		"[WARN] bridge configured",
		"[SKIP] bridge CLI on PATH",
		"[WARN] post-commit hook",
		"[SKIP] commit-msg hook (trailer)",
	)
	mustNotContain(t, "doctor before setup", doctor, "[FAIL]")

	// hooks.
	mustContain(t, "hooks status before install", u.mustAgit(repo, "hooks", "status").stdout, "post-commit: not installed")
	mustContain(t, "hooks install", u.mustAgit(repo, "hooks", "install").stdout, "agit: installed post-commit hook:", "agit: installed commit-msg hook:")
	mustContain(t, "hooks install again", u.mustAgit(repo, "hooks", "install").stdout, "agit: post-commit hook already installed:", "agit: commit-msg hook already installed:")
	status := u.mustAgit(repo, "hooks", "status").stdout
	mustContain(t, "hooks status", status, "post-commit: installed", "commit-msg: installed", "agit binary: "+filepath.ToSlash(agitBin(t)))
	mustNotContain(t, "agit init after hooks install", u.mustAgit(repo, "init").stdout, "Plain git commits:")

	// Agent setup with a (fake) Codex on PATH: doctor goes green.
	u.fake("codex", testutil.FakeCLI{})
	mustContain(t, "bridge install", u.mustAgit(repo, "bridge", "codex", "install").stdout, "Codex context provider configured")
	mustContain(t, "mcp install", u.mustAgit(repo, "mcp", "install", "codex").stdout, "Installed agit MCP server for Codex.")
	mustContain(t, "mcp install again", u.mustAgit(repo, "mcp", "install", "codex").stdout, "already configured for Codex")
	doctor = u.mustAgit(repo, "doctor").stdout
	mustContain(t, "doctor after setup", doctor,
		"[PASS] bridge configured",
		"[PASS] bridge CLI on PATH",
		"[PASS] MCP server installed",
		"[PASS] post-commit hook",
		"[PASS] commit-msg hook (trailer)",
	)
	mustNotContain(t, "doctor after setup", doctor, "[FAIL]")

	// Start the MCP server exactly as Codex would from config.toml.
	config := readFile(t, filepath.Join(u.home, ".codex", "config.toml"))
	m := regexp.MustCompile(`(?m)^command = (".*")$`).FindStringSubmatch(config)
	if m == nil || !strings.Contains(config, `args = ["mcp", "serve"]`) {
		t.Fatalf("unexpected Codex MCP config:\n%s", config)
	}
	command, err := strconv.Unquote(m[1])
	if err != nil {
		t.Fatalf("command %s is not a valid TOML basic string: %v", m[1], err)
	}
	if runtime.GOOS == "windows" {
		// Windows clients spawn without PATHEXT, so the command must be
		// the absolute .exe path.
		if command != agitBin(t) {
			t.Errorf("Windows MCP command = %q, want the absolute binary path %q", command, agitBin(t))
		}
	} else {
		if command != "agit" {
			t.Errorf("MCP command = %q, want agit", command)
		}
		command = agitBin(t) // what PATH resolves "agit" to for this user
	}
	s := u.startMCPCommand(repo, command, "mcp", "serve")
	s.initialize("2025-06-18")
	if got := str(t, s.toolJSON("get_context_status", nil), "activeContext", "intentSummary"); got != "Try agit" {
		t.Errorf("MCP server from the Codex config: intent %q", got)
	}
	if code := s.closeAndWait(); code != 0 {
		t.Errorf("MCP server exited %d", code)
	}
}
