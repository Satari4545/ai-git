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

func chdirTo(t *testing.T, dir string) {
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

func fetchRefspecs(t *testing.T, dir string) []string {
	t.Helper()
	out := testutil.RunGit(t, dir, "config", "--get-all", "remote.origin.fetch")
	var specs []string
	for _, line := range strings.Split(out, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			specs = append(specs, s)
		}
	}
	return specs
}

func TestInitInitializesGitRepo(t *testing.T) {
	dir := t.TempDir()
	chdirTo(t, dir)

	if err := Init(); err != nil {
		t.Fatalf("Init() in non-repo = %v, want nil", err)
	}
	if out := testutil.RunGit(t, dir, "rev-parse", "--is-inside-work-tree"); strings.TrimSpace(out) != "true" {
		t.Errorf("after Init, not inside a work tree")
	}
}

func TestInitAddsNotesRefspecWhenOriginExists(t *testing.T) {
	dir := testutil.InitRepo(t)
	bare := t.TempDir()
	testutil.RunGit(t, bare, "init", "--bare", "-q")
	testutil.RunGit(t, dir, "remote", "add", "origin", bare)

	if err := Init(); err != nil {
		t.Fatalf("Init() = %v, want nil", err)
	}

	found := false
	for _, s := range fetchRefspecs(t, dir) {
		if s == notesFetchRefspec("origin") {
			found = true
		}
	}
	if !found {
		t.Errorf("notes refspec %q not found in remote.origin.fetch", notesFetchRefspec("origin"))
	}
}

func TestInitIsIdempotent(t *testing.T) {
	dir := testutil.InitRepo(t)
	bare := t.TempDir()
	testutil.RunGit(t, bare, "init", "--bare", "-q")
	testutil.RunGit(t, dir, "remote", "add", "origin", bare)

	for i := 0; i < 2; i++ {
		if err := Init(); err != nil {
			t.Fatalf("Init() run %d = %v, want nil", i+1, err)
		}
	}

	count := 0
	for _, s := range fetchRefspecs(t, dir) {
		if s == notesFetchRefspec("origin") {
			count++
		}
	}
	if count != 1 {
		t.Errorf("notes refspec appears %d times, want exactly 1", count)
	}
}

func TestInitWithoutOriginSkipsRefspec(t *testing.T) {
	dir := testutil.InitRepo(t)

	if err := Init(); err != nil {
		t.Fatalf("Init() without origin = %v, want nil", err)
	}

	if _, err := os.Stat(filepath.Join(dir, ".agit")); !os.IsNotExist(err) {
		t.Errorf(".agit dir should not be created eagerly by init")
	}
}

func rewriteRefs(t *testing.T, dir string) []string {
	t.Helper()
	cmd := exec.Command("git", "config", "--get-all", "notes.rewriteRef")
	cmd.Dir = dir
	out, _ := cmd.Output() // exit 1 when unset
	return strings.Fields(string(out))
}

func TestInitSetsNotesRewriteRefIdempotently(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "notes.rewriteRef", "refs/notes/commits")

	for i := 0; i < 2; i++ {
		if err := Init(); err != nil {
			t.Fatalf("Init() run %d = %v", i+1, err)
		}
	}

	got := rewriteRefs(t, dir)
	if strings.Join(got, ",") != "refs/notes/commits,"+NotesRef {
		t.Errorf("notes.rewriteRef = %v, want existing value kept and %s added once", got, NotesRef)
	}
	if status, _ := checkDoctorNotesRewriteRef(); status != doctorPass {
		t.Errorf("doctor rewriteRef check after init = %s, want PASS", status)
	}
}

func TestInitRespectsRewriteRefGlob(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "notes.rewriteRef", "refs/notes/*")

	if err := Init(); err != nil {
		t.Fatalf("Init() = %v", err)
	}
	if got := rewriteRefs(t, dir); strings.Join(got, ",") != "refs/notes/*" {
		t.Errorf("notes.rewriteRef = %v, want the covering glob left alone", got)
	}
}

func TestDoctorWarnsWithoutNotesRewriteRef(t *testing.T) {
	testutil.InitRepo(t)
	status, detail := checkDoctorNotesRewriteRef()
	if status != doctorWarn || !strings.Contains(detail, "agit init") {
		t.Errorf("checkDoctorNotesRewriteRef() = %s %q, want WARN pointing at agit init", status, detail)
	}
}

// Real `git commit --amend`: before init the note stays on the old SHA;
// after init it follows the commit.
func TestAmendKeepsNoteAfterInit(t *testing.T) {
	dir := testutil.InitRepo(t)
	const note = `{"contextID":"ctx_sha256:amend"}`

	before := testutil.CommitFile(t, dir, "a.go", "package x", "before init")
	addAgitNote(t, dir, before, note)
	testutil.RunGit(t, dir, "commit", "-q", "--amend", "-m", "amended without init")
	if _, ok, _ := readAgitNote("HEAD"); ok {
		t.Fatal("precondition: without notes.rewriteRef git should not copy the note")
	}

	if err := Init(); err != nil {
		t.Fatalf("Init() = %v", err)
	}
	head := testutil.CommitFile(t, dir, "b.go", "package x // b", "after init")
	addAgitNote(t, dir, head, note)
	testutil.RunGit(t, dir, "commit", "-q", "--amend", "-m", "amended after init")

	amended := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))
	if amended == head {
		t.Fatal("amend did not create a new commit")
	}
	raw, ok, err := readAgitNote(amended)
	if err != nil || !ok || !strings.Contains(string(raw), "ctx_sha256:amend") {
		t.Errorf("note did not follow the amended commit: %s %v %v", raw, ok, err)
	}
}

func TestInitConfiguresAllRemotes(t *testing.T) {
	dir := testutil.InitRepo(t)
	bare1 := t.TempDir()
	bare2 := t.TempDir()
	testutil.RunGit(t, bare1, "init", "--bare", "-q")
	testutil.RunGit(t, bare2, "init", "--bare", "-q")
	testutil.RunGit(t, dir, "remote", "add", "origin", bare1)
	testutil.RunGit(t, dir, "remote", "add", "upstream", bare2)

	if err := Init(); err != nil {
		t.Fatalf("Init() = %v, want nil", err)
	}

	for _, name := range []string{"origin", "upstream"} {
		out := testutil.RunGit(t, dir, "config", "--get-all", "remote."+name+".fetch")
		if !strings.Contains(out, "refs/notes/agit") {
			t.Errorf("remote %q fetch refspec missing notes ref", name)
		}
	}
}

// TestInitRemoteConfiguresOnlyThatRemote: `agit init --remote upstream`
// adds the notes refspec to an extra remote (a fork's base repository)
// and leaves the other remotes' refspecs alone.
func TestInitRemoteConfiguresOnlyThatRemote(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "remote", "add", "origin", "https://example.com/fork.git")
	testutil.RunGit(t, dir, "remote", "add", "upstream", "https://example.com/base.git")

	out := captureStdout(t, func() {
		if err := Init("--remote", "upstream"); err != nil {
			t.Fatalf("Init --remote upstream: %v", err)
		}
	})
	if !strings.Contains(out, "configured 'upstream'") {
		t.Errorf("output:\n%s", out)
	}
	if specs := fetchRefspecsFor(t, dir, "upstream"); !slices.Contains(specs, notesFetchRefspec("upstream")) {
		t.Errorf("upstream refspecs = %q", specs)
	}
	if specs := fetchRefspecsFor(t, dir, "origin"); slices.Contains(specs, notesFetchRefspec("origin")) {
		t.Errorf("--remote upstream also configured origin: %q", specs)
	}
	if !notesRewriteRefConfigured() {
		t.Error("--remote must still do the rest of agit init")
	}

	if err := Init("--remote", "nope"); err == nil || !strings.Contains(err.Error(), `no remote named "nope"`) {
		t.Errorf("Init --remote nope = %v", err)
	}
	if err := Init("--bogus"); err == nil || !strings.Contains(err.Error(), "Usage: agit init") {
		t.Errorf("Init --bogus = %v", err)
	}
}

func fetchRefspecsFor(t *testing.T, dir, remote string) []string {
	t.Helper()
	out := gitOutputIn(t, dir, "config", "--get-all", "remote."+remote+".fetch")
	return strings.Fields(out)
}
