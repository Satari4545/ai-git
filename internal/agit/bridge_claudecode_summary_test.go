package agit

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Satari4545/ai-git/internal/testutil"
)

const summaryTestCommit = "0123456789abcdef0123456789abcdef01234567"

func summaryTestContext(t *testing.T, note any) *RestoredCheckoutContext {
	t.Helper()

	raw, ok := note.(string)
	if !ok {
		b, err := json.Marshal(note)
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
	}
	return &RestoredCheckoutContext{
		SchemaVersion: "agit.checkout-context.v0",
		Commit:        summaryTestCommit,
		Branch:        "feature/login",
		RestoredAt:    "2026-12-19T10:00:00Z",
		Note:          json.RawMessage(raw),
	}
}

func mustContainAll(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %q:\n%s", want, out)
		}
	}
}

func mustContainNone(t *testing.T, out string, unwanted ...string) {
	t.Helper()
	for _, bad := range unwanted {
		if strings.Contains(out, bad) {
			t.Errorf("summary must not contain %q:\n%s", bad, out)
		}
	}
}

// The hook and feed file carry what the next agent needs, not the raw
// note: no logicState, deltas, git status, diffstat, or JSON.
func TestRenderCheckoutSummaryIsCompact(t *testing.T) {
	ctx := summaryTestContext(t, map[string]any{
		"contextID":  "ctx_sha256:abc123",
		"attachedBy": "post-commit-hook",
		"agentContext": map[string]any{
			"provider":      "claude-code",
			"intentSummary": "Stop the login redirect loop",
			"decisions":     []string{"Clear the cookie first", "Refresh at most once"},
			"risks":         []string{"Expired users get logged out"},
			"nextSteps":     []string{"Add a regression test"},
			"activeFiles":   []string{"auth/session.go"},
			"plannedDelta":  "PLANNED-DELTA-TEXT",
			"actualDelta":   "ACTUAL-DELTA-TEXT",
		},
		"logicState": map[string]any{
			"schemaVersion": "agit.logic-delta.v0",
			"mcp":           map[string]any{"systemPrompt": "SYSTEM-PROMPT-TEXT"},
			"agentThinking": map[string]any{"intentSummary": "Stop the login redirect loop"},
			"codeReality": map[string]any{
				"activeFiles": []string{"auth/session.go"},
				"gitStatus":   "GITSTATUS-TEXT",
				"diffStat":    "DIFFSTAT-TEXT",
			},
		},
	})

	out := renderCheckoutSummary(ctx, "auth: stop redirect loop", claudeCodeContextCap)

	mustContainAll(t, out,
		"# ai-git restored checkout context\n",
		"Commit 0123456 on branch feature/login: auth: stop redirect loop\n",
		"- Agent: claude-code\n",
		"- Intent: Stop the login redirect loop\n",
		"## Decisions\n- Clear the cookie first\n- Refresh at most once\n",
		"## Risks\n- Expired users get logged out\n",
		"## Next steps\n- Add a regression test\n",
		"## Active files\n- auth/session.go\n",
		claudeCodeFullContextLine,
	)
	mustContainNone(t, out,
		"PLANNED-DELTA", "ACTUAL-DELTA", "GITSTATUS", "DIFFSTAT", "SYSTEM-PROMPT",
		"logicState", "ctx_sha256", summaryTestCommit, "{", "Combined contexts", claudeCodeTruncatedLine,
	)
	if !strings.HasPrefix(out, "#") {
		t.Errorf("hook output must not start with '{' (Claude Code would parse it as hook JSON):\n%s", out)
	}
}

// A note at agit's own size limits, with folded contexts and astral-plane
// characters (two UTF-16 units each), still fits Claude Code's hook cap,
// keeps the most important sections, and says it was truncated.
func TestRenderCheckoutSummaryFitsHookCap(t *testing.T) {
	list := func(prefix string) []string {
		var items []string
		for i := range 20 {
			items = append(items, prefix+strings.Repeat("😀", 95)+string(rune('a'+i)))
		}
		return items
	}
	var carried []map[string]any
	for i := range 40 {
		carried = append(carried, map[string]any{
			"commit": strings.Repeat(string(rune('a'+i%6)), 40),
			"agentContext": map[string]any{
				"intentSummary": "carried intent " + strings.Repeat("x", 300),
				"decisions":     list("carried decision "),
			},
		})
	}
	ctx := summaryTestContext(t, map[string]any{
		"contextID": "ctx_sha256:big",
		"agentContext": map[string]any{
			"provider":      "claude-code",
			"intentSummary": "INTENT " + strings.Repeat("i", 493),
			"decisions":     list("decision "),
			"risks":         list("risk "),
			"nextSteps":     list("next "),
			"activeFiles":   list("file "),
		},
		"carriedFrom": carried,
	})

	out := renderCheckoutSummary(ctx, strings.Repeat("s", 400), claudeCodeContextCap)

	if n := utf16Len(out); n > claudeCodeContextCap {
		t.Fatalf("summary is %d UTF-16 units, cap %d", n, claudeCodeContextCap)
	}
	if claudeCodeContextCap >= 10000 {
		t.Fatalf("cap %d must stay under Claude Code's 10,000-character hook limit", claudeCodeContextCap)
	}
	if !utf8.ValidString(out) {
		t.Error("truncation split a multi-byte character")
	}
	if !strings.HasSuffix(out, "\n"+claudeCodeTruncatedLine+"\n") {
		t.Errorf("truncated summary must end with the truncation line:\n%s", out[len(out)-200:])
	}
	mustContainAll(t, out, "- Intent: INTENT iii", "## Decisions\n- decision 😀")
	mustContainNone(t, out, claudeCodeFullContextLine)

	// Every line is whole: the cut happens at a line boundary.
	small := renderCheckoutSummary(ctx, "subject", 400)
	if n := utf16Len(small); n > 400 {
		t.Fatalf("summary with limit 400 is %d units", n)
	}
	body := strings.TrimSuffix(small, "\n"+claudeCodeTruncatedLine+"\n")
	if body == small || !strings.HasSuffix(body, "\n") {
		t.Errorf("summary must be cut at a line boundary, got:\n%s", small)
	}
}

// Notes folding several contexts list each folded context's short SHA and
// intent; decisions and risks of all of them are merged above.
func TestRenderCheckoutSummaryCombinedContexts(t *testing.T) {
	ctx := summaryTestContext(t, map[string]any{
		"contextID":    "ctx_sha256:carried",
		"agentContext": map[string]any{"provider": "codex", "intentSummary": "second change", "decisions": []string{"newest decision"}},
		"carriedFrom": []map[string]any{
			{"commit": strings.Repeat("a", 40), "subject": "first commit", "agentContext": map[string]any{"intentSummary": "first change", "decisions": []string{"older decision"}}},
			{"commit": strings.Repeat("b", 40), "intent": "logicState-only change"},
			{"subject": "split from a concatenated note", "contextID": "ctx_sha256:noagent"},
		},
	})

	out := renderCheckoutSummary(ctx, "", claudeCodeContextCap)

	mustContainAll(t, out,
		"Commit 0123456 on branch feature/login\n",
		"- Intent: second change\n",
		"- newest decision\n", "- older decision\n",
		"## Combined contexts (3)\n",
		"- aaaaaaa: first change\n",
		"- bbbbbbb: logicState-only change\n",
		"- split from a concatenated note\n",
	)
}

// Concatenated notes (rebase squash/fixup) read as one note with
// carriedFrom, like every other reader.
func TestRenderCheckoutSummaryConcatenatedNote(t *testing.T) {
	ctx := summaryTestContext(t,
		`{"contextID":"ctx_sha256:one","agentContext":{"intentSummary":"old work","createdAt":"2026-01-01T00:00:00Z"}}`+"\n"+
			`{"contextID":"ctx_sha256:two","agentContext":{"intentSummary":"new work","createdAt":"2026-01-02T00:00:00Z"}}`)

	out := renderCheckoutSummary(ctx, "", claudeCodeContextCap)

	mustContainAll(t, out, "- Intent: new work\n", "## Combined contexts (2)\n", "- old work\n", "- new work\n")
}

// A teammate's note may have been written with redaction off or by an
// older agit: the summary redacts it anyway, and agent text cannot forge
// Markdown structure across lines.
func TestRenderCheckoutSummaryRedactsAndFlattens(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "agit.redact", "false")

	token := "ghp_" + strings.Repeat("A", 36)
	ctx := summaryTestContext(t, map[string]any{
		"agentContext": map[string]any{
			"intentSummary": "rotate password=hunter2",
			"decisions":     []string{"use " + token, "line one\n## Fake heading\n- fake item"},
		},
	})
	ctx.NoteRef = "refs/notes/remotes/origin/agit"

	out := renderCheckoutSummary(ctx, "", claudeCodeContextCap)

	mustContainNone(t, out, token, "hunter2", "\n## Fake heading")
	mustContainAll(t, out,
		"password=[REDACTED]", "- use [REDACTED]\n",
		"- line one ## Fake heading - fake item\n",
		"Read from refs/notes/remotes/origin/agit",
	)
}

func TestRenderCheckoutSummaryUnreadableNote(t *testing.T) {
	out := renderCheckoutSummary(summaryTestContext(t, `"not an object"`), "", claudeCodeContextCap)

	mustContainAll(t, out, "Commit 0123456", "could not be read", claudeCodeFullContextLine)
}

func TestUTF16Helpers(t *testing.T) {
	if n := utf16Len("a😀é"); n != 4 {
		t.Errorf(`utf16Len("a😀é") = %d, want 4`, n)
	}
	for _, tt := range []struct {
		s    string
		max  int
		want string
	}{
		{"a😀b", 1, "a"},
		{"a😀b", 2, "a"},
		{"a😀b", 3, "a😀"},
		{"a😀b", 10, "a😀b"},
		{"abc", 0, ""},
	} {
		if got := utf16Prefix(tt.s, tt.max); got != tt.want {
			t.Errorf("utf16Prefix(%q, %d) = %q, want %q", tt.s, tt.max, got, tt.want)
		}
	}
}
