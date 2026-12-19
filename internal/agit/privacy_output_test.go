package agit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

var (
	outputTestToken = "ghp_" + strings.Repeat("B", 36)
	outputTestKey   = "sk-" + strings.Repeat("c", 30)
)

func TestRedactJSONStringsKeepsTheDocument(t *testing.T) {
	in := `{"zeta":"keep <b> & co","token":"plain-value","nested":{"list":["use ` + outputTestToken + `",42,1.50,true,null],` +
		`"repo":"https://alice:hunter2@example.com/r.git"},"big":12345678901234567890,"alpha":"password=swordfish","emoji":"é😀"}`

	out := string(redactJSONStrings([]byte(in)))

	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	for _, leaked := range []string{outputTestToken, "hunter2", "swordfish"} {
		if strings.Contains(out, leaked) {
			t.Errorf("output leaks %q:\n%s", leaked, out)
		}
	}
	for _, want := range []string{
		`"zeta": "keep <b> & co"`, // no HTML escaping
		`"token": "plain-value"`,  // keys are never rewritten; the value alone is not a secret shape
		`"use [REDACTED]"`,
		`"https://alice:[REDACTED]@example.com/r.git"`,
		`"password=[REDACTED]"`,
		"12345678901234567890", "1.50", // numbers as written
		`"é😀"`,
		"\n  \"nested\": {\n    \"list\": [", // two-space indent
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	// Key order is kept, not sorted.
	if strings.Index(out, `"zeta"`) > strings.Index(out, `"alpha"`) {
		t.Errorf("key order changed:\n%s", out)
	}
}

// Anything that is not one JSON value is redacted as text, never returned
// as is.
func TestRedactJSONStringsInvalidInput(t *testing.T) {
	for _, in := range []string{
		`{"a":"` + outputTestToken + `"`,
		`{"a":1} {"b":"` + outputTestToken + `"}`,
		`not json ` + outputTestToken,
	} {
		if out := string(redactJSONStrings([]byte(in))); strings.Contains(out, outputTestToken) {
			t.Errorf("redactJSONStrings(%q) leaks the token: %s", in, out)
		}
	}
}

// A teammate's note written without redaction (or by an older agit) is
// redacted on the way to the agent, even with agit.redact off here; the
// stored note and checkout.json are left as they are.
func TestGetContextRedactsRestoredNote(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "agit.redact", "false")
	head := testutil.CommitFile(t, dir, "feat.go", "package feat\n", "feature")
	addAgitNote(t, dir, head, `{
  "contextID": "ctx_sha256:teammate",
  "agentContext": {
    "provider": "codex",
    "repo": "https://bob:hunter2@example.com/shop.git",
    "intentSummary": "rotate keys",
    "decisions": ["keep `+outputTestToken+` for now"]
  },
  "logicState": {
    "schemaVersion": "agit.logic-delta.v0",
    "mcp": {"systemPrompt": "agent key `+outputTestKey+`"},
    "codeReality": {"activeFiles": ["feat.go"], "gitStatus": "M  config/password=swordfish"}
  }
}`)
	if _, err := RestoreHEADContext(); err != nil {
		t.Fatal(err)
	}

	responses := runMCPExchange(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_context","arguments":{}}}`+"\n")
	if len(responses) != 1 || responses[0].Error != nil {
		t.Fatalf("get_context: %+v", responses)
	}
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(responses[0].Result, &result); err != nil || len(result.Content) != 1 {
		t.Fatalf("get_context result %s: %v", responses[0].Result, err)
	}
	cli := captureStdout(t, func() {
		if err := PrintCheckoutContext(); err != nil {
			t.Fatal(err)
		}
	})

	for where, text := range map[string]string{"MCP get_context": result.Content[0].Text, "agit mcp get-context": cli} {
		var restored RestoredCheckoutContext
		if err := json.Unmarshal([]byte(text), &restored); err != nil {
			t.Fatalf("%s is not valid JSON: %v\n%s", where, err, text)
		}
		if restored.Commit != head {
			t.Errorf("%s commit = %q, want %s", where, restored.Commit, head)
		}
		for _, leaked := range []string{outputTestToken, outputTestKey, "hunter2", "swordfish"} {
			if strings.Contains(text, leaked) {
				t.Errorf("%s leaks %q:\n%s", where, leaked, text)
			}
		}
		if !strings.Contains(text, "keep [REDACTED] for now") || !strings.Contains(text, "rotate keys") {
			t.Errorf("%s should keep the context and redact only the secret:\n%s", where, text)
		}
	}

	stored, err := os.ReadFile(filepath.Join(dir, ".agit", "state", "checkout.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stored), outputTestToken) {
		t.Error("checkout.json itself should hold the note as restored; redaction applies to output")
	}
}

func TestFeedPromptRedactsRestoredNote(t *testing.T) {
	testutil.InitRepo(t)
	ctx := &RestoredCheckoutContext{
		SchemaVersion: "agit.checkout-context.v0",
		Commit:        summaryTestCommit,
		Note:          json.RawMessage(`{"agentContext":{"intentSummary":"use ` + outputTestToken + `"}}`),
	}

	prompt, err := feedPromptContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(prompt, outputTestToken) || !strings.Contains(prompt, "use [REDACTED]") {
		t.Errorf("feed prompt must carry the redacted note:\n%s", prompt)
	}
}
