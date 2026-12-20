package agit

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// prRepo is a temp repo with a base commit and a three-commit feature
// branch: c1 and c3 carry context notes, c2 has none.
type prRepo struct {
	dir, mainBranch, base, c1, c2, c3 string
}

func (p prRepo) rangeSpec() string { return p.base + ".." + p.c3 }

func setupPRRepo(t *testing.T) prRepo {
	t.Helper()
	dir := testutil.InitRepo(t)
	p := prRepo{dir: dir}
	p.base = testutil.CommitFile(t, dir, "base.go", "package x", "base")
	p.mainBranch = strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "--abbrev-ref", "HEAD"))
	testutil.RunGit(t, dir, "checkout", "-q", "-b", "feature")

	p.c1 = testutil.CommitFile(t, dir, "a.go", "package x // a", "add parser")
	addAgitNote(t, dir, p.c1, carryTestNote(t, "ctx_sha256:c1", "add parser", "2026-01-01T00:00:00Z", []string{"use json.Decoder"}, []string{"perf on huge notes"}, []string{"wire readers"}))
	p.c2 = testutil.CommitFile(t, dir, "b.go", "package x // b", "tidy")
	p.c3 = testutil.CommitFile(t, dir, "c.go", "package x // c", "wire readers")
	addAgitNote(t, dir, p.c3, carryTestNote(t, "ctx_sha256:c3", "wire readers", "2026-01-03T00:00:00Z", []string{"keep old keys primary"}, nil, []string{"ship"}))
	return p
}

// squash simulates a GitHub squash merge: one new commit on the base with
// the feature's final tree.
func (p prRepo) squash(t *testing.T, message string) string {
	t.Helper()
	out := testutil.RunGit(t, p.dir, "commit-tree", p.c3+"^{tree}", "-p", p.base, "-m", message)
	return strings.TrimSpace(out)
}

func noteOn(t *testing.T, commit string) (map[string]json.RawMessage, []carriedContext, bool) {
	t.Helper()
	raw, ok, err := readAgitNote(commit)
	if err != nil {
		t.Fatalf("readAgitNote(%s): %v", commit, err)
	}
	if !ok {
		return nil, nil, false
	}
	obj, carried := decodeLogicalNote(t, raw)
	return obj, carried, true
}

func runCarry(t *testing.T, args ...string) string {
	t.Helper()
	out, err := captureStdoutConcurrent(t, func() error { return ContextCarry(args) })
	if err != nil {
		t.Fatalf("ContextCarry(%v) = %v\n%s", args, err, out)
	}
	return out
}

// captureStdoutConcurrent drains the pipe while fn runs, so output larger
// than the OS pipe buffer (small on Windows) cannot block the writer.
func captureStdoutConcurrent(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	os.Stdout = w
	fnErr := fn()
	os.Stdout = old
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return <-done, fnErr
}

func TestCarryOntoSquashCommit(t *testing.T) {
	p := setupPRRepo(t)
	squash := p.squash(t, "Feature (#1)")

	out := runCarry(t, p.rangeSpec(), "--onto", squash)
	if !strings.Contains(out, "carried context from 2 of 3 commit(s)") {
		t.Errorf("unexpected carry output:\n%s", out)
	}

	obj, carried, ok := noteOn(t, squash)
	if !ok {
		t.Fatal("squash commit has no note after carry")
	}
	id := jsonString(t, obj["contextID"])
	if !strings.HasPrefix(id, "ctx_sha256:") || id == "ctx_sha256:c3" {
		t.Errorf("contextID = %q, want a recomputed ctx_sha256 id", id)
	}
	if !strings.Contains(string(obj["agentContext"]), "wire readers") {
		t.Errorf("agentContext should be the newest (c3): %s", obj["agentContext"])
	}
	if _, ok := obj["logicState"]; !ok {
		t.Error("newest note's logicState should stay primary for older readers")
	}
	if len(carried) != 2 || carried[0].Commit != p.c1 || carried[1].Commit != p.c3 {
		t.Fatalf("carriedFrom = %+v, want c1 then c3", carried)
	}
	if carried[0].ContextID != "ctx_sha256:c1" || carried[0].Subject != "add parser" || len(carried[0].AgentContext) == 0 {
		t.Errorf("carriedFrom[0] = %+v", carried[0])
	}

	// Older readers: the summary keeps the newest intent and folds in the
	// other contexts' decisions and risks.
	raw, _, _ := readAgitNote(squash)
	s, err := summarizeNote(raw)
	if err != nil {
		t.Fatal(err)
	}
	if s.Intent != "wire readers" || s.Carried != 2 || len(s.Decisions) != 2 || len(s.Risks) != 1 {
		t.Errorf("unexpected summary of carried note: %+v", s)
	}
}

func TestCarryIsIdempotent(t *testing.T) {
	p := setupPRRepo(t)
	squash := p.squash(t, "Feature (#1)")

	runCarry(t, p.rangeSpec(), "--onto", squash)
	first := testutil.RunGit(t, p.dir, "notes", "--ref=agit", "show", squash)
	notesRef := testutil.RunGit(t, p.dir, "rev-parse", NotesRef)

	out := runCarry(t, p.rangeSpec(), "--onto", squash)
	if !strings.Contains(out, "already carries this context") {
		t.Errorf("second carry should be a no-op:\n%s", out)
	}
	if second := testutil.RunGit(t, p.dir, "notes", "--ref=agit", "show", squash); second != first {
		t.Errorf("note changed on re-run:\n%s\nvs\n%s", first, second)
	}
	if after := testutil.RunGit(t, p.dir, "rev-parse", NotesRef); after != notesRef {
		t.Error("re-run created a new notes commit")
	}
}

func TestCarryMergesExistingTargetNote(t *testing.T) {
	p := setupPRRepo(t)
	squash := p.squash(t, "Feature (#1)")
	addAgitNote(t, p.dir, squash, carryTestNote(t, "ctx_sha256:own", "squash fixups", "2026-01-04T00:00:00Z", []string{"own decision"}, nil, nil))

	runCarry(t, p.rangeSpec(), "--onto", squash)
	obj, carried, _ := noteOn(t, squash)
	if len(carried) != 3 || carried[0].Commit != squash || carried[0].ContextID != "ctx_sha256:own" {
		t.Fatalf("existing note should be kept as a carried context, got %+v", carried)
	}
	if !strings.Contains(string(obj["agentContext"]), "squash fixups") {
		t.Errorf("the newest context (the existing note) should stay primary: %s", obj["agentContext"])
	}

	// Carrying again, or carrying an overlapping range, adds nothing.
	before := testutil.RunGit(t, p.dir, "notes", "--ref=agit", "show", squash)
	runCarry(t, p.base+".."+p.c1, "--onto", squash)
	if after := testutil.RunGit(t, p.dir, "notes", "--ref=agit", "show", squash); after != before {
		t.Errorf("overlapping carry changed the note:\n%s", after)
	}
}

func TestCarryDryRunWritesNothing(t *testing.T) {
	p := setupPRRepo(t)
	squash := p.squash(t, "Feature (#1)")

	out := runCarry(t, p.rangeSpec(), "--onto", squash, "--dry-run")
	if !strings.Contains(out, "dry run") || !strings.Contains(out, `"carriedFrom"`) {
		t.Errorf("dry run should print the note it would write:\n%s", out)
	}
	if _, _, ok := noteOn(t, squash); ok {
		t.Error("dry run wrote a note")
	}
}

func TestCarrySkipsWhenRangeIsAlreadyInHistory(t *testing.T) {
	p := setupPRRepo(t)
	testutil.RunGit(t, p.dir, "checkout", "-q", p.mainBranch)
	testutil.RunGit(t, p.dir, "merge", "-q", "--no-ff", "-m", "Merge feature", "feature")
	merge := strings.TrimSpace(testutil.RunGit(t, p.dir, "rev-parse", "HEAD"))

	out := runCarry(t, p.rangeSpec(), "--onto", merge)
	if !strings.Contains(out, "already in the history") {
		t.Errorf("merge commit should need no carry:\n%s", out)
	}
	if _, _, ok := noteOn(t, merge); ok {
		t.Error("carry wrote a note onto a merge commit whose history keeps the notes")
	}
}

func TestCarryNothingToCarry(t *testing.T) {
	dir := testutil.InitRepo(t)
	base := testutil.CommitFile(t, dir, "a.go", "package x", "base")
	head := testutil.CommitFile(t, dir, "b.go", "package x // b", "no context")
	squash := strings.TrimSpace(testutil.RunGit(t, dir, "commit-tree", head+"^{tree}", "-p", base, "-m", "squash"))

	out := runCarry(t, base+".."+head, "--onto", squash)
	if !strings.Contains(out, "nothing to carry") {
		t.Errorf("unexpected output:\n%s", out)
	}
	if _, _, ok := noteOn(t, squash); ok {
		t.Error("carry wrote a note with nothing to carry")
	}
}

func TestCarryDiagnosesTrailers(t *testing.T) {
	p := setupPRRepo(t)
	// A commit made with agit whose note was never pushed.
	testutil.RunGit(t, p.dir, "commit", "-q", "--allow-empty", "-m", "unpushed", "-m", "Agit-Context-ID: ctx_sha256:unpushed")
	head := strings.TrimSpace(testutil.RunGit(t, p.dir, "rev-parse", "HEAD"))
	// GitHub's default squash message lists every PR commit's trailer.
	msg := "Feature (#1)\n\n* add parser\n\nAgit-Context-ID: ctx_sha256:c1\n\n* wire readers\n\nAgit-Context-ID: ctx_sha256:c3\n\n* unpushed\n\nAgit-Context-ID: ctx_sha256:unpushed"
	squash := strings.TrimSpace(testutil.RunGit(t, p.dir, "commit-tree", head+"^{tree}", "-p", p.base, "-m", msg))

	out := runCarry(t, p.base+".."+head, "--onto", squash)
	for _, want := range []string{
		"1 commit(s) name an Agit-Context-ID but have no note here (not pushed?)",
		"names 3 context ID(s); 2 carried",
		"ctx_sha256:unpushed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("carry output missing %q:\n%s", want, out)
		}
	}
}

func TestCarryRefusesUnreadableTargetNote(t *testing.T) {
	p := setupPRRepo(t)
	squash := p.squash(t, "Feature (#1)")
	addAgitNote(t, p.dir, squash, "{not json")

	err := ContextCarry([]string{p.rangeSpec(), "--onto", squash})
	if err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("want refusal, got %v", err)
	}
	if got := strings.TrimSpace(testutil.RunGit(t, p.dir, "notes", "--ref=agit", "show", squash)); got != "{not json" {
		t.Errorf("unreadable note was modified: %q", got)
	}
}

func TestCarryPushRetriesAfterConcurrentNotesPush(t *testing.T) {
	p := setupPRRepo(t)
	squash := p.squash(t, "Feature (#1)")
	bare := t.TempDir()
	testutil.RunGit(t, bare, "init", "--bare", "-q")
	testutil.RunGit(t, p.dir, "remote", "add", "origin", bare)
	testutil.RunGit(t, p.dir, "push", "-q", "origin", "feature", squash+":refs/heads/main", NotesRef)

	// A teammate's clone pushes another note right before our first push
	// attempt, so that push is rejected as a non-fast-forward.
	other := t.TempDir()
	testutil.RunGit(t, other, "init", "-q")
	testutil.RunGit(t, other, "config", "user.email", "other@example.com")
	testutil.RunGit(t, other, "config", "user.name", "other")
	testutil.RunGit(t, other, "fetch", "-q", bare, "+refs/heads/*:refs/heads/*", "+"+NotesRef+":"+NotesRef)

	pushes := 0
	oldBefore, oldBackoff := notesBeforePush, notesPushBackoff
	t.Cleanup(func() { notesBeforePush, notesPushBackoff = oldBefore, oldBackoff })
	notesPushBackoff = func(int) {}
	notesBeforePush = func() {
		pushes++
		if pushes == 1 {
			testutil.RunGit(t, other, "notes", "--ref=agit", "add", "-m", `{"contextID":"ctx_sha256:teammate"}`, p.base)
			testutil.RunGit(t, other, "push", "-q", bare, NotesRef)
		}
	}

	out := runCarry(t, p.rangeSpec(), "--onto", squash, "--push", "origin")
	if pushes != 2 || !strings.Contains(out, "retrying (1/5)") || !strings.Contains(out, "pushed agit notes to origin") {
		t.Fatalf("expected one rejected push then success (pushes=%d):\n%s", pushes, out)
	}

	// The remote now holds both the teammate's note and the carried one.
	check := t.TempDir()
	testutil.RunGit(t, check, "init", "-q")
	testutil.RunGit(t, check, "fetch", "-q", bare, "+refs/heads/*:refs/heads/*", "+"+NotesRef+":"+NotesRef)
	if got := testutil.RunGit(t, check, "notes", "--ref=agit", "show", p.base); !strings.Contains(got, "teammate") {
		t.Errorf("teammate's concurrent note was lost: %q", got)
	}
	if got := testutil.RunGit(t, check, "notes", "--ref=agit", "show", squash); !strings.Contains(got, "carriedFrom") {
		t.Errorf("carried note not on remote: %q", got)
	}
	if got := testutil.RunGit(t, p.dir, "for-each-ref", notesScratchRef, notesPreFetchRef); strings.TrimSpace(got) != "" {
		t.Errorf("scratch notes refs left behind: %s", got)
	}
}

func TestCarryPushMergesDivergedLocalNotes(t *testing.T) {
	p := setupPRRepo(t)
	squash := p.squash(t, "Feature (#1)")
	bare := t.TempDir()
	testutil.RunGit(t, bare, "init", "--bare", "-q")
	testutil.RunGit(t, p.dir, "remote", "add", "origin", bare)
	testutil.RunGit(t, p.dir, "push", "-q", "origin", "feature", squash+":refs/heads/main", NotesRef)

	other := t.TempDir()
	testutil.RunGit(t, other, "init", "-q")
	testutil.RunGit(t, other, "config", "user.email", "other@example.com")
	testutil.RunGit(t, other, "config", "user.name", "other")
	testutil.RunGit(t, other, "fetch", "-q", bare, "+refs/heads/*:refs/heads/*", "+"+NotesRef+":"+NotesRef)
	testutil.RunGit(t, other, "notes", "--ref=agit", "add", "-m", `{"contextID":"ctx_sha256:remote"}`, p.base)
	testutil.RunGit(t, other, "push", "-q", bare, NotesRef)

	// Local has an unpushed note the remote does not: it must survive.
	addAgitNote(t, p.dir, p.c2, `{"contextID":"ctx_sha256:local-only"}`)

	runCarry(t, p.rangeSpec(), "--onto", squash, "--push", "origin")
	if got := testutil.RunGit(t, p.dir, "notes", "--ref=agit", "show", p.c2); !strings.Contains(got, "local-only") {
		t.Errorf("local unpushed note lost during sync: %q", got)
	}
	if got := testutil.RunGit(t, p.dir, "notes", "--ref=agit", "show", p.base); !strings.Contains(got, "ctx_sha256:remote") {
		t.Errorf("remote note not merged locally: %q", got)
	}
}

func TestParseCarryArgs(t *testing.T) {
	opts, err := parseCarryArgs([]string{"a..b", "--onto=c", "--dry-run"})
	if err != nil || opts.rangeSpec != "a..b" || opts.onto != "c" || !opts.dryRun {
		t.Errorf("parseCarryArgs = %+v, %v", opts, err)
	}
	for _, args := range [][]string{
		nil,
		{"a..b"},
		{"--onto", "c"},
		{"a..b", "--onto"},
		{"a..b", "--onto", "c", "--bogus"},
		{"a..b", "x..y", "--onto", "c"},
		{"a..b", "--onto", "c", "--dry-run", "--push", "origin"},
	} {
		if _, err := parseCarryArgs(args); err == nil {
			t.Errorf("parseCarryArgs(%v): want error", args)
		}
	}
}

func TestResolveCommitRangeRejectsBadSpecs(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.CommitFile(t, dir, "a.go", "package x", "base")
	for _, spec := range []string{"HEAD", "HEAD...HEAD", "--output=x..HEAD", "nope..HEAD"} {
		if _, err := resolveCommitRange(spec); err == nil {
			t.Errorf("resolveCommitRange(%q): want error", spec)
		}
	}
	if r, err := resolveCommitRange("HEAD.."); err != nil || r.base != r.head {
		t.Errorf("resolveCommitRange(HEAD..) = %+v, %v", r, err)
	}
}
