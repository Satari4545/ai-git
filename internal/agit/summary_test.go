package agit

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

const summarySecret = "sk-abcdefghijklmnopqrstuvwxyz123456"

// setupSummaryRepo extends the PR repo with a commit whose note was never
// pushed (trailer only) and a context whose text needs redaction/escaping.
func setupSummaryRepo(t *testing.T) (prRepo, string) {
	t.Helper()
	p := setupPRRepo(t)
	testutil.RunGit(t, p.dir, "commit", "-q", "--allow-empty", "-m", "unpushed work", "-m", "Agit-Context-ID: ctx_sha256:unpushed")
	head := testutil.CommitFile(t, p.dir, "d.go", "package x // d", "harden | escape")
	addAgitNote(t, p.dir, head, carryTestNote(t, "ctx_sha256:c5", "rotate key "+summarySecret,
		"2026-01-05T00:00:00Z", []string{"ask @alice before <!-- agit-context --> merge"}, []string{"token=hunter2secret"}, []string{"deploy | verify"}))
	return p, head
}

func TestContextSummaryJSONShape(t *testing.T) {
	p, head := setupSummaryRepo(t)

	out, err := captureStdoutConcurrent(t, func() error {
		return ContextSummary([]string{p.base + ".." + head, "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var s PRContextSummary
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatalf("summary --json is not valid JSON: %v\n%s", err, out)
	}
	if s.SchemaVersion != "agit.pr-context-summary.v0" || s.Base != p.base || s.Head != head {
		t.Errorf("header = %+v", s)
	}
	if s.Commits != 5 || s.WithContext != 3 || s.MissingNotes != 1 || s.WithoutContext != 1 {
		t.Errorf("counts = commits %d, with %d, missing %d, without %d; want 5/3/1/1", s.Commits, s.WithContext, s.MissingNotes, s.WithoutContext)
	}
	var statuses []string
	for _, e := range s.Entries {
		statuses = append(statuses, e.Status)
	}
	if got := strings.Join(statuses, ","); got != "context,no-context,context,missing-note,context" {
		t.Errorf("entry statuses (oldest first) = %s", got)
	}
	if s.Entries[3].ContextID != "ctx_sha256:unpushed" {
		t.Errorf("missing-note entry should name its trailer context ID: %+v", s.Entries[3])
	}
	if len(s.Intents) != 3 || len(s.Decisions) != 3 || len(s.Providers) != 1 {
		t.Errorf("aggregates: intents %v, decisions %v, providers %v", s.Intents, s.Decisions, s.Providers)
	}
	if strings.Join(s.NextSteps, ";") != "deploy | verify" {
		t.Errorf("NextSteps = %v, want only the latest context's", s.NextSteps)
	}
	if strings.Contains(out, summarySecret) || strings.Contains(out, "hunter2secret") {
		t.Errorf("secrets leaked into summary JSON:\n%s", out)
	}
	if !strings.Contains(out, redactToken) {
		t.Error("expected redaction marker in summary JSON")
	}
}

func TestContextSummaryMarkdown(t *testing.T) {
	p, head := setupSummaryRepo(t)
	s, err := BuildPRContextSummary(p.base + ".." + head)
	if err != nil {
		t.Fatal(err)
	}
	md := s.Markdown()

	if !strings.HasPrefix(md, summaryMarker+"\n") {
		t.Fatalf("markdown must start with the marker:\n%s", md)
	}
	if strings.Count(md, summaryMarker) != 1 {
		t.Errorf("agent text must not be able to forge the marker:\n%s", md)
	}
	for _, want := range []string{
		"**3 of 5 commits** in this PR carry agent context (codex)",
		"[!WARNING]",
		"`agit push`",
		"1 commit has no agent context.",
		"**Decisions**",
		"**Next steps**",
		"<summary>Per-commit context (5 commits)</summary>",
		"| `" + shortSHA(p.c1),
		"_note not pushed_",
		"harden \\| escape",
		"@&#8203;alice",
		redactToken,
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}
	for _, leak := range []string{summarySecret, "hunter2secret", "@alice", "<!-- agit-context --> merge"} {
		if strings.Contains(md, leak) {
			t.Errorf("markdown contains %q:\n%s", leak, md)
		}
	}
}

func TestContextSummaryEmptyRange(t *testing.T) {
	dir := testutil.InitRepo(t)
	head := testutil.CommitFile(t, dir, "a.go", "package x", "base")
	s, err := BuildPRContextSummary(head + ".." + head)
	if err != nil {
		t.Fatal(err)
	}
	if s.Commits != 0 || len(s.Entries) != 0 {
		t.Errorf("empty range summary = %+v", s)
	}
	if md := s.Markdown(); !strings.HasPrefix(md, summaryMarker) || !strings.Contains(md, "no commits") {
		t.Errorf("unexpected markdown for empty range:\n%s", md)
	}
}

func TestContextSummaryNoContextAnywhere(t *testing.T) {
	dir := testutil.InitRepo(t)
	base := testutil.CommitFile(t, dir, "a.go", "package x", "base")
	head := testutil.CommitFile(t, dir, "b.go", "package x // b", "plain commit")
	s, err := BuildPRContextSummary(base + ".." + head)
	if err != nil {
		t.Fatal(err)
	}
	if md := s.Markdown(); !strings.Contains(md, "None of the 1 commit in this PR carry ai-git context.") {
		t.Errorf("unexpected markdown:\n%s", md)
	}
}

func TestContextSummaryMarkdownSizeCapped(t *testing.T) {
	s := &PRContextSummary{Commits: maxRangeCommits, WithContext: maxRangeCommits}
	huge := strings.Repeat("@", maxSummaryItemRunes)
	for i := 0; i < maxRangeCommits; i++ {
		s.Entries = append(s.Entries, PRContextSummaryRow{Short: "abc1234", Subject: huge, Intent: huge, Provider: huge, Status: statusContext})
		s.Decisions = append(s.Decisions, huge+string(rune('a'+i%26)))
	}
	md := s.Markdown()
	if len(md) > maxSummaryMarkdownBytes {
		t.Errorf("markdown is %d bytes, cap is %d", len(md), maxSummaryMarkdownBytes)
	}
	if !strings.HasPrefix(md, summaryMarker) || !strings.Contains(md, "more") {
		t.Errorf("capped markdown should keep the marker and say what was dropped")
	}

	capped := s.capped()
	if !capped.Truncated || len(capped.Entries) != maxSummaryJSONEntries || len(capped.Decisions) != maxSummaryListItems {
		t.Errorf("JSON caps not applied: truncated=%v entries=%d decisions=%d", capped.Truncated, len(capped.Entries), len(capped.Decisions))
	}
}

func TestParseSummaryArgs(t *testing.T) {
	if r, asJSON, err := parseSummaryArgs([]string{"a..b", "--json"}); err != nil || r != "a..b" || !asJSON {
		t.Errorf("parseSummaryArgs json = %q %v %v", r, asJSON, err)
	}
	if _, asJSON, err := parseSummaryArgs([]string{"--markdown", "a..b"}); err != nil || asJSON {
		t.Errorf("parseSummaryArgs markdown = %v %v", asJSON, err)
	}
	for _, args := range [][]string{nil, {"--json"}, {"a..b", "c..d"}, {"a..b", "--html"}} {
		if _, _, err := parseSummaryArgs(args); err == nil {
			t.Errorf("parseSummaryArgs(%v): want error", args)
		}
	}
}
