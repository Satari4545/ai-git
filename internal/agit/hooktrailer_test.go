package agit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// These tests run the hook entry points in process, in the order git runs
// them: commit-msg on the message file, `git commit -F` (no hooks are
// installed, so git runs none), then post-commit.

func writeMsgFile(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, ".git", "COMMIT_EDITMSG")
	testutil.WriteFile(t, path, content)
	return path
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func pendingNoteExists(t *testing.T, dir string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, ".agit", "state", "pending-note.json"))
	return err == nil
}

// trailerIDs returns the Agit-Context-ID values in msg.
func trailerIDs(msg string) []string {
	var ids []string
	for _, m := range contextIDTrailerRe.FindAllStringSubmatch(msg, -1) {
		ids = append(ids, m[1])
	}
	return ids
}

func TestCommitMsgHookTrailerNamesTheAttachedNote(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.CommitFile(t, dir, "seed.go", "package seed\n", "seed")
	recordTestContext(t, "hook intent")
	testutil.StageFile(t, dir, "feat.go", "package feat\n")
	msgFile := writeMsgFile(t, dir, "Add feat\n\nSigned-off-by: A <a@example.com>\n# Please enter the commit message\n")

	HookCommitMsg([]string{msgFile})

	msg := readFileString(t, msgFile)
	ids := trailerIDs(msg)
	if len(ids) != 1 {
		t.Fatalf("message after commit-msg has %d trailers, want 1:\n%s", len(ids), msg)
	}
	if !strings.Contains(msg, "Signed-off-by: A <a@example.com>\nAgit-Context-ID: "+ids[0]+"\n") {
		t.Errorf("trailer not appended to the existing trailer block:\n%s", msg)
	}
	if !pendingNoteExists(t, dir) {
		t.Fatal("commit-msg added a trailer without saving the note it names")
	}
	if status, _ := BuildContextStatus(); status.ActiveContextConsumed {
		t.Error("commit-msg must not consume the context; the commit may still abort")
	}

	testutil.RunGit(t, dir, "commit", "-q", "-F", msgFile)
	head := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))
	if out := captureStdout(t, HookPostCommit); !strings.Contains(out, "attached context note") {
		t.Errorf("post-commit output = %q", out)
	}

	note, ok := readNote(t, dir, head)
	if !ok {
		t.Fatal("no note attached")
	}
	if note.ContextID != ids[0] {
		t.Errorf("note contextID %s != trailer %s", note.ContextID, ids[0])
	}
	if note.AttachedBy != attachedByHook || note.AgentContext == nil || note.AgentContext.IntentSummary != "hook intent" {
		t.Errorf("note = %+v", note)
	}
	delta := assertLogicStateMatchesID(t, note)
	if strings.Join(delta.CodeReality.ActiveFiles, ",") != "feat.go" {
		t.Errorf("note files = %v; want the commit's", delta.CodeReality.ActiveFiles)
	}
	if pendingNoteExists(t, dir) {
		t.Error("post-commit left the pending note behind")
	}
	if status, _ := BuildContextStatus(); !status.ActiveContextConsumed || status.ConsumedBy != head {
		t.Errorf("context consumed = %v by %q; want consumed by %s", status.ActiveContextConsumed, status.ConsumedBy, head)
	}
}

func TestCommitMsgHookFirstCommit(t *testing.T) {
	dir := testutil.InitRepo(t)
	recordTestContext(t, "first")
	testutil.StageFile(t, dir, "a.go", "package a\n")
	msgFile := writeMsgFile(t, dir, "first commit\n")

	HookCommitMsg([]string{msgFile})
	testutil.RunGit(t, dir, "commit", "-q", "-F", msgFile)
	captureStdout(t, HookPostCommit)

	note, ok := readNote(t, dir, "HEAD")
	ids := trailerIDs(testutil.RunGit(t, dir, "log", "-1", "--format=%B"))
	if !ok || len(ids) != 1 || note.ContextID != ids[0] {
		t.Fatalf("root commit: note %+v (%v), trailers %v", note, ok, ids)
	}
	if delta := assertLogicStateMatchesID(t, note); strings.Join(delta.CodeReality.ActiveFiles, ",") != "a.go" {
		t.Errorf("root commit files = %v", delta.CodeReality.ActiveFiles)
	}
}

func TestCommitMsgHookSkips(t *testing.T) {
	tests := []struct {
		name  string
		msg   string
		setup func(t *testing.T, dir string)
	}{
		{name: "no context", msg: "subject\n", setup: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, ".agit", "state", "current.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "consumed context", msg: "subject\n", setup: func(t *testing.T, dir string) {
			_, _, digest, err := loadAgentContextWithDigest()
			if err != nil {
				t.Fatal(err)
			}
			if err := markContextConsumed(digest, nil, "0123456789abcdef0123456789abcdef01234567", "ctx_sha256:used", attachedByHook); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "stale context", msg: "subject\n", setup: func(t *testing.T, dir string) {
			ctx := &AgentContext{Provider: "test-agent", IntentSummary: "old", CreatedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}
			if err := SaveAgentContext(ctx); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "message already has a trailer", msg: "subject\n\nagit-context-id: ctx_sha256:existing\n"},
		{name: "empty message aborts the commit", msg: "\n# Please enter the commit message\n#\n"},
		{name: "merge in progress", msg: "Merge branch 'side'\n", setup: func(t *testing.T, dir string) {
			head := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))
			testutil.WriteFile(t, filepath.Join(dir, ".git", "MERGE_HEAD"), head+"\n")
		}},
		{name: "rebase in progress", msg: "subject\n", setup: func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Join(dir, ".git", "rebase-merge"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "agit commit in progress", msg: "subject\n", setup: func(t *testing.T, dir string) {
			t.Setenv(commitInProgressEnv, "1")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := testutil.InitRepo(t)
			testutil.CommitFile(t, dir, "seed.go", "package seed\n", "seed")
			recordTestContext(t, "intent")
			testutil.StageFile(t, dir, "feat.go", "package feat\n")
			if tt.setup != nil {
				tt.setup(t, dir)
			}
			msgFile := writeMsgFile(t, dir, tt.msg)

			stderr := captureStderr(t, func() { HookCommitMsg([]string{msgFile}) })

			if got := readFileString(t, msgFile); got != tt.msg {
				t.Errorf("message changed:\n%q\nwant\n%q", got, tt.msg)
			}
			if pendingNoteExists(t, dir) {
				t.Error("pending note saved without a trailer")
			}
			if stderr != "" {
				t.Errorf("stderr = %q; want silence", stderr)
			}
		})
	}
}

// TestCommitMsgHookIgnoresTextBelowScissors: `git commit -v` shows the
// diff below the scissors line; trailer-looking text there is not the
// message, and the trailer goes above it.
func TestCommitMsgHookIgnoresTextBelowScissors(t *testing.T) {
	dir := testutil.InitRepo(t)
	recordTestContext(t, "intent")
	testutil.StageFile(t, dir, "a.go", "package a\n")
	msgFile := writeMsgFile(t, dir, "subject\n# ------------------------ >8 ------------------------\n# Do not modify or remove the line above.\n+Agit-Context-ID: ctx_sha256:in-the-diff\n")

	HookCommitMsg([]string{msgFile})

	msg := readFileString(t, msgFile)
	body, _, _ := strings.Cut(msg, "# ------------------------ >8")
	if len(trailerIDs(body)) != 1 {
		t.Errorf("want one trailer above the scissors line:\n%s", msg)
	}
}

// TestStalePendingNoteNeverAttaches: a commit aborted after commit-msg (a
// user's commit-msg hook rejecting it) leaves a pending note. A later
// commit made with --no-verify, which skips commit-msg and so has no
// trailer, must not get it; post-commit attaches the context without a
// trailer instead, as it always has.
func TestStalePendingNoteNeverAttaches(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.CommitFile(t, dir, "seed.go", "package seed\n", "seed")
	recordTestContext(t, "intent")
	testutil.StageFile(t, dir, "feat.go", "package feat\n")
	aborted := writeMsgFile(t, dir, "WIP\n")
	HookCommitMsg([]string{aborted})
	staleIDs := trailerIDs(readFileString(t, aborted))
	if len(staleIDs) != 1 || !pendingNoteExists(t, dir) {
		t.Fatalf("setup: trailers %v, pending %v", staleIDs, pendingNoteExists(t, dir))
	}

	// The aborted commit never happens; a different commit does, with no
	// trailer.
	testutil.StageFile(t, dir, "other.go", "package other\n")
	testutil.RunGit(t, dir, "commit", "-q", "-m", "real commit")
	captureStdout(t, HookPostCommit)

	note, ok := readNote(t, dir, "HEAD")
	if !ok {
		t.Fatal("post-commit did not fall back to attaching the context")
	}
	if note.ContextID == staleIDs[0] {
		t.Error("the stale pending note was attached to an unrelated commit")
	}
	if delta := assertLogicStateMatchesID(t, note); strings.Join(delta.CodeReality.ActiveFiles, ",") != "feat.go,other.go" {
		t.Errorf("fallback note files = %v", delta.CodeReality.ActiveFiles)
	}
	if pendingNoteExists(t, dir) {
		t.Error("stale pending note not cleared")
	}
}

// TestCommitMsgHookReplacesItsLeftoverTrailer: a message reused from an
// aborted commit (git commit -F .git/COMMIT_EDITMSG) still carries the
// trailer agit added then. commit-msg replaces it with one for this
// commit's content.
func TestCommitMsgHookReplacesItsLeftoverTrailer(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.CommitFile(t, dir, "seed.go", "package seed\n", "seed")
	recordTestContext(t, "intent")
	testutil.StageFile(t, dir, "feat.go", "package feat\n")
	msgFile := writeMsgFile(t, dir, "Add feat\n")
	HookCommitMsg([]string{msgFile})
	first := trailerIDs(readFileString(t, msgFile))

	testutil.StageFile(t, dir, "more.go", "package feat\n")
	HookCommitMsg([]string{msgFile})
	second := trailerIDs(readFileString(t, msgFile))
	if len(first) != 1 || len(second) != 1 || first[0] == second[0] {
		t.Fatalf("trailers before %v, after %v; want one, replaced", first, second)
	}

	testutil.RunGit(t, dir, "commit", "-q", "-F", msgFile)
	captureStdout(t, HookPostCommit)
	if note, ok := readNote(t, dir, "HEAD"); !ok || note.ContextID != second[0] {
		t.Errorf("note = %+v, %v; want contextID %s", note, ok, second[0])
	}
}

// TestPostCommitAttachesNothingForABrokenPromise: if the commit names the
// pending note's ID but no longer has the tree it was computed for, a
// note under a different ID would contradict the trailer, so post-commit
// attaches none and says why.
func TestPostCommitAttachesNothingForABrokenPromise(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.CommitFile(t, dir, "seed.go", "package seed\n", "seed")
	recordTestContext(t, "intent")
	testutil.StageFile(t, dir, "feat.go", "package feat\n")
	msgFile := writeMsgFile(t, dir, "Add feat\n")
	HookCommitMsg([]string{msgFile})

	testutil.StageFile(t, dir, "sneaked-in.go", "package feat\n")
	testutil.RunGit(t, dir, "commit", "-q", "-F", msgFile)
	stderr := captureStderr(t, func() { captureStdout(t, HookPostCommit) })

	if _, ok := readNote(t, dir, "HEAD"); ok {
		t.Error("a note was attached under an ID other than the trailer's")
	}
	if !strings.Contains(stderr, "no longer matches") {
		t.Errorf("stderr = %q; want a warning", stderr)
	}
	if status, _ := BuildContextStatus(); status.ActiveContextConsumed {
		t.Error("context consumed although nothing was attached")
	}
}

func TestCommitMessageBodyAndTrailerRemoval(t *testing.T) {
	msg := "subject\n\nbody\n# comment\nAgit-Context-ID: ctx_sha256:abc\n; other\n# ------------------------ >8 ------------------------\ndiff\n"
	if got := commitMessageBody(msg, "#"); got != "subject\n\nbody\nAgit-Context-ID: ctx_sha256:abc\n; other" {
		t.Errorf("commitMessageBody = %q", got)
	}
	if got := commitMessageBody(msg, ";"); strings.Contains(got, "; other") || !strings.Contains(got, "# comment") {
		t.Errorf("commitMessageBody with ';' = %q", got)
	}
	if got := removeContextIDTrailer(msg, "ctx_sha256:abc"); strings.Contains(got, "ctx_sha256:abc") || !strings.Contains(got, "body\n# comment\n; other") {
		t.Errorf("removeContextIDTrailer = %q", got)
	}
	if got := removeContextIDTrailer(msg, "ctx_sha256:other"); got != msg {
		t.Errorf("removeContextIDTrailer removed another ID's trailer: %q", got)
	}
}
