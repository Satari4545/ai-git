package agit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Satari4545/ai-git/internal/state"
	"github.com/Satari4545/ai-git/internal/testutil"
)

func TestRedactStringPatterns(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		secret string
	}{
		{
			name:   "openai key",
			input:  "configured key sk-proj-abcdefghij1234567890ABCDEFGHIJ for the client",
			secret: "sk-proj-abcdefghij1234567890ABCDEFGHIJ",
		},
		{
			name:   "github pat",
			input:  "token is ghp_abcdefghijklmnopqrstuvwxyz1234567890",
			secret: "ghp_abcdefghijklmnopqrstuvwxyz1234567890",
		},
		{
			name:   "github fine-grained pat",
			input:  "using github_pat_abcdefghijklmnopqrstuvwxyz1234567890 in CI",
			secret: "github_pat_abcdefghijklmnopqrstuvwxyz1234567890",
		},
		{
			name:   "aws access key",
			input:  "deployed with AKIAIOSFODNN7EXAMPLE",
			secret: "AKIAIOSFODNN7EXAMPLE",
		},
		{
			name:   "stripe live key",
			input:  "stripe key sk_live_abcdefghijklmnopqrstuvwxyz12",
			secret: "sk_live_abcdefghijklmnopqrstuvwxyz12",
		},
		{
			name:   "slack bot token",
			input:  "notify via xoxb-123456789012-ABCDEFGHIJKL",
			secret: "xoxb-123456789012-ABCDEFGHIJKL",
		},
		{
			name:   "private key block",
			input:  "cert:\n-----BEGIN RSA PRIVATE KEY-----\nMIIBOgIBAAJBAKsecretbytes\n-----END RSA PRIVATE KEY-----\ndone",
			secret: "MIIBOgIBAAJBAKsecretbytes",
		},
		{
			name:   "password assignment",
			input:  "login with password=hunter2",
			secret: "hunter2",
		},
		{
			name:   "json token assignment",
			input:  `config: {"token": "abc123def456"}`,
			secret: "abc123def456",
		},
		{
			name:   "api key with colon",
			input:  "header api_key: xyz789",
			secret: "xyz789",
		},
		{
			name:   "env style token",
			input:  "export DB_TOKEN=s3cr3tvalue",
			secret: "s3cr3tvalue",
		},
		{
			name:   "url credentials",
			input:  "cloned https://yousif:hunter2@github.com/org/repo",
			secret: "hunter2@github.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := RedactString(tt.input)
			if !strings.Contains(out, redactToken) {
				t.Errorf("RedactString(%q) = %q, want it to contain %q", tt.input, out, redactToken)
			}
			if strings.Contains(out, tt.secret) {
				t.Errorf("RedactString(%q) = %q, still contains secret", tt.input, out)
			}
		})
	}
}

func TestRedactStringNoFalsePositives(t *testing.T) {
	inputs := []string{
		"tokenize the input stream",
		"my passport expires in 2030",
		"the secret sauce recipe",
		"a token bucket algorithm",
		"classified documents are here",
		"the password field was left blank",
		"api keyboard shortcuts",
	}

	for _, in := range inputs {
		if out := RedactString(in); out != in {
			t.Errorf("RedactString(%q) = %q, want unchanged", in, out)
		}
	}
}

func TestRedactionDefaultOn(t *testing.T) {
	testutil.InitRepo(t)
	if !redactionEnabled() {
		t.Error("redactionEnabled() = false with no config, want true (default ON)")
	}
	if got := RedactMode(); got != "enabled" {
		t.Errorf("RedactMode() = %q, want %q", got, "enabled")
	}
}

func TestAgitConfigRedactToggle(t *testing.T) {
	dir := testutil.InitRepo(t)

	if err := Config([]string{"redact", "off"}); err != nil {
		t.Fatalf("Config(redact off) = %v", err)
	}
	if redactionEnabled() {
		t.Error("redactionEnabled() = true after 'agit config redact off', want false")
	}

	if err := Config([]string{"redact", "on"}); err != nil {
		t.Fatalf("Config(redact on) = %v", err)
	}
	if !redactionEnabled() {
		t.Error("redactionEnabled() = false after 'agit config redact on', want true")
	}

	value := testutil.RunGit(t, dir, "config", "--get", "agit.redact")
	if strings.TrimSpace(value) != "true" {
		t.Errorf("git config agit.redact = %q, want %q", value, "true")
	}
}

func TestSaveAgentContextRedactsSecrets(t *testing.T) {
	testutil.InitRepo(t)

	secret := "ghp_abcdefghijklmnopqrstuvwxyz1234567890"
	ctx := &AgentContext{
		IntentSummary:           "rotate the deploy token",
		CommitMessageSuggestion: "rotate token",
		PlannedDelta:            "replace " + secret + " in CI config",
		ActualDelta:             "export DB_TOKEN=" + secret,
		Decisions:               []string{"use " + secret + " for now"},
		Risks:                   []string{"password=hunter2 in the old script"},
		NextSteps:               []string{"revoke " + secret},
		ActiveFiles:             []string{"deploy.sh"},
		Repo:                    "https://bot:" + secret + "@github.com/org/repo",
	}

	if err := SaveAgentContext(ctx); err != nil {
		t.Fatalf("SaveAgentContext = %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(".agit", "state", "current.json"))
	if err != nil {
		t.Fatalf("reading state file: %v", err)
	}
	content := string(raw)

	if !strings.Contains(content, redactToken) {
		t.Error("state file has no [REDACTED] marker, want secrets redacted")
	}
	for _, leaked := range []string{secret, "hunter2", "DB_TOKEN=" + secret} {
		if strings.Contains(content, leaked) {
			t.Errorf("state file leaks secret %q", leaked)
		}
	}
}

func TestRedactionCanBeDisabled(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "agit.redact", "false")

	secret := "sk-proj-abcdefghij1234567890ABCDEFGHIJ"
	ctx := &AgentContext{
		IntentSummary: "test",
		PlannedDelta:  "key " + secret,
	}
	if err := SaveAgentContext(ctx); err != nil {
		t.Fatalf("SaveAgentContext = %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(".agit", "state", "current.json"))
	if err != nil {
		t.Fatalf("reading state file: %v", err)
	}
	if !strings.Contains(string(raw), secret) {
		t.Error("state file does not contain the secret with redaction disabled, want it preserved")
	}
}

func TestNotePayloadIsRedacted(t *testing.T) {
	testutil.InitRepo(t)

	secret := "xoxb-123456789012-ABCDEFGHIJKL"
	ctx := &AgentContext{
		IntentSummary: "fix alerts",
		PlannedDelta:  "notify via " + secret,
	}
	if err := SaveAgentContext(ctx); err != nil {
		t.Fatalf("SaveAgentContext = %v", err)
	}

	loaded, ok, err := LoadAgentContext()
	if err != nil || !ok {
		t.Fatalf("LoadAgentContext = %v, %v", loaded, err)
	}

	notePayload := map[string]any{"agentContext": loaded}
	raw, err := json.Marshal(notePayload)
	if err != nil {
		t.Fatalf("marshal note payload: %v", err)
	}

	if strings.Contains(string(raw), secret) {
		t.Error("note payload leaks secret, want it redacted before commit attaches it")
	}
	if !strings.Contains(string(raw), redactToken) {
		t.Error("note payload has no [REDACTED] marker")
	}
}

func TestRedactBeforeTruncate(t *testing.T) {
	testutil.InitRepo(t)

	ctx := &AgentContext{
		IntentSummary: strings.Repeat("a", 600) + " password=hunter2",
	}
	SanitizeAgentContext(ctx)

	if strings.Contains(ctx.IntentSummary, "hunter2") {
		t.Error("secret survived because truncation ran before redaction")
	}
	if utf8.RuneCountInString(ctx.IntentSummary) > maxIntentRunes {
		t.Errorf("intent has %d runes, want <= %d", utf8.RuneCountInString(ctx.IntentSummary), maxIntentRunes)
	}
}

func TestEnforceSizeLimitsTruncatesFields(t *testing.T) {
	ctx := &AgentContext{
		Provider:                strings.Repeat("p", 300),
		IntentSummary:           strings.Repeat("日", 600),
		CommitMessageSuggestion: strings.Repeat("m", 600),
		PlannedDelta:            strings.Repeat("d", 2500),
		ActualDelta:             strings.Repeat("🚀", 2500),
		Decisions:               make([]string, 25),
		Risks:                   []string{strings.Repeat("r", 300)},
	}
	for i := range ctx.Decisions {
		ctx.Decisions[i] = "decision"
	}

	enforceSizeLimits(ctx)

	checks := []struct {
		name  string
		value string
		max   int
	}{
		{"provider", ctx.Provider, maxMetaRunes},
		{"intent", ctx.IntentSummary, maxIntentRunes},
		{"message", ctx.CommitMessageSuggestion, maxMessageRunes},
		{"planned", ctx.PlannedDelta, maxDeltaRunes},
		{"actual", ctx.ActualDelta, maxDeltaRunes},
		{"risk item", ctx.Risks[0], maxListItemRunes},
	}
	for _, c := range checks {
		n := utf8.RuneCountInString(c.value)
		if n > c.max {
			t.Errorf("%s has %d runes, want <= %d", c.name, n, c.max)
		}
		if !utf8.ValidString(c.value) {
			t.Errorf("%s is not valid UTF-8 after truncation", c.name)
		}
		if !strings.HasSuffix(c.value, "...") {
			t.Errorf("%s = %q..., want truncation marker", c.name, c.value[:20])
		}
	}

	if len(ctx.Decisions) != maxListItems+1 {
		t.Errorf("decisions has %d items, want %d", len(ctx.Decisions), maxListItems+1)
	}
	if last := ctx.Decisions[len(ctx.Decisions)-1]; last != "+5 more" {
		t.Errorf("last decision item = %q, want %q", last, "+5 more")
	}
}

func TestEnforceSizeLimitsTotalCap(t *testing.T) {
	big := func(n int) string { return strings.Repeat("\u65e5", n) }
	bigList := func() []string {
		items := make([]string, 20)
		for i := range items {
			items[i] = big(200)
		}
		return items
	}
	ctx := &AgentContext{
		Provider:                big(200),
		TaskID:                  big(200),
		Repo:                    big(200),
		Branch:                  big(200),
		BaseCommit:              big(200),
		IntentSummary:           big(500),
		CommitMessageSuggestion: big(500),
		PlannedDelta:            big(2000),
		ActualDelta:             big(2000),
		ActiveFiles:             bigList(),
		Decisions:               bigList(),
		Risks:                   bigList(),
		NextSteps:               bigList(),
	}

	enforceSizeLimits(ctx)

	raw, err := json.Marshal(ctx)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if len(raw) > maxPayloadBytes {
		t.Errorf("payload is %d bytes, want <= %d", len(raw), maxPayloadBytes)
	}

	var decoded AgentContext
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("payload is not valid JSON: %v", err)
	}
	for _, f := range []string{decoded.IntentSummary, decoded.PlannedDelta, decoded.ActualDelta} {
		if !utf8.ValidString(f) {
			t.Error("shrunk field is not valid UTF-8")
		}
	}
}

func TestSanitizeAgentContextEndToEnd(t *testing.T) {
	testutil.InitRepo(t)

	ctx := &AgentContext{
		IntentSummary: "deploy",
		PlannedDelta:  "use AKIAIOSFODNN7EXAMPLE for the deploy role",
		ActualDelta:   strings.Repeat("x", 5000),
	}
	SanitizeAgentContext(ctx)

	if strings.Contains(ctx.PlannedDelta, "AKIAIOSFODNN7EXAMPLE") {
		t.Error("AWS key survived sanitizeAgentContext")
	}
	if utf8.RuneCountInString(ctx.ActualDelta) > maxDeltaRunes {
		t.Error("delta not truncated by sanitizeAgentContext")
	}
}

func testLogicDelta() *state.LogicDelta {
	return &state.LogicDelta{
		MCP: state.MCPContext{
			SystemPrompt: "use sk-abcdefghijklmnopqrstuvwxyz123456 for calls",
			Resources:    []state.MCPResource{{URI: "file://token=abc.go", Name: "token=abc.go"}},
		},
		AgentThinking: state.AgentThinking{IntentSummary: "rotate password=hunter2"},
		CodeReality: state.CodeReality{
			ActiveFiles: []string{"token=abc.go"},
			GitStatus:   "M  app.go\n?? leaked ghp_abcdefghijklmnopqrstuvwxyz0123456789",
			DiffStat:    "app.go | 2 +- AKIAABCDEFGHIJKLMNOP",
		},
	}
}

func TestSanitizeLogicDeltaRedactsAndCaps(t *testing.T) {
	testutil.InitRepo(t)

	delta := testLogicDelta()
	delta.CodeReality.GitStatus += "\n" + strings.Repeat("?? untracked-file.txt\n", 1000)
	delta.CodeReality.DiffStat += "\n" + strings.Repeat("x", maxDiffStatRunes*2)
	delta.MCP.SystemPrompt += strings.Repeat("p", maxSystemPromptRunes*2)
	delta.AgentThinking.IntentSummary += " " + strings.Repeat("i", maxIntentRunes*2)
	sanitizeLogicDelta(delta)

	raw, err := json.Marshal(delta)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"sk-abcdefghijklmnopqrstuvwxyz123456", "hunter2", "ghp_abcdefghijklmnopqrstuvwxyz0123456789", "AKIAABCDEFGHIJKLMNOP"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("logic delta leaks %q", secret)
		}
	}
	for name, tc := range map[string]struct {
		value string
		max   int
	}{
		"systemPrompt":  {delta.MCP.SystemPrompt, maxSystemPromptRunes},
		"intentSummary": {delta.AgentThinking.IntentSummary, maxIntentRunes},
		"gitStatus":     {delta.CodeReality.GitStatus, maxGitStatusRunes},
		"diffStat":      {delta.CodeReality.DiffStat, maxDiffStatRunes},
	} {
		if n := utf8.RuneCountInString(tc.value); n > tc.max {
			t.Errorf("%s has %d runes, want <= %d", name, n, tc.max)
		}
		if !strings.Contains(tc.value, redactToken) {
			t.Errorf("%s lost its [REDACTED] marker: %q", name, truncateLine(tc.value, 80))
		}
	}
	// File paths are lookup keys (agit why), never rewritten.
	if delta.CodeReality.ActiveFiles[0] != "token=abc.go" || delta.MCP.Resources[0].Name != "token=abc.go" {
		t.Errorf("file paths were rewritten: %v / %+v", delta.CodeReality.ActiveFiles, delta.MCP.Resources)
	}
}

func TestSanitizeLogicDeltaRespectsRedactionOff(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "agit.redact", "false")

	delta := testLogicDelta()
	delta.CodeReality.GitStatus += strings.Repeat("y", maxGitStatusRunes*2)
	sanitizeLogicDelta(delta)

	if !strings.Contains(delta.AgentThinking.IntentSummary, "hunter2") {
		t.Errorf("redaction off must keep the intent as written, got %q", delta.AgentThinking.IntentSummary)
	}
	if !strings.Contains(delta.MCP.SystemPrompt, "sk-abcdefghijklmnopqrstuvwxyz123456") {
		t.Errorf("redaction off must keep the system prompt as written, got %q", delta.MCP.SystemPrompt)
	}
	if n := utf8.RuneCountInString(delta.CodeReality.GitStatus); n > maxGitStatusRunes {
		t.Errorf("size caps stay on with redaction off: gitStatus has %d runes", n)
	}
}
