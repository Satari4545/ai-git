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

// Capture captures the logic delta of the staged index: what a plain
// `git commit` would commit.
func Capture(intent string, sanitizers ...Sanitizer) (*LogicDelta, string, []byte, error) {
	return CaptureSnapshot(intent, IndexSnapshot{}, sanitizers...)
}

// IndexSnapshot says where to read what a commit will contain before the
// commit exists. The zero value is the repository's index compared with
// HEAD, which is what Capture reads.
type IndexSnapshot struct {
	// IndexFile is an index file to read instead of the one git would
	// use (it becomes GIT_INDEX_FILE): for example a temporary copy that
	// holds what `git commit -a` or `git commit <path>` will stage.
	IndexFile string
	// Base is the commit (or tree) the index is compared with. Empty
	// means HEAD, or the empty tree before the first commit. An amend
	// compares with the parent of the commit it replaces.
	Base string
}

// CaptureSnapshot captures the logic delta of the commit snap describes.
// Like Capture it records file names, status letters and a diffstat only,
// never diff content. It never writes the index.
func CaptureSnapshot(intent string, snap IndexSnapshot, sanitizers ...Sanitizer) (*LogicDelta, string, []byte, error) {
	var env []string
	if snap.IndexFile != "" {
		env = []string{"GIT_INDEX_FILE=" + snap.IndexFile}
	}
	var base []string
	if snap.Base != "" {
		base = []string{snap.Base, "--"}
	}

	files, _ := gitPathsEnv(env, append([]string{"diff", "--cached", "--name-only"}, base...)...)
	// --no-optional-locks: reading the status must not rewrite the index
	// (the user's, or one git holds locked while a commit hook runs).
	status, _ := gitTextEnv(env, unquotedPaths("--no-optional-locks", "status", "--short")...)
	diffstat, _ := gitTextEnv(env, unquotedPaths(append([]string{"diff", "--cached", "--stat"}, base...)...)...)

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
	return gitTextEnv(nil, args...)
}

// gitTextEnv is gitText with extra environment variables.
func gitTextEnv(env []string, args ...string) (string, error) {
	out, err := gitCommand(env, args...).Output()
	return strings.TrimSpace(string(out)), err
}

func gitCommand(env []string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	return cmd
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
	return gitPathsEnv(nil, args...)
}

// gitPathsEnv is gitPaths with extra environment variables.
func gitPathsEnv(env []string, args ...string) ([]string, error) {
	zargs := append([]string{args[0], "-z"}, args[1:]...)
	out, err := gitCommand(env, zargs...).Output()
	paths := []string{}
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, err
}
