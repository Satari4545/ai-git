package agit

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

func setupBareRemote(t *testing.T) string {
	t.Helper()
	bare := t.TempDir()
	testutil.RunGit(t, bare, "init", "--bare", "-q")
	testutil.RunGit(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
	return bare
}

func commitWithNote(t *testing.T, dir, msg, note string) {
	t.Helper()
	testutil.RunGit(t, dir, "commit", "--allow-empty", "-q", "-m", msg)
	testutil.RunGit(t, dir, "notes", "--ref=agit", "add", "-m", note, "HEAD")
}

func pushBranchAndNotes(t *testing.T, dir, bare string) {
	t.Helper()
	testutil.RunGit(t, dir, "push", "-q", bare, "HEAD:refs/heads/main", NotesRef+":"+NotesRef)
}

func chdir(t *testing.T, dir string) {
	t.Helper()
	oldwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(oldwd); err != nil {
			t.Fatal(err)
		}
	})
}

func noteForHEAD(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "notes", "--ref=agit", "show", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(out)
}

func TestParseRemoteArgs(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		valueFlags map[string]bool
		positional []string
		all        bool
		multiple   bool
		repo       string
	}{
		{"no args", nil, fetchValueFlags, nil, false, false, ""},
		{"bare remote", []string{"origin"}, fetchValueFlags, []string{"origin"}, false, false, ""},
		{"flags before remote", []string{"--prune", "upstream"}, fetchValueFlags, []string{"upstream"}, false, false, ""},
		{"remote and branch", []string{"origin", "main"}, fetchValueFlags, []string{"origin", "main"}, false, false, ""},
		{"value flags skipped", []string{"--depth", "1", "-j", "4", "-X", "ours", "upstream"}, fetchValueFlags, []string{"upstream"}, false, false, ""},
		{"attached values", []string{"--depth=1", "-j4", "upstream"}, fetchValueFlags, []string{"upstream"}, false, false, ""},
		{"--all", []string{"--all", "--prune"}, fetchValueFlags, nil, true, false, ""},
		{"--multiple", []string{"--multiple", "origin", "upstream"}, fetchValueFlags, []string{"origin", "upstream"}, false, true, ""},
		{"after --", []string{"--", "-weird"}, fetchValueFlags, []string{"-weird"}, false, false, ""},
		{"push --repo", []string{"--repo", "upstream", "-o", "ci.skip"}, pushValueFlags, nil, false, false, "upstream"},
		{"push --repo=", []string{"--repo=upstream", "main"}, pushValueFlags, []string{"main"}, false, false, "upstream"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := parseRemoteArgs(tt.args, tt.valueFlags)
			if !slices.Equal(r.positional, tt.positional) || r.all != tt.all || r.multiple != tt.multiple || r.repo != tt.repo {
				t.Errorf("parseRemoteArgs(%q) = %+v, want positional %q all %v multiple %v repo %q", tt.args, r, tt.positional, tt.all, tt.multiple, tt.repo)
			}
		})
	}
}

// TestDefaultRemotes: without a remote argument agit syncs notes with the
// remote git itself fetched from or pushed to, not always origin.
func TestDefaultRemotes(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "commit", "-q", "--allow-empty", "-m", "x")
	branch := strings.TrimSpace(testutil.RunGit(t, dir, "branch", "--show-current"))

	if got := defaultFetchRemote(); got != "origin" {
		t.Errorf("no remotes: fetch remote = %q, want origin", got)
	}
	testutil.RunGit(t, dir, "remote", "add", "upstream", "https://example.com/base.git")
	if got := defaultFetchRemote(); got != "upstream" {
		t.Errorf("one remote: fetch remote = %q, want it (git uses the only remote)", got)
	}
	testutil.RunGit(t, dir, "remote", "add", "origin", "https://example.com/fork.git")
	if got := defaultFetchRemote(); got != "origin" {
		t.Errorf("two remotes, no upstream branch: fetch remote = %q, want origin", got)
	}
	testutil.RunGit(t, dir, "config", "branch."+branch+".remote", "upstream")
	if got := defaultFetchRemote(); got != "upstream" {
		t.Errorf("branch tracks upstream: fetch remote = %q", got)
	}
	if got := pushRemoteFromArgs(nil); got != "upstream" {
		t.Errorf("push without pushRemote: %q, want the branch remote", got)
	}
	testutil.RunGit(t, dir, "config", "remote.pushDefault", "origin")
	if got := pushRemoteFromArgs(nil); got != "origin" {
		t.Errorf("push with remote.pushDefault: %q", got)
	}
	testutil.RunGit(t, dir, "config", "branch."+branch+".pushRemote", "upstream")
	if got := pushRemoteFromArgs([]string{"-u"}); got != "upstream" {
		t.Errorf("push with branch pushRemote: %q", got)
	}
	if got := pushRemoteFromArgs([]string{"--repo=origin"}); got != "origin" {
		t.Errorf("push --repo: %q", got)
	}
	if got := pushRemoteFromArgs([]string{"--repo=origin", "upstream", "main"}); got != "upstream" {
		t.Errorf("push repository argument beats --repo: %q", got)
	}
	testutil.RunGit(t, dir, "config", "branch."+branch+".remote", ".")
	testutil.RunGit(t, dir, "config", "--unset", "branch."+branch+".pushRemote")
	testutil.RunGit(t, dir, "config", "--unset", "remote.pushDefault")
	if got := defaultFetchRemote(); got != "origin" {
		t.Errorf("branch tracking a local branch: fetch remote = %q, want origin", got)
	}
}

func TestFetchSyncsNotesFromRemote(t *testing.T) {
	bare := setupBareRemote(t)
	work := testutil.InitRepo(t)

	commitWithNote(t, work, "first", `{"contextID":"ctx-fetch-1"}`)
	pushBranchAndNotes(t, work, bare)

	parent := t.TempDir()
	testutil.RunGit(t, parent, "clone", "-q", bare, "clone")
	clone := filepath.Join(parent, "clone")

	if got := noteForHEAD(t, clone); got != "" {
		t.Fatalf("plain clone unexpectedly carried agit notes: %q", got)
	}

	chdir(t, clone)
	if err := Fetch(nil); err != nil {
		t.Fatalf("Fetch(nil) = %v", err)
	}

	if got := noteForHEAD(t, clone); !strings.Contains(got, "ctx-fetch-1") {
		t.Errorf("after Fetch, note on HEAD = %q, want it to contain ctx-fetch-1", got)
	}
}

func TestFetchToleratesRemoteWithoutNotes(t *testing.T) {
	bare := setupBareRemote(t)
	work := testutil.InitRepo(t)

	testutil.RunGit(t, work, "commit", "--allow-empty", "-q", "-m", "no notes here")
	testutil.RunGit(t, work, "push", "-q", bare, "HEAD:refs/heads/main")

	parent := t.TempDir()
	testutil.RunGit(t, parent, "clone", "-q", bare, "clone")
	clone := filepath.Join(parent, "clone")

	chdir(t, clone)
	if err := Fetch(nil); err != nil {
		t.Fatalf("Fetch(nil) on note-less remote = %v, want nil", err)
	}
}

func TestPullSyncsNotesFromRemote(t *testing.T) {
	bare := setupBareRemote(t)
	work := testutil.InitRepo(t)

	commitWithNote(t, work, "first", `{"contextID":"ctx-pull-1"}`)
	pushBranchAndNotes(t, work, bare)

	parent := t.TempDir()
	testutil.RunGit(t, parent, "clone", "-q", bare, "clone")
	clone := filepath.Join(parent, "clone")

	commitWithNote(t, work, "second", `{"contextID":"ctx-pull-2"}`)
	pushBranchAndNotes(t, work, bare)

	chdir(t, clone)
	if err := Pull(nil); err != nil {
		t.Fatalf("Pull(nil) = %v", err)
	}

	if got := noteForHEAD(t, clone); !strings.Contains(got, "ctx-pull-2") {
		t.Errorf("after Pull, note on HEAD = %q, want it to contain ctx-pull-2", got)
	}
}

// forkSetup is a fork workflow: origin is the user's fork, upstream the
// base repository. Each bare remote holds notes on its own commit.
type forkSetup struct {
	work, origin, upstream              string
	originCommit, upstreamCommit, plain string
}

func setupFork(t *testing.T) forkSetup {
	t.Helper()
	var f forkSetup
	seed := testutil.InitRepo(t)
	f.origin = setupBareRemote(t)
	f.upstream = setupBareRemote(t)

	f.upstreamCommit = testutil.CommitFile(t, seed, "base.go", "package x\n", "base")
	addAgitNote(t, seed, f.upstreamCommit, `{"contextID":"ctx_sha256:upstream"}`)
	pushBranchAndNotes(t, seed, f.upstream)

	f.originCommit = testutil.CommitFile(t, seed, "fork.go", "package x\n", "fork work")
	addAgitNote(t, seed, f.originCommit, `{"contextID":"ctx_sha256:origin"}`)
	pushBranchAndNotes(t, seed, f.origin)

	parent := t.TempDir()
	testutil.RunGit(t, parent, "clone", "-q", f.origin, "work")
	f.work = filepath.Join(parent, "work")
	testutil.RunGit(t, f.work, "remote", "add", "upstream", f.upstream)
	testutil.RunGit(t, f.work, "config", "user.email", "agit-test@example.com")
	testutil.RunGit(t, f.work, "config", "user.name", "agit-test")
	chdir(t, f.work)
	return f
}

// TestFetchAllSyncsEveryRemoteWithNotesRefspec: `agit fetch --all` syncs
// notes from each remote that has the agit notes refspec, and says which
// remotes it skipped and why.
func TestFetchAllSyncsEveryRemoteWithNotesRefspec(t *testing.T) {
	f := setupFork(t)
	// A third remote without the refspec, and one git fetch --all skips.
	extra := setupBareRemote(t)
	testutil.RunGit(t, f.work, "remote", "add", "mirror", extra)
	testutil.RunGit(t, f.work, "remote", "add", "archive", f.upstream)
	captureStdout(t, func() {
		if err := Init(); err != nil {
			t.Fatal(err)
		}
	})
	testutil.RunGit(t, f.work, "config", "--unset-all", "remote.mirror.fetch", "notes")
	testutil.RunGit(t, f.work, "config", "remote.archive.skipFetchAll", "true")

	out := captureStdout(t, func() {
		if err := Fetch([]string{"--all", "-q"}); err != nil {
			t.Fatalf("Fetch --all: %v", err)
		}
	})

	if got := localNote(t, f.work, f.originCommit); !strings.Contains(got, "ctx_sha256:origin") {
		t.Errorf("origin's note not synced: %q\n%s", got, out)
	}
	if got := localNote(t, f.work, f.upstreamCommit); !strings.Contains(got, "ctx_sha256:upstream") {
		t.Errorf("upstream's note not synced (fetch --all used to sync origin only): %q\n%s", got, out)
	}
	for _, want := range []string{
		"fetched logic notes from 'origin'",
		"logic notes from 'upstream'",
		"skipping logic notes from 'mirror': no agit notes refspec (run `agit init --remote mirror`",
		"skipping logic notes from 'archive': remote.archive.skipFetchAll is set",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// TestFetchPullPushUseTheNamedRemote: a remote argument is where the notes
// come from and go to, not origin.
func TestFetchPullPushUseTheNamedRemote(t *testing.T) {
	f := setupFork(t)

	out := captureStdout(t, func() {
		if err := Fetch([]string{"-q", "upstream"}); err != nil {
			t.Fatalf("Fetch upstream: %v", err)
		}
	})
	if got := localNote(t, f.work, f.upstreamCommit); !strings.Contains(got, "ctx_sha256:upstream") {
		t.Errorf("agit fetch upstream did not sync upstream's notes: %q\n%s", got, out)
	}
	if got := localNote(t, f.work, f.originCommit); got != "" {
		t.Errorf("agit fetch upstream synced origin's notes too: %q", got)
	}

	// pull upstream main: upstream's main is behind (an ancestor), so the
	// pull is a no-op merge; the notes still come from upstream only.
	testutil.RunGit(t, f.work, "update-ref", "-d", NotesRef)
	captureStdout(t, func() {
		if err := Pull([]string{"-q", "--no-rebase", "upstream", "main"}); err != nil {
			t.Fatalf("Pull upstream main: %v", err)
		}
	})
	if got := localNote(t, f.work, f.upstreamCommit); !strings.Contains(got, "ctx_sha256:upstream") {
		t.Errorf("agit pull upstream main did not sync upstream's notes: %q", got)
	}
	if got := localNote(t, f.work, f.originCommit); got != "" {
		t.Errorf("agit pull upstream main synced origin's notes: %q", got)
	}

	// push upstream: the local note goes to upstream, not origin.
	mine := testutil.CommitFile(t, f.work, "mine.go", "package x\n", "mine")
	addAgitNote(t, f.work, mine, `{"contextID":"ctx_sha256:mine"}`)
	captureStdout(t, func() {
		if err := Push([]string{"-q", "upstream", "HEAD:refs/heads/feature"}); err != nil {
			t.Fatalf("Push upstream: %v", err)
		}
	})
	if got := remoteNote(t, f.upstream, mine); !strings.Contains(got, "ctx_sha256:mine") {
		t.Errorf("agit push upstream did not push the note to upstream: %q", got)
	}
	if got := remoteNote(t, f.origin, mine); got != "" {
		t.Errorf("agit push upstream pushed the note to origin: %q", got)
	}
}

// TestFetchMultipleAndGroups: --multiple and remote groups sync each of
// their remotes.
func TestFetchMultipleAndGroups(t *testing.T) {
	for name, args := range map[string][]string{
		"--multiple": {"-q", "--multiple", "origin", "upstream"},
		"group":      {"-q", "both"},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupFork(t)
			testutil.RunGit(t, f.work, "config", "remotes.both", "origin upstream")
			captureStdout(t, func() {
				if err := Fetch(args); err != nil {
					t.Fatalf("Fetch(%q): %v", args, err)
				}
			})
			if !strings.Contains(localNote(t, f.work, f.originCommit), "ctx_sha256:origin") || !strings.Contains(localNote(t, f.work, f.upstreamCommit), "ctx_sha256:upstream") {
				t.Errorf("Fetch(%q) did not sync both remotes' notes", args)
			}
		})
	}
}
