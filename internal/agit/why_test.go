package agit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

func whyNoteJSON(t *testing.T, contextID, intent string, decisions, risks []string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"contextID": contextID,
		"agentContext": map[string]any{
			"provider":      "claude",
			"intentSummary": intent,
			"decisions":     decisions,
			"risks":         risks,
			"nextSteps":     []string{"follow up on " + intent},
			"activeFiles":   []string{"f.go"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// whyCommit commits path at a fixed, increasing date so blame ordering by
// committer time is deterministic, and attaches a note when contextID is set.
func whyCommit(t *testing.T, dir string, day int, path, content, msg, contextID string) string {
	t.Helper()
	date := fmt.Sprintf("2026-01-%02dT12:00:00+0000", day)
	t.Setenv("GIT_AUTHOR_DATE", date)
	t.Setenv("GIT_COMMITTER_DATE", date)
	sha := testutil.CommitFile(t, dir, path, content, msg)
	if contextID != "" {
		addAgitNote(t, dir, sha, whyNoteJSON(t, contextID, msg, []string{"decision for " + msg}, []string{"risk for " + msg}))
	}
	return sha
}

func whyReport(t *testing.T, maxCommits int, specs ...string) *WhyReport {
	t.Helper()
	report, err := BuildWhyReport(specs, maxCommits)
	if err != nil {
		t.Fatalf("BuildWhyReport(%v) = %v", specs, err)
	}
	if report.SchemaVersion != "agit.why.v0" {
		t.Errorf("SchemaVersion = %q", report.SchemaVersion)
	}
	if len(report.Results) != len(specs) {
		t.Fatalf("len(Results) = %d, want %d", len(report.Results), len(specs))
	}
	return report
}

func whyContextIDs(r WhyResult) []string {
	ids := make([]string, 0, len(r.Commits))
	for _, c := range r.Commits {
		ids = append(ids, c.ContextID)
	}
	return ids
}

func assertWhyIDs(t *testing.T, r WhyResult, want ...string) {
	t.Helper()
	if r.Error != "" {
		t.Fatalf("%s: unexpected error %q", r.Query, r.Error)
	}
	got := whyContextIDs(r)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("%s: context IDs = %v, want %v", r.Query, got, want)
	}
}

func TestWhyWholeFileReturnsNotedCommitsNewestFirst(t *testing.T) {
	dir := testutil.InitRepo(t)

	whyCommit(t, dir, 1, "a.go", "v1\n", "create a", "ctx_sha256:a1")
	whyCommit(t, dir, 2, "b.go", "b\n", "unrelated b", "ctx_sha256:b1")
	whyCommit(t, dir, 3, "a.go", "v2\n", "tweak a without context", "")
	headSHA := whyCommit(t, dir, 4, "a.go", "v3\n", "rework a", "ctx_sha256:a3")

	r := whyReport(t, 10, "a.go").Results[0]
	assertWhyIDs(t, r, "ctx_sha256:a3", "ctx_sha256:a1")
	if r.Path != "a.go" || r.StartLine != 0 || r.EndLine != 0 {
		t.Errorf("path/range = %q %d-%d", r.Path, r.StartLine, r.EndLine)
	}
	if r.CommitsScanned != 3 || r.CommitsWithNotes != 2 || r.ScanTruncated || r.ScanLimit != whyScanLimit {
		t.Errorf("scan stats = scanned %d, noted %d, truncated %v, limit %d; want 3, 2, false, %d",
			r.CommitsScanned, r.CommitsWithNotes, r.ScanTruncated, r.ScanLimit, whyScanLimit)
	}

	c := r.Commits[0]
	if c.Commit != headSHA || c.Short == "" || !strings.HasPrefix(headSHA, c.Short) {
		t.Errorf("commit = %q short %q, want %q", c.Commit, c.Short, headSHA)
	}
	if c.Date != "2026-01-04" || c.Subject != "rework a" {
		t.Errorf("date/subject = %q %q", c.Date, c.Subject)
	}
	if c.Provider != "claude" || c.Intent != "rework a" {
		t.Errorf("provider/intent = %q %q", c.Provider, c.Intent)
	}
	if len(c.Decisions) != 1 || c.Decisions[0] != "decision for rework a" ||
		len(c.Risks) != 1 || c.Risks[0] != "risk for rework a" ||
		len(c.NextSteps) != 1 || len(c.ActiveFiles) != 1 || c.ActiveFiles[0] != "f.go" {
		t.Errorf("context fields incomplete: %+v", c)
	}
}

func TestWhyLineRangeUsesBlame(t *testing.T) {
	dir := testutil.InitRepo(t)

	whyCommit(t, dir, 1, "f.go", "l1\nl2\nl3\nl4\nl5\n", "create f", "ctx_sha256:create")
	whyCommit(t, dir, 2, "f.go", "l1\nl2\nl3\nl4\nL5 changed\n", "change line 5", "ctx_sha256:line5")
	whyCommit(t, dir, 3, "f.go", "l1\nl2\nL3 changed\nl4\nL5 changed\n", "change line 3 without context", "")
	whyCommit(t, dir, 4, "other.go", "x\n", "touch other file", "ctx_sha256:other")

	report := whyReport(t, 10, "f.go:1-2", "f.go:5", "f.go:1-5", "f.go:3")

	assertWhyIDs(t, report.Results[0], "ctx_sha256:create")
	if r := report.Results[0]; r.StartLine != 1 || r.EndLine != 2 || r.CommitsScanned != 1 {
		t.Errorf("f.go:1-2 range/scan = %d-%d scanned %d", r.StartLine, r.EndLine, r.CommitsScanned)
	}

	assertWhyIDs(t, report.Results[1], "ctx_sha256:line5")
	if r := report.Results[1]; r.StartLine != 5 || r.EndLine != 5 {
		t.Errorf("f.go:5 range = %d-%d, want 5-5", r.StartLine, r.EndLine)
	}

	// Newest first; the note-less line-3 commit is scanned but skipped, and
	// the later commit to other.go never shows up.
	all := report.Results[2]
	assertWhyIDs(t, all, "ctx_sha256:line5", "ctx_sha256:create")
	if all.CommitsScanned != 3 || all.CommitsWithNotes != 2 {
		t.Errorf("f.go:1-5 scanned %d noted %d, want 3 and 2", all.CommitsScanned, all.CommitsWithNotes)
	}

	none := report.Results[3]
	assertWhyIDs(t, none)
	if none.CommitsScanned != 1 || none.CommitsWithNotes != 0 {
		t.Errorf("f.go:3 scanned %d noted %d, want 1 and 0", none.CommitsScanned, none.CommitsWithNotes)
	}
}

func TestWhyLineRangeSkipsUncommittedLines(t *testing.T) {
	dir := testutil.InitRepo(t)

	whyCommit(t, dir, 1, "f.go", "l1\nl2\n", "create f", "ctx_sha256:create")
	// Uncommitted edit: blame reports the all-zero SHA for line 1.
	testutil.WriteFile(t, filepath.Join(dir, "f.go"), "edited\nl2\n")

	report := whyReport(t, 10, "f.go:1", "f.go:1-2")
	assertWhyIDs(t, report.Results[0])
	if report.Results[0].CommitsScanned != 0 {
		t.Errorf("uncommitted line scanned %d commits, want 0", report.Results[0].CommitsScanned)
	}
	assertWhyIDs(t, report.Results[1], "ctx_sha256:create")
}

func TestWhyLegacyNoteFallsBackToLogicStateIntent(t *testing.T) {
	dir := testutil.InitRepo(t)

	sha := testutil.CommitFile(t, dir, "a.go", "a\n", "legacy commit")
	addAgitNote(t, dir, sha, `{"contextID":"ctx_sha256:legacy","logicState":{"schemaVersion":"agit.logic-delta.v0","kind":"logic_delta","agentThinking":{"intentSummary":"legacy intent"},"codeReality":{"activeFiles":["a.go"]}}}`)

	r := whyReport(t, 10, "a.go").Results[0]
	assertWhyIDs(t, r, "ctx_sha256:legacy")
	c := r.Commits[0]
	if c.Intent != "legacy intent" || c.Provider != "" || len(c.ActiveFiles) != 1 || c.ActiveFiles[0] != "a.go" {
		t.Errorf("legacy fallback = %+v", c)
	}
}

func TestWhyMaxCommits(t *testing.T) {
	dir := testutil.InitRepo(t)

	for day := 1; day <= 4; day++ {
		whyCommit(t, dir, day, "a.go", fmt.Sprintf("v%d\n", day), fmt.Sprintf("edit %d", day), fmt.Sprintf("ctx_sha256:e%d", day))
	}

	r := whyReport(t, 2, "a.go").Results[0]
	assertWhyIDs(t, r, "ctx_sha256:e4", "ctx_sha256:e3")
	if r.CommitsWithNotes != 4 {
		t.Errorf("CommitsWithNotes = %d, want 4 (all noted commits counted, 2 shown)", r.CommitsWithNotes)
	}

	if got := whyReport(t, 1000, "a.go"); got.MaxCommits != maxWhyCount || len(got.Results[0].Commits) != 4 {
		t.Errorf("maxCommits 1000: MaxCommits %d, %d commits; want cap %d and 4", got.MaxCommits, len(got.Results[0].Commits), maxWhyCount)
	}
	for _, n := range []int{0, -1} {
		if _, err := BuildWhyReport([]string{"a.go"}, n); err == nil {
			t.Errorf("maxCommits %d: want error", n)
		}
	}

	out := captureTestOutput(t, func() {
		if err := Why([]string{"-n", "1", "a.go"}); err != nil {
			t.Errorf("Why -n 1 = %v", err)
		}
	})
	if !strings.Contains(out, "showing 1 of 4 commits with AGIT context") || strings.Contains(out, "edit 3") {
		t.Errorf("-n 1 output:\n%s", out)
	}
}

func TestWhyFollowsRenamesAndDeletedFiles(t *testing.T) {
	dir := testutil.InitRepo(t)

	whyCommit(t, dir, 1, "old.go", "package old\n\nfunc A() {}\n", "create old", "ctx_sha256:old")
	testutil.RunGit(t, dir, "mv", "old.go", "new.go")
	testutil.RunGit(t, dir, "commit", "-qm", "rename to new")
	whyCommit(t, dir, 3, "gone.go", "bye\n", "create gone", "ctx_sha256:gone")
	testutil.RunGit(t, dir, "rm", "-q", "gone.go")
	testutil.RunGit(t, dir, "commit", "-qm", "delete gone")

	report := whyReport(t, 10, "new.go", "new.go:3", "gone.go")
	assertWhyIDs(t, report.Results[0], "ctx_sha256:old")
	if report.Results[0].CommitsScanned != 2 {
		t.Errorf("new.go scanned %d commits, want 2 (rename followed)", report.Results[0].CommitsScanned)
	}
	assertWhyIDs(t, report.Results[1], "ctx_sha256:old")
	assertWhyIDs(t, report.Results[2], "ctx_sha256:gone")
}

func TestWhyPathResolution(t *testing.T) {
	dir := testutil.InitRepo(t)

	whyCommit(t, dir, 1, "sub/a.go", "a\n", "create sub a", "ctx_sha256:sub")
	whyCommit(t, dir, 2, "top.go", "t\n", "create top", "ctx_sha256:top")

	report := whyReport(t, 10,
		`sub\a.go`,
		filepath.Join(dir, "sub", "a.go"),
		filepath.Join(dir, "sub", "a.go")+":1",
		"sub",
		".",
	)
	for i, wantPath := range []string{"sub/a.go", "sub/a.go", "sub/a.go", "sub", "."} {
		if report.Results[i].Path != wantPath {
			t.Errorf("result %d (%s): Path = %q, want %q", i, report.Results[i].Query, report.Results[i].Path, wantPath)
		}
	}
	assertWhyIDs(t, report.Results[0], "ctx_sha256:sub")
	assertWhyIDs(t, report.Results[1], "ctx_sha256:sub")
	assertWhyIDs(t, report.Results[2], "ctx_sha256:sub")
	assertWhyIDs(t, report.Results[3], "ctx_sha256:sub")
	assertWhyIDs(t, report.Results[4], "ctx_sha256:top", "ctx_sha256:sub")

	// Relative paths resolve against the working directory.
	if err := os.Chdir(filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}
	report = whyReport(t, 10, "a.go", "../top.go")
	if report.Results[0].Path != "sub/a.go" || report.Results[1].Path != "top.go" {
		t.Errorf("from sub/: paths = %q, %q", report.Results[0].Path, report.Results[1].Path)
	}
	assertWhyIDs(t, report.Results[0], "ctx_sha256:sub")
	assertWhyIDs(t, report.Results[1], "ctx_sha256:top")
}

func TestWhyPathErrors(t *testing.T) {
	dir := testutil.InitRepo(t)
	whyCommit(t, dir, 1, "sub/a.go", "a\n", "create sub a", "ctx_sha256:sub")
	outside := t.TempDir()

	cases := []struct {
		spec string
		want string
	}{
		{"nope.go", "no such path"},
		{"nope.go:3", "no such file"},
		{"../escape.go", "outside the repository"},
		{filepath.Join(outside, "x.go"), "outside the repository"},
		{"sub:1-2", "is a directory"},
		{"sub/a.go:0", "invalid line range"},
		{"sub/a.go:5-2", "invalid line range"},
		{"sub/a.go:1-", "invalid line range"},
		{"sub/a.go:9", "sub/a.go:9-9"},
		{":5", "missing path"},
	}
	specs := make([]string, 0, len(cases))
	for _, c := range cases {
		specs = append(specs, c.spec)
	}
	report := whyReport(t, 10, specs...)
	for i, c := range cases {
		r := report.Results[i]
		if r.Error == "" || !strings.Contains(r.Error, c.want) {
			t.Errorf("%q: Error = %q, want it to contain %q", c.spec, r.Error, c.want)
		}
		if r.Commits == nil || len(r.Commits) != 0 {
			t.Errorf("%q: Commits = %v, want empty non-nil slice", c.spec, r.Commits)
		}
	}

	// The CLI surfaces path errors as a non-nil error (exit 1).
	_ = captureTestOutput(t, func() {
		if err := Why([]string{"nope.go"}); err == nil || !strings.Contains(err.Error(), "no such path") {
			t.Errorf("Why(nope.go) = %v, want a no-such-path error", err)
		}
	})
}

func TestParseWhySpec(t *testing.T) {
	cases := []struct {
		spec       string
		path       string
		start, end int
	}{
		{"a.go", "a.go", 0, 0},
		{"a.go:7", "a.go", 7, 7},
		{"a.go:10-40", "a.go", 10, 40},
		{`C:\repo\a.go`, `C:\repo\a.go`, 0, 0},
		{`C:\repo\a.go:3-4`, `C:\repo\a.go`, 3, 4},
		{"weird:name.go", "weird:name.go", 0, 0},
	}
	for _, c := range cases {
		p, start, end, err := parseWhySpec(c.spec)
		if err != nil || p != c.path || start != c.start || end != c.end {
			t.Errorf("parseWhySpec(%q) = %q %d %d %v; want %q %d %d", c.spec, p, start, end, err, c.path, c.start, c.end)
		}
	}
	for _, bad := range []string{"", "  ", "a.go:0", "a.go:4-3", "a.go:-3", "a.go:1-2-3", ":4"} {
		if _, _, _, err := parseWhySpec(bad); err == nil {
			t.Errorf("parseWhySpec(%q): want error", bad)
		}
	}
}

func TestParseWhyArgs(t *testing.T) {
	opts, err := parseWhyArgs([]string{"-n", "3", "--json", "a.go", "b.go:1-2", "--", "-dash.go"})
	if err != nil {
		t.Fatalf("parseWhyArgs = %v", err)
	}
	if opts.maxCommits != 3 || !opts.asJSON || strings.Join(opts.specs, ",") != "a.go,b.go:1-2,-dash.go" {
		t.Errorf("opts = %+v", opts)
	}
	if opts, err := parseWhyArgs([]string{"--max-count=7", "a.go"}); err != nil || opts.maxCommits != 7 {
		t.Errorf("--max-count=7: %+v %v", opts, err)
	}
	for _, bad := range [][]string{{}, {"--json"}, {"-n"}, {"-n", "0", "a.go"}, {"-n", "x", "a.go"}, {"--bogus", "a.go"}} {
		if _, err := parseWhyArgs(bad); err == nil {
			t.Errorf("parseWhyArgs(%q): want error", bad)
		}
	}
}

func TestWhyJSONSchema(t *testing.T) {
	dir := testutil.InitRepo(t)
	whyCommit(t, dir, 1, "a.go", "a\n", "create a", "ctx_sha256:json")

	out := captureTestOutput(t, func() {
		if err := Why([]string{"--json", "a.go:1"}); err != nil {
			t.Errorf("Why --json = %v", err)
		}
	})

	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("--json output is not JSON: %v\n%s", err, out)
	}
	if doc["schemaVersion"] != "agit.why.v0" || doc["maxCommits"] != float64(defaultWhyCount) {
		t.Errorf("envelope = %v", doc)
	}
	results, _ := doc["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("results = %v", doc["results"])
	}
	result := results[0].(map[string]any)
	for _, key := range []string{"query", "path", "startLine", "endLine", "commitsScanned", "commitsWithNotes", "scanLimit", "scanTruncated", "commits"} {
		if _, ok := result[key]; !ok {
			t.Errorf("result missing %q: %v", key, result)
		}
	}
	commits, _ := result["commits"].([]any)
	if len(commits) != 1 {
		t.Fatalf("commits = %v", result["commits"])
	}
	commit := commits[0].(map[string]any)
	for _, key := range []string{"commit", "short", "date", "subject", "contextID", "provider", "intent", "decisions", "risks", "nextSteps", "activeFiles"} {
		if _, ok := commit[key]; !ok {
			t.Errorf("commit missing %q: %v", key, commit)
		}
	}
}

func TestWhyHumanOutput(t *testing.T) {
	dir := testutil.InitRepo(t)
	whyCommit(t, dir, 1, "a.go", "a\n", "create a", "ctx_sha256:0123456789abcdef0123")
	whyCommit(t, dir, 2, "plain.go", "p\n", "plain commit", "")

	out := captureTestOutput(t, func() {
		if err := Why([]string{"a.go", "plain.go"}); err != nil {
			t.Errorf("Why = %v", err)
		}
	})

	for _, want := range []string{
		"a.go (1 commit with AGIT context, checked 1 commit)",
		"create a",
		"provider:  claude",
		"intent:    create a",
		"decisions: decision for create a",
		"risks:     risk for create a",
		"context:   ctx_sha256:0123456789ab...",
		"no AGIT context recorded for plain.go (checked 1 commit)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestWhyEmptyAndUnbornRepos(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.WriteFile(t, filepath.Join(dir, "new.go"), "x\n")

	report := whyReport(t, 10, "new.go", "new.go:1")
	for _, r := range report.Results {
		assertWhyIDs(t, r)
		if r.CommitsScanned != 0 {
			t.Errorf("%s: scanned %d in unborn repo", r.Query, r.CommitsScanned)
		}
	}
	if r := whyReport(t, 10, "missing.go").Results[0]; !strings.Contains(r.Error, "no such path") {
		t.Errorf("missing path in unborn repo: Error = %q", r.Error)
	}

	// With history present, a file not yet in HEAD (untracked or only
	// staged) has no context yet rather than being an error.
	whyCommit(t, dir, 1, "a.go", "a\n", "create a", "ctx_sha256:a")
	testutil.StageFile(t, dir, "staged.go", "s\n")
	report = whyReport(t, 10, "new.go", "new.go:1", "staged.go:1")
	for _, r := range report.Results {
		assertWhyIDs(t, r)
	}
}

func TestWhyOutsideRepo(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	oldwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(oldwd); err != nil {
			t.Fatal(err)
		}
	}()

	if _, err := BuildWhyReport([]string{"a.go"}, 10); err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Errorf("BuildWhyReport outside repo = %v, want not-a-git-repository error", err)
	}
}

func whyMCPText(t *testing.T, resp mcpWireResponse) string {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("want result, got error %+v", resp.Error)
	}
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil || len(result.Content) != 1 {
		t.Fatalf("bad result %s: %v", resp.Result, err)
	}
	return result.Content[0].Text
}

func TestMCPGetContextForFiles(t *testing.T) {
	dir := testutil.InitRepo(t)
	whyCommit(t, dir, 1, "a.go", "l1\nl2\n", "create a", "ctx_sha256:mcpa")
	whyCommit(t, dir, 2, "a.go", "l1\nL2\n", "edit a line 2", "ctx_sha256:mcpb")

	responses := runMCPExchange(t,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_context_for_files","arguments":{"paths":["a.go","a.go:1","nope.go"],"maxCommits":5}}}`+"\n"+
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`+"\n",
	)
	if len(responses) != 2 {
		t.Fatalf("want 2 responses, got %d", len(responses))
	}

	var report WhyReport
	if err := json.Unmarshal([]byte(whyMCPText(t, responses[0])), &report); err != nil {
		t.Fatalf("tool text is not a why report: %v", err)
	}
	if report.SchemaVersion != "agit.why.v0" || report.MaxCommits != 5 || len(report.Results) != 3 {
		t.Fatalf("report = %+v", report)
	}
	assertWhyIDs(t, report.Results[0], "ctx_sha256:mcpb", "ctx_sha256:mcpa")
	assertWhyIDs(t, report.Results[1], "ctx_sha256:mcpa")
	if !strings.Contains(report.Results[2].Error, "no such path") {
		t.Errorf("nope.go: Error = %q, want per-path error", report.Results[2].Error)
	}

	var list struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(responses[1].Result, &list); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range list.Tools {
		if tool.Name == "get_context_for_files" {
			found = true
			if !strings.Contains(tool.Description, "BEFORE modifying files") {
				t.Errorf("description should tell agents to call it before editing: %q", tool.Description)
			}
			if req, _ := tool.InputSchema["required"].([]any); len(req) != 1 || req[0] != "paths" {
				t.Errorf("inputSchema.required = %v, want [paths]", tool.InputSchema["required"])
			}
		}
	}
	if !found || len(list.Tools) < 6 {
		t.Errorf("tools/list missing get_context_for_files or existing tools: %+v", list.Tools)
	}
}

func TestMCPGetContextForFilesBadArgs(t *testing.T) {
	dir := testutil.InitRepo(t)
	whyCommit(t, dir, 1, "a.go", "a\n", "create a", "ctx_sha256:bad")

	tooMany := make([]string, maxWhyPaths+1)
	for i := range tooMany {
		tooMany[i] = `"a.go"`
	}
	const toolError = 1
	call := func(id int, args string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"get_context_for_files","arguments":%s}}`+"\n", id, args)
	}
	cases := []struct {
		args string
		code int // 0 means success, toolError an isError tool result
	}{
		{`{}`, -32602},
		{`{"paths":"a.go"}`, -32602},
		{`{"paths":[]}`, -32602},
		{`{"paths":[1]}`, -32602},
		{`{"paths":[""]}`, -32602},
		{`{"paths":["a.go"],"maxCommits":"ten"}`, -32602},
		{`{"paths":[` + strings.Join(tooMany, ",") + `]}`, -32602},
		{`{"paths":["a.go"],"maxCommits":0}`, toolError},
		{`{"paths":["a.go"],"maxCommits":-3}`, toolError},
		{`{"paths":["a.go"],"maxCommits":1000000}`, 0},
		{`{"paths":["a.go"],"maxCommits":null}`, 0},
	}

	input := ""
	for i, c := range cases {
		input += call(i+1, c.args)
	}
	responses := runMCPExchange(t, input)
	if len(responses) != len(cases) {
		t.Fatalf("want %d responses, got %d", len(cases), len(responses))
	}
	for i, c := range cases {
		resp := responses[i]
		if c.code == 0 {
			if resp.Error != nil {
				t.Errorf("%s: want result, got error %+v", c.args, resp.Error)
			}
			continue
		}
		if c.code == toolError {
			if text := mcpToolErrorText(t, resp); !strings.Contains(text, "max commits") {
				t.Errorf("%s: tool error should explain maxCommits, got %q", c.args, text)
			}
			continue
		}
		if code := mcpErrorCode(t, resp); code != c.code {
			t.Errorf("%s: want code %d, got %d (%s)", c.args, c.code, code, resp.Error.Message)
		}
	}
}
