package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Satari4545/ai-git/internal/testutil"
)

var contextIDPattern = regexp.MustCompile(`^ctx_sha256:[0-9a-f]{64}$`)

func TestCaptureWithStagedChanges(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.StageFile(t, dir, "feat/new.go", "package feat\n")
	testutil.StageFile(t, dir, "README.md", "# docs\n")

	delta, contextID, raw, err := Capture("implement feature")
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}

	if delta.AgentThinking.IntentSummary != "implement feature" {
		t.Errorf("IntentSummary = %q", delta.AgentThinking.IntentSummary)
	}
	for _, want := range []string{"feat/new.go", "README.md"} {
		found := false
		for _, f := range delta.CodeReality.ActiveFiles {
			if f == want {
				found = true
			}
		}
		if !found {
			t.Errorf("ActiveFiles = %v, missing %q", delta.CodeReality.ActiveFiles, want)
		}
	}
	if delta.CodeReality.DiffStat == "" {
		t.Error("expected DiffStat to be populated for staged changes")
	}
	if delta.SchemaVersion != "agit.logic-delta.v0" {
		t.Errorf("SchemaVersion = %q", delta.SchemaVersion)
	}
	if delta.Kind != "logic_delta" {
		t.Errorf("Kind = %q", delta.Kind)
	}
	if !contextIDPattern.MatchString(contextID) {
		t.Errorf("contextID %q does not match ctx_sha256:<64 hex>", contextID)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("raw payload is not valid JSON: %v", err)
	}
	if _, err := time.Parse(time.RFC3339, delta.CreatedAt); err != nil {
		t.Errorf("CreatedAt %q is not RFC3339: %v", delta.CreatedAt, err)
	}
}

func TestCaptureEmptyIntent(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.StageFile(t, dir, "a.go", "package a\n")

	delta, contextID, _, err := Capture("")
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}
	if !strings.Contains(delta.AgentThinking.IntentSummary, "No intent summary") {
		t.Errorf("expected default intent message, got %q", delta.AgentThinking.IntentSummary)
	}
	if !contextIDPattern.MatchString(contextID) {
		t.Errorf("contextID %q has wrong format", contextID)
	}
}

// Git C-quotes non-ASCII file names in its default output
// ("src/\303\274.go", quotes included); capture must record the real names,
// which every reader (why, history, get_history) shows to agents.
func TestCaptureRecordsUnquotedFileNames(t *testing.T) {
	const spaced, unicode = "docs/design notes.md", "src/ünïcødé/日本語.go"
	dir := testutil.InitRepo(t)
	testutil.StageFile(t, dir, spaced, "# notes\n")
	testutil.StageFile(t, dir, unicode, "package mod\n")

	check := func(name string, delta *LogicDelta) {
		t.Helper()
		for _, want := range []string{spaced, unicode} {
			found := false
			for _, f := range delta.CodeReality.ActiveFiles {
				found = found || f == want
			}
			if !found {
				t.Errorf("%s: ActiveFiles = %q, missing %q", name, delta.CodeReality.ActiveFiles, want)
			}
		}
		for _, r := range delta.MCP.Resources {
			if strings.Contains(r.Name, `\3`) || strings.HasPrefix(r.Name, `"`) {
				t.Errorf("%s: resource name %q is C-quoted", name, r.Name)
			}
		}
		if strings.Contains(delta.CodeReality.GitStatus+delta.CodeReality.DiffStat, `\3`) {
			t.Errorf("%s: status/diffstat escape non-ASCII names:\n%s\n%s", name, delta.CodeReality.GitStatus, delta.CodeReality.DiffStat)
		}
	}

	staged, _, _, err := Capture("unicode")
	if err != nil {
		t.Fatal(err)
	}
	check("Capture", staged)

	testutil.RunGit(t, dir, "commit", "-qm", "unicode")
	committed, _, _, err := CaptureCommit("unicode", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	check("CaptureCommit", committed)
}

func TestCaptureNoStagedChanges(t *testing.T) {
	testutil.InitRepo(t)

	delta, contextID, _, err := Capture("nothing staged")
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}
	if len(delta.CodeReality.ActiveFiles) != 0 {
		t.Errorf("ActiveFiles = %v, want empty", delta.CodeReality.ActiveFiles)
	}
	if !contextIDPattern.MatchString(contextID) {
		t.Errorf("contextID %q has wrong format", contextID)
	}
}

func TestCaptureContextIDBindsToContent(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.StageFile(t, dir, "a.go", "package a\n")

	delta1, id1, _, err := Capture("first intent")
	if err != nil {
		t.Fatal(err)
	}
	delta2, id2, _, err := Capture("second intent")
	if err != nil {
		t.Fatal(err)
	}
	if id1 == id2 {
		t.Error("different intents produced the same context ID; the ID must bind to content")
	}

	for i, tc := range []struct {
		delta *LogicDelta
		id    string
	}{
		{delta1, id1},
		{delta2, id2},
	} {
		raw, err := json.Marshal(tc.delta)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		want := "ctx_sha256:" + hex.EncodeToString(sum[:])
		if tc.id != want {
			t.Errorf("capture %d: context ID %q != sha256 of captured payload (%q)", i+1, tc.id, want)
		}
	}
}

// Sanitizers must run before hashing: the contextID is what the commit
// trailer carries, so it has to describe the payload that gets stored.
func TestCaptureSanitizersRunBeforeHashing(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.StageFile(t, dir, "a.go", "package a\n")

	_, rawID, _, err := Capture("ship password=hunter2")
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	delta, id, pretty, err := Capture("ship password=hunter2",
		func(d *LogicDelta) {
			order = append(order, "first")
			d.AgentThinking.IntentSummary = strings.ReplaceAll(d.AgentThinking.IntentSummary, "hunter2", "[REDACTED]")
		},
		func(d *LogicDelta) { order = append(order, "second") },
	)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "first,second" {
		t.Errorf("sanitizers ran as %v, want in order", order)
	}
	if strings.Contains(string(pretty), "hunter2") {
		t.Errorf("serialized payload still has the unsanitized value:\n%s", pretty)
	}
	if id == rawID {
		t.Error("contextID did not change with the sanitized content; it was hashed before sanitizing")
	}
	raw, err := json.Marshal(delta)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if want := "ctx_sha256:" + hex.EncodeToString(sum[:]); id != want {
		t.Errorf("contextID %q != sha256 of the sanitized payload (%q)", id, want)
	}
	var stored LogicDelta
	if err := json.Unmarshal(pretty, &stored); err != nil || stored.AgentThinking.IntentSummary != delta.AgentThinking.IntentSummary {
		t.Errorf("stored payload intent = %q (err %v), want %q", stored.AgentThinking.IntentSummary, err, delta.AgentThinking.IntentSummary)
	}
}

func TestMapFilesToResources(t *testing.T) {
	res := mapFilesToResources([]string{"a.go", "dir/b.go"})
	if len(res) != 2 {
		t.Fatalf("got %d resources, want 2", len(res))
	}
	if res[0].URI != "file://a.go" || res[0].Name != "a.go" {
		t.Errorf("unexpected resource: %+v", res[0])
	}
	if got := mapFilesToResources(nil); len(got) != 0 {
		t.Errorf("expected empty resources for nil, got %v", got)
	}
}
