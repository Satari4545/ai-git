package agit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

// AgentBridge is one coding-agent integration. It knows how to wire agit
// into the agent (Install), how to deliver restored checkout context to a
// running session (Feed), and how to ask the agent for fresh context JSON
// at commit time (Provide).
//
// New agents plug in by implementing this interface and calling
// RegisterBridge, usually from an init function in their own file.
// Nothing else in agit needs to change.
type AgentBridge interface {
	// Name is the CLI identifier, e.g. "codex".
	Name() string
	// DisplayName is the human-facing name used in prompts, e.g. "Codex".
	DisplayName() string
	// Install wires agit into the agent: provider command, native config,
	// and selecting this bridge via `git config agit.bridge`.
	Install() error
	// Feed delivers restored checkout context to the agent.
	Feed(ctx *RestoredCheckoutContext) error
	// Provide asks the agent for fresh context JSON. The caller parses
	// and normalizes the response; only the agent invocation differs.
	Provide() ([]byte, error)
}

var bridgeRegistry = map[string]AgentBridge{}

// RegisterBridge makes an agent bridge available under its Name.
func RegisterBridge(b AgentBridge) {
	bridgeRegistry[b.Name()] = b
}

// GetBridge returns the registered bridge for name, or an error naming
// 'agit bridge list' as the remedy.
func GetBridge(name string) (AgentBridge, error) {
	b, ok := bridgeRegistry[name]
	if !ok {
		return nil, fmt.Errorf("unknown bridge %q (see 'agit bridge list')", name)
	}
	return b, nil
}

// BridgeNames returns the registered bridge names, sorted.
func BridgeNames() []string {
	names := make([]string, 0, len(bridgeRegistry))
	for name := range bridgeRegistry {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ErrNoBridgeConfigured is returned by ActiveBridge when the repo has not
// selected an agent bridge.
var ErrNoBridgeConfigured = errors.New("no agent bridge configured; run 'agit bridge <agent> install' (see 'agit bridge list')")

// ActiveBridge returns the bridge selected by `git config agit.bridge`.
// There is no implicit default: running an agent CLI is a model call the
// user may pay for, so it only happens once they picked a bridge. For
// repos set up before agit.bridge existed, the bridge is inferred from an
// agit.contextCommand that a bridge install wrote.
func ActiveBridge() (AgentBridge, error) {
	name, _ := gitwrap.OutputQuiet("config", "--get", "agit.bridge")
	name = strings.TrimSpace(name)
	if name == "" {
		name = bridgeFromContextCommand()
		if name == "" {
			return nil, ErrNoBridgeConfigured
		}
	}
	b, err := GetBridge(name)
	if err != nil {
		return nil, fmt.Errorf("invalid agit.bridge %q: %w", name, err)
	}
	return b, nil
}

// bridgeFromContextCommand returns the bridge whose install wrote the
// current agit.contextCommand ("agit bridge <name> provider"), or "" when
// the command is anything else.
func bridgeFromContextCommand() string {
	command, _ := gitwrap.OutputQuiet("config", "--get", "agit.contextCommand")
	return bridgeNameFromCommand(command)
}

// bridgeNameFromCommand returns the registered bridge a provider command
// runs ("agit bridge <name> provider"), or "".
func bridgeNameFromCommand(command string) string {
	name, ok := strings.CutPrefix(strings.TrimSpace(command), "agit bridge ")
	if !ok {
		return ""
	}
	name, ok = strings.CutSuffix(name, " provider")
	if !ok {
		return ""
	}
	if _, registered := bridgeRegistry[name]; !registered {
		return ""
	}
	return name
}

var bridgeExecutables = map[string]func() string{}

// registerBridgeExecutable records how to locate a bridge's CLI executable.
// Each bridge calls it from its own init alongside RegisterBridge, so PATH
// probing (doctor, init suggestions) reuses the canonical per-bridge
// definition instead of hardcoding executable names a second time.
func registerBridgeExecutable(name string, executable func() string) {
	bridgeExecutables[name] = executable
}

// BridgeExecutable returns the platform-specific CLI executable name for a
// registered bridge, e.g. "codex", or "codex.cmd" on Windows.
func BridgeExecutable(name string) (string, error) {
	executable, ok := bridgeExecutables[name]
	if !ok {
		return "", fmt.Errorf("no CLI executable registered for bridge %q", name)
	}
	return executable(), nil
}

const bridgeUsage = `usage: agit bridge list
       agit bridge <agent> install|provider|feed
       agit bridge <agent> session set <id>|get|unset|list
       agit bridge claude-code hook [--plugin]`

// Bridge implements `agit bridge`: generic verbs dispatch through the
// registry, while agent-specific verbs (codex session) keep working.
func Bridge(args []string) error {
	if len(args) == 0 {
		fmt.Println(bridgeUsage)
		return nil
	}

	if args[0] == "list" {
		for _, name := range BridgeNames() {
			fmt.Println(name)
		}
		return nil
	}

	name := args[0]

	// Session management for bridges whose CLI can inject into a live
	// session (codex, cursor, pi, gemini, opencode). Each keeps its own git config key
	// and env override, so the verb stays agent-scoped.
	if len(args) > 1 && args[1] == "session" {
		switch name {
		case "codex":
			return bridgeSessionCommand(name, "Codex", "agit.codexSession", "--last", args[2:])
		case "cursor":
			return bridgeSessionCommand(name, "Cursor", "agit.cursorSession", "--continue", args[2:])
		case "pi":
			return bridgeSessionCommand(name, "Pi", "agit.piSession", "--continue", args[2:])
		case "gemini":
			return bridgeSessionCommand(name, "Gemini CLI", "agit.geminiSession", "--resume latest", args[2:])
		case "opencode":
			return bridgeSessionCommand(name, "OpenCode", "agit.opencodeSession", "--continue", args[2:])
		}
	}

	// The Claude Code SessionStart hook entry point.
	if name == "claude-code" && len(args) > 1 && args[1] == "hook" {
		return claudeCodeHook(args[2:])
	}

	b, err := GetBridge(name)
	if err != nil {
		return fmt.Errorf("%w\n%s", err, bridgeUsage)
	}

	if len(args) < 2 {
		fmt.Println(bridgeUsage)
		return nil
	}

	switch args[1] {
	case "install":
		return b.Install()
	case "feed":
		return feedViaBridge(b)
	case "provider":
		return provideViaBridge(b)
	default:
		fmt.Println(bridgeUsage)
		return nil
	}
}

func feedViaBridge(b AgentBridge) error {
	ctx, err := LoadCheckoutContext()
	if err != nil {
		return err
	}
	return b.Feed(ctx)
}

// feedPromptContext renders the checkout context as the prompt used by
// bridges that inject it into a live agent session.
func feedPromptContext(ctx *RestoredCheckoutContext) (string, error) {
	raw, err := json.MarshalIndent(ctx, "", "  ")
	if err != nil {
		return "", err
	}
	// Redacted on the way to the agent: the note may be a teammate's.
	raw = redactJSONStrings(raw)

	return "The user just checked out a branch. Read this ai-git restored checkout context and use it as working context for future coding help. Do not summarize it back unless asked.\n\n" + string(raw), nil
}

// bridgeSessionCommand implements `agit bridge <agent> session
// set <id>|get|unset|list`: it pins which live session Feed and the provider
// target, defaulting to the bridge's "latest session" flag when unset.
// `list` shows the bridge's live sessions for the current repo.
func bridgeSessionCommand(name string, displayName string, configKey string, latestFlag string, args []string) error {
	if len(args) == 1 && args[0] == "list" {
		return listBridgeSessions(name, displayName)
	}

	if len(args) == 2 && args[0] == "set" {
		if err := gitwrapRunConfig(configKey, args[1]); err != nil {
			return err
		}
		fmt.Printf("agit: %s session configured\n", displayName)
		return nil
	}

	if len(args) == 1 && args[0] == "get" {
		sessionID, _ := gitwrapOutputConfig(configKey)
		if sessionID == "" {
			fmt.Printf("No %s session configured. Provider will use %s.\n", displayName, latestFlag)
			return nil
		}
		fmt.Println(sessionID)
		return nil
	}

	if len(args) == 1 && args[0] == "unset" {
		_ = gitwrapUnsetConfig(configKey)
		fmt.Printf("agit: %s session unset\n", displayName)
		return nil
	}

	fmt.Printf("usage: agit bridge %s session set <id>|get|unset|list\n", name)
	return nil
}

func provideViaBridge(b AgentBridge) error {
	raw, err := b.Provide()
	if err != nil {
		return err
	}
	normalized, err := normalizeProviderContext(raw, b.Name())
	if err != nil {
		return err
	}
	fmt.Println(string(normalized))
	return nil
}

// normalizeProviderContext parses the agent's raw response and stamps the
// bridge name as provider when the agent did not name one itself.
func normalizeProviderContext(raw []byte, providerName string) ([]byte, error) {
	ctx, err := ParseAgentContextJSON(raw)
	if err != nil {
		return nil, err
	}
	ctx.Provider = firstNonEmpty(ctx.Provider, providerName)
	return json.Marshal(ctx)
}

// bridgeSessionID resolves a pinned agent session id: explicit env
// override first, then the repo's git config. Empty means "use the
// agent's default latest-session resolution".
func bridgeSessionID(envKey, configKey string) string {
	if sessionID := os.Getenv(envKey); sessionID != "" {
		return sessionID
	}

	sessionID, _ := gitwrapOutputConfig(configKey)
	return sessionID
}

// bridgeExecutableName returns the platform-specific executable name for a
// bridge CLI, appending the Windows extension when needed.
func bridgeExecutableName(stem, windowsExt string) string {
	if runtime.GOOS == "windows" {
		return stem + windowsExt
	}
	return stem
}

// installBridgeProvider wires the standard bridge install: the provider
// command and bridge selection in git config, plus the MCP follow-up hint.
// Bridges with extra install steps (Claude Code's SessionStart hook) keep
// their own Install.
func installBridgeProvider(b AgentBridge) error {
	if err := gitwrapRunConfig("agit.contextCommand", "agit bridge "+b.Name()+" provider"); err != nil {
		return err
	}
	if err := gitwrapRunConfig("agit.bridge", b.Name()); err != nil {
		return err
	}

	fmt.Printf("agit: %s context provider configured\n", b.DisplayName())
	fmt.Printf("agit: run 'agit mcp install %s' so %s can also restore/read context through MCP\n", mcpInstallTarget(b.Name()), b.DisplayName())
	return nil
}

// runBridgeFeed runs the bridge CLI to deliver restored checkout context
// to a live session. extraEnv entries are appended to the process
// environment. The success signal is the exit code, not stdout: feed
// prompts ask the model to stay quiet, and anything the CLI prints around
// the model turn (version checks, session banners) is noise, so stderr is
// only surfaced when the command fails.
func runBridgeFeed(b AgentBridge, args []string, extraEnv []string) error {
	executable, err := BridgeExecutable(b.Name())
	if err != nil {
		return err
	}

	cmd, err := agentCommand(context.Background(), executable, args...)
	if err != nil {
		return fmt.Errorf("%s checkout feed failed: %w", b.DisplayName(), err)
	}
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		return fmt.Errorf("%s checkout feed failed: %s", b.DisplayName(), message)
	}

	fmt.Printf("agit: fed checkout context to %s\n", b.DisplayName())
	return nil
}

// runBridgeProvide runs the bridge CLI to ask for fresh context JSON and
// returns its stdout for the caller to parse. extraEnv entries are appended
// to the process environment.
func runBridgeProvide(b AgentBridge, args []string, extraEnv []string) ([]byte, error) {
	executable, err := BridgeExecutable(b.Name())
	if err != nil {
		return nil, err
	}

	cmd, err := agentCommand(context.Background(), executable, args...)
	if err != nil {
		return nil, fmt.Errorf("%s context bridge failed: %w", b.DisplayName(), err)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}

	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		return nil, fmt.Errorf("%s context bridge failed: %s", b.DisplayName(), message)
	}

	return stdout.Bytes(), nil
}

// bridgeContextPrompt renders the standard commit-time context prompt,
// stamped with the bridge's provider name. repoState describes which
// session/repo state the model should read; it varies slightly per bridge.
func bridgeContextPrompt(provider, repoState string) string {
	return `Return ONLY a JSON object for ai-git agent context. Do not include markdown or commentary.

Use this schema:
{
  "provider": "` + provider + `",
  "intent": "short task intent",
  "message": "suggested git commit message",
  "files": ["path/to/file"],
  "planned": "planned change summary",
  "actual": "actual change summary",
  "decisions": ["important decision"],
  "risks": ["risk or caveat"],
  "nextSteps": ["useful next step"]
}

` + repoState + ` Do not include hidden chain-of-thought. Keep values concise and auditable.`
}
