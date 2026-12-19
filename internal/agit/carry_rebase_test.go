package agit

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// rebaseRepo is a temp repo with a base commit, a feature branch of four
// commits, and helpers to rewrite that branch the way a rebase merge does.
type rebaseRepo struct {
	dir, mainBranch, base string
	orig                  map[string]string // subject -> original commit
	head                  string            // original feature head
}

func (p *rebaseRepo) prRange() string { return p.base + ".." + p.head }

func newRebaseRepo(t *testing.T) *rebaseRepo {
	t.Helper()
	// InitRepo isolates git config, so notes.rewriteRef is unset and a
	// rebase copies no notes: carry is what is under test.
	dir := testutil.InitRepo(t)
	p := &rebaseRepo{dir: dir, orig: map[string]string{}}
	testutil.StageFile(t, dir, "shared.txt", "one\ntwo\nthree\n")
	p.base = testutil.CommitFile(t, dir, "base.go", "package x", "base")
	p.mainBranch = strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "--abbrev-ref", "HEAD"))
	testutil.RunGit(t, dir, "checkout", "-q", "-b", "feature")
	return p
}

// commit adds a feature commit (with a note when id is set).
func (p *rebaseRepo) commit(t *testing.T, path, content, subject, id, createdAt string) string {
	t.Helper()
	sha := testutil.CommitFile(t, p.dir, path, content, subject)
	if id != "" {
		addAgitNote(t, p.dir, sha, carryTestNote(t, id, subject, createdAt, []string{"decided " + subject}, nil, nil))
	}
	p.orig[subject] = sha
	p.head = sha
	return sha
}

// onMain runs fn with the main branch checked out, then returns to feature.
func (p *rebaseRepo) onMain(t *testing.T, fn func()) string {
	t.Helper()
	testutil.RunGit(t, p.dir, "checkout", "-q", p.mainBranch)
	fn()
	tip := strings.TrimSpace(testutil.RunGit(t, p.dir, "rev-parse", "HEAD"))
	testutil.RunGit(t, p.dir, "checkout", "-q", "feature")
	return tip
}

// rebased returns the feature branch's commits after a rebase, by subject.
func (p *rebaseRepo) rebased(t *testing.T, upstream string) map[string]string {
	t.Helper()
	out := testutil.RunGit(t, p.dir, "log", "--format=%H %s", upstream+"..feature")
	got := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		sha, subject, _ := strings.Cut(line, " ")
		got[subject] = sha
	}
	return got
}

func gitMayFail(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func noteContextID(t *testing.T, commit string) string {
	t.Helper()
	obj, _, ok := noteOn(t, commit)
	if !ok {
		t.Fatalf("%s has no note", shortSHA(commit))
	}
	return jsonString(t, obj["contextID"])
}

func carriedCommits(t *testing.T, commit string) []string {
	t.Helper()
	_, carried, ok := noteOn(t, commit)
	if !ok {
		t.Fatalf("%s has no note", shortSHA(commit))
	}
	var commits []string
	for _, c := range carried {
		commits = append(commits, c.Commit)
	}
	return commits
}

// TestCarryOntoRangeAfterRealRebase: a real `git rebase` onto an advanced
// base, with a conflict resolved along the way, then one note per rebased
// commit.
func TestCarryOntoRangeAfterRealRebase(t *testing.T) {
	p := newRebaseRepo(t)
	p.commit(t, "a.go", "package x // a", "add parser", "ctx_sha256:c1", "2026-01-01T00:00:00Z")
	p.commit(t, "shared.txt", "one\ntwo feature\nthree\n", "tune shared", "ctx_sha256:c2", "2026-01-02T00:00:00Z")
	p.commit(t, "b.go", "package x // b", "tidy", "", "")
	p.commit(t, "c.go", "package x // c", "wire readers", "ctx_sha256:c4", "2026-01-04T00:00:00Z")

	newBase := p.onMain(t, func() {
		testutil.StageFile(t, p.dir, "shared.txt", "one\ntwo main\nthree\n")
		testutil.CommitFile(t, p.dir, "main.go", "package x // main", "main moves on")
	})

	t.Setenv("GIT_EDITOR", "true")
	if out, err := gitMayFail(p.dir, "rebase", p.mainBranch); err == nil {
		t.Fatalf("expected a rebase conflict on shared.txt:\n%s", out)
	}
	// Resolving the conflict changes the commit's patch, so it can only be
	// matched by author, author date, and subject.
	testutil.StageFile(t, p.dir, "shared.txt", "one\ntwo main and feature\nthree\n")
	testutil.RunGit(t, p.dir, "rebase", "--continue")
	newHead := strings.TrimSpace(testutil.RunGit(t, p.dir, "rev-parse", "feature"))
	got := p.rebased(t, newBase)
	if len(got) != 4 {
		t.Fatalf("rebase produced %d commits, want 4: %v", len(got), got)
	}

	out := runCarry(t, p.prRange(), "--onto-range", newBase+".."+newHead)
	for _, want := range []string{
		"matched 4 of 4 commit(s) to rebased commits",
		"(3 by patch-id, 1 by author/date/subject)",
		shortSHA(p.orig["tune shared"]) + " -> " + shortSHA(got["tune shared"]) + " (author/date/subject)",
		shortSHA(p.orig["add parser"]) + " -> " + shortSHA(got["add parser"]) + " (patch-id)",
		"carried context onto 3 rebased commit(s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("carry output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, shortSHA(p.orig["tidy"])+" ->") {
		t.Errorf("commits without a note should not be listed:\n%s", out)
	}

	for subject, id := range map[string]string{"add parser": "ctx_sha256:c1", "tune shared": "ctx_sha256:c2", "wire readers": "ctx_sha256:c4"} {
		// One context per commit keeps its ID, so it still matches the
		// Agit-Context-ID trailer the rebase kept.
		if gotID := noteContextID(t, got[subject]); gotID != id {
			t.Errorf("%q: contextID %q, want %q", subject, gotID, id)
		}
		if c := carriedCommits(t, got[subject]); len(c) != 1 || c[0] != p.orig[subject] {
			t.Errorf("%q: carriedFrom commits %v, want [%s]", subject, c, p.orig[subject])
		}
	}
	if _, _, ok := noteOn(t, got["tidy"]); ok {
		t.Error("a commit whose original had no note must not get one")
	}

	again := runCarry(t, p.prRange(), "--onto-range", newBase+".."+newHead)
	if !strings.Contains(again, "all 3 rebased commit(s) already carry their context") {
		t.Errorf("second carry should be a no-op:\n%s", again)
	}
}

// TestCarryOntoRangeFoldsDroppedAndFixup: a commit the rebase dropped
// (its change was already upstream) folds onto the last rebased commit; a
// fixup squashed by --autosquash joins the commit it fixes up.
func TestCarryOntoRangeFoldsDroppedAndFixup(t *testing.T) {
	p := newRebaseRepo(t)
	p.commit(t, "a.go", "package x // a", "add parser", "ctx_sha256:c1", "2026-01-01T00:00:00Z")
	cache := p.commit(t, "cache.go", "package x // cache", "add cache", "ctx_sha256:c2", "2026-01-02T00:00:00Z")
	p.commit(t, "a.go", "package x // a, fixed", "fixup! add parser", "ctx_sha256:c3", "2026-01-03T00:00:00Z")
	p.commit(t, "c.go", "package x // c", "wire readers", "ctx_sha256:c4", "2026-01-04T00:00:00Z")

	// The cache change lands on main on its own first, so the rebase drops
	// it as already applied.
	newBase := p.onMain(t, func() { testutil.RunGit(t, p.dir, "cherry-pick", cache) })

	t.Setenv("GIT_SEQUENCE_EDITOR", "true")
	testutil.RunGit(t, p.dir, "rebase", "-q", "-i", "--autosquash", p.mainBranch)
	newHead := strings.TrimSpace(testutil.RunGit(t, p.dir, "rev-parse", "feature"))
	got := p.rebased(t, newBase)
	if len(got) != 2 || got["add parser"] == "" || got["wire readers"] == "" {
		t.Fatalf("rebase should leave 'add parser' and 'wire readers', got %v", got)
	}

	out := runCarry(t, p.prRange(), "--onto-range", newBase+".."+newHead)
	for _, want := range []string{
		"matched 2 of 4 commit(s)",
		"(1 by patch-id, 1 by author/date/subject)",
		"1 fixup/squash commit(s) were folded by the rebase",
		shortSHA(p.orig["fixup! add parser"]) + " -> " + shortSHA(got["add parser"]),
		"1 commit(s) have no rebased counterpart",
		shortSHA(cache) + " -> " + shortSHA(got["wire readers"]),
		"carried context onto 2 rebased commit(s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("carry output missing %q:\n%s", want, out)
		}
	}

	if c := carriedCommits(t, got["add parser"]); len(c) != 2 || c[0] != p.orig["add parser"] || c[1] != p.orig["fixup! add parser"] {
		t.Errorf("'add parser' should carry itself and its fixup, got %v", c)
	}
	if c := carriedCommits(t, got["wire readers"]); len(c) != 2 || c[0] != cache || c[1] != p.orig["wire readers"] {
		t.Errorf("the last rebased commit should carry the dropped commit and itself, got %v", c)
	}
	// Two contexts on one commit: a recomputed ID, the newest stays primary.
	obj, _, _ := noteOn(t, got["wire readers"])
	if id := jsonString(t, obj["contextID"]); id == "ctx_sha256:c4" || !strings.HasPrefix(id, "ctx_sha256:") {
		t.Errorf("combined note should get a recomputed contextID, got %q", id)
	}
	if !strings.Contains(string(obj["agentContext"]), "wire readers") {
		t.Errorf("newest context should stay primary: %s", obj["agentContext"])
	}
}

func TestCarryOntoRangeKeepsLocallyRewrittenNotes(t *testing.T) {
	p := newRebaseRepo(t)
	testutil.RunGit(t, p.dir, "config", "notes.rewriteRef", NotesRef)
	p.commit(t, "a.go", "package x // a", "add parser", "ctx_sha256:c1", "2026-01-01T00:00:00Z")
	p.commit(t, "c.go", "package x // c", "wire readers", "ctx_sha256:c4", "2026-01-04T00:00:00Z")
	newBase := p.onMain(t, func() { testutil.CommitFile(t, p.dir, "main.go", "package x // main", "main moves on") })
	testutil.RunGit(t, p.dir, "rebase", "-q", p.mainBranch)
	newHead := strings.TrimSpace(testutil.RunGit(t, p.dir, "rev-parse", "feature"))
	before := testutil.RunGit(t, p.dir, "rev-parse", NotesRef)

	// git already copied each note; carrying must not double them.
	out := runCarry(t, p.prRange(), "--onto-range", newBase+".."+newHead)
	if !strings.Contains(out, "all 2 rebased commit(s) already carry their context") {
		t.Errorf("notes copied by notes.rewriteRef should count as carried:\n%s", out)
	}
	if after := testutil.RunGit(t, p.dir, "rev-parse", NotesRef); after != before {
		t.Error("carry rewrote notes git had already copied")
	}
}

func TestCarryOntoRangeRejectsBadTargets(t *testing.T) {
	p := newRebaseRepo(t)
	p.commit(t, "a.go", "package x // a", "add parser", "ctx_sha256:c1", "2026-01-01T00:00:00Z")
	p.commit(t, "c.go", "package x // c", "wire readers", "ctx_sha256:c4", "2026-01-04T00:00:00Z")

	var side, mainTwo, merge string
	p.onMain(t, func() {
		testutil.CommitFile(t, p.dir, "m1.go", "package x // m1", "main one")
		testutil.RunGit(t, p.dir, "checkout", "-q", "-b", "side")
		side = testutil.CommitFile(t, p.dir, "s.go", "package x // s", "side work")
		testutil.RunGit(t, p.dir, "checkout", "-q", p.mainBranch)
		mainTwo = testutil.CommitFile(t, p.dir, "m2.go", "package x // m2", "main two")
		testutil.RunGit(t, p.dir, "merge", "-q", "--no-ff", "-m", "merge side", "side")
		merge = strings.TrimSpace(testutil.RunGit(t, p.dir, "rev-parse", "HEAD"))
	})

	for _, tc := range []struct{ name, targets, want string }{
		{"merge commit inside", p.base + ".." + merge, "merge commit"},
		{"base not an ancestor", side + ".." + p.orig["add parser"], "not an ancestor"},
		{"empty range", p.base + ".." + p.base, "is empty"},
		// Several targets, none of which matches: refuse rather than fold
		// every note onto an unrelated commit.
		{"nothing matches", p.base + ".." + mainTwo, "none of the 2 commit(s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := captureStdoutConcurrent(t, func() error {
				return ContextCarry([]string{p.prRange(), "--onto-range", tc.targets})
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want error containing %q, got %v\n%s", tc.want, err, out)
			}
		})
	}
	if out := runCarry(t, p.prRange(), "--onto-range", p.base+".."+p.head); !strings.Contains(out, "already in the history") {
		t.Errorf("a target range holding the original commits needs no carry:\n%s", out)
	}
	if _, _, ok := noteOn(t, mainTwo); ok {
		t.Error("a refused carry wrote a note")
	}
}

func TestDetectMergeShape(t *testing.T) {
	setup := func(t *testing.T) *rebaseRepo {
		p := newRebaseRepo(t)
		p.commit(t, "a.go", "package x // a", "add parser", "ctx_sha256:c1", "2026-01-01T00:00:00Z")
		p.commit(t, "b.go", "package x // b", "tidy", "", "")
		p.commit(t, "c.go", "package x // c", "wire readers", "ctx_sha256:c4", "2026-01-04T00:00:00Z")
		return p
	}
	detect := func(t *testing.T, p *rebaseRepo, merged string) mergeShape {
		t.Helper()
		r, err := resolveCommitRange(p.prRange())
		if err != nil {
			t.Fatal(err)
		}
		shape, err := detectMergeShape(r, merged)
		if err != nil {
			t.Fatal(err)
		}
		return shape
	}

	t.Run("merge commit", func(t *testing.T) {
		p := setup(t)
		m := p.onMain(t, func() {
			testutil.CommitFile(t, p.dir, "main.go", "package x // main", "main moves on")
			testutil.RunGit(t, p.dir, "merge", "-q", "--no-ff", "-m", "Merge feature", "feature")
		})
		if s := detect(t, p, m); s.kind != shapeMerge {
			t.Errorf("shape = %+v, want merge", s)
		}
	})

	t.Run("fast-forward", func(t *testing.T) {
		p := setup(t)
		if s := detect(t, p, p.head); s.kind != shapeMerge {
			t.Errorf("shape = %+v, want merge", s)
		}
	})

	t.Run("squash", func(t *testing.T) {
		p := setup(t)
		tip := p.onMain(t, func() { testutil.CommitFile(t, p.dir, "main.go", "package x // main", "main moves on") })
		squash := strings.TrimSpace(testutil.RunGit(t, p.dir, "commit-tree", p.head+"^{tree}", "-p", tip, "-m", "Feature (#7)"))
		if s := detect(t, p, squash); s.kind != shapeSingle || !strings.Contains(s.reason, "squash merge") {
			t.Errorf("shape = %+v, want single (squash)", s)
		}
	})

	t.Run("rebase", func(t *testing.T) {
		p := setup(t)
		tip := p.onMain(t, func() { testutil.CommitFile(t, p.dir, "main.go", "package x // main", "main moves on") })
		testutil.RunGit(t, p.dir, "rebase", "-q", p.mainBranch)
		newHead := strings.TrimSpace(testutil.RunGit(t, p.dir, "rev-parse", "feature"))
		s := detect(t, p, newHead)
		if s.kind != shapeRebase || s.commits != 3 || s.newBase != tip {
			t.Errorf("shape = %+v, want rebase of 3 commits onto %s", s, shortSHA(tip))
		}
	})

	t.Run("rebase without base movement", func(t *testing.T) {
		// GitHub rewrites every commit even when the PR is up to date.
		p := setup(t)
		testutil.RunGit(t, p.dir, "-c", "user.name=GitHub", "-c", "user.email=noreply@github.com", "rebase", "-q", "--force-rebase", p.base)
		newHead := strings.TrimSpace(testutil.RunGit(t, p.dir, "rev-parse", "feature"))
		s := detect(t, p, newHead)
		if s.kind != shapeRebase || s.commits != 3 || s.newBase != p.base {
			t.Errorf("shape = %+v, want rebase of 3 commits onto the base", s)
		}
	})

	t.Run("single-commit PR", func(t *testing.T) {
		p := newRebaseRepo(t)
		p.commit(t, "a.go", "package x // a", "add parser", "ctx_sha256:c1", "2026-01-01T00:00:00Z")
		tip := p.onMain(t, func() { testutil.CommitFile(t, p.dir, "main.go", "package x // main", "main moves on") })
		testutil.RunGit(t, p.dir, "rebase", "-q", tip)
		newHead := strings.TrimSpace(testutil.RunGit(t, p.dir, "rev-parse", "feature"))
		if s := detect(t, p, newHead); s.kind != shapeSingle {
			t.Errorf("shape = %+v, want single", s)
		}
	})

	t.Run("merge commit without the head", func(t *testing.T) {
		p := setup(t)
		m := p.onMain(t, func() {
			testutil.RunGit(t, p.dir, "checkout", "-q", "-b", "other")
			testutil.CommitFile(t, p.dir, "o.go", "package x // o", "other work")
			testutil.RunGit(t, p.dir, "checkout", "-q", p.mainBranch)
			testutil.CommitFile(t, p.dir, "main.go", "package x // main", "main moves on")
			testutil.RunGit(t, p.dir, "merge", "-q", "--no-ff", "-m", "Merge other", "other")
		})
		if s := detect(t, p, m); s.kind != shapeSingle || !strings.Contains(s.reason, "2 parents") {
			t.Errorf("shape = %+v, want the single-commit fallback", s)
		}
	})

	t.Run("only the tip matches", func(t *testing.T) {
		// A squash whose commit happens to equal the last PR commit's
		// patch: one note on it, as for a squash.
		p := setup(t)
		tip := p.onMain(t, func() { testutil.CommitFile(t, p.dir, "main.go", "package x // main", "main moves on") })
		testutil.RunGit(t, p.dir, "checkout", "-q", "-b", "lone", tip)
		testutil.RunGit(t, p.dir, "cherry-pick", p.head)
		lone := strings.TrimSpace(testutil.RunGit(t, p.dir, "rev-parse", "HEAD"))
		testutil.RunGit(t, p.dir, "checkout", "-q", "feature")
		if s := detect(t, p, lone); s.kind != shapeSingle || !strings.Contains(s.reason, "only") {
			t.Errorf("shape = %+v, want single (only the tip matches)", s)
		}
	})
}

// TestCarryMergedRebase runs the CI entry point (--merged) on a real
// rebase merge and checks every rebased commit got its own note.
func TestCarryMergedRebase(t *testing.T) {
	p := newRebaseRepo(t)
	p.commit(t, "a.go", "package x // a", "add parser", "ctx_sha256:c1", "2026-01-01T00:00:00Z")
	p.commit(t, "b.go", "package x // b", "add cache", "ctx_sha256:c2", "2026-01-02T00:00:00Z")
	p.commit(t, "c.go", "package x // c", "wire readers", "ctx_sha256:c3", "2026-01-03T00:00:00Z")
	p.onMain(t, func() { testutil.CommitFile(t, p.dir, "main.go", "package x // main", "main moves on") })
	testutil.RunGit(t, p.dir, "rebase", "-q", p.mainBranch)
	merged := strings.TrimSpace(testutil.RunGit(t, p.dir, "rev-parse", "feature"))
	got := p.rebased(t, p.mainBranch)

	out := runCarry(t, p.prRange(), "--merged", merged)
	if !strings.Contains(out, "detected rebase merge: 3 new commits") || !strings.Contains(out, "carried context onto 3 rebased commit(s)") {
		t.Errorf("unexpected output:\n%s", out)
	}
	for subject, id := range map[string]string{"add parser": "ctx_sha256:c1", "add cache": "ctx_sha256:c2", "wire readers": "ctx_sha256:c3"} {
		if gotID := noteContextID(t, got[subject]); gotID != id {
			t.Errorf("%q: contextID %q, want %q", subject, gotID, id)
		}
	}
}

func TestCarryMergedSquashAndMerge(t *testing.T) {
	p := newRebaseRepo(t)
	p.commit(t, "a.go", "package x // a", "add parser", "ctx_sha256:c1", "2026-01-01T00:00:00Z")
	p.commit(t, "c.go", "package x // c", "wire readers", "ctx_sha256:c3", "2026-01-03T00:00:00Z")
	squash := strings.TrimSpace(testutil.RunGit(t, p.dir, "commit-tree", p.head+"^{tree}", "-p", p.base, "-m", "Feature (#9)"))

	out := runCarry(t, p.prRange(), "--merged", squash, "--dry-run")
	if !strings.Contains(out, "detected squash merge") || !strings.Contains(out, "would write context from 2 of 2 commit(s) onto "+shortSHA(squash)) {
		t.Errorf("unexpected squash output:\n%s", out)
	}

	m := p.onMain(t, func() { testutil.RunGit(t, p.dir, "merge", "-q", "--no-ff", "-m", "Merge feature", "feature") })
	if out := runCarry(t, p.prRange(), "--merged", m); !strings.Contains(out, "nothing to carry") {
		t.Errorf("merge commit should need no carry:\n%s", out)
	}
	if _, _, ok := noteOn(t, m); ok {
		t.Error("carry wrote a note onto a merge commit")
	}
}

func TestMatchRebasedCommits(t *testing.T) {
	c := func(id, patch, identity, subject string) rebaseCommit {
		return rebaseCommit{Commit: id, Short: id[:7], PatchID: patch, Identity: identity, Subject: subject}
	}
	sources := []rebaseCommit{
		c("a000000000", "p0", "i0", "add parser"),
		c("a111111111", "p1", "i1", "tune"),
		c("a222222222", "pX", "i2", "add again"), // same patch as the next
		c("a333333333", "pX", "i3", "add again 2"),
		c("a444444444", "", "i4", "empty"),
		c("a555555555", "p5", "i5", "fixup! add parser"),
	}
	targets := []rebaseCommit{
		c("b000000000", "p0-changed", "i0", "add parser"), // patch changed: identity
		c("b111111111", "p1", "i1", "tune"),
		c("b222222222", "pX", "i2", "add again"),
		c("b333333333", "pX", "i3", "add again 2"),
		c("b444444444", "pZ", "iZ", "unrelated"),
	}
	srcFor, how := matchRebasedCommits(sources, targets)
	want := []int{0, 1, 2, 3, -1}
	for i := range want {
		if srcFor[i] != want[i] {
			t.Fatalf("srcFor = %v, want %v (how %v)", srcFor, want, how)
		}
	}
	if how[0] != matchByIdentity || how[1] != matchByPatchID || how[2] != matchByPatchID || how[4] != "" {
		t.Errorf("how = %v", how)
	}

	targetOf := map[int]int{0: 0, 1: 1, 2: 2, 3: 3}
	if tgt, followed := foldTarget(5, sources, targetOf, 4); tgt != 0 || !followed {
		t.Errorf("fixup should follow the commit it names: %d %v", tgt, followed)
	}
	if tgt, followed := foldTarget(4, sources, targetOf, 4); tgt != 4 || followed {
		t.Errorf("a dropped commit folds onto the last target: %d %v", tgt, followed)
	}
	sources[5].Subject = "fixup! fixup! add parser"
	if tgt, _ := foldTarget(5, sources, targetOf, 4); tgt != 0 {
		t.Errorf("nested fixup prefixes should be stripped: %d", tgt)
	}
	sources[5].Subject = "fixup! a1111"
	if tgt, _ := foldTarget(5, sources, targetOf, 4); tgt != 1 {
		t.Errorf("fixup! <sha> should follow that commit: %d", tgt)
	}
	sources[5].Subject = "fixup! nothing like it"
	if tgt, followed := foldTarget(5, sources, targetOf, 4); tgt != 4 || followed {
		t.Errorf("unknown fixup target folds onto the last target: %d %v", tgt, followed)
	}
}

func TestMatchRebasedCommitsPrefersTheTip(t *testing.T) {
	// A change cherry-picked onto the base earlier sits below the rebased
	// commits; matching newest first keeps the PR's own rebased commit.
	src := []rebaseCommit{{Commit: "s0", PatchID: "p", Identity: "i"}}
	targets := []rebaseCommit{{Commit: "old-pick", PatchID: "p", Identity: "i"}, {Commit: "rebased", PatchID: "p", Identity: "i"}}
	srcFor, _ := matchRebasedCommits(src, targets)
	if srcFor[0] != -1 || srcFor[1] != 0 {
		t.Errorf("srcFor = %v, want the newest target matched", srcFor)
	}
}

func TestParseCarryArgsTargets(t *testing.T) {
	for _, args := range [][]string{
		{"a..b", "--onto-range", "c..d"},
		{"a..b", "--onto-range=c..d", "--push", "origin"},
		{"a..b", "--merged", "m"},
		{"a..b", "--merged=m", "-n"},
	} {
		if _, err := parseCarryArgs(args); err != nil {
			t.Errorf("parseCarryArgs(%v): %v", args, err)
		}
	}
	opts, _ := parseCarryArgs([]string{"a..b", "--merged=m"})
	if opts.merged != "m" || opts.onto != "" || opts.ontoRange != "" {
		t.Errorf("parseCarryArgs --merged=m = %+v", opts)
	}
	for _, args := range [][]string{
		{"a..b", "--onto", "c", "--merged", "m"},
		{"a..b", "--onto-range", "c..d", "--onto", "c"},
		{"a..b", "--onto-range"},
		{"a..b", "--merged", ""},
	} {
		if _, err := parseCarryArgs(args); err == nil {
			t.Errorf("parseCarryArgs(%v): want error", args)
		}
	}
}
