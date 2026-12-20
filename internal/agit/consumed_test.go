package agit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

func TestCommitConsumesContext(t *testing.T) {
	t.Setenv("AGIT_CONTEXT_COMMAND", "")
	dir := testutil.InitRepo(t)

	recordTestContext(t, "first task")
	testutil.StageFile(t, dir, "a.go", "package a\n")
	captureStdout(t, func() {
		if err := Commit([]string{"--quiet", "-m", "first"}); err != nil {
			t.Fatalf("first Commit: %v", err)
		}
	})
	first := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))
	if note, ok := readNote(t, dir, first); !ok || note.AttachedBy != attachedByAgitCommit || note.AgentContext == nil {
		t.Fatalf("first commit note = %+v, %v", note, ok)
	}
	status, err := BuildContextStatus()
	if err != nil {
		t.Fatal(err)
	}
	if !status.ActiveContextConsumed || status.ConsumedBy != first {
		t.Errorf("status = consumed %v by %q; want consumed by %s", status.ActiveContextConsumed, status.ConsumedBy, first)
	}
	if out := captureStdout(t, func() { _ = PrintContextStatus() }); !strings.Contains(out, "Consumed: true") {
		t.Errorf("context status output:\n%s", out)
	}

	// Same context, next commit: treated like missing context.
	testutil.StageFile(t, dir, "b.go", "package a\n")
	err = Commit([]string{"--quiet", "-m", "second"})
	if err == nil || !strings.Contains(err.Error(), "already attached") || !strings.Contains(err.Error(), "--allow-missing-context") {
		t.Fatalf("second Commit err = %v; want an already-attached error suggesting --allow-missing-context", err)
	}
	if head := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD")); head != first {
		t.Error("refused commit still created a commit")
	}

	// --allow-missing-context commits without the consumed context.
	captureStdout(t, func() {
		if err := Commit([]string{"--quiet", "--allow-missing-context", "-m", "second"}); err != nil {
			t.Fatalf("Commit --allow-missing-context: %v", err)
		}
	})
	second := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))
	if note, ok := readNote(t, dir, second); !ok || note.AgentContext != nil {
		t.Errorf("second note = %+v, %v; want a note without agentContext", note, ok)
	}
	if status, _ := BuildContextStatus(); status.ConsumedBy != first {
		t.Errorf("consumption moved to %q without attaching the context", status.ConsumedBy)
	}

	// New context is attachable again.
	recordTestContext(t, "third task")
	testutil.StageFile(t, dir, "c.go", "package a\n")
	captureStdout(t, func() {
		if err := Commit([]string{"--quiet", "-m", "third"}); err != nil {
			t.Fatalf("third Commit: %v", err)
		}
	})
}

func TestCommitAmendReusesContextOfAmendedCommit(t *testing.T) {
	t.Setenv("AGIT_CONTEXT_COMMAND", "")
	dir := testutil.InitRepo(t)

	recordTestContext(t, "task")
	testutil.StageFile(t, dir, "a.go", "package a\n")
	captureStdout(t, func() {
		if err := Commit([]string{"--quiet", "-m", "first"}); err != nil {
			t.Fatalf("Commit: %v", err)
		}
	})

	testutil.StageFile(t, dir, "a.go", "package a // fixed\n")
	captureStdout(t, func() {
		if err := Commit([]string{"--quiet", "--amend", "-m", "first, fixed"}); err != nil {
			t.Fatalf("Commit --amend of the consuming commit: %v", err)
		}
	})
	amended := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))
	if note, ok := readNote(t, dir, amended); !ok || note.AgentContext == nil || note.AgentContext.IntentSummary != "task" {
		t.Errorf("amended note = %+v, %v; want the amended commit's context", note, ok)
	}
	if status, _ := BuildContextStatus(); status.ConsumedBy != amended {
		t.Errorf("consumedBy = %q; want the amended commit %s", status.ConsumedBy, amended)
	}

	// A further, non-amend commit still may not reuse it.
	testutil.StageFile(t, dir, "b.go", "package a\n")
	if err := Commit([]string{"--quiet", "-m", "next"}); err == nil {
		t.Error("non-amend commit reused consumed context")
	}
}

func TestCommitProviderRefreshUnconsumes(t *testing.T) {
	dir := testutil.InitRepo(t)
	recordTestContext(t, "task")
	testutil.StageFile(t, dir, "a.go", "package a\n")
	t.Setenv("AGIT_CONTEXT_COMMAND", "")
	captureStdout(t, func() {
		if err := Commit([]string{"--quiet", "-m", "first"}); err != nil {
			t.Fatalf("Commit: %v", err)
		}
	})

	// A provider rewrite of current.json is a new context: the consumed
	// marker is keyed on the old bytes.
	ctx, ok, digest, err := loadAgentContextWithDigest()
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, consumed := contextConsumption(digest); !consumed {
		t.Fatal("context not consumed after commit")
	}
	ctx.IntentSummary = "refreshed by provider"
	if err := SaveAgentContext(ctx); err != nil {
		t.Fatal(err)
	}
	_, _, digest, err = loadAgentContextWithDigest()
	if err != nil {
		t.Fatal(err)
	}
	if _, consumed := contextConsumption(digest); consumed {
		t.Error("rewritten context still reported as consumed")
	}
}

func TestCommitClusteredMessageFlagsKeepUserMessage(t *testing.T) {
	t.Setenv("AGIT_CONTEXT_COMMAND", "")
	dir := testutil.InitRepo(t)
	testutil.CommitFile(t, dir, "a.go", "package a\n", "base")

	ctx := &AgentContext{Provider: "test-agent", IntentSummary: "intent", CommitMessageSuggestion: "AGENT SUGGESTION"}
	if err := SaveAgentContext(ctx); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, filepath.Join(dir, "a.go"), "package a // edited\n")

	captureStdout(t, func() {
		if err := Commit([]string{"--quiet", "-am", "human message"}); err != nil {
			t.Fatalf("Commit -am: %v", err)
		}
	})
	msg := testutil.RunGit(t, dir, "log", "-1", "--format=%B")
	if strings.Contains(msg, "AGENT SUGGESTION") {
		t.Errorf("-am message was supplemented with the agent suggestion:\n%s", msg)
	}
	if !strings.HasPrefix(msg, "human message") || !strings.Contains(msg, "Agit-Context-ID: ") {
		t.Errorf("commit message = %q; want the user's message plus the trailer", msg)
	}
}

func TestCommitMessageFileDoesNotGetSuggestion(t *testing.T) {
	t.Setenv("AGIT_CONTEXT_COMMAND", "")
	dir := testutil.InitRepo(t)

	ctx := &AgentContext{Provider: "test-agent", IntentSummary: "intent", CommitMessageSuggestion: "AGENT SUGGESTION"}
	if err := SaveAgentContext(ctx); err != nil {
		t.Fatal(err)
	}
	msgFile := filepath.Join(t.TempDir(), "msg.txt")
	if err := os.WriteFile(msgFile, []byte("from file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.StageFile(t, dir, "a.go", "package a\n")

	// git rejects -m combined with -F, so agit must not add its -m.
	captureStdout(t, func() {
		if err := Commit([]string{"--quiet", "-sF", msgFile}); err != nil {
			t.Fatalf("Commit -sF: %v", err)
		}
	})
	msg := testutil.RunGit(t, dir, "log", "-1", "--format=%B")
	if !strings.HasPrefix(msg, "from file") || strings.Contains(msg, "AGENT SUGGESTION") {
		t.Errorf("commit message = %q", msg)
	}
}
