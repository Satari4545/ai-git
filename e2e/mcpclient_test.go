package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// mcpServer is a running `agit mcp serve` driven over stdio exactly as an
// MCP client drives it: newline-delimited JSON-RPC 2.0 on stdin/stdout.
// Every stdout line is checked to be a well-formed JSON-RPC response, so
// any stray print on stdout (which breaks real clients) fails the test.
type mcpServer struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan string
	exited chan struct{}
	stderr *lockedBuffer
	nextID int
	closed bool
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type rpcResponse struct {
	ID     json.RawMessage
	Result json.RawMessage
	Error  *rpcError
	Raw    string
}

type toolContent struct {
	Type string  `json:"type"`
	Text *string `json:"text"`
}

type toolResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError"`
}

// text joins the text of every content item.
func (r toolResult) text() string {
	var parts []string
	for _, c := range r.Content {
		if c.Text != nil {
			parts = append(parts, *c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// startMCP launches `agit mcp serve` in dir.
func (u *user) startMCP(dir string) *mcpServer {
	u.t.Helper()
	return u.startMCPCommand(dir, agitBin(u.t), "mcp", "serve")
}

// startMCPCommand launches an MCP server from a client-style command line,
// such as the command and args `agit mcp install` wrote into a client's
// config.
func (u *user) startMCPCommand(dir, name string, args ...string) *mcpServer {
	u.t.Helper()

	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = u.environ()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		u.t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		u.t.Fatal(err)
	}
	s := &mcpServer{
		t:      u.t,
		cmd:    cmd,
		stdin:  stdin,
		lines:  make(chan string, 4096),
		exited: make(chan struct{}),
		stderr: &lockedBuffer{},
	}
	cmd.Stderr = s.stderr
	if err := cmd.Start(); err != nil {
		u.t.Fatalf("start MCP server %s %q: %v", name, args, err)
	}

	go func() {
		r := bufio.NewReaderSize(stdout, 1<<20)
		for {
			line, err := r.ReadString('\n')
			if line != "" {
				s.lines <- line
			}
			if err != nil {
				close(s.lines)
				break
			}
		}
		_ = cmd.Wait()
		close(s.exited)
	}()

	u.t.Cleanup(func() {
		if !s.closed {
			_ = s.stdin.Close()
		}
		select {
		case <-s.exited:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-s.exited
		}
	})
	return s
}

func (s *mcpServer) sendLine(line string) {
	s.t.Helper()

	if _, err := io.WriteString(s.stdin, line+"\n"); err != nil {
		s.t.Fatalf("write to MCP server: %v\nstderr:\n%s", err, s.stderr)
	}
}

func (s *mcpServer) send(msg any) {
	s.t.Helper()

	raw, err := json.Marshal(msg)
	if err != nil {
		s.t.Fatal(err)
	}
	s.sendLine(string(raw))
}

// next reads the next stdout line and checks it is one well-formed
// JSON-RPC 2.0 response object.
func (s *mcpServer) next() rpcResponse {
	s.t.Helper()

	var line string
	select {
	case l, ok := <-s.lines:
		if !ok {
			s.t.Fatalf("MCP server closed stdout; stderr:\n%s", s.stderr)
		}
		line = l
	case <-time.After(30 * time.Second):
		s.t.Fatalf("MCP server sent nothing for 30s; stderr:\n%s", s.stderr)
	}

	trimmed := strings.TrimRight(line, "\r\n")
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		s.t.Fatalf("MCP server wrote a non-JSON stdout line (breaks stdio clients): %q", line)
	}
	if string(obj["jsonrpc"]) != `"2.0"` {
		s.t.Errorf("response must carry jsonrpc \"2.0\": %s", trimmed)
	}
	if _, ok := obj["method"]; ok {
		s.t.Errorf("server sent a request or notification, none expected: %s", trimmed)
	}
	id, hasID := obj["id"]
	if !hasID {
		s.t.Errorf("response must carry an id (null for parse errors): %s", trimmed)
	}
	result, hasResult := obj["result"]
	rawErr, hasError := obj["error"]
	if hasResult == hasError {
		s.t.Errorf("response must have exactly one of result and error: %s", trimmed)
	}
	resp := rpcResponse{ID: id, Result: result, Raw: trimmed}
	if hasError {
		resp.Error = &rpcError{}
		if err := json.Unmarshal(rawErr, resp.Error); err != nil {
			s.t.Errorf("error member is not an object: %s", trimmed)
		}
	}
	return resp
}

// request sends a request with a fresh numeric id and returns its
// response, which must be the next message and carry the same id.
func (s *mcpServer) request(method string, params any) rpcResponse {
	s.t.Helper()

	s.nextID++
	msg := map[string]any{"jsonrpc": "2.0", "id": s.nextID, "method": method}
	if params != nil {
		msg["params"] = params
	}
	s.send(msg)
	resp := s.next()
	if string(resp.ID) != strconv.Itoa(s.nextID) {
		s.t.Fatalf("%s: response id %s, want %d: %s", method, resp.ID, s.nextID, resp.Raw)
	}
	return resp
}

func (s *mcpServer) notify(method string, params any) {
	s.t.Helper()

	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	s.send(msg)
}

// initialize runs the MCP handshake: initialize, then the initialized
// notification.
func (s *mcpServer) initialize(version string) map[string]any {
	s.t.Helper()

	resp := s.request("initialize", map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"roots": map[string]any{"listChanged": true}},
		"clientInfo":      map[string]any{"name": "agit-e2e", "version": "1.0.0"},
	})
	if resp.Error != nil {
		s.t.Fatalf("initialize %s failed: %s", version, resp.Raw)
	}
	var result map[string]any
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		s.t.Fatalf("initialize result is not an object: %s", resp.Raw)
	}
	s.notify("notifications/initialized", nil)
	return result
}

// callTool calls a tool and returns the raw response.
func (s *mcpServer) callTool(name string, args any) rpcResponse {
	s.t.Helper()

	params := map[string]any{"name": name}
	if args != nil {
		params["arguments"] = args
	}
	return s.request("tools/call", params)
}

// toolResultOf decodes a tools/call result and checks the content shape
// MCP requires: a non-empty content array of text items.
func (s *mcpServer) toolResultOf(name string, resp rpcResponse) toolResult {
	s.t.Helper()

	if resp.Error != nil {
		s.t.Fatalf("%s: want a tool result, got JSON-RPC error %d %q", name, resp.Error.Code, resp.Error.Message)
	}
	var result toolResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		s.t.Fatalf("%s: result is not a CallToolResult: %s", name, resp.Raw)
	}
	if len(result.Content) == 0 {
		s.t.Fatalf("%s: result has no content: %s", name, resp.Raw)
	}
	for _, c := range result.Content {
		if c.Type != "text" || c.Text == nil {
			s.t.Errorf("%s: content items must be {type:\"text\", text:...}: %s", name, resp.Raw)
		}
	}
	return result
}

// tool calls a tool that must succeed and returns its text.
func (s *mcpServer) tool(name string, args any) string {
	s.t.Helper()

	result := s.toolResultOf(name, s.callTool(name, args))
	if result.IsError {
		s.t.Fatalf("%s: unexpected tool error: %s", name, result.text())
	}
	return result.text()
}

// toolJSON calls a tool whose text is JSON and decodes it.
func (s *mcpServer) toolJSON(name string, args any) any {
	s.t.Helper()
	return decodeJSON(s.t, s.tool(name, args))
}

// toolError calls a tool that must fail as a tool execution error
// (result.isError, readable by the model) and returns the error text.
func (s *mcpServer) toolError(name string, args any) string {
	s.t.Helper()

	result := s.toolResultOf(name, s.callTool(name, args))
	if !result.IsError {
		s.t.Fatalf("%s %v: want isError result, got success: %s", name, args, result.text())
	}
	return result.text()
}

// protocolError calls a tool that must fail with a JSON-RPC error.
func (s *mcpServer) protocolError(name string, args any) *rpcError {
	s.t.Helper()

	resp := s.callTool(name, args)
	if resp.Error == nil {
		s.t.Fatalf("%s %v: want JSON-RPC error, got %s", name, args, resp.Raw)
	}
	return resp.Error
}

// closeAndWait closes stdin, as MCP clients do to shut a stdio server
// down, and returns the server's exit code.
func (s *mcpServer) closeAndWait() int {
	s.t.Helper()

	s.closed = true
	_ = s.stdin.Close()
	select {
	case <-s.exited:
	case <-time.After(15 * time.Second):
		s.t.Fatalf("MCP server did not exit within 15s of stdin EOF")
	}
	for line := range s.lines {
		s.t.Errorf("MCP server wrote after the last request: %q", line)
	}
	return s.cmd.ProcessState.ExitCode()
}
