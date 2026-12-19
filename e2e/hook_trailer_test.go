package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// TestPlainCommitGetsTrailer: with `agit hooks install`, a plain
// `git commit` gets the Agit-Context-ID trailer naming the note the hook
// attaches, and every way a commit can go sideways (a user's commit-msg
// hook rejecting it, --no-verify, an empty message, a merge, an amend)
// leaves trailers and notes consistent.
func TestPlainCommitGetsTrailer(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")

	// The user already has a commit-msg hook: it rejects WIP commits.
	userHook := "#!/bin/sh\nif grep -q '^WIP' \"$1\"; then echo 'no WIP commits' >&2; exit 1; fi\n"
	hookPath := filepath.Join(repo, ".git", "hooks", "commit-msg")
	testutil.WriteFile(t, hookPath, userHook)
	if err := os.Chmod(hookPath, 0o755); err != nil {
		t.Fatal(err)
	}
	out := u.mustAgit(repo, "hooks", "install").stdout
	mustContain(t, "hooks install", out,
		"agit: installed post-commit hook:",
		"agit: added agit block to your existing commit-msg hook:",
		"names it in an Agit-Context-ID trailer")
	mustContain(t, "hooks status", u.mustAgit(repo, "hooks", "status").stdout, "post-commit: installed", "commit-msg: installed")
	mustContain(t, "doctor", u.mustAgit(repo, "doctor").stdout, "[PASS] post-commit hook", "[PASS] commit-msg hook (trailer)")
	u.commitFile(repo, "README.md", "# app\n", "seed")
	if u.hasNote(repo, "HEAD") || strings.Contains(u.git(repo, "log", "-1", "--format=%B"), "Agit-Context-ID") {
		t.Error("a commit without recorded context must get neither a note nor a trailer")
	}

	commit := func(args ...string) result {
		t.Helper()
		return u.run(repo, "", "git", append([]string{"commit"}, args...)...)
	}

	// 1. The user's hook rejects the commit after agit's block ran.
	u.recordContext(repo, map[string]string{"provider": "claude", "intent": "Add login", "files": "login.go"})
	testutil.WriteFile(t, filepath.Join(repo, "login.go"), "package app\n")
	u.git(repo, "add", "login.go")
	if r := commit("-m", "WIP login"); r.code == 0 || !strings.Contains(r.stderr, "no WIP commits") {
		t.Fatalf("the user's commit-msg hook should still run and reject:\n%s", r)
	}

	// 2. An empty message aborts the commit; agit must not rescue it with
	// a trailer (GIT_EDITOR=true leaves the template's comments only).
	if r := commit(); r.code == 0 || !strings.Contains(r.stderr, "empty commit message") {
		t.Fatalf("an empty message must still abort the commit:\n%s", r)
	}

	// 3. The real commit: trailer and note agree.
	if r := commit("-m", "Add login"); r.code != 0 {
		t.Fatalf("git commit failed:\n%s", r)
	}
	c1 := u.git(repo, "rev-parse", "HEAD")
	if got, want := str(t, u.noteJSON(repo, c1), "contextID"), u.trailerID(repo, c1); got != want {
		t.Errorf("hook note contextID %s != trailer %s", got, want)
	}
	if got := str(t, u.noteJSON(repo, c1), "agentContext", "intentSummary"); got != "Add login" {
		t.Errorf("hook note intent = %q", got)
	}
	if got := strs(t, u.noteJSON(repo, c1), "logicState", "codeReality", "activeFiles"); len(got) != 1 || got[0] != "login.go" {
		t.Errorf("hook note files = %q", got)
	}

	// 4. --no-verify skips commit-msg: the note still comes, without a
	// trailer, as before the commit-msg hook existed.
	u.recordContext(repo, map[string]string{"provider": "claude", "intent": "Add logout"})
	testutil.WriteFile(t, filepath.Join(repo, "logout.go"), "package app\n")
	u.git(repo, "add", "logout.go")
	if r := commit("--no-verify", "-m", "Add logout"); r.code != 0 {
		t.Fatalf("git commit --no-verify failed:\n%s", r)
	}
	if msg := u.git(repo, "log", "-1", "--format=%B"); strings.Contains(msg, "Agit-Context-ID") {
		t.Errorf("--no-verify commit got a trailer:\n%s", msg)
	}
	if got := str(t, u.noteJSON(repo, "HEAD"), "agentContext", "intentSummary"); got != "Add logout" {
		t.Errorf("--no-verify note intent = %q", got)
	}

	// 5. Amend with fresh context: the amended commit keeps one trailer,
	// and the note it names is the primary one (notes.rewriteRef then
	// folds in the replaced commit's note).
	u.recordContext(repo, map[string]string{"provider": "claude", "intent": "Fix logout"})
	testutil.WriteFile(t, filepath.Join(repo, "logout.go"), "package app // fixed\n")
	u.git(repo, "add", "logout.go")
	if r := commit("--amend", "-m", "Add logout, fixed"); r.code != 0 {
		t.Fatalf("git commit --amend failed:\n%s", r)
	}
	amended := u.git(repo, "rev-parse", "HEAD")
	log := decodeJSON(t, u.mustAgit(repo, "context", "log", "-n", "1", "--json").stdout)
	if got, want := str(t, log, 0, "summary", "contextID"), u.trailerID(repo, amended); got != want {
		t.Errorf("amended commit: primary contextID %s != trailer %s", got, want)
	}

	// 6. An amend that keeps the message keeps its single trailer.
	if r := commit("--amend", "--no-edit"); r.code != 0 {
		t.Fatalf("git commit --amend --no-edit failed:\n%s", r)
	}
	if n := strings.Count(u.git(repo, "log", "-1", "--format=%B"), "Agit-Context-ID"); n != 1 {
		t.Errorf("amend --no-edit: %d trailers, want 1", n)
	}

	// 7. git merge runs commit-msg but not post-commit: no trailer, which
	// would otherwise name a note nobody attaches.
	main := u.git(repo, "branch", "--show-current")
	u.git(repo, "checkout", "-q", "-b", "side")
	u.commitFile(repo, "side.go", "package app\n", "side work")
	u.git(repo, "checkout", "-q", main)
	u.commitFile(repo, "main.go", "package app\n", "main work")
	u.recordContext(repo, map[string]string{"provider": "claude", "intent": "Merge side"})
	u.git(repo, "merge", "-q", "--no-ff", "-m", "Merge side", "side")
	if msg := u.git(repo, "log", "-1", "--format=%B"); strings.Contains(msg, "Agit-Context-ID") {
		t.Errorf("merge commit got a trailer:\n%s", msg)
	}
	if fileExists(filepath.Join(repo, ".agit", "state", "pending-note.json")) {
		t.Error("pending note left behind")
	}

	// Uninstall restores the user's hook byte for byte.
	mustContain(t, "hooks uninstall", u.mustAgit(repo, "hooks", "uninstall").stdout, "removed post-commit hook", "kept the rest of your commit-msg hook")
	if got := readFile(t, hookPath); got != userHook {
		t.Errorf("commit-msg hook after uninstall:\n%s", got)
	}
}
