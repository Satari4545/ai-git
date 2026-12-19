package agit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// carryTestNote builds an AGIT note the way `agit commit` shapes it.
func carryTestNote(t *testing.T, contextID, intent, createdAt string, decisions, risks, nextSteps []string) string {
	t.Helper()
	note := map[string]any{
		"contextID": contextID,
		"logicState": map[string]any{
			"schemaVersion": "agit.logic-delta.v0",
			"kind":          "logic_delta",
			"agentThinking": map[string]any{"intentSummary": intent},
			"codeReality":   map[string]any{"activeFiles": []string{intent + ".go"}},
			"createdAt":     createdAt,
		},
		"agentContext": map[string]any{
			"provider":      "codex",
			"intentSummary": intent,
			"decisions":     decisions,
			"risks":         risks,
			"nextSteps":     nextSteps,
			"activeFiles":   []string{intent + ".go"},
			"createdAt":     createdAt,
		},
	}
	raw, err := json.Marshal(note)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func decodeLogicalNote(t *testing.T, raw []byte) (map[string]json.RawMessage, []carriedContext) {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("logical note is not an object: %v\n%s", err, raw)
	}
	var carried []carriedContext
	if c, ok := obj["carriedFrom"]; ok {
		if err := json.Unmarshal(c, &carried); err != nil {
			t.Fatalf("carriedFrom is not a list of contexts: %v", err)
		}
	}
	return obj, carried
}

func jsonString(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("not a JSON string: %s", raw)
	}
	return s
}

func TestParseAgitNoteSingleObjectVerbatim(t *testing.T) {
	raw := "  {\"contextID\": \"ctx_sha256:one\",\n  \"futureKey\": [1, 2]}\n"
	got, err := parseAgitNote([]byte(raw))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(got) != strings.TrimSpace(raw) {
		t.Errorf("single object not returned verbatim:\n got %q\nwant %q", got, strings.TrimSpace(raw))
	}
	if strings.Contains(string(got), "carriedFrom") {
		t.Error("single-object note must not gain carriedFrom")
	}
}

func TestParseAgitNoteSingleNonObjectUnchanged(t *testing.T) {
	// The original readers accepted any single JSON value at this layer and
	// rejected non-objects later; that must not change.
	for _, raw := range []string{"null", "[1,2]", `"text"`} {
		got, err := parseAgitNote([]byte(raw))
		if err != nil || string(got) != raw {
			t.Errorf("parseAgitNote(%s) = %s, %v; want verbatim", raw, got, err)
		}
	}
}

func TestParseAgitNoteTwoConcatenatedObjects(t *testing.T) {
	older := carryTestNote(t, "ctx_sha256:old", "first pass", "2026-01-01T00:00:00Z", []string{"keep API"}, nil, []string{"stale step"})
	newer := carryTestNote(t, "ctx_sha256:new", "second pass", "2026-01-02T00:00:00Z", []string{"add cache"}, nil, []string{"ship it"})

	got, err := parseAgitNote([]byte(older + "\n\n" + newer + "\n"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	obj, carried := decodeLogicalNote(t, got)
	if id := jsonString(t, obj["contextID"]); id != "ctx_sha256:new" {
		t.Errorf("primary contextID = %q, want the newest note's", id)
	}
	if !strings.Contains(string(obj["agentContext"]), "second pass") {
		t.Errorf("primary agentContext is not the newest: %s", obj["agentContext"])
	}
	if len(carried) != 2 || carried[0].ContextID != "ctx_sha256:old" || carried[1].ContextID != "ctx_sha256:new" {
		t.Fatalf("carriedFrom = %+v, want [old, new] in note order", carried)
	}
}

func TestParseAgitNoteNewestWinsRegardlessOfOrder(t *testing.T) {
	newer := carryTestNote(t, "ctx_sha256:new", "newer", "2026-03-01T00:00:00Z", nil, nil, nil)
	older := carryTestNote(t, "ctx_sha256:old", "older", "2026-01-01T00:00:00Z", nil, nil, nil)

	got, err := parseAgitNote([]byte(newer + older))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	obj, _ := decodeLogicalNote(t, got)
	if id := jsonString(t, obj["contextID"]); id != "ctx_sha256:new" {
		t.Errorf("primary contextID = %q, want the newer note even when it comes first", id)
	}
}

func TestParseAgitNoteWhitespaceBetweenObjects(t *testing.T) {
	raw := "\r\n\t{\"contextID\":\"a\"}\r\n\r\n   \n{\"contextID\":\"b\"}\n\n"
	got, err := parseAgitNote([]byte(raw))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	obj, carried := decodeLogicalNote(t, got)
	if id := jsonString(t, obj["contextID"]); id != "b" {
		t.Errorf("without timestamps the later note wins; got %q", id)
	}
	if len(carried) != 2 {
		t.Errorf("carriedFrom = %+v, want 2 entries", carried)
	}
}

func TestParseAgitNoteIdenticalCopiesFold(t *testing.T) {
	note := carryTestNote(t, "ctx_sha256:same", "same", "2026-01-01T00:00:00Z", nil, nil, nil)
	got, err := parseAgitNote([]byte(note + "\n\n" + note))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(got) != note {
		t.Errorf("identical copies should fold to the single note, got %s", got)
	}
}

func TestParseAgitNoteGarbage(t *testing.T) {
	valid := `{"contextID":"a"}`
	for _, raw := range []string{
		"",
		"   \n",
		"{not json",
		valid + " garbage",
		valid + "\n\n{\"contextID\":",
		valid + "\n[1,2]",
		"1 2",
		valid + " null",
	} {
		if got, err := parseAgitNote([]byte(raw)); err == nil {
			t.Errorf("parseAgitNote(%q) = %s, want error", raw, got)
		}
	}
}

func TestParseAgitNoteFlattensCarriedNotes(t *testing.T) {
	a := carriedContext{Commit: "aaa", ContextID: "ctx_sha256:a", AgentContext: json.RawMessage(`{"intentSummary":"a","createdAt":"2026-01-01T00:00:00Z"}`)}
	b := carriedContext{Commit: "bbb", ContextID: "ctx_sha256:b", AgentContext: json.RawMessage(`{"intentSummary":"b","createdAt":"2026-01-02T00:00:00Z"}`)}
	carriedRaw, err := json.Marshal([]carriedContext{a, b})
	if err != nil {
		t.Fatal(err)
	}
	folded := `{"contextID":"ctx_sha256:ab","agentContext":{"intentSummary":"b","createdAt":"2026-01-02T00:00:00Z"},"carriedFrom":` + string(carriedRaw) + `}`
	later := carryTestNote(t, "ctx_sha256:c", "c", "2026-01-03T00:00:00Z", nil, nil, nil)

	got, err := parseAgitNote([]byte(folded + "\n\n" + later))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_, carried := decodeLogicalNote(t, got)
	var ids []string
	for _, e := range carried {
		ids = append(ids, e.ContextID)
	}
	if strings.Join(ids, ",") != "ctx_sha256:a,ctx_sha256:b,ctx_sha256:c" {
		t.Errorf("carriedFrom ids = %v, want flattened a,b,c", ids)
	}
	if carried[0].Commit != "aaa" {
		t.Errorf("flattened entry lost its commit: %+v", carried[0])
	}
}

func TestParseAgitNoteLogicStateOnlySource(t *testing.T) {
	plain := `{"contextID":"ctx_sha256:plain","logicState":{"agentThinking":{"intentSummary":"from message"},"codeReality":{"activeFiles":["x.go"]},"createdAt":"2026-01-01T00:00:00Z"}}`
	later := carryTestNote(t, "ctx_sha256:later", "later", "2026-01-02T00:00:00Z", nil, nil, nil)

	got, err := parseAgitNote([]byte(plain + "\n" + later))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_, carried := decodeLogicalNote(t, got)
	if len(carried) != 2 {
		t.Fatalf("carriedFrom = %+v", carried)
	}
	e := carried[0]
	if e.Intent != "from message" || len(e.Files) != 1 || e.Files[0] != "x.go" || e.CreatedAt == "" || len(e.AgentContext) != 0 {
		t.Errorf("logicState-only source should keep intent/files/createdAt fallback, got %+v", e)
	}
	if len(carried[1].AgentContext) == 0 || carried[1].Intent != "" {
		t.Errorf("agentContext source should carry agentContext only, got %+v", carried[1])
	}
}

func TestSummarizeNoteConcatenated(t *testing.T) {
	older := carryTestNote(t, "ctx_sha256:old", "first pass", "2026-01-01T00:00:00Z", []string{"keep API"}, []string{"old risk"}, []string{"stale step"})
	newer := carryTestNote(t, "ctx_sha256:new", "second pass", "2026-01-02T00:00:00Z", []string{"add cache"}, nil, []string{"ship it"})

	s, err := summarizeNote([]byte(older + "\n\n" + newer))
	if err != nil {
		t.Fatalf("summarizeNote on concatenated note: %v", err)
	}
	if s.ContextID != "ctx_sha256:new" || s.Intent != "second pass" {
		t.Errorf("summary primary = %q/%q, want newest", s.ContextID, s.Intent)
	}
	if s.Carried != 2 {
		t.Errorf("Carried = %d, want 2", s.Carried)
	}
	if strings.Join(s.Decisions, ";") != "add cache;keep API" {
		t.Errorf("Decisions = %v, want union newest-first", s.Decisions)
	}
	if strings.Join(s.Risks, ";") != "old risk" {
		t.Errorf("Risks = %v", s.Risks)
	}
	if strings.Join(s.NextSteps, ";") != "ship it" {
		t.Errorf("NextSteps = %v, want the newest context's only", s.NextSteps)
	}
}

func TestRestoreHEADContextConcatenatedNote(t *testing.T) {
	dir := testutil.InitRepo(t)
	head := testutil.CommitFile(t, dir, "feat.go", "package x", "squashed work")
	older := carryTestNote(t, "ctx_sha256:old", "first pass", "2026-01-01T00:00:00Z", nil, nil, nil)
	newer := carryTestNote(t, "ctx_sha256:new", "second pass", "2026-01-02T00:00:00Z", nil, nil, nil)
	addAgitNote(t, dir, head, older+"\n\n"+newer)

	restored, err := RestoreHEADContext()
	if err != nil {
		t.Fatalf("RestoreHEADContext on concatenated note: %v", err)
	}
	if !restored {
		t.Fatal("expected restored=true")
	}
	ctx, err := LoadCheckoutContext()
	if err != nil {
		t.Fatal(err)
	}
	obj, carried := decodeLogicalNote(t, ctx.Note)
	if id := jsonString(t, obj["contextID"]); id != "ctx_sha256:new" {
		t.Errorf("restored contextID = %q, want newest", id)
	}
	if len(carried) != 2 {
		t.Errorf("restored carriedFrom = %+v, want both contexts", carried)
	}
}

// End to end with real git: after `agit init`, a fixup rebase concatenates
// the notes, and every reader still works.
func TestFixupRebaseAfterInitKeepsReadableContext(t *testing.T) {
	dir := testutil.InitRepo(t)
	if err := Init(); err != nil {
		t.Fatalf("Init() = %v", err)
	}
	base := testutil.CommitFile(t, dir, "base.go", "package x", "base")
	first := testutil.CommitFile(t, dir, "feat.go", "package x // 1", "feature")
	addAgitNote(t, dir, first, carryTestNote(t, "ctx_sha256:first", "feature", "2026-01-01T00:00:00Z", []string{"d1"}, nil, nil))
	testutil.StageFile(t, dir, "feat.go", "package x // 2")
	testutil.RunGit(t, dir, "commit", "-q", "--fixup="+first)
	addAgitNote(t, dir, "HEAD", carryTestNote(t, "ctx_sha256:fixup", "fix feature", "2026-01-02T00:00:00Z", []string{"d2"}, nil, nil))

	t.Setenv("GIT_SEQUENCE_EDITOR", ":")
	testutil.RunGit(t, dir, "rebase", "-q", "-i", "--autosquash", base)

	if n := strings.TrimSpace(testutil.RunGit(t, dir, "rev-list", "--count", base+"..HEAD")); n != "1" {
		t.Fatalf("autosquash left %s commits, want 1", n)
	}
	raw := testutil.RunGit(t, dir, "notes", "--ref=agit", "show", "HEAD")
	if strings.Count(raw, "contextID") != 2 {
		t.Fatalf("expected git to concatenate both notes, got:\n%s", raw)
	}

	if _, err := RestoreHEADContext(); err != nil {
		t.Fatalf("checkout restore failed on rebased note: %v", err)
	}
	entries, err := walkContextLogEntries(5, "HEAD", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if entries[0].NoteError != "" || entries[0].Summary == nil {
		t.Fatalf("context log could not read the rebased note: %+v", entries[0])
	}
	if s := entries[0].Summary; s.ContextID != "ctx_sha256:fixup" || s.Carried != 2 || len(s.Decisions) != 2 {
		t.Errorf("unexpected summary for rebased note: %+v", s)
	}
}

func TestDebugHEADShowsMergedViewForConcatenatedNote(t *testing.T) {
	dir := testutil.InitRepo(t)
	head := testutil.CommitFile(t, dir, "feat.go", "package x", "work")
	addAgitNote(t, dir, head, `{"contextID":"a"}`+"\n\n"+`{"contextID":"b"}`)

	out := captureStdout(t, func() {
		if err := DebugHEAD(); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "2 concatenated contexts") || !strings.Contains(out, "carriedFrom") {
		t.Errorf("debug output should show the merged view:\n%s", out)
	}
}

func TestReadAgitNoteMissing(t *testing.T) {
	dir := testutil.InitRepo(t)
	head := testutil.CommitFile(t, dir, "x.go", "package x", "no note")
	note, ok, err := readAgitNote(head)
	if ok || err != nil || note != nil {
		t.Errorf("readAgitNote without note = %s, %v, %v; want nil, false, nil", note, ok, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".agit")); !os.IsNotExist(err) {
		t.Error("reading notes must not create .agit state")
	}
}
