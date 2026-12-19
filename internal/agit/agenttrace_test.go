package agit

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// traceNoteJSON builds an AGIT note with an agentContext.
func traceNoteJSON(t *testing.T, contextID, provider, intent string, activeFiles []string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"contextID": contextID,
		"logicState": map[string]any{
			"schemaVersion": "agit.logic-delta.v0",
			"agentThinking": map[string]any{"intentSummary": intent},
			"createdAt":     "2026-12-01T00:00:00Z",
		},
		"agentContext": map[string]any{
			"provider":      provider,
			"intentSummary": intent,
			"activeFiles":   activeFiles,
			"decisions":     []string{"a decision the export must not copy"},
			"createdAt":     "2026-12-01T00:00:00Z",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// runExport runs `agit context export args...` and returns stdout and
// stderr.
func runExport(t *testing.T, args ...string) (string, string) {
	t.Helper()
	opts, err := parseExportArgs(args)
	if err != nil {
		t.Fatalf("parseExportArgs(%q): %v", args, err)
	}
	var stdout, stderr bytes.Buffer
	if err := exportAgentTrace(opts, &stdout, &stderr); err != nil {
		t.Fatalf("export %q: %v\nstderr: %s", args, err, stderr.String())
	}
	return stdout.String(), stderr.String()
}

// traceRecords validates every JSONL line against the published Agent
// Trace schema and decodes it.
func traceRecords(t *testing.T, out string) []agentTraceRecord {
	t.Helper()
	if out == "" {
		return nil
	}
	if !strings.HasSuffix(out, "\n") {
		t.Fatalf("JSONL output must end with a newline: %q", out)
	}
	var records []agentTraceRecord
	for i, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if err := testutil.ValidateAgentTraceRecord([]byte(line)); err != nil {
			t.Fatalf("record %d fails the Agent Trace schema: %v\n%s", i, err, line)
		}
		var rec agentTraceRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		records = append(records, rec)
	}
	return records
}

// fileKinds maps each file of a record to "<contributor> <ranges>".
func fileKinds(t *testing.T, rec agentTraceRecord) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, f := range rec.Files {
		if len(f.Conversations) != 1 || f.Conversations[0].Contributor == nil {
			t.Fatalf("file %s: want exactly one conversation with a contributor: %+v", f.Path, f.Conversations)
		}
		c := f.Conversations[0]
		var ranges []string
		for _, r := range c.Ranges {
			ranges = append(ranges, strconv.Itoa(r.StartLine)+"-"+strconv.Itoa(r.EndLine))
		}
		got[f.Path] = c.Contributor.Type + " " + strings.Join(ranges, ",")
	}
	return got
}

func agitMeta(t *testing.T, rec agentTraceRecord) agentTraceMetadata {
	t.Helper()
	m, ok := rec.Metadata[agentTraceMetadataKey]
	if !ok {
		t.Fatalf("record has no %s metadata: %+v", agentTraceMetadataKey, rec.Metadata)
	}
	return m
}

func TestContextExportMapsCommitsWithNotes(t *testing.T) {
	dir := testutil.InitRepo(t)
	base := testutil.CommitFile(t, dir, "README.md", "hello\n", "base")

	testutil.StageFile(t, dir, "src/app.go", "package app\n\nvar UniqueLineContent = 1\n")
	testutil.StageFile(t, dir, "docs/guide.md", "# Guide\nsecond\n")
	testutil.RunGit(t, dir, "commit", "-qm", "add app")
	c1 := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))
	addAgitNote(t, dir, c1, traceNoteJSON(t, "ctx_sha256:c1", "codex", "Add app with token=hunter2hunter2", []string{"src/app.go"}))

	testutil.CommitFile(t, dir, "README.md", "hello\nworld\n", "no context")

	c3 := testutil.CommitFile(t, dir, "src/app.go", "package app\n// changed\nvar UniqueLineContent = 1\nvar More = 2\n", "tweak app")
	addAgitNote(t, dir, c3, traceNoteJSON(t, "ctx_sha256:c3", "claude-code", "Tweak app", []string{"./src/app.go"}))

	stdout, stderr := runExport(t, base+".."+c3)
	records := traceRecords(t, stdout)
	if len(records) != 2 {
		t.Fatalf("want one record per commit with a note (2), got %d:\n%s", len(records), stdout)
	}

	r1, r3 := records[0], records[1]
	if r1.VCS == nil || r1.VCS.Type != "git" || r1.VCS.Revision != c1 || r3.VCS.Revision != c3 {
		t.Fatalf("records must be oldest first with git revisions c1, c3: %+v / %+v", r1.VCS, r3.VCS)
	}
	if r1.Version != "0.1" {
		t.Errorf("version = %q, want 0.1", r1.Version)
	}
	if r1.Tool == nil || r1.Tool.Name != "agit" || r1.Tool.Version == "" {
		t.Errorf("tool = %+v, want agit and its version", r1.Tool)
	}

	if got, want := fileKinds(t, r1), map[string]string{
		"docs/guide.md": "unknown 1-2",
		"src/app.go":    "mixed 1-3",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("c1 files = %v, want %v", got, want)
	}
	if got, want := fileKinds(t, r3), map[string]string{
		"src/app.go": "mixed 2-2,4-4",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("c3 files = %v, want %v (only the changed lines, at the new revision)", got, want)
	}

	m1 := agitMeta(t, r1)
	if m1.SchemaVersion != agentTraceExportSchema || m1.ContextID != "ctx_sha256:c1" || m1.Provider != "codex" {
		t.Errorf("c1 metadata = %+v", m1)
	}
	if m1.Intent != "Add app with token="+redactToken {
		t.Errorf("intent must be redacted: %q", m1.Intent)
	}
	if m1.Attribution == "" || len(m1.Contexts) != 0 {
		t.Errorf("c1 metadata: want the attribution rule and no folded contexts: %+v", m1)
	}
	if agitMeta(t, r3).Provider != "claude-code" {
		t.Errorf("c3 provider = %q", agitMeta(t, r3).Provider)
	}

	for _, leak := range []string{"hunter2", "UniqueLineContent", "a decision the export must not copy", "# Guide"} {
		if strings.Contains(stdout, leak) {
			t.Errorf("export leaked %q (secret, diff content, or unexported note field):\n%s", leak, stdout)
		}
	}
	if want := "Exported 2 Agent Trace records for " + base + ".." + c3 + " (3 commits scanned; 1 without agit context)."; !strings.Contains(stderr, want) {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestContextExportRenameDeleteBinaryAndNonASCIIPaths(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.StageFile(t, dir, "old/name.go", "package name\n\nfunc One() {}\n\nfunc Two() {}\n\nfunc Three() {}\n")
	testutil.StageFile(t, dir, "gone.txt", "bye\n")
	testutil.RunGit(t, dir, "commit", "-qm", "base")

	if err := os.MkdirAll(filepath.Join(dir, "new"), 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, dir, "mv", "old/name.go", "new/name.go")
	testutil.WriteFile(t, filepath.Join(dir, "new", "name.go"), "package name\n\nfunc One() {}\n\nfunc TwoRenamed() {}\n\nfunc Three() {}\n")
	testutil.RunGit(t, dir, "rm", "-q", "gone.txt")
	testutil.WriteFile(t, filepath.Join(dir, "assets", "logo.png"), "\x89PNG\r\n\x1a\n\x00\x00\x00binary")
	testutil.WriteFile(t, filepath.Join(dir, "ünïcødé", "café.go"), "package café\n\nvar Ä = 1\n")
	testutil.WriteFile(t, filepath.Join(dir, "dir with space", "file name.txt"), "one line\n")
	testutil.RunGit(t, dir, "add", "-A")
	testutil.RunGit(t, dir, "commit", "-qm", "rename, delete, binary, unicode")
	c := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))
	addAgitNote(t, dir, c, traceNoteJSON(t, "ctx_sha256:mv", "codex", "Reshuffle", []string{"new/name.go", "ünïcødé/café.go", "assets/logo.png"}))

	stdout, _ := runExport(t, "HEAD")
	records := traceRecords(t, stdout)
	if len(records) != 1 {
		t.Fatalf("want 1 record, got %d:\n%s", len(records), stdout)
	}
	want := map[string]string{
		// Renamed with one changed line: only that line, under the new path.
		"new/name.go": "mixed 5-5",
		// Non-ASCII path, spelled as written (no C-quoting).
		"ünïcødé/café.go": "mixed 1-3",
		// Not in activeFiles: unknown.
		"dir with space/file name.txt": "unknown 1-1",
		// gone.txt (deleted) and assets/logo.png (binary) have no lines
		// at this revision and are omitted, as is the old rename path.
	}
	if got := fileKinds(t, records[0]); !reflect.DeepEqual(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}
}

func TestContextExportCarriedNote(t *testing.T) {
	dir := testutil.InitRepo(t)
	base := testutil.CommitFile(t, dir, "base.go", "package x\n", "base")
	testutil.RunGit(t, dir, "checkout", "-q", "-b", "feature")
	c1 := testutil.CommitFile(t, dir, "a.go", "package x // a\n", "add a")
	addAgitNote(t, dir, c1, traceNoteJSON(t, "ctx_sha256:a", "codex", "Add a", []string{"a.go"}))
	testutil.CommitFile(t, dir, "b.go", "package x // b\n", "add b, no context")
	c3 := testutil.CommitFile(t, dir, "c.go", "package x // c\n", "add c")
	addAgitNote(t, dir, c3, traceNoteJSON(t, "ctx_sha256:c", "claude-code", "Add c", []string{"c.go"}))

	squash := strings.TrimSpace(testutil.RunGit(t, dir, "commit-tree", c3+"^{tree}", "-p", base, "-m", "Feature (#1)"))
	runCarry(t, base+".."+c3, "--onto", squash)

	stdout, stderr := runExport(t, squash)
	records := traceRecords(t, stdout)
	if len(records) != 1 {
		t.Fatalf("want one record for the squash commit, got %d:\n%s\n%s", len(records), stdout, stderr)
	}
	rec := records[0]
	if rec.VCS.Revision != squash {
		t.Errorf("revision = %s, want the squash commit %s", rec.VCS.Revision, squash)
	}
	// Each folded context's activeFiles count; b.go had no context.
	if got, want := fileKinds(t, rec), map[string]string{
		"a.go": "mixed 1-1",
		"b.go": "unknown 1-1",
		"c.go": "mixed 1-1",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}

	m := agitMeta(t, rec)
	if len(m.Contexts) != 2 {
		t.Fatalf("metadata.contexts = %+v, want the 2 folded contexts", m.Contexts)
	}
	if m.Contexts[0].Commit != c1 || m.Contexts[0].ContextID != "ctx_sha256:a" || m.Contexts[0].Provider != "codex" || m.Contexts[0].Intent != "Add a" {
		t.Errorf("contexts[0] = %+v", m.Contexts[0])
	}
	if m.Contexts[1].Commit != c3 || m.Contexts[1].Provider != "claude-code" {
		t.Errorf("contexts[1] = %+v", m.Contexts[1])
	}
	if !strings.HasPrefix(m.ContextID, "ctx_sha256:") || m.Provider != "claude-code" {
		t.Errorf("primary context = %q/%q, want the carried note's (newest) context", m.ContextID, m.Provider)
	}
}

func TestContextExportManualAndLegacyNotesStayUnknown(t *testing.T) {
	dir := testutil.InitRepo(t)
	c1 := testutil.CommitFile(t, dir, "a.go", "package a\n", "manual")
	addAgitNote(t, dir, c1, traceNoteJSON(t, "ctx_sha256:manual", manualProvider, "Typed by hand", []string{"a.go"}))

	c2 := testutil.CommitFile(t, dir, "b.go", "package b\n", "legacy")
	addAgitNote(t, dir, c2, `{"contextID":"ctx_sha256:legacy","logicState":{"agentThinking":{"intentSummary":"Legacy intent"},"codeReality":{"activeFiles":["b.go"]}}}`)

	c3 := testutil.CommitFile(t, dir, "c.go", "package c\n", "null context")
	addAgitNote(t, dir, c3, `{"contextID":"ctx_sha256:null","agentContext":null}`)

	// c1 is the root commit, so export it on its own, then c1..HEAD.
	stdout, _ := runExport(t, c1)
	records := traceRecords(t, stdout)
	stdout, _ = runExport(t, c1+"..HEAD")
	records = append(records, traceRecords(t, stdout)...)
	if len(records) != 3 {
		t.Fatalf("want records for c1, c2 and c3, got %d", len(records))
	}

	wantFiles := []map[string]string{
		{"a.go": "unknown 1-1"}, // manual-cli context is not agent evidence
		{"b.go": "unknown 1-1"}, // logicState files are git status, not an agent's claim
		{"c.go": "unknown 1-1"},
	}
	for i, rec := range records {
		if got := fileKinds(t, rec); !reflect.DeepEqual(got, wantFiles[i]) {
			t.Errorf("record %d files = %v, want %v", i, got, wantFiles[i])
		}
	}
	if m := agitMeta(t, records[1]); m.Intent != "Legacy intent" || m.Provider != "" || m.ContextID != "ctx_sha256:legacy" {
		t.Errorf("legacy metadata = %+v", m)
	}
}

func TestContextExportEmptyRange(t *testing.T) {
	dir := testutil.InitRepo(t)
	c := testutil.CommitFile(t, dir, "a.go", "package a\n", "one")
	addAgitNote(t, dir, c, traceNoteJSON(t, "ctx_sha256:one", "codex", "One", []string{"a.go"}))

	stdout, stderr := runExport(t, "HEAD..HEAD")
	if stdout != "" {
		t.Errorf("empty range must print nothing on stdout, got %q", stdout)
	}
	if !strings.Contains(stderr, "Exported 0 Agent Trace records for HEAD..HEAD (0 commits scanned).") {
		t.Errorf("stderr = %q", stderr)
	}

	out := filepath.Join(t.TempDir(), "empty.jsonl")
	runExport(t, "HEAD..HEAD", "--output", out)
	raw, err := os.ReadFile(out)
	if err != nil || len(raw) != 0 {
		t.Errorf("--output for an empty range: want an empty file, got %q (%v)", raw, err)
	}
}

func TestContextExportDefaultRange(t *testing.T) {
	dir := testutil.InitRepo(t)
	c1 := testutil.CommitFile(t, dir, "a.go", "package a\n", "one")
	addAgitNote(t, dir, c1, traceNoteJSON(t, "ctx_sha256:one", "codex", "One", []string{"a.go"}))
	c2 := testutil.CommitFile(t, dir, "b.go", "package b\n", "two")
	addAgitNote(t, dir, c2, traceNoteJSON(t, "ctx_sha256:two", "codex", "Two", []string{"b.go"}))

	// No upstream: HEAD only.
	stdout, stderr := runExport(t)
	records := traceRecords(t, stdout)
	if len(records) != 1 || records[0].VCS.Revision != c2 {
		t.Fatalf("without an upstream the default is HEAD alone, got %d record(s):\n%s", len(records), stdout)
	}
	if !strings.Contains(stderr, " for HEAD (1 commit scanned).") {
		t.Errorf("stderr = %q", stderr)
	}

	// Upstream at c1: the commits HEAD has that the upstream lacks.
	testutil.RunGit(t, dir, "branch", "published", c1)
	testutil.RunGit(t, dir, "branch", "--set-upstream-to=published")
	c3 := testutil.CommitFile(t, dir, "c.go", "package c\n", "three")
	addAgitNote(t, dir, c3, traceNoteJSON(t, "ctx_sha256:three", "codex", "Three", []string{"c.go"}))
	stdout, stderr = runExport(t)
	records = traceRecords(t, stdout)
	if len(records) != 2 || records[0].VCS.Revision != c2 || records[1].VCS.Revision != c3 {
		t.Fatalf("with an upstream the default is @{upstream}..HEAD, got %d record(s):\n%s", len(records), stdout)
	}
	if !strings.Contains(stderr, " for published..HEAD (2 commits scanned).") {
		t.Errorf("stderr = %q", stderr)
	}

	// Up to date with the upstream: nothing, and a hint.
	testutil.RunGit(t, dir, "branch", "-f", "published", c3)
	stdout, stderr = runExport(t)
	if stdout != "" || !strings.Contains(stderr, "pass a commit or a range") {
		t.Errorf("up to date: stdout %q, stderr %q", stdout, stderr)
	}
}

func TestContextExportOutputFileIsDeterministic(t *testing.T) {
	dir := testutil.InitRepo(t)
	c := testutil.CommitFile(t, dir, "a.go", "package a\n", "one")
	addAgitNote(t, dir, c, traceNoteJSON(t, "ctx_sha256:one", "codex", "One", []string{"a.go"}))

	first, _ := runExport(t, "HEAD")
	second, _ := runExport(t, "HEAD")
	out := filepath.Join(t.TempDir(), "trace.jsonl")
	fileStdout, stderr := runExport(t, "-o", out, "HEAD")
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if first != second || string(raw) != first {
		t.Errorf("exports of the same context must be byte-identical:\n%s\n%s\n%s", first, second, raw)
	}
	if fileStdout != "" || !strings.Contains(stderr, "to "+out) {
		t.Errorf("--output: stdout %q, stderr %q", fileStdout, stderr)
	}

	rec := traceRecords(t, first)[0]
	if rec.ID[14] != '5' {
		t.Errorf("id %s is not a UUIDv5", rec.ID)
	}
	commitTime := strings.TrimSpace(testutil.RunGit(t, dir, "log", "-1", "--format=%cI"))
	if rec.Timestamp == "" || !strings.HasSuffix(rec.Timestamp, "Z") || commitTime == "" {
		t.Errorf("timestamp %q should be the commit time (%s) in UTC", rec.Timestamp, commitTime)
	}

	// A changed note is a different record.
	addAgitNote(t, dir, c, traceNoteJSON(t, "ctx_sha256:one", "codex", "One, revised", []string{"a.go"}))
	revised, _ := runExport(t, "HEAD")
	if traceRecords(t, revised)[0].ID == rec.ID {
		t.Error("a changed note must get a new record ID")
	}
}

func TestContextExportSkipsMergesAndUnreadableNotes(t *testing.T) {
	dir := testutil.InitRepo(t)
	base := testutil.CommitFile(t, dir, "base.go", "package x\n", "base")
	mainBranch := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "--abbrev-ref", "HEAD"))
	testutil.RunGit(t, dir, "checkout", "-q", "-b", "side")
	side := testutil.CommitFile(t, dir, "side.go", "package x\n", "side")
	addAgitNote(t, dir, side, `this is not json`)
	testutil.RunGit(t, dir, "checkout", "-q", mainBranch)
	testutil.CommitFile(t, dir, "main.go", "package x\n", "main")
	testutil.RunGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge side", "side")
	merge := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))
	addAgitNote(t, dir, merge, traceNoteJSON(t, "ctx_sha256:merge", "codex", "Merge", []string{"side.go"}))

	stdout, stderr := runExport(t, base+"..HEAD")
	if stdout != "" {
		t.Errorf("merge and unreadable notes must not export records, got:\n%s", stdout)
	}
	for _, want := range []string{"skipping " + shortSHA(side) + ": unreadable AGIT note", "1 merge commit with context skipped", "1 unreadable", "(3 commits scanned"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
}

func TestParseExportArgs(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		want    exportOptions
		wantErr string
	}{
		{args: nil, want: exportOptions{}},
		{args: []string{"main..HEAD"}, want: exportOptions{rangeSpec: "main..HEAD"}},
		{args: []string{"HEAD", "--output", "t.jsonl"}, want: exportOptions{rangeSpec: "HEAD", output: "t.jsonl"}},
		{args: []string{"-o", "t.jsonl", "--format", "agent-trace"}, want: exportOptions{output: "t.jsonl"}},
		{args: []string{"--output=t.jsonl", "--format=agent-trace", "HEAD~1"}, want: exportOptions{rangeSpec: "HEAD~1", output: "t.jsonl"}},
		{args: []string{"--format", "spdx"}, wantErr: "unsupported format"},
		{args: []string{"--output"}, wantErr: "--output requires a value"},
		{args: []string{"--output="}, wantErr: "--output requires a value"},
		{args: []string{"--json"}, wantErr: "unknown flag"},
		{args: []string{"a..b", "c..d"}, wantErr: "unexpected argument"},
	} {
		got, err := parseExportArgs(tc.args)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("parseExportArgs(%q) error = %v, want %q", tc.args, err, tc.wantErr)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("parseExportArgs(%q) = %+v, %v; want %+v", tc.args, got, err, tc.want)
		}
	}
}

func TestContextExportRejectsBadRevisions(t *testing.T) {
	dir := testutil.InitRepo(t)
	opts := exportOptions{}
	var stdout, stderr bytes.Buffer
	if err := exportAgentTrace(opts, &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "no commits yet") {
		t.Errorf("empty repo: err = %v", err)
	}
	testutil.CommitFile(t, dir, "a.go", "package a\n", "one")
	for _, spec := range []string{"nope", "nope..HEAD", "HEAD...HEAD", "--all"} {
		if err := exportAgentTrace(exportOptions{rangeSpec: spec}, &stdout, &stderr); err == nil {
			t.Errorf("range %q: want an error", spec)
		}
	}
}

func TestDeclaredFileMatching(t *testing.T) {
	top := filepath.ToSlash(filepath.Join(t.TempDir(), "repo"))
	norm := func(p string) string { return normalizeDeclaredPath(p, top) }
	for in, want := range map[string]string{
		"src/a.go":           "src/a.go",
		"./src/a.go":         "src/a.go",
		`src\a.go`:           "src/a.go",
		" src/dir/ ":         "src/dir",
		top + "/src/a.go":    "src/a.go",
		top + "/../other.go": "",
		".":                  "",
		"../x.go":            "",
		"":                   "",
	} {
		if got := norm(in); got != want {
			t.Errorf("normalizeDeclaredPath(%q) = %q, want %q", in, got, want)
		}
	}

	declared := []string{"src/a.go", "docs", "internal/*.go"}
	for file, want := range map[string]bool{
		"src/a.go":          true,
		"src/a.go.bak":      false,
		"src/ab.go":         false,
		"docs/guide.md":     true,
		"docs2/guide.md":    false,
		"internal/x.go":     true,
		"internal/sub/x.go": false,
	} {
		if got := matchesDeclaredFile(file, declared); got != want {
			t.Errorf("matchesDeclaredFile(%q) = %v, want %v", file, got, want)
		}
	}
}

func TestParseNewSideRanges(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/a.txt b/b.txt",
		"similarity index 60%",
		"rename from a.txt",
		"rename to b.txt",
		"index 0ddd0f3..904251a 100644",
		"--- a/a.txt",
		"+++ b/b.txt",
		"@@ -2 +2 @@ l1",
		"-l2",
		"+L2",
		"@@ -4,0 +5,3 @@ l4",
		"+++ an added line that looks like a header",
		"+diff --git is only a header at the start of a line",
		"+x",
		"@@ -9,2 +11,0 @@",
		"-gone",
		"-gone",
		"diff --git a/del.txt b/del.txt",
		"deleted file mode 100644",
		"--- a/del.txt",
		"+++ /dev/null",
		"@@ -1 +0,0 @@",
		"-del",
		"diff --git a/img.bin b/img.bin",
		"new file mode 100644",
		"Binary files /dev/null and b/img.bin differ",
		"diff --git a/sub b/sub",
		"index 1111111..2222222 160000",
		"--- a/sub",
		"+++ b/sub",
		"@@ -1 +1 @@",
		"-Subproject commit 1111111",
		"+Subproject commit 2222222",
		`diff --git "a/we\"ird\ttab path.txt" "b/we\"ird\ttab path.txt"`,
		"new file mode 100644",
		"--- /dev/null",
		"+++ \"b/we\\\"ird\\ttab path.txt\"\t",
		"@@ -0,0 +1,2 @@",
		"+a",
		"+b",
		"diff --git a/sp ace.txt b/sp ace.txt",
		"deleted file mode 100644",
		"--- a/sp ace.txt\t",
		"+++ /dev/null",
		"@@ -1,2 +0,0 @@",
		"-y",
		"-z",
		"diff --git a/sp ace.txt b/sp ace.txt",
		"new file mode 120000",
		"--- /dev/null",
		"+++ b/sp ace.txt\t",
		"@@ -0,0 +1 @@",
		"+b.txt",
		`\ No newline at end of file`,
		"diff --git \"a/\\303\\274.go\" \"b/\\303\\274.go\"",
		"new file mode 100644",
		"--- /dev/null",
		"+++ \"b/\\303\\274.go\"",
		"@@ -0,0 +1 @@",
		"+package u",
		"",
	}, "\n")

	got := map[string][]agentTraceRange{}
	var order []string
	for _, f := range parseNewSideRanges(diff) {
		got[f.path] = f.ranges
		order = append(order, f.path)
	}
	want := map[string][]agentTraceRange{
		"b.txt":                 {{2, 2}, {5, 7}},
		"we\"ird\ttab path.txt": {{1, 2}},
		"sp ace.txt":            {{1, 1}},
		"ü.go":                  {{1, 1}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ranges = %v, want %v", got, want)
	}
	if strings.Join(order, "|") != "b.txt|we\"ird\ttab path.txt|sp ace.txt|ü.go" {
		t.Errorf("files must keep diff order, got %q", order)
	}
}

// The validator must reject what the schema rejects, or a passing export
// test proves nothing.
func TestAgentTraceSchemaValidatorRejects(t *testing.T) {
	valid := `{"version":"0.1","id":"550e8400-e29b-41d4-a716-446655440000","timestamp":"2026-01-25T10:00:00Z",` +
		`"vcs":{"type":"git","revision":"a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0"},"tool":{"name":"agit","version":"dev"},` +
		`"files":[{"path":"src/app.ts","conversations":[{"contributor":{"type":"ai"},"ranges":[{"start_line":1,"end_line":50}]}]}],` +
		`"metadata":{"anything":{"goes":true}}}`
	if err := testutil.ValidateAgentTraceRecord([]byte(valid)); err != nil {
		t.Fatalf("a valid record failed: %v", err)
	}
	for name, edit := range map[string][2]string{
		// The spec's own examples write "0.1.0", which its schema rejects.
		"three-part version":   {`"version":"0.1"`, `"version":"0.1.0"`},
		"bad uuid":             {`"id":"550e8400-e29b-41d4-a716-446655440000"`, `"id":"not-a-uuid"`},
		"bad timestamp":        {`"timestamp":"2026-01-25T10:00:00Z"`, `"timestamp":"yesterday"`},
		"unknown vcs":          {`"type":"git"`, `"type":"cvs"`},
		"tool without version": {`"tool":{"name":"agit","version":"dev"}`, `"tool":{"name":"agit"}`},
		"unknown contributor":  {`"type":"ai"`, `"type":"bot"`},
		"line zero":            {`"start_line":1`, `"start_line":0`},
		"fractional line":      {`"end_line":50`, `"end_line":50.5`},
		"extra range field":    {`"end_line":50}`, `"end_line":50,"text":"x"}`},
		"extra file field":     {`"path":"src/app.ts"`, `"path":"src/app.ts","lines":3`},
		"extra top-level":      {`"metadata":`, `"agit":{},"metadata":`},
		"missing files":        {`"files":[{"path":"src/app.ts","conversations":[{"contributor":{"type":"ai"},"ranges":[{"start_line":1,"end_line":50}]}]}],`, ``},
		"missing ranges":       {`"ranges":[{"start_line":1,"end_line":50}]`, `"related":[]`},
	} {
		bad := strings.Replace(valid, edit[0], edit[1], 1)
		if bad == valid {
			t.Fatalf("%s: edit did not apply", name)
		}
		if err := testutil.ValidateAgentTraceRecord([]byte(bad)); err == nil {
			t.Errorf("%s: the validator accepted an invalid record:\n%s", name, bad)
		}
	}
}
