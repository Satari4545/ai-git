package e2e

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// latestProtocolVersion is the newest MCP revision `agit mcp serve`
// implements; it answers clients asking for an unknown version with it.
const latestProtocolVersion = "2025-06-18"

// TestMCPInitializeVersionNegotiation follows the lifecycle spec: a server
// that supports the client's protocolVersion MUST answer with that same
// version, otherwise with another version it supports (its latest).
func TestMCPInitializeVersionNegotiation(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))

	cases := []struct {
		client string
		want   string
	}{
		{"2025-06-18", "2025-06-18"}, // Claude Code, Codex, Cursor today
		{"2025-03-26", "2025-03-26"},
		{"2024-11-05", "2024-11-05"}, // older SDK-based clients
		{"2099-01-01", latestProtocolVersion},
	}
	for _, tc := range cases {
		s := u.startMCP(repo)
		result := s.initialize(tc.client)
		if got := str(t, result, "protocolVersion"); got != tc.want {
			t.Errorf("client %s: server answered protocolVersion %q, want %q", tc.client, got, tc.want)
		}
		if _, ok := field(t, result, "capabilities", "tools").(map[string]any); !ok {
			t.Errorf("client %s: capabilities.tools must be an object: %v", tc.client, result)
		}
		if got := str(t, result, "serverInfo", "name"); got != "agit" {
			t.Errorf("serverInfo.name = %q, want agit", got)
		}
		if str(t, result, "serverInfo", "version") == "" {
			t.Errorf("serverInfo.version must not be empty")
		}
		if code := s.closeAndWait(); code != 0 {
			t.Errorf("client %s: server exited %d on stdin EOF; stderr:\n%s", tc.client, code, s.stderr)
		}
	}
}

// TestMCPStdioProtocol drives one session the way a client does and checks
// JSON-RPC and MCP framing: notifications get no response, ping answers {},
// errors carry the right codes, a >64KB line survives, and the server
// exits cleanly on stdin EOF.
func TestMCPStdioProtocol(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.commitFile(repo, "main.go", "package main\n", "seed")

	s := u.startMCP(repo)
	s.initialize("2025-06-18")

	// Notifications are never answered. If notifications/initialized (sent
	// by initialize) or these produced any output, it would arrive before
	// the ping response below.
	s.notify("notifications/cancelled", map[string]any{"requestId": 99, "reason": "user cancelled"})
	s.notify("notifications/roots/list_changed", nil)

	// ping MUST get an empty result, echoing a string id unchanged.
	s.send(map[string]any{"jsonrpc": "2.0", "id": "ping-1", "method": "ping"})
	pong := s.next()
	if string(pong.ID) != `"ping-1"` {
		t.Errorf("ping: id %s, want \"ping-1\"", pong.ID)
	}
	if pong.Error != nil || strings.TrimSpace(string(pong.Result)) != "{}" {
		t.Errorf("ping: want result {}, got %s", pong.Raw)
	}

	// tools/list: every tool is well-formed, names are unique and valid.
	list := s.request("tools/list", map[string]any{})
	if list.Error != nil {
		t.Fatalf("tools/list failed: %s", list.Raw)
	}
	var tools struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(list.Result, &tools); err != nil {
		t.Fatalf("tools/list result: %v", err)
	}
	validName := regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	var names []string
	for _, tool := range tools.Tools {
		if !validName.MatchString(tool.Name) {
			t.Errorf("tool name %q is not a valid MCP tool name", tool.Name)
		}
		if slices.Contains(names, tool.Name) {
			t.Errorf("duplicate tool %q", tool.Name)
		}
		names = append(names, tool.Name)
		if strings.TrimSpace(tool.Description) == "" {
			t.Errorf("tool %s has no description", tool.Name)
		}
		if tool.InputSchema["type"] != "object" {
			t.Errorf("tool %s: inputSchema.type must be \"object\", got %v", tool.Name, tool.InputSchema["type"])
		}
		props, _ := tool.InputSchema["properties"].(map[string]any)
		if _, ok := tool.InputSchema["properties"]; ok && props == nil {
			t.Errorf("tool %s: inputSchema.properties must be an object", tool.Name)
		}
		if req, ok := tool.InputSchema["required"].([]any); ok {
			for _, r := range req {
				if _, ok := props[fmt.Sprint(r)]; !ok {
					t.Errorf("tool %s: required %v is not a declared property", tool.Name, r)
				}
			}
		}
	}
	for _, want := range []string{"record_context", "get_context", "get_git_state", "get_context_status", "get_history", "get_context_for_files"} {
		if !slices.Contains(names, want) {
			t.Errorf("tools/list is missing %s (got %v)", want, names)
		}
	}

	// Unknown method: -32601. Unknown tool: -32602 (spec example).
	if resp := s.request("resources/list", nil); resp.Error == nil || resp.Error.Code != -32601 {
		t.Errorf("unknown method: want -32601, got %s", resp.Raw)
	}
	if err := s.protocolError("no_such_tool", map[string]any{}); err.Code != -32602 || !strings.Contains(err.Message, "no_such_tool") {
		t.Errorf("unknown tool: want -32602 naming the tool, got %d %q", err.Code, err.Message)
	}

	// Malformed JSON: -32700 with a null id, and the session survives.
	s.sendLine(`{"jsonrpc":"2.0","id":7,"method":"tools/list"`)
	parseErr := s.next()
	if parseErr.Error == nil || parseErr.Error.Code != -32700 || string(parseErr.ID) != "null" {
		t.Errorf("malformed JSON: want -32700 with id null, got %s", parseErr.Raw)
	}

	// A blank line is not a message and gets no answer; valid JSON that is
	// not a request object is -32600 (invalid request), not a parse error.
	s.sendLine("")
	s.sendLine(`["not","a","request"]`)
	if invalid := s.next(); invalid.Error == nil || invalid.Error.Code != -32600 || string(invalid.ID) != "null" {
		t.Errorf("non-object JSON: want -32600 with id null, got %s", invalid.Raw)
	}
	s.sendLine(`{"jsonrpc":"2.0","id":8}`)
	if invalid := s.next(); invalid.Error == nil || invalid.Error.Code != -32600 || string(invalid.ID) != "8" {
		t.Errorf("request without method: want -32600 with id 8, got %s", invalid.Raw)
	}

	// A request line far beyond bufio.Scanner's 64KB default.
	big := strings.Repeat("x", 200*1024)
	text := s.tool("record_context", map[string]any{"provider": "e2e", "intent": "big line " + big})
	mustContain(t, "record_context over 200KB", text, "recorded")
	status := s.toolJSON("get_context_status", nil)
	intent := str(t, status, "activeContext", "intentSummary")
	if !strings.HasPrefix(intent, "big line x") || len([]rune(intent)) > 500 {
		t.Errorf("200KB intent must be stored capped at 500 runes, got %d runes", len([]rune(intent)))
	}

	// The session still answers after all of the above.
	if resp := s.request("ping", nil); resp.Error != nil {
		t.Errorf("ping after errors failed: %s", resp.Raw)
	}

	if code := s.closeAndWait(); code != 0 {
		t.Errorf("server exited %d on stdin EOF; stderr:\n%s", code, s.stderr)
	}
}

// TestMCPToolCalls calls every tool with valid and invalid arguments.
// Bad argument types are JSON-RPC -32602; failures while running a tool
// are tool execution errors (isError: true) so the model can read them.
func TestMCPToolCalls(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")
	u.commitFile(repo, "pkg/auth.go", "package auth\n\nfunc Login() {}\n", "seed")

	s := u.startMCP(repo)
	s.initialize("2025-06-18")

	// get_context before any checkout: a hint, not an error.
	mustContain(t, "get_context before checkout", s.tool("get_context", nil), "No checkout context")

	// record_context: valid, then invalid.
	s.tool("record_context", map[string]any{
		"provider":  "claude",
		"intent":    "Harden login",
		"message":   "Harden login",
		"files":     "pkg/auth.go",
		"taskID":    "AUTH-7",
		"decisions": "bcrypt cost 12,keep session cookie",
		"risks":     "slower logins",
		"nextSteps": "load test",
		"planned":   "add rate limiting",
	})
	mustContain(t, "record_context without intent", s.toolError("record_context", map[string]any{"provider": "claude"}), "intent")
	mustContain(t, "record_context with numeric intent", s.toolError("record_context", map[string]any{"intent": 42}), "intent")

	// get_context_status reflects the recorded context.
	status := s.toolJSON("get_context_status", map[string]any{})
	if got := str(t, status, "activeContext", "intentSummary"); got != "Harden login" {
		t.Errorf("get_context_status intent = %q", got)
	}
	if got := strs(t, status, "activeContext", "decisions"); !slices.Equal(got, []string{"bcrypt cost 12", "keep session cookie"}) {
		t.Errorf("get_context_status decisions = %q", got)
	}
	if field(t, status, "activeContextFresh") != true || field(t, status, "activeContextConsumed") != false {
		t.Errorf("fresh, unconsumed context expected: %v", status)
	}

	// get_git_state.
	state := s.toolJSON("get_git_state", nil)
	if got := str(t, state, "branch"); got != "main" {
		t.Errorf("get_git_state branch = %q", got)
	}
	if head := str(t, state, "head"); !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(head) {
		t.Errorf("get_git_state head = %q", head)
	}
	if rh, ok := field(t, state, "remoteHead").(string); ok && rh != "" {
		t.Errorf("no remote: remoteHead must be empty, got %q", rh)
	}

	// Commit the context so history and why have something to return.
	commitAuthChange(t, u, repo)

	history := s.toolJSON("get_history", map[string]any{})
	if n := len(field(t, history).([]any)); n != 1 {
		t.Fatalf("get_history: want 1 entry, got %d", n)
	}
	if got := str(t, history, 0, "intent"); got != "Harden login" {
		t.Errorf("get_history intent = %q", got)
	}
	s.toolJSON("get_history", map[string]any{"n": 1, "branch": "main", "since": "2000-01-01"})
	if err := s.protocolError("get_history", map[string]any{"n": "ten"}); err.Code != -32602 {
		t.Errorf("get_history n=\"ten\": want -32602, got %d", err.Code)
	}
	mustContain(t, "get_history n=-3", s.toolError("get_history", map[string]any{"n": -3}), "positive")
	mustContain(t, "get_history unknown branch", s.toolError("get_history", map[string]any{"branch": "no-such-branch"}), "no-such-branch")

	why := s.toolJSON("get_context_for_files", map[string]any{"paths": []string{"pkg/auth.go", "pkg/auth.go:3", "../outside.go"}})
	if got := strs(t, why, "results", 0, "commits", 0, "decisions"); !slices.Contains(got, "bcrypt cost 12") {
		t.Errorf("get_context_for_files decisions = %q", got)
	}
	if got := str(t, why, "results", 1, "commits", 0, "intent"); got != "Harden login" {
		t.Errorf("get_context_for_files line range intent = %q", got)
	}
	mustContain(t, "path outside the repo", str(t, why, "results", 2, "error"), "outside the repository")
	for _, bad := range []map[string]any{
		{},
		{"paths": "pkg/auth.go"},
		{"paths": []any{}},
		{"paths": []any{42}},
		{"paths": []string{"pkg/auth.go"}, "maxCommits": "ten"},
		{"paths": make([]string, 21)},
	} {
		if err := s.protocolError("get_context_for_files", bad); err.Code != -32602 {
			t.Errorf("get_context_for_files %v: want -32602, got %d %q", bad, err.Code, err.Message)
		}
	}
	mustContain(t, "maxCommits 0", s.toolError("get_context_for_files", map[string]any{"paths": []string{"pkg/auth.go"}, "maxCommits": 0}), "max commits")

	// tools/call params that are not an object.
	for _, params := range []string{`[1,2]`, `null`, `"get_context"`} {
		s.sendLine(`{"jsonrpc":"2.0","id":"bad-params","method":"tools/call","params":` + params + `}`)
		if resp := s.next(); resp.Error == nil || resp.Error.Code != -32602 {
			t.Errorf("tools/call params %s: want -32602, got %s", params, resp.Raw)
		}
	}

	// get_context after a checkout restores the note.
	u.mustAgit(repo, "checkout", "--no-feed-context", "main")
	restored := s.toolJSON("get_context", nil)
	if got := str(t, restored, "note", "agentContext", "taskID"); got != "AUTH-7" {
		t.Errorf("get_context after checkout: taskID = %q", got)
	}

	if code := s.closeAndWait(); code != 0 {
		t.Errorf("server exited %d; stderr:\n%s", code, s.stderr)
	}
}

// commitAuthChange changes pkg/auth.go and commits it with agit
// commit, attaching the active context.
func commitAuthChange(t *testing.T, u *user, repo string) {
	t.Helper()

	path := filepath.Join(repo, "pkg", "auth.go")
	testutil.WriteFile(t, path, "package auth\n\nfunc Login() { rateLimit() }\n")
	u.git(repo, "add", "pkg/auth.go")
	u.mustAgit(repo, "commit", "-m", "Harden login")
}
