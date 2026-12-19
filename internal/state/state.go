package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"time"
)

type LogicDelta struct {
	SchemaVersion string `json:"schemaVersion"`
	Kind          string `json:"kind"`

	MCP MCPContext `json:"mcp"`

	AgentThinking AgentThinking `json:"agentThinking"`
	CodeReality   CodeReality   `json:"codeReality"`

	CreatedAt string `json:"createdAt"`
}

type MCPContext struct {
	SystemPrompt string        `json:"systemPrompt"`
	Resources    []MCPResource `json:"resources"`
	Tools        []MCPTool     `json:"tools,omitempty"`
}

type MCPResource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	MimeType    string `json:"mimeType,omitempty"`
	Description string `json:"description,omitempty"`
}

type MCPTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
}

type AgentThinking struct {
	IntentSummary string   `json:"intentSummary"`
	Assumptions   []string `json:"assumptions,omitempty"`
	OpenQuestions []string `json:"openQuestions,omitempty"`
	RiskFlags     []string `json:"riskFlags,omitempty"`
}

type CodeReality struct {
	ActiveFiles []string `json:"activeFiles"`
	GitStatus   string   `json:"gitStatus"`
	DiffStat    string   `json:"diffStat"`
}

// Sanitizer rewrites a captured delta (secret redaction, size caps) before
// it is hashed and serialized, so the contextID always matches the stored
// payload. The policy lives with the caller; state applies it in order.
type Sanitizer func(*LogicDelta)

func Capture(intent string, sanitizers ...Sanitizer) (*LogicDelta, string, []byte, error) {
	files, _ := gitPaths("diff", "--name-only", "--cached")
	status, _ := gitText(unquotedPaths("status", "--short")...)
	diffstat, _ := gitText(unquotedPaths("diff", "--cached", "--stat")...)

	return buildDelta(intent, files, status, diffstat, sanitizers)
}

// CaptureCommit captures the logic delta of an existing commit instead of
// the staged index. A post-commit hook runs after the index has been
// committed, so the staged view Capture reads is already empty there; the
// file list and diffstat come from the commit itself (first parent for
// merges, the full tree for a root commit). Like Capture it records file
// names and a diffstat only, never diff content.
func CaptureCommit(intent string, rev string, sanitizers ...Sanitizer) (*LogicDelta, string, []byte, error) {
	base := commitDiffBase(rev)
	files, _ := gitPaths(append(append([]string{}, base...), "--name-only")...)
	diffstat, _ := gitText(unquotedPaths(append(append([]string{}, base...), "--stat")...)...)
	// --no-optional-locks: never contend for the index lock from a hook.
	status, _ := gitText(unquotedPaths("--no-optional-locks", "status", "--short")...)

	return buildDelta(intent, files, status, diffstat, sanitizers)
}

// commitDiffBase returns the diff-tree invocation comparing rev with its
// first parent. Plain diff-tree prints nothing for merge commits, so
// merges compare against rev^1 explicitly.
func commitDiffBase(rev string) []string {
	parents, _ := gitText("rev-list", "--parents", "-n", "1", rev)
	if len(strings.Fields(parents)) > 2 {
		return []string{"diff-tree", "-r", rev + "^1", rev}
	}
	return []string{"diff-tree", "--no-commit-id", "-r", "--root", rev}
}

func buildDelta(intent string, files []string, status string, diffstat string, sanitizers []Sanitizer) (*LogicDelta, string, []byte, error) {
	prompt := os.Getenv("AGIT_SYSTEM_PROMPT")
	if prompt == "" {
		prompt = "unknown"
	}

	if intent == "" {
		intent = "No intent summary provided. Set AGIT_INTENT or use --intent."
	}

	delta := &LogicDelta{
		SchemaVersion: "agit.logic-delta.v0",
		Kind:          "logic_delta",
		MCP: MCPContext{
			SystemPrompt: prompt,
			Resources:    mapFilesToResources(files),
		},
		AgentThinking: AgentThinking{
			IntentSummary: intent,
		},
		CodeReality: CodeReality{
			ActiveFiles: files,
			GitStatus:   status,
			DiffStat:    diffstat,
		},
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}

	for _, sanitize := range sanitizers {
		sanitize(delta)
	}

	raw, err := json.Marshal(delta)
	if err != nil {
		return nil, "", nil, err
	}

	sum := sha256.Sum256(raw)
	contextID := "ctx_sha256:" + hex.EncodeToString(sum[:])

	pretty, err := json.MarshalIndent(delta, "", "  ")
	return delta, contextID, pretty, err
}

func mapFilesToResources(files []string) []MCPResource {
	res := make([]MCPResource, 0, len(files))
	for _, f := range files {
		res = append(res, MCPResource{
			URI:      "file://" + f,
			Name:     f,
			MimeType: "text/plain",
		})
	}
	return res
}

func gitText(args ...string) (string, error) {
	out, err := exec.Command("git", args...).Output()
	return strings.TrimSpace(string(out)), err
}

// unquotedPaths prefixes git args with core.quotePath=false, so text git
// prints for people (status, diffstat) shows non-ASCII file names as they
// are instead of as octal escapes.
func unquotedPaths(args ...string) []string {
	return append([]string{"-c", "core.quotePath=false"}, args...)
}

// gitPaths runs a git command that lists file names and returns them
// verbatim. Without -z git C-quotes names holding non-ASCII characters,
// quotes or control characters ("src/\303\274.go", with the quotes), and
// those escaped strings would be recorded as active files. args[0] is the
// git subcommand; -z goes right after it.
func gitPaths(args ...string) ([]string, error) {
	zargs := append([]string{args[0], "-z"}, args[1:]...)
	out, err := exec.Command("git", zargs...).Output()
	paths := []string{}
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, err
}
