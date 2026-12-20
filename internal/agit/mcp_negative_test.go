package agit

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Satari4545/ai-git/internal/testutil"
)

type mcpWireResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func runMCPExchange(t *testing.T, input string) []mcpWireResponse {
	t.Helper()

	done := make(chan struct{})
	var serveErr error
	var out bytes.Buffer
	go func() {
		defer close(done)
		serveErr = serveMCP(strings.NewReader(input), &out)
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("serveMCP did not terminate: possible hang on input")
	}
	if serveErr != nil {
		t.Fatalf("serveMCP returned error: %v", serveErr)
	}

	raw := bytes.TrimSpace(out.Bytes())
	if len(raw) == 0 {
		return nil
	}
	var responses []mcpWireResponse
	for _, line := range bytes.Split(raw, []byte("\n")) {
		var resp mcpWireResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatalf("server emitted non-JSON line %q: %v", line, err)
		}
		if resp.JSONRPC != "2.0" {
			t.Errorf("line %q: want jsonrpc 2.0, got %q", line, resp.JSONRPC)
		}
		if resp.Result == nil && resp.Error == nil {
			t.Errorf("line %q: response has neither result nor error", line)
		}
		if resp.Result != nil && resp.Error != nil {
			t.Errorf("line %q: response has both result and error", line)
		}
		responses = append(responses, resp)
	}
	return responses
}

func mcpErrorCode(t *testing.T, resp mcpWireResponse) int {
	t.Helper()
	if resp.Error == nil {
		t.Fatalf("want error response, got result %s", resp.Result)
	}
	return resp.Error.Code
}

// mcpToolErrorText asserts a tool execution error, which MCP reports as a
// normal result with isError set (not a JSON-RPC error) so the model can
// read it, and returns its text.
func mcpToolErrorText(t *testing.T, resp mcpWireResponse) string {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("want an isError tool result, got JSON-RPC error %d %q", resp.Error.Code, resp.Error.Message)
	}
	var result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("tool result: %v", err)
	}
	if !result.IsError || len(result.Content) != 1 || result.Content[0].Type != "text" {
		t.Fatalf("want one text item with isError true, got %s", resp.Result)
	}
	return result.Content[0].Text
}

func TestMCPPing(t *testing.T) {
	testutil.InitRepo(t)

	responses := runMCPExchange(t,
		"{\"jsonrpc\":\"2.0\",\"id\":\"p1\",\"method\":\"ping\"}\n",
	)

	if len(responses) != 1 {
		t.Fatalf("want 1 response, got %d", len(responses))
	}
	if responses[0].Error != nil || string(responses[0].Result) != "{}" {
		t.Errorf("ping must get an empty result, got error %v result %s", responses[0].Error, responses[0].Result)
	}
	if responses[0].ID != "p1" {
		t.Errorf("ping id must round-trip, got %v", responses[0].ID)
	}
}

func TestMCPInitializeNegotiatesVersion(t *testing.T) {
	testutil.InitRepo(t)

	cases := map[string]string{
		"2025-06-18": "2025-06-18",
		"2025-03-26": "2025-03-26",
		"2024-11-05": "2024-11-05",
		"2099-01-01": "2025-06-18",
		"":           "2025-06-18",
	}
	for requested, want := range cases {
		responses := runMCPExchange(t,
			"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{\"protocolVersion\":\""+requested+"\"}}\n",
		)
		var result struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(responses) != 1 || json.Unmarshal(responses[0].Result, &result) != nil {
			t.Fatalf("initialize %q: bad response %+v", requested, responses)
		}
		if result.ProtocolVersion != want {
			t.Errorf("initialize %q: protocolVersion %q, want %q", requested, result.ProtocolVersion, want)
		}
	}
}

// Invalid JSON is a parse error (-32700) with a null id.
func TestMCPMalformedInput(t *testing.T) {
	testutil.InitRepo(t)

	responses := runMCPExchange(t,
		"this is not json\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"ping\"} trailing\n",
	)

	if len(responses) != 3 {
		t.Fatalf("want 3 parse-error responses, got %d", len(responses))
	}
	for i, resp := range responses {
		if code := mcpErrorCode(t, resp); code != -32700 {
			t.Errorf("input %d: want parse error -32700, got %d", i, code)
		}
		if resp.ID != nil {
			t.Errorf("input %d: parse error must carry null id, got %v", i, resp.ID)
		}
	}
}

// Valid JSON that is not a valid request object is an invalid request
// (-32600), not a parse error. The id is echoed when it could be read.
// Blank lines and responses (this server sends no requests) get no answer.
func TestMCPInvalidRequests(t *testing.T) {
	testutil.InitRepo(t)

	cases := []struct {
		line string
		id   any
	}{
		{`[1,2,3]`, nil},
		{`[]`, nil},
		{`"bare string"`, nil},
		{`42`, nil},
		{`null`, nil},
		{`true`, nil},
		{`{}`, nil},
		{`{"jsonrpc":"2.0","id":7}`, float64(7)},
		{`{"jsonrpc":"2.0","id":"s8","method":42}`, "s8"},
		{`{"jsonrpc":"2.0","id":null,"method":"ping"}`, nil},
		{`{"jsonrpc":"2.0","id":{"a":1},"method":"ping"}`, nil},
		{`{"jsonrpc":"2.0","id":[1],"method":"ping"}`, nil},
		{`{"jsonrpc":"2.0","id":true,"method":"ping"}`, nil},
	}
	var input strings.Builder
	for _, c := range cases {
		input.WriteString(c.line + "\n")
		// Not messages: blank and whitespace-only lines, and responses.
		input.WriteString("\n   \t\n")
		input.WriteString(`{"jsonrpc":"2.0","id":99,"result":{}}` + "\n")
		input.WriteString(`{"jsonrpc":"2.0","id":98,"error":{"code":-1,"message":"x"}}` + "\n")
	}
	input.WriteString(`{"jsonrpc":"2.0","id":"after","method":"ping"}` + "\n")

	responses := runMCPExchange(t, input.String())

	if len(responses) != len(cases)+1 {
		t.Fatalf("want %d responses (one per invalid request, plus the ping), got %d: %+v", len(cases)+1, len(responses), responses)
	}
	for i, c := range cases {
		resp := responses[i]
		if code := mcpErrorCode(t, resp); code != -32600 {
			t.Errorf("%s: want invalid request -32600, got %d", c.line, code)
		}
		if resp.ID != c.id {
			t.Errorf("%s: response id %v, want %v", c.line, resp.ID, c.id)
		}
	}
	if !strings.Contains(responses[1].Error.Message, "batch") {
		t.Errorf("an array should be reported as an unsupported batch, got %q", responses[1].Error.Message)
	}
	last := responses[len(responses)-1]
	if last.Error != nil || last.ID != "after" {
		t.Errorf("the session must keep answering after invalid requests, got %+v", last)
	}
}

// Request ids round-trip exactly, including integers beyond float64
// precision.
func TestMCPRequestIDRoundTripsExactly(t *testing.T) {
	testutil.InitRepo(t)

	var out bytes.Buffer
	in := `{"jsonrpc":"2.0","id":9007199254740993,"method":"ping"}` + "\n" +
		`{"jsonrpc":"2.0","id":"x-1","method":"ping"}` + "\n"
	if err := serveMCP(strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	want := `{"jsonrpc":"2.0","id":9007199254740993,"result":{}}` + "\n" +
		`{"jsonrpc":"2.0","id":"x-1","result":{}}` + "\n"
	if out.String() != want {
		t.Errorf("responses:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestMCPServerContinuesAfterErrors(t *testing.T) {
	testutil.InitRepo(t)

	responses := runMCPExchange(t,
		"garbage\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\"}\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"nope\"}\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":3,\"method\":\"tools/list\"}\n",
	)

	if len(responses) != 4 {
		t.Fatalf("want 4 responses, got %d", len(responses))
	}
	if code := mcpErrorCode(t, responses[0]); code != -32700 {
		t.Errorf("garbage: want -32700, got %d", code)
	}
	if responses[1].Error != nil {
		t.Errorf("initialize after garbage: want result, got error %v", responses[1].Error)
	}
	if code := mcpErrorCode(t, responses[2]); code != -32601 {
		t.Errorf("unknown method: want -32601, got %d", code)
	}
	if responses[3].Error != nil {
		t.Errorf("tools/list after errors: want result, got error %v", responses[3].Error)
	}
}

func TestMCPNotificationsGetNoResponse(t *testing.T) {
	testutil.InitRepo(t)

	responses := runMCPExchange(t,
		"{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n"+
			"{\"jsonrpc\":\"2.0\",\"method\":\"notifications/unknown\"}\n"+
			"{\"jsonrpc\":\"2.0\",\"method\":\"tools/list\"}\n",
	)

	if len(responses) != 0 {
		t.Fatalf("notifications must not be answered, got %d responses", len(responses))
	}
}

func TestMCPUnknownTool(t *testing.T) {
	testutil.InitRepo(t)

	responses := runMCPExchange(t,
		"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"nope\",\"arguments\":{}}}\n",
	)

	if len(responses) != 1 {
		t.Fatalf("want 1 response, got %d", len(responses))
	}
	// The MCP tools spec answers unknown tools with -32602 (the method,
	// tools/call, exists).
	if code := mcpErrorCode(t, responses[0]); code != -32602 {
		t.Errorf("unknown tool: want -32602, got %d", code)
	}
	if !strings.Contains(responses[0].Error.Message, "nope") {
		t.Errorf("unknown tool error should name the tool, got %q", responses[0].Error.Message)
	}
}

func TestMCPToolCallBadParams(t *testing.T) {
	testutil.InitRepo(t)

	responses := runMCPExchange(t,
		"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":[1,2]}\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\"}\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":3,\"method\":\"tools/call\",\"params\":null}\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":4,\"method\":\"tools/call\",\"params\":{\"arguments\":{}}}\n",
	)

	if len(responses) != 4 {
		t.Fatalf("want 4 responses, got %d", len(responses))
	}
	for i, resp := range responses {
		if code := mcpErrorCode(t, resp); code != -32602 {
			t.Errorf("case %d: want invalid params -32602, got %d", i, code)
		}
	}
}

func TestMCPGetHistoryBadArgs(t *testing.T) {
	dir := testutil.InitRepo(t)
	commitEmpty(t, dir, "seed")

	responses := runMCPExchange(t,
		"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"get_history\",\"arguments\":{\"n\":\"ten\"}}}\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\",\"params\":{\"name\":\"get_history\",\"arguments\":{\"n\":-3}}}\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":3,\"method\":\"tools/call\",\"params\":{\"name\":\"get_history\",\"arguments\":{\"n\":1000000}}}\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":4,\"method\":\"tools/call\",\"params\":{\"name\":\"get_history\",\"arguments\":{\"branch\":\"no-such-branch\"}}}\n",
	)

	if len(responses) != 4 {
		t.Fatalf("want 4 responses, got %d", len(responses))
	}
	if code := mcpErrorCode(t, responses[0]); code != -32602 {
		t.Errorf("string n: want -32602, got %d", code)
	}
	if text := mcpToolErrorText(t, responses[1]); !strings.Contains(text, "positive") {
		t.Errorf("negative n: tool error should explain the bound, got %q", text)
	}
	if responses[2].Error != nil {
		t.Errorf("huge n: want capped result, got error %v", responses[2].Error)
	}
	if text := mcpToolErrorText(t, responses[3]); !strings.Contains(text, "no-such-branch") {
		t.Errorf("bad branch: tool error should name the branch, got %q", text)
	}
}

func TestMCPRecordContextMissingIntent(t *testing.T) {
	testutil.InitRepo(t)

	responses := runMCPExchange(t,
		"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"record_context\",\"arguments\":{\"provider\":\"codex\"}}}\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\",\"params\":{\"name\":\"record_context\",\"arguments\":{\"intent\":42}}}\n",
	)

	if len(responses) != 2 {
		t.Fatalf("want 2 responses, got %d", len(responses))
	}
	for i, resp := range responses {
		if text := mcpToolErrorText(t, resp); !strings.Contains(text, "intent") {
			t.Errorf("case %d: error should mention intent, got %q", i, text)
		}
	}
}

func TestMCPGetContextFreshRepo(t *testing.T) {
	testutil.InitRepo(t)

	responses := runMCPExchange(t,
		"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"get_context\",\"arguments\":{}}}\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\",\"params\":{\"name\":\"get_git_state\",\"arguments\":{}}}\n"+
			"{\"jsonrpc\":\"2.0\",\"id\":0,\"method\":\"tools/list\"}\n",
	)

	if len(responses) != 3 {
		t.Fatalf("want 3 responses, got %d", len(responses))
	}
	for i, resp := range responses {
		if resp.Error != nil {
			t.Errorf("case %d: want result, got error %v", i, resp.Error)
		}
	}
	if responses[2].ID != float64(0) {
		t.Errorf("zero id must round-trip, got %v", responses[2].ID)
	}
	var getContext struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(responses[0].Result, &getContext); err != nil {
		t.Fatalf("get_context result: %v", err)
	}
	if len(getContext.Content) != 1 || !strings.Contains(getContext.Content[0].Text, "No checkout context") {
		t.Errorf("get_context on fresh repo: unexpected text %q", getContext.Content[0].Text)
	}
}

func TestMCPLongLineSurvives(t *testing.T) {
	testutil.InitRepo(t)

	padding := strings.Repeat("x", 300*1024)
	line := "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{\"note\":\"" + padding + "\"}}\n"

	responses := runMCPExchange(t, line)

	if len(responses) != 1 {
		t.Fatalf("want 1 response to 300KB line, got %d", len(responses))
	}
	if responses[0].Error != nil {
		t.Errorf("300KB line: want result, got error %v", responses[0].Error)
	}
}

// serverInfo reports the build version (main's -ldflags value), not a
// hardcoded one, so MCP clients and bug reports name the real release.
func TestMCPInitializeReportsBuildVersion(t *testing.T) {
	testutil.InitRepo(t)
	defer func(v string) { buildVersion = v }(buildVersion)

	for _, version := range []string{"v9.8.7-test", ""} {
		want := buildVersion
		if version != "" {
			want = version
		}
		SetVersion(version)

		responses := runMCPExchange(t, "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\"}\n")
		if len(responses) != 1 || responses[0].Error != nil {
			t.Fatalf("initialize: want one result, got %+v", responses)
		}
		var result struct {
			ServerInfo struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"serverInfo"`
		}
		if err := json.Unmarshal(responses[0].Result, &result); err != nil {
			t.Fatalf("initialize result: %v", err)
		}
		if result.ServerInfo.Name != "agit" || result.ServerInfo.Version != want {
			t.Errorf("SetVersion(%q): serverInfo = %+v, want agit %s", version, result.ServerInfo, want)
		}
	}
}

// The release version reaches serverInfo through main: build agit with the
// release workflow's -ldflags and ask the binary itself.
func TestMCPServeBinaryReportsLdflagsVersion(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test source file")
	}
	bin := filepath.Join(t.TempDir(), "agit")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-ldflags", "-X main.version=v9.8.7-ldflags", "-o", bin, "./cmd/agit")
	build.Dir = filepath.Join(filepath.Dir(file), "..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/agit failed: %v\n%s", err, out)
	}

	serve := exec.Command(bin, "mcp", "serve")
	serve.Dir = testutil.InitRepo(t)
	serve.Stdin = strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\"}\n")
	out, err := serve.Output()
	if err != nil {
		t.Fatalf("agit mcp serve failed: %v", err)
	}
	var resp struct {
		Result struct {
			ServerInfo struct {
				Version string `json:"version"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &resp); err != nil {
		t.Fatalf("initialize response %q: %v", out, err)
	}
	if got := resp.Result.ServerInfo.Version; got != "v9.8.7-ldflags" {
		t.Errorf("serverInfo.version = %q, want the -ldflags version v9.8.7-ldflags", got)
	}
}
