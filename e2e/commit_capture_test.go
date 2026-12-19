package e2e

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// committedFiles lists what rev changes relative to its first parent.
func (u *user) committedFiles(repo, rev string) []string {
	u.t.Helper()

	files := strings.Fields(u.git(repo, "diff-tree", "--no-commit-id", "-r", "--root", "--name-only", rev))
	slices.Sort(files)
	return files
}

// noteFiles returns the file list agit recorded in rev's logicState.
func (u *user) noteFiles(repo, rev string) []string {
	u.t.Helper()

	files := strs(u.t, u.noteJSON(repo, rev), "logicState", "codeReality", "activeFiles")
	slices.Sort(files)
	return files
}

// TestCommitCapturesWhatGitCommits: `agit commit -a`, a pathspec commit
// and `--amend` record the files the commit actually contains, not what
// happened to be staged beforehand, and the user's index ends up exactly
// as plain git leaves it.
func TestCommitCapturesWhatGitCommits(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")
	u.commitFile(repo, "a.go", "package a\n", "seed a")
	u.commitFile(repo, "b.go", "package b\n", "seed b")

	// -a: a modified tracked file and an unstaged deletion, plus an
	// untracked file git leaves alone.
	u.recordContext(repo, map[string]string{"provider": "codex", "intent": "Rework a, drop b", "files": "a.go,b.go"})
	testutil.WriteFile(t, filepath.Join(repo, "a.go"), "package a // v2\n")
	if err := os.Remove(filepath.Join(repo, "b.go")); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, filepath.Join(repo, "scratch.txt"), "not for git\n")
	u.mustAgit(repo, "commit", "-am", "Rework a, drop b")
	if got, want := u.noteFiles(repo, "HEAD"), u.committedFiles(repo, "HEAD"); !slices.Equal(got, want) || !slices.Equal(want, []string{"a.go", "b.go"}) {
		t.Errorf("agit commit -a: note files %q, commit files %q (want a.go, b.go)", got, want)
	}
	if got, want := str(t, u.noteJSON(repo, "HEAD"), "contextID"), u.trailerID(repo, "HEAD"); got != want {
		t.Errorf("agit commit -a: note contextID %s != trailer %s", got, want)
	}

	// Pathspec: commit c.go only, while d.go sits staged.
	u.recordContext(repo, map[string]string{"provider": "codex", "intent": "Add c", "files": "c.go"})
	testutil.WriteFile(t, filepath.Join(repo, "c.go"), "package c\n")
	u.git(repo, "add", "c.go")
	testutil.WriteFile(t, filepath.Join(repo, "c.go"), "package c // edited after staging\n")
	testutil.WriteFile(t, filepath.Join(repo, "d.go"), "package d\n")
	u.git(repo, "add", "d.go")
	u.mustAgit(repo, "commit", "-m", "Add c", "--", "c.go")
	if got, want := u.noteFiles(repo, "HEAD"), u.committedFiles(repo, "HEAD"); !slices.Equal(got, want) || !slices.Equal(want, []string{"c.go"}) {
		t.Errorf("agit commit -- c.go: note files %q, commit files %q (want c.go)", got, want)
	}
	if got := u.git(repo, "show", "HEAD:c.go"); got != "package c // edited after staging" {
		t.Errorf("the pathspec commit must take the working tree version of c.go, got %q", got)
	}
	if staged := u.git(repo, "diff", "--cached", "--name-only"); staged != "d.go" {
		t.Errorf("after the pathspec commit d.go must still be staged, alone; staged: %q", staged)
	}
	if got, want := str(t, u.noteJSON(repo, "HEAD"), "contextID"), u.trailerID(repo, "HEAD"); got != want {
		t.Errorf("pathspec commit: note contextID %s != trailer %s", got, want)
	}

	// --amend: the amended commit's files, relative to its parent.
	u.mustAgit(repo, "commit", "--amend", "--allow-missing-context", "-m", "Add c and d")
	if got, want := u.noteFiles(repo, "HEAD"), u.committedFiles(repo, "HEAD"); !slices.Equal(got, want) || !slices.Equal(want, []string{"c.go", "d.go"}) {
		t.Errorf("agit commit --amend: note files %q, commit files %q (want c.go, d.go)", got, want)
	}
}
