package agit

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// team is a shared bare remote with two clones, each set up by `agit init`.
// The remote's main holds one base commit and no notes.
type team struct {
	bare, alice, bob, base string
}

func setupTeam(t *testing.T) team {
	t.Helper()
	seed := testutil.InitRepo(t) // also isolates git config for the test
	tm := team{bare: setupBareRemote(t)}
	tm.base = testutil.CommitFile(t, seed, "base.go", "package x", "base")
	testutil.RunGit(t, seed, "push", "-q", tm.bare, "HEAD:refs/heads/main")
	tm.alice = cloneTeammate(t, tm.bare, "alice")
	tm.bob = cloneTeammate(t, tm.bare, "bob")
	return tm
}

func cloneTeammate(t *testing.T, bare, name string) string {
	t.Helper()
	parent := t.TempDir()
	testutil.RunGit(t, parent, "clone", "-q", bare, name)
	dir := filepath.Join(parent, name)
	if canonical, err := filepath.EvalSymlinks(dir); err == nil {
		dir = canonical
	}
	testutil.RunGit(t, dir, "config", "user.email", name+"@example.com")
	testutil.RunGit(t, dir, "config", "user.name", name)
	chdir(t, dir)
	captureStdout(t, func() {
		if err := Init(); err != nil {
			t.Fatalf("Init() in %s's clone = %v", name, err)
		}
	})
	return dir
}

// prettyNote is a pretty-printed note, as `agit commit` writes them: union
// merges must keep multi-line JSON intact.
func prettyNote(t *testing.T, contextID, intent, createdAt string) string {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Indent(&buf, []byte(carryTestNote(t, contextID, intent, createdAt, []string{intent + " decision"}, nil, nil)), "", "  "); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// commitWithTeamNote commits a file in dir and attaches a pretty note to it.
func commitWithTeamNote(t *testing.T, dir, file, contextID, intent string) string {
	t.Helper()
	sha := testutil.CommitFile(t, dir, file, "package x // "+intent, intent)
	addAgitNote(t, dir, sha, prettyNote(t, contextID, intent, "2026-12-01T00:00:00Z"))
	return sha
}

func localNote(t *testing.T, dir, commit string) string {
	t.Helper()
	return gitOutputIn(t, dir, "notes", "--ref=agit", "show", commit)
}

// gitOutputIn runs git in dir and returns its trimmed stdout, or "" when
// git fails (e.g. no such note).
func gitOutputIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// remoteNote reads a note as the remote holds it, in a fresh repo.
func remoteNote(t *testing.T, bare, commit string) string {
	t.Helper()
	check := t.TempDir()
	testutil.RunGit(t, check, "init", "-q")
	testutil.RunGit(t, check, "fetch", "-q", bare, "+refs/heads/*:refs/heads/*", "+"+NotesRef+":"+NotesRef)
	return gitOutputIn(t, check, "notes", "--ref=agit", "show", commit)
}

func carriedIDs(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	_, carried := decodeLogicalNote(t, raw)
	var ids []string
	for _, c := range carried {
		ids = append(ids, c.ContextID)
	}
	slices.Sort(ids)
	return ids
}

// (1) The data-loss bug: with the old forced refspec, `git pull` replaced
// Bob's notes with Alice's. With the tracking refspec it must not.
func TestPlainGitPullKeepsUnpushedLocalNotes(t *testing.T) {
	tm := setupTeam(t)

	aliceCommit := commitWithTeamNote(t, tm.alice, "alice.go", "ctx_sha256:alice", "alice change")
	testutil.RunGit(t, tm.alice, "push", "-q", "origin", "HEAD:main", NotesRef)

	bobCommit := commitWithTeamNote(t, tm.bob, "bob.go", "ctx_sha256:bob", "bob change")
	testutil.RunGit(t, tm.bob, "pull", "-q", "--no-rebase", "--no-edit", "origin", "main")
	testutil.RunGit(t, tm.bob, "fetch", "-q") // plain fetch, configured refspecs only

	if got := localNote(t, tm.bob, bobCommit); !strings.Contains(got, "ctx_sha256:bob") {
		t.Fatalf("plain git pull/fetch lost Bob's unpushed note: %q", got)
	}
	if got := gitOutputIn(t, tm.bob, "notes", "--ref="+notesTrackingRef("origin"), "show", aliceCommit); !strings.Contains(got, "ctx_sha256:alice") {
		t.Errorf("plain git fetch did not update the tracking notes ref: %q", got)
	}
}

// (2) agit push after a teammate pushed notes: rejected, merged, retried.
func TestAgitPushMergesTeammateNotesAndRetries(t *testing.T) {
	tm := setupTeam(t)
	oldBackoff := notesPushBackoff
	t.Cleanup(func() { notesPushBackoff = oldBackoff })
	notesPushBackoff = func(int) { t.Error("first rejection of an unsynced push should retry without backoff") }

	aliceCommit := commitWithTeamNote(t, tm.alice, "alice.go", "ctx_sha256:alice", "alice change")
	testutil.RunGit(t, tm.alice, "push", "-q", "origin", "HEAD:main", NotesRef)

	bobCommit := commitWithTeamNote(t, tm.bob, "bob.go", "ctx_sha256:bob", "bob change")
	chdir(t, tm.bob)
	out, err := captureStdoutConcurrent(t, func() error { return Push([]string{"origin", "HEAD:refs/heads/bob"}) })
	if err != nil {
		t.Fatalf("agit push = %v\n%s", err, out)
	}
	if !strings.Contains(out, "retrying (1/5)") || !strings.Contains(out, "pushed agit notes to origin") {
		t.Errorf("want one rejected notes push, then success:\n%s", out)
	}

	if got := remoteNote(t, tm.bare, aliceCommit); !strings.Contains(got, "ctx_sha256:alice") {
		t.Errorf("Alice's note lost on the remote: %q", got)
	}
	if got := remoteNote(t, tm.bare, bobCommit); !strings.Contains(got, "ctx_sha256:bob") {
		t.Errorf("Bob's note not on the remote: %q", got)
	}
	if got := localNote(t, tm.bob, aliceCommit); !strings.Contains(got, "ctx_sha256:alice") {
		t.Errorf("Alice's note not merged into Bob's local notes: %q", got)
	}
}

// (3) Both annotate the same commit: union concatenates the two pretty
// JSON notes and every reader sees both contexts.
func TestSameCommitNotesUnionMergeIntoOneLogicalNote(t *testing.T) {
	tm := setupTeam(t)

	addAgitNote(t, tm.alice, tm.base, prettyNote(t, "ctx_sha256:alice", "alice view", "2026-12-01T00:00:00Z"))
	testutil.RunGit(t, tm.alice, "push", "-q", "origin", NotesRef)
	addAgitNote(t, tm.bob, tm.base, prettyNote(t, "ctx_sha256:bob", "bob view", "2026-12-02T00:00:00Z"))

	chdir(t, tm.bob)
	out, err := captureStdoutConcurrent(t, func() error { return Fetch(nil) })
	if err != nil {
		t.Fatalf("agit fetch = %v\n%s", err, out)
	}
	if !strings.Contains(out, "merged remote logic notes") {
		t.Errorf("want a union merge:\n%s", out)
	}
	raw, ok, err := readAgitNote(tm.base)
	if err != nil || !ok {
		t.Fatalf("union-merged note unreadable: ok=%v err=%v\n%s", ok, err, localNote(t, tm.bob, tm.base))
	}
	if got := carriedIDs(t, raw); !slices.Equal(got, []string{"ctx_sha256:alice", "ctx_sha256:bob"}) {
		t.Errorf("carriedFrom context IDs = %v, want both", got)
	}

	if out, err := captureStdoutConcurrent(t, func() error { return Push([]string{"origin"}) }); err != nil {
		t.Fatalf("agit push = %v\n%s", err, out)
	}
	chdir(t, tm.alice)
	if out, err := captureStdoutConcurrent(t, func() error { return Pull(nil) }); err != nil {
		t.Fatalf("agit pull = %v\n%s", err, out)
	}
	raw, ok, err = readAgitNote(tm.base)
	if err != nil || !ok {
		t.Fatalf("Alice cannot read the merged note: ok=%v err=%v", ok, err)
	}
	if got := carriedIDs(t, raw); !slices.Equal(got, []string{"ctx_sha256:alice", "ctx_sha256:bob"}) {
		t.Errorf("after agit pull, Alice's carriedFrom = %v, want both", got)
	}
	if n := strings.Count(localNote(t, tm.alice, tm.base), `"contextID": "ctx_sha256:alice"`); n != 1 {
		t.Errorf("Alice's context appears %d times after the round trip, want 1 (fast-forward, no re-merge)", n)
	}
}

// (4) After a plain `git pull`, Alice's notes are only in the tracking ref;
// checkout restore, why, history and debug must still see them, without
// writing to Bob's local notes.
func TestPlainFetchMakesTeammateContextReadable(t *testing.T) {
	tm := setupTeam(t)

	aliceCommit := commitWithTeamNote(t, tm.alice, "feature.go", "ctx_sha256:alice", "explain feature")
	testutil.RunGit(t, tm.alice, "push", "-q", "origin", "HEAD:main", NotesRef)
	testutil.RunGit(t, tm.bob, "pull", "-q", "--ff-only")

	chdir(t, tm.bob)
	out, err := captureStdoutConcurrent(t, func() error { return Checkout([]string{"--no-feed-context", "main"}) })
	if err != nil {
		t.Fatalf("agit checkout = %v\n%s", err, out)
	}
	if !strings.Contains(out, "restored checkout context") {
		t.Errorf("checkout did not restore Alice's context:\n%s", out)
	}
	ctx, err := LoadCheckoutContext()
	if err != nil {
		t.Fatal(err)
	}
	if ctx.NoteRef != notesTrackingRef("origin") || !strings.Contains(string(ctx.Note), "ctx_sha256:alice") {
		t.Errorf("restored context = ref %q note %s, want Alice's note from the tracking ref", ctx.NoteRef, ctx.Note)
	}

	report, err := BuildWhyReport([]string{"feature.go"}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if c := report.Results[0].Commits; len(c) != 1 || c[0].ContextID != "ctx_sha256:alice" {
		t.Errorf("agit why feature.go = %+v, want Alice's context", report.Results[0])
	}

	history, err := GetHistory(5, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].Commit != aliceCommit || history[0].ContextID != "ctx_sha256:alice" {
		t.Errorf("get_history = %+v, want Alice's commit with context", history)
	}

	if debug := captureStdout(t, func() { _ = DebugHEAD() }); !strings.Contains(debug, "Source: "+notesTrackingRef("origin")) {
		t.Errorf("agit debug does not name the tracking ref:\n%s", debug)
	}

	if got := gitOutputIn(t, tm.bob, "rev-parse", "--verify", "--quiet", NotesRef); got != "" {
		t.Errorf("readers wrote the local notes ref: %s", got)
	}
}

// A local note wins over the tracking ref's note on the same commit.
func TestLocalNoteWinsOverTrackingNote(t *testing.T) {
	tm := setupTeam(t)
	addAgitNote(t, tm.alice, tm.base, `{"contextID":"ctx_sha256:alice"}`)
	testutil.RunGit(t, tm.alice, "push", "-q", "origin", NotesRef)
	addAgitNote(t, tm.bob, tm.base, `{"contextID":"ctx_sha256:bob"}`)
	testutil.RunGit(t, tm.bob, "fetch", "-q")

	chdir(t, tm.bob)
	raw, ok, err := readAgitNote(tm.base)
	if err != nil || !ok || !strings.Contains(string(raw), "ctx_sha256:bob") {
		t.Errorf("readAgitNote = %s %v %v, want Bob's local note", raw, ok, err)
	}
}

// (5) Migration: a clone set up by the old `agit init` keeps its unpushed
// notes through plain git fetch once `agit init` runs again.
func TestInitMigratesLegacyRefspecAndStopsOverwrites(t *testing.T) {
	tm := setupTeam(t)
	// Simulate the old `agit init`: replace the new refspec with the legacy one.
	testutil.RunGit(t, tm.bob, "config", "--unset-all", "remote.origin.fetch", "refs/notes")
	testutil.RunGit(t, tm.bob, "config", "--add", "remote.origin.fetch", legacyNotesFetchRefspec)
	testutil.RunGit(t, tm.bob, "config", "--add", "remote.origin.fetch", "+refs/tags/v*:refs/tags/v*")
	testutil.RunGit(t, tm.bob, "remote", "add", "upstream", tm.bare)
	testutil.RunGit(t, tm.bob, "config", "--add", "remote.upstream.fetch", legacyNotesFetchRefspec)

	chdir(t, tm.bob)
	if status, detail := checkDoctorNotesRefspec(); status != doctorFail || !strings.Contains(detail, "agit init") || !strings.Contains(detail, "'origin' force-fetches") {
		t.Errorf("doctor before migration = %s %q, want FAIL pointing at agit init", status, detail)
	}

	bobCommit := commitWithTeamNote(t, tm.bob, "bob.go", "ctx_sha256:bob", "bob change")
	out := captureStdout(t, func() {
		if err := Init(); err != nil {
			t.Fatalf("Init() = %v", err)
		}
	})
	if !strings.Contains(out, "migrated 'origin' notes refspec") || !strings.Contains(out, "migrated 'upstream' notes refspec") {
		t.Errorf("init did not report the migration:\n%s", out)
	}
	wantOrigin := []string{"+refs/heads/*:refs/remotes/origin/*", notesFetchRefspec("origin"), "+refs/tags/v*:refs/tags/v*"}
	if got := fetchRefspecs(t, tm.bob); !slices.Equal(got, wantOrigin) {
		t.Errorf("origin refspecs = %q, want %q (migrated in place, others untouched)", got, wantOrigin)
	}
	upstream := strings.Fields(testutil.RunGit(t, tm.bob, "config", "--get-all", "remote.upstream.fetch"))
	if want := []string{"+refs/heads/*:refs/remotes/upstream/*", notesFetchRefspec("upstream")}; !slices.Equal(upstream, want) {
		t.Errorf("upstream refspecs = %q, want %q", upstream, want)
	}
	if status, detail := checkDoctorNotesRefspec(); status != doctorPass {
		t.Errorf("doctor after migration = %s %q, want PASS", status, detail)
	}

	commitWithTeamNote(t, tm.alice, "alice.go", "ctx_sha256:alice", "alice change")
	testutil.RunGit(t, tm.alice, "push", "-q", "origin", "HEAD:main", NotesRef)
	testutil.RunGit(t, tm.bob, "fetch", "-q", "origin")
	if got := localNote(t, tm.bob, bobCommit); !strings.Contains(got, "ctx_sha256:bob") {
		t.Errorf("plain git fetch after migration lost Bob's note: %q", got)
	}
}

// (6) init is idempotent, drops a leftover legacy refspec next to the new
// one, and its glob refspec keeps plain git fetch working against a remote
// with no agit notes (an exact refspec makes git fetch die there).
func TestInitNotesRefspecIdempotent(t *testing.T) {
	tm := setupTeam(t)
	testutil.RunGit(t, tm.bob, "config", "--add", "remote.origin.fetch", legacyNotesFetchRefspec)
	testutil.RunGit(t, tm.bob, "config", "--add", "remote.origin.fetch", legacyNotesFetchRefspec)

	chdir(t, tm.bob)
	var outs []string
	for i := 0; i < 3; i++ {
		outs = append(outs, captureStdout(t, func() {
			if err := Init(); err != nil {
				t.Fatalf("Init() run %d = %v", i+1, err)
			}
		}))
	}
	if !strings.Contains(outs[0], "removed the old forced notes refspec") || !strings.Contains(outs[2], "notes refspec already configured for 'origin'") {
		t.Errorf("unexpected init output:\n%s", strings.Join(outs, "\n---\n"))
	}
	want := []string{"+refs/heads/*:refs/remotes/origin/*", notesFetchRefspec("origin")}
	if got := fetchRefspecs(t, tm.bob); !slices.Equal(got, want) {
		t.Errorf("refspecs after 3 inits = %q, want %q", got, want)
	}

	testutil.RunGit(t, tm.bob, "fetch", "-q") // the remote has no agit notes yet
	testutil.RunGit(t, tm.bob, "pull", "-q", "--ff-only")
}

// agit fetch never loses unpushed notes, even with the legacy refspec
// still configured: it merges back what git overwrote.
func TestAgitFetchRestoresNotesOverwrittenByLegacyRefspec(t *testing.T) {
	tm := setupTeam(t)
	testutil.RunGit(t, tm.bob, "config", "--add", "remote.origin.fetch", legacyNotesFetchRefspec)

	aliceCommit := commitWithTeamNote(t, tm.alice, "alice.go", "ctx_sha256:alice", "alice change")
	testutil.RunGit(t, tm.alice, "push", "-q", "origin", "HEAD:main", NotesRef)
	bobCommit := commitWithTeamNote(t, tm.bob, "bob.go", "ctx_sha256:bob", "bob change")

	chdir(t, tm.bob)
	out, err := captureStdoutConcurrent(t, func() error { return Fetch(nil) })
	if err != nil {
		t.Fatalf("agit fetch = %v\n%s", err, out)
	}
	if !strings.Contains(out, "merged your unpushed notes back") || !strings.Contains(out, "agit init") {
		t.Errorf("want the overwrite reported with an agit init hint:\n%s", out)
	}
	if got := localNote(t, tm.bob, bobCommit); !strings.Contains(got, "ctx_sha256:bob") {
		t.Errorf("Bob's unpushed note lost: %q", got)
	}
	if got := localNote(t, tm.bob, aliceCommit); !strings.Contains(got, "ctx_sha256:alice") {
		t.Errorf("Alice's note not fetched: %q", got)
	}
	if got := gitOutputIn(t, tm.bob, "for-each-ref", notesPreFetchRef); got != "" {
		t.Errorf("pin ref left behind: %s", got)
	}
}

func TestDoctorWarnsOnUserRefspecIntoLocalNotes(t *testing.T) {
	tm := setupTeam(t)
	const userSpec = "+refs/notes/*:refs/notes/*"
	testutil.RunGit(t, tm.bob, "config", "--add", "remote.origin.fetch", userSpec)

	chdir(t, tm.bob)
	status, detail := checkDoctorNotesRefspec()
	if status != doctorWarn || !strings.Contains(detail, userSpec) {
		t.Errorf("doctor = %s %q, want WARN naming %s", status, detail, userSpec)
	}
	out := captureStdout(t, func() {
		if err := Init(); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "warning") || !slices.Contains(fetchRefspecs(t, tm.bob), userSpec) {
		t.Errorf("init must warn about and keep the user's refspec:\n%s", out)
	}
}

func TestNotesRefspecTarget(t *testing.T) {
	tests := []struct {
		spec   string
		dst    string
		forced bool
		ok     bool
	}{
		{notesFetchRefspec("origin"), "refs/notes/remotes/origin/agit", true, true},
		{legacyNotesFetchRefspec, NotesRef, true, true},
		{"refs/notes/agit:refs/notes/remotes/up/agit", "refs/notes/remotes/up/agit", false, true},
		{"+refs/notes/*:refs/notes/*", NotesRef, true, true},
		{"+refs/*:refs/*", NotesRef, true, true},
		{"+refs/heads/*:refs/remotes/origin/*", "", false, false},
		{"+refs/notes/commits:refs/notes/commits", "", false, false},
		{"refs/notes/agit", "", false, false},
		{"^refs/notes/agit", "", false, false},
	}
	for _, tt := range tests {
		dst, forced, ok := notesRefspecTarget(tt.spec)
		if dst != tt.dst || forced != tt.forced || ok != tt.ok {
			t.Errorf("notesRefspecTarget(%q) = %q %v %v, want %q %v %v", tt.spec, dst, forced, ok, tt.dst, tt.forced, tt.ok)
		}
	}
}

func TestNotesPushRejected(t *testing.T) {
	for out, want := range map[string]bool{
		" ! [rejected]        refs/notes/agit -> refs/notes/agit (fetch first)":                       true,
		" ! [rejected]        refs/notes/agit -> refs/notes/agit (non-fast-forward)":                  true,
		" ! [remote rejected] refs/notes/agit -> refs/notes/agit (cannot lock ref 'refs/notes/agit')": true,
		" ! [remote rejected] refs/notes/agit -> refs/notes/agit (pre-receive hook declined)":         false,
		"fatal: Authentication failed for 'https://example.com/repo.git/'":                            false,
	} {
		if got := notesPushRejected(out); got != want {
			t.Errorf("notesPushRejected(%q) = %v, want %v", out, got, want)
		}
	}
}
