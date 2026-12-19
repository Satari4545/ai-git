package agit

import (
	"slices"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// git rev-parse echoes an unresolvable argument on stdout, so get_git_state
// used to report head "HEAD" before the first commit and remoteHead
// "origin/<branch>" for every unpushed branch.
func TestBuildGitStateLeavesUnresolvedRevsEmpty(t *testing.T) {
	dir := testutil.InitRepo(t)

	st := BuildGitState()
	if st.Head != "" || st.RemoteHead != "" {
		t.Errorf("no commits: head %q remoteHead %q, want both empty", st.Head, st.RemoteHead)
	}
	ctx := &AgentContext{IntentSummary: "first"}
	populateGitContext(ctx)
	if ctx.BaseCommit != "" {
		t.Errorf("no commits: baseCommit %q, want empty", ctx.BaseCommit)
	}
	history, err := GetHistory(10, "", "")
	if err != nil || len(history) != 0 {
		t.Errorf("no commits: GetHistory = %v, %v; want empty, nil", history, err)
	}

	head := testutil.CommitFile(t, dir, "a.go", "package a\n", "seed")
	testutil.RunGit(t, dir, "remote", "add", "origin", "https://example.invalid/x.git")
	st = BuildGitState()
	if st.Head != head {
		t.Errorf("head = %q, want %s", st.Head, head)
	}
	if st.RemoteHead != "" {
		t.Errorf("unpushed branch: remoteHead %q, want empty", st.RemoteHead)
	}
}

func TestBuildGitStateRedactsRemoteCredentials(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "remote", "add", "origin", "https://alice:s3cr3t-pass@git.example.invalid/team/app.git")

	if repo := BuildGitState().Repo; strings.Contains(repo, "s3cr3t-pass") || !strings.Contains(repo, "git.example.invalid") {
		t.Errorf("repo = %q: want the host kept and the password redacted", repo)
	}
}

func TestBuildGitStateListsRealFileNames(t *testing.T) {
	const unicode = "src/ünïcødé/日本語.go"
	dir := testutil.InitRepo(t)
	testutil.StageFile(t, dir, unicode, "package mod\n")
	testutil.WriteFile(t, dir+"/notes ä.md", "x\n")

	st := BuildGitState()
	if !slices.Contains(st.Staged, unicode) {
		t.Errorf("staged = %q, want %q", st.Staged, unicode)
	}
	if !slices.Contains(st.Untracked, "notes ä.md") {
		t.Errorf("untracked = %q, want %q", st.Untracked, "notes ä.md")
	}
	if strings.Contains(st.Status, `\3`) {
		t.Errorf("status escapes non-ASCII names:\n%s", st.Status)
	}
}
