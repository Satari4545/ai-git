package e2e

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

type prCommit struct{ path, intent, decision string }

// commitWithContext records context and commits one file with agit commit
// (so the message gets an Agit-Context-ID trailer), returning the commit.
func (u *user) commitWithContext(repo string, c prCommit) string {
	u.t.Helper()

	u.recordContext(repo, map[string]string{"provider": "codex", "intent": c.intent, "files": c.path, "decisions": c.decision})
	testutil.WriteFile(u.t, filepath.Join(repo, c.path), "package app // "+c.intent+"\n")
	u.git(repo, "add", c.path)
	u.mustAgit(repo, "commit", "-m", c.intent)
	return u.git(repo, "rev-parse", "HEAD")
}

// rebaseMerge does what GitHub's "Rebase and merge" does, in a clone with
// no agit setup (so git copies no notes): replay the PR onto the current
// base branch as new commits with a new committer, and update the base
// branch to the last one. It returns the new commits, oldest first.
func (u *user) rebaseMerge(remote, dir, prRef string) []string {
	u.t.Helper()

	s := u.clone(remote, dir)
	u.git(s, "fetch", "-q", "origin", "+"+prRef+":refs/heads/pr")
	u.git(s, "checkout", "-q", "pr")
	u.git(s, "rebase", "-q", "--force-rebase", "origin/main")
	rebased := strings.Fields(u.git(s, "rev-list", "--reverse", "origin/main..HEAD"))
	u.git(s, "push", "-q", "origin", "HEAD:main")
	return rebased
}

// TestRebaseMergeCarry covers GitHub's "Rebase and merge": every PR commit
// becomes a new commit on main and no note follows. The CI path,
// `agit context carry --merged <merge_commit_sha> --push`, detects the
// rebase and gives each new commit its own original note, so `agit why`
// on main points at the right commit with only that commit's decisions.
func TestRebaseMergeCarry(t *testing.T) {
	t.Parallel()

	root := tempDir(t)
	alice := newUser(t, "Alice")
	bob := newUser(t, "Bob")
	github := newUser(t, "GitHub")

	remote := alice.bareRemote(root)
	a := alice.clone(remote, filepath.Join(root, "alice"))
	alice.mustAgit(a, "init")
	base := alice.commitFile(a, "app.go", "package app\n", "seed")
	alice.git(a, "push", "-q", "-u", "origin", "main")
	alice.git(a, "checkout", "-q", "-b", "feature/cache")

	commits := []prCommit{
		{"cache.go", "Add LRU cache", "LRU with 1k entries"},
		{"evict.go", "Evict on memory pressure", "evict at 80% heap"},
		{"metrics.go", "Export cache metrics", "Prometheus counters"},
	}
	var orig, ids []string
	for _, c := range commits {
		sha := alice.commitWithContext(a, c)
		orig = append(orig, sha)
		ids = append(ids, alice.trailerID(a, sha))
	}
	head := orig[len(orig)-1]
	alice.mustAgit(a, "push", "-u", "origin", "feature/cache")

	// Main moves on before the merge.
	b := bob.clone(remote, filepath.Join(root, "bob"))
	bob.mustAgit(b, "init")
	bob.commitFile(b, "README.md", "# app\n", "docs")
	bob.git(b, "push", "-q", "origin", "main")

	rebased := github.rebaseMerge(remote, filepath.Join(root, "server"), "refs/heads/feature/cache")
	if len(rebased) != 3 {
		t.Fatalf("rebase merge created %d commits, want 3", len(rebased))
	}
	merged := rebased[2] // merge_commit_sha: what main was updated to

	// The action: a fresh clone, notes fetched, then carry --merged --push.
	ci := github.clone(remote, filepath.Join(root, "ci"))
	github.git(ci, "fetch", "-q", "origin", "+refs/notes/agit:refs/notes/agit")
	out := github.mustAgit(ci, "context", "carry", base+".."+head, "--merged", merged, "--push", "origin").stdout
	mustContain(t, "carry --merged", out,
		"detected rebase merge: 3 new commits",
		"matched 3 of 3 commit(s)",
		"carried context onto 3 rebased commit(s)",
		"pushed agit notes to origin")
	again := github.mustAgit(ci, "context", "carry", base+".."+head, "--merged", merged, "--push", "origin").stdout
	mustContain(t, "carry --merged again", again, "already carry their context")

	bob.mustAgit(b, "pull", "-q", "origin", "main")
	for i, c := range commits {
		note := bob.noteJSON(b, rebased[i])
		if got := str(t, note, "contextID"); got != ids[i] {
			t.Errorf("%s: contextID %s, want the trailer's %s", c.intent, got, ids[i])
		}
		if got := str(t, note, "carriedFrom", 0, "commit"); got != orig[i] {
			t.Errorf("%s: carriedFrom commit %s, want %s", c.intent, got, orig[i])
		}
		why := decodeJSON(t, bob.mustAgit(b, "why", "--json", c.path).stdout)
		if got := str(t, why, "results", 0, "commits", 0, "commit"); got != rebased[i] {
			t.Errorf("why %s on main points at %s, want %s", c.path, got, rebased[i])
		}
		if got := strs(t, why, "results", 0, "commits", 0, "decisions"); !slices.Equal(got, []string{c.decision}) {
			t.Errorf("why %s decisions = %q, want only %q", c.path, got, c.decision)
		}
	}
}

// TestForkPRSummaryAndCarry mirrors what the pull_request_target workflow
// does for a fork PR, with the action's git commands: the PR commits come
// from the base repository's refs/pull/<n>/head, the fork's notes are
// fetched into refs/notes/remotes/agit-fork/agit, the summary reads them
// with hostile text neutralized, and an opted-in carry pushes the carried
// notes, and nothing else from the fork's notes, to the base repository.
func TestForkPRSummaryAndCarry(t *testing.T) {
	t.Parallel()

	root := tempDir(t)
	maint := newUser(t, "Maintainer")
	carol := newUser(t, "Carol")
	github := newUser(t, "GitHub")

	upstream := maint.bareRemote(root)
	m := maint.clone(upstream, filepath.Join(root, "maint"))
	maint.mustAgit(m, "init")
	base := maint.commitFile(m, "app.go", "package app\n", "seed")
	maint.git(m, "push", "-q", "-u", "origin", "main")

	// Carol forks, works with agit, and pushes commits and notes to her fork.
	forkDir := filepath.Join(root, "fork")
	if err := os.MkdirAll(forkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fork := carol.bareRemote(forkDir)
	c := carol.clone(upstream, filepath.Join(root, "carol"))
	carol.git(c, "remote", "set-url", "origin", fork)
	carol.git(c, "push", "-q", "origin", "main")
	carol.mustAgit(c, "init")
	// A note on a commit upstream also has: it must never reach upstream.
	carol.git(c, "notes", "--ref=agit", "add", "-m", `{"contextID":"ctx_sha256:fork-only"}`, base)
	carol.git(c, "checkout", "-q", "-b", "feature")
	carol.commitWithContext(c, prCommit{"cache.go", "Add cache", "ping @maint about <img src=x onerror=alert(1)>"})
	carol.commitWithContext(c, prCommit{"evict.go", "Evict entries", "see #1 and [docs](https://evil.example)"})
	head := carol.git(c, "rev-parse", "HEAD")
	carol.mustAgit(c, "push", "-u", "origin", "feature")
	// GitHub keeps the PR head in the base repository.
	carol.git(c, "push", "-q", upstream, "HEAD:refs/pull/1/head")

	// Summary job: base checkout, PR commits and fork notes as data.
	w := github.clone(upstream, filepath.Join(root, "ci"))
	github.git(w, "fetch", "-q", "--no-tags", "origin", "+refs/pull/1/head:refs/remotes/agit-pr/head")
	github.git(w, "fetch", "-q", "--no-tags", fork, "+refs/notes/agit:refs/notes/remotes/agit-fork/agit")
	md := github.mustAgit(w, "context", "summary", base+".."+head, "--markdown").stdout
	mustContain(t, "fork summary", md, "**2 of 2 commits** in this PR carry agent context (codex).", "@&#8203;maint", "&lt;img", `\[docs\]`, "#&#8203;1")
	mustNotContain(t, "fork summary", md, "@maint", "<img", "[docs](", "https://")

	// Rebase merge, then the opted-in carry job.
	maint.commitFile(m, "README.md", "# app\n", "docs")
	maint.git(m, "push", "-q", "origin", "main")
	rebased := github.rebaseMerge(upstream, filepath.Join(root, "server"), "refs/pull/1/head")
	github.git(w, "fetch", "-q", "origin")
	out := github.mustAgit(w, "context", "carry", base+".."+head, "--merged", rebased[len(rebased)-1], "--push", "origin").stdout
	mustContain(t, "fork carry", out, "detected rebase merge: 2 new commits", "carried context onto 2 rebased commit(s)", "pushed agit notes to origin")

	check := maint.clone(upstream, filepath.Join(root, "check"))
	maint.git(check, "fetch", "-q", "origin", "+refs/notes/agit:refs/notes/agit")
	for _, sha := range rebased {
		if !maint.hasNote(check, sha) {
			t.Errorf("rebased commit %s has no carried note upstream", sha)
		}
	}
	if maint.hasNote(check, base) {
		t.Errorf("the fork's own notes leaked upstream: %s", maint.git(check, "notes", "--ref=agit", "show", base))
	}
	if refs := maint.git(check, "ls-remote", "origin", "refs/notes/*"); strings.Contains(refs, "agit-fork") {
		t.Errorf("the fork's notes ref was pushed upstream:\n%s", refs)
	}
}
