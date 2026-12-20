package agit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"slices"
)

type MCPRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type MCPResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id"`
	Result  any       `json:"result,omitempty"`
	Error   *MCPError `json:"error,omitempty"`
}

type MCPError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// mcpProtocolVersions are the MCP revisions this server implements,
// newest first. A tools-only server speaks all of them the same way
// (tools/list, tools/call with text content and isError, ping).
var mcpProtocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// negotiateProtocolVersion follows the lifecycle spec: answer with the
// client's requested version when supported, otherwise with the latest
// version this server supports (the client then decides whether to stay).
func negotiateProtocolVersion(params json.RawMessage) string {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	if slices.Contains(mcpProtocolVersions, p.ProtocolVersion) {
		return p.ProtocolVersion
	}
	return mcpProtocolVersions[0]
}

// buildVersion is the agit release this binary reports, e.g. in the MCP
// serverInfo. main sets it from its -ldflags version via SetVersion.
var buildVersion = "dev"

// SetVersion records the build version for the places that report it.
// An empty value keeps the "dev" default.
func SetVersion(v string) {
	if v != "" {
		buildVersion = v
	}
}

func MCPServe() error {
	return serveMCP(os.Stdin, os.Stdout)
}

// JSON-RPC 2.0 error codes for messages the server cannot dispatch.
const (
	rpcParseError     = -32700 // not valid JSON
	rpcInvalidRequest = -32600 // valid JSON, but not a valid request object
)

type mcpMessageKind int

const (
	mcpRequestMessage mcpMessageKind = iota
	mcpNotification
	mcpIgnored // a response: this server sends no requests, so none is expected
	mcpInvalidRequest
	mcpParseError
)

// parseMCPMessage classifies one line per JSON-RPC 2.0. Invalid JSON is a
// parse error. Valid JSON that is not a request object (an array, a
// scalar, null, an object without a string method, or an id that is not a
// string or number) is an invalid request; errID is the request's id when
// it could be read, else nil. MCP forbids a null id, so it is invalid too.
// Batches (arrays) are not supported: MCP 2025-06-18 removed them.
func parseMCPMessage(line []byte) (req MCPRequest, kind mcpMessageKind, errID any, errMessage string) {
	if !json.Valid(line) {
		return req, mcpParseError, nil, ""
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(line, &obj); err != nil || obj == nil {
		if line[0] == '[' {
			return req, mcpInvalidRequest, nil, "invalid request: batch requests are not supported"
		}
		return req, mcpInvalidRequest, nil, "invalid request: expected a JSON-RPC request object"
	}

	rawID, hasID := obj["id"]
	id, idOK := decodeRPCID(rawID)
	if hasID && idOK {
		errID = id
	}

	rawMethod, hasMethod := obj["method"]
	if !hasMethod {
		_, hasResult := obj["result"]
		_, hasError := obj["error"]
		if hasResult || hasError {
			return req, mcpIgnored, nil, ""
		}
		return req, mcpInvalidRequest, errID, "invalid request: missing method"
	}
	var method string
	if err := json.Unmarshal(rawMethod, &method); err != nil {
		return req, mcpInvalidRequest, errID, "invalid request: method must be a string"
	}
	if hasID && !idOK {
		return req, mcpInvalidRequest, nil, "invalid request: id must be a string or a number"
	}

	_ = json.Unmarshal(obj["jsonrpc"], &req.JSONRPC)
	req.Method = method
	req.Params = obj["params"]
	if !hasID {
		return req, mcpNotification, nil, ""
	}
	req.ID = id
	return req, mcpRequestMessage, nil, ""
}

// decodeRPCID reads a request id: a string, or a number kept as written so
// large integer ids round-trip exactly.
func decodeRPCID(raw json.RawMessage) (any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var id any
	if err := dec.Decode(&id); err != nil {
		return nil, false
	}
	switch id.(type) {
	case string, json.Number:
		return id, true
	default:
		return nil, false
	}
}

func serveMCP(r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	// The default 64KB line cap aborts the server on one long JSON-RPC
	// line; agent context payloads can legitimately exceed it.
	scanner.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	s := &mcpSession{out: w}

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			// A blank line is not a message: nothing to answer.
			continue
		}

		req, kind, errID, errMessage := parseMCPMessage(line)
		switch kind {
		case mcpParseError:
			s.writeError(nil, rpcParseError, "parse error")
			continue
		case mcpInvalidRequest:
			s.writeError(errID, rpcInvalidRequest, errMessage)
			continue
		case mcpNotification, mcpIgnored:
			continue
		}

		switch req.Method {
		case "initialize":
			s.writeResult(req.ID, map[string]any{
				"protocolVersion": negotiateProtocolVersion(req.Params),
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "agit",
					"version": buildVersion,
				},
			})

		case "ping":
			// The receiver MUST answer a ping with an empty result.
			s.writeResult(req.ID, map[string]any{})

		case "tools/list":
			s.writeResult(req.ID, map[string]any{
				"tools": []map[string]any{
					{
						"name":        "record_context",
						"description": "Record the active AI coding agent context for the current Git repository.",
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"provider": map[string]any{
									"type":        "string",
									"description": "Agent provider, e.g. codex, claude, cursor.",
								},
								"intent": map[string]any{
									"type":        "string",
									"description": "Short summary of what the agent is trying to do.",
								},
								"message": map[string]any{
									"type":        "string",
									"description": "Suggested Git commit message.",
								},
								"files": map[string]any{
									"type":        "string",
									"description": "Comma-separated active file list.",
								},
								"taskID": map[string]any{
									"type":        "string",
									"description": "External task or ticket ID.",
								},
								"repo": map[string]any{
									"type":        "string",
									"description": "Repository identifier or remote URL.",
								},
								"branch": map[string]any{
									"type":        "string",
									"description": "Current Git branch.",
								},
								"baseCommit": map[string]any{
									"type":        "string",
									"description": "Commit SHA the agent started from.",
								},
								"planned": map[string]any{
									"type":        "string",
									"description": "Planned logic delta.",
								},
								"actual": map[string]any{
									"type":        "string",
									"description": "Actual code delta.",
								},
								"decisions": map[string]any{
									"type":        "string",
									"description": "Comma-separated important decisions.",
								},
								"risks": map[string]any{
									"type":        "string",
									"description": "Comma-separated risks or caveats.",
								},
								"nextSteps": map[string]any{
									"type":        "string",
									"description": "Comma-separated suggested next steps.",
								},
							},
							"required": []string{"intent"},
						},
					},
					{
						"name":        "get_context",
						"description": "Read AGIT context restored from the currently checked-out commit.",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{},
						},
					},
					{
						"name":        "get_git_state",
						"description": "Read current Git repo state so an agent can record accurate context.",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{},
						},
					},
					{
						"name":        "get_context_status",
						"description": "Read active agent context freshness, whether it was already attached to a commit (activeContextConsumed: record new context before the next commit), and Git state.",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{},
						},
					},
					{
						"name":        "get_history",
						"description": "Read past AGIT context on a branch, newest first. Use this to see what was done previously on the branch (e.g. what we did yesterday) and continue from where work stopped. Only commits with recorded agent context are returned.",
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"n": map[string]any{
									"type":        "integer",
									"description": "Max number of context entries to return. Defaults to 10, capped at 50.",
								},
								"branch": map[string]any{
									"type":        "string",
									"description": "Branch to read history from. Defaults to the current branch.",
								},
								"since": map[string]any{
									"type":        "string",
									"description": "Only include commits after this date (git date format, e.g. \"yesterday\", \"2026-09-01\").",
								},
							},
						},
					},
					whyToolSpec(),
				},
			})

		case "tools/call":
			s.handleToolCall(req)

		default:
			s.writeError(req.ID, -32601, "method not found")
		}
	}

	return scanner.Err()
}

type mcpSession struct {
	out io.Writer
}

func (s *mcpSession) handleToolCall(req MCPRequest) {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}

	if err := json.Unmarshal(req.Params, &params); err != nil {
		s.writeError(req.ID, -32602, "invalid params")
		return
	}

	switch params.Name {
	case "record_context":
		s.handleRecordContext(req.ID, params.Arguments)
	case "get_context":
		s.handleGetContext(req.ID)
	case "get_git_state":
		s.handleGetGitState(req.ID)
	case "get_context_status":
		s.handleGetContextStatus(req.ID)
	case "get_history":
		s.handleGetHistory(req.ID, params.Arguments)
	case "get_context_for_files":
		s.handleGetContextForFiles(req.ID, params.Arguments)
	default:
		s.writeError(req.ID, -32602, "unknown tool: "+params.Name)
	}
}

func (s *mcpSession) handleRecordContext(id any, arguments map[string]any) {
	args := []string{}

	addArg := func(flag string, value any) {
		if value == nil {
			return
		}
		s, ok := value.(string)
		if !ok || s == "" {
			return
		}
		args = append(args, flag, s)
	}

	addArg("--provider", arguments["provider"])
	addArg("--task-id", arguments["taskID"])
	addArg("--repo", arguments["repo"])
	addArg("--branch", arguments["branch"])
	addArg("--base-commit", arguments["baseCommit"])
	addArg("--intent", arguments["intent"])
	addArg("--message", arguments["message"])
	addArg("--files", arguments["files"])
	addArg("--planned", arguments["planned"])
	addArg("--actual", arguments["actual"])
	addArg("--decisions", arguments["decisions"])
	addArg("--risks", arguments["risks"])
	addArg("--next-steps", arguments["nextSteps"])

	os.Setenv("AGIT_MCP_SILENT", "1")
	defer os.Unsetenv("AGIT_MCP_SILENT")

	if err := AgentWrite(args); err != nil {
		s.writeToolError(id, err.Error())
		return
	}

	s.writeResult(id, map[string]any{
		"content": []map[string]any{
			{
				"type": "text",
				"text": "agit recorded agent context successfully.",
			},
		},
	})
}

func (s *mcpSession) handleGetGitState(id any) {
	raw, err := json.MarshalIndent(BuildGitState(), "", "  ")
	if err != nil {
		s.writeToolError(id, err.Error())
		return
	}

	s.writeTextResult(id, string(raw))
}

func (s *mcpSession) handleGetContextStatus(id any) {
	status, err := BuildContextStatus()
	if err != nil {
		s.writeToolError(id, err.Error())
		return
	}

	raw, err := json.MarshalIndent(status, "", "  ")
	if err != nil {
		s.writeToolError(id, err.Error())
		return
	}

	s.writeTextResult(id, string(raw))
}

func (s *mcpSession) handleGetContext(id any) {
	raw, ok, err := LoadCheckoutContextRaw()
	if err != nil {
		s.writeToolError(id, err.Error())
		return
	}

	if !ok {
		s.writeTextResult(id, "No checkout context has been restored. Run `agit checkout <branch>` on a commit with AGIT notes.")
		return
	}

	// Redacted on the way out: the note may be a teammate's (privacy.go).
	s.writeTextResult(id, string(redactJSONStrings(raw)))
}

func (s *mcpSession) handleGetHistory(id any, arguments map[string]any) {
	n := defaultHistoryCount
	if v, ok := arguments["n"]; ok && v != nil {
		f, ok := v.(float64)
		if !ok {
			s.writeError(id, -32602, "invalid params: n must be a number")
			return
		}
		n = int(f)
	}
	branch, _ := arguments["branch"].(string)
	since, _ := arguments["since"].(string)

	entries, err := GetHistory(n, branch, since)
	if err != nil {
		s.writeToolError(id, err.Error())
		return
	}

	raw, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		s.writeToolError(id, err.Error())
		return
	}
	s.writeTextResult(id, string(raw))
}

func (s *mcpSession) writeTextResult(id any, text string) {
	s.writeResult(id, map[string]any{
		"content": []map[string]any{
			{
				"type": "text",
				"text": text,
			},
		},
	})
}

// writeToolError reports a failure while running a tool as a tool
// execution error: a normal result with isError set, which clients hand to
// the model so it can correct itself. JSON-RPC errors are reserved for
// protocol problems (unknown tool, malformed arguments).
func (s *mcpSession) writeToolError(id any, message string) {
	s.writeResult(id, map[string]any{
		"content": []map[string]any{
			{
				"type": "text",
				"text": message,
			},
		},
		"isError": true,
	})
}

func (s *mcpSession) writeResult(id any, result any) {
	resp := MCPResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	}

	s.writeJSON(resp)
}

func (s *mcpSession) writeError(id any, code int, message string) {
	resp := MCPResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error: &MCPError{
			Code:    code,
			Message: message,
		},
	}

	s.writeJSON(resp)
}

func (s *mcpSession) writeJSON(v any) {
	raw, _ := json.Marshal(v)
	raw = append(raw, '\n')
	s.out.Write(raw)
}
