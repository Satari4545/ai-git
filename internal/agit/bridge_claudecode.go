package agit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

func init() {
	RegisterBridge(claudeCodeBridge{})
	registerBridgeExecutable("claude-code", claudeCodeExecutable)
}

// claudeCodeBridge is the AgentBridge implementation for Claude Code.
//
// Unlike Codex, Claude Code has no "resume session and inject" CLI, so
// checkout handoff uses the native SessionStart hook: Install registers
// `agit bridge claude-code hook` in ~/.claude/settings.json, and the hook
// injects a compact summary of the restored checkout context at the start
// of every Claude Code session in the repo. Commit-time context comes from
// `claude -p --output-format json`, whose envelope carries the model's
// response in the `result` field.
type claudeCodeBridge struct{}

var _ AgentBridge = claudeCodeBridge{}

func (claudeCodeBridge) Name() string        { return "claude-code" }
func (claudeCodeBridge) DisplayName() string { return "Claude Code" }

func (claudeCodeBridge) Install() error {
	// Install the hook before touching git config: if the settings file
	// is corrupt or unwritable, fail without leaving a half-installed
	// bridge behind.
	if err := installClaudeCodeSessionStartHook(); err != nil {
		return err
	}
	if err := gitwrapRunConfig("agit.contextCommand", "agit bridge claude-code provider"); err != nil {
		return err
	}
	if err := gitwrapRunConfig("agit.bridge", "claude-code"); err != nil {
		return err
	}

	fmt.Println("agit: Claude Code context provider configured")
	fmt.Println("agit: checkout context will be injected at each Claude Code session start")
	return nil
}

// Provide asks Claude Code for fresh context JSON via print mode, then
// extracts the model's answer from the CLI's JSON envelope.
func (claudeCodeBridge) Provide() ([]byte, error) {
	out, err := runBridgeProvide(claudeCodeBridge{},
		[]string{"-p", "--output-format", "json", claudeCodeContextPrompt()}, nil)
	if err != nil {
		return nil, err
	}

	var envelope struct {
		Result string `json:"result"`
	}
	if err := json.Unmarshal(out, &envelope); err != nil {
		return nil, fmt.Errorf("Claude Code did not return a JSON envelope: %w", err)
	}
	if strings.TrimSpace(envelope.Result) == "" {
		return nil, fmt.Errorf("Claude Code returned an empty result")
	}

	return extractJSONObject([]byte(envelope.Result))
}

// Feed writes the same compact summary the SessionStart hook injects to
// claude-code-feed.md. Claude Code has no session-injection CLI, so the
// hook delivers it automatically at the next session start; the file
// covers manual paste in the meantime.
func (claudeCodeBridge) Feed(ctx *RestoredCheckoutContext) error {
	text := renderClaudeCodeCheckoutContext(ctx)

	path := filepath.Join(agitStateDir(), "claude-code-feed.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return err
	}

	fmt.Println("agit: checkout context written to .agit/state/claude-code-feed.md")
	fmt.Println("agit: it is also injected automatically at your next Claude Code session start")
	return nil
}

func claudeCodeExecutable() string {
	return bridgeExecutableName("claude", ".cmd")
}

func claudeCodeContextPrompt() string {
	return bridgeContextPrompt("claude-code", "Use the current repository state (git status, recent commits, diffs).")
}

// claudeCodePluginFlag marks the copy of the hook that the agit Claude Code
// plugin runs (plugins/agit/hooks/hooks.json).
const claudeCodePluginFlag = "--plugin"

// claudeCodeHook implements `agit bridge claude-code hook [--plugin]`, the
// command Install registers as a SessionStart hook. Claude Code adds a
// SessionStart hook's plain-text stdout (exit 0) to the new session's
// context, so the hook prints the compact Markdown summary of the restored
// checkout context. It never starts with "{", which Claude Code would
// parse as hook JSON. With no restored context it stays silent rather than
// injecting stale text.
//
// The plugin's copy passes --plugin and stays silent when the native hook
// is also registered in ~/.claude/settings.json: Claude Code runs a
// plugin hook and a settings hook separately even when both run the same
// command, so the session would get the summary twice. Other arguments
// are ignored, so a newer plugin keeps working with an older agit.
func claudeCodeHook(args []string) error {
	if slices.Contains(args, claudeCodePluginFlag) && claudeCodeNativeHookInstalled() {
		return nil
	}
	out, err := renderClaudeCodeHookContext()
	if err != nil {
		return err
	}
	if out != "" {
		fmt.Print(out)
	}
	return nil
}

func renderClaudeCodeHookContext() (string, error) {
	raw, ok, err := LoadCheckoutContextRaw()
	if err != nil {
		return "", err
	}
	if !ok {
		return "", nil
	}

	var ctx RestoredCheckoutContext
	if err := json.Unmarshal(raw, &ctx); err != nil {
		return "", err
	}
	return renderClaudeCodeCheckoutContext(&ctx), nil
}

// Claude Code caps the context one hook injects (plain stdout, or
// additionalContext) at 10,000 characters. Past the cap it saves the
// output to a file and shows the model only the path and a 2,000-character
// preview, without asking it to read the file. So the hook renders a
// compact summary and hard-caps it well under the limit. Length is counted
// in UTF-16 code units, the strictest reading of "characters" for a
// JavaScript host.
const (
	claudeCodeContextCap     = 8000
	claudeCodeMaxIntentRunes = 500
	claudeCodeMaxItemRunes   = 200
	claudeCodeMaxListItems   = 10
	claudeCodeMaxFiles       = 15
	claudeCodeMaxCarried     = 10
)

const (
	claudeCodeFullContextLine = "Full context (planned/actual delta, raw note): MCP get_context or .agit/state/checkout.json."
	claudeCodeTruncatedLine   = "… truncated; full context via MCP get_context / .agit/state/checkout.json"
)

var hexCommitRe = regexp.MustCompile(`^[0-9a-fA-F]{4,64}$`)

// renderClaudeCodeCheckoutContext renders the restored checkout context as
// the compact Markdown summary the SessionStart hook injects and Feed
// writes to claude-code-feed.md.
func renderClaudeCodeCheckoutContext(ctx *RestoredCheckoutContext) string {
	subject := ""
	if hexCommitRe.MatchString(ctx.Commit) {
		subject, _ = gitwrap.OutputQuiet("log", "-1", "--format=%s", ctx.Commit)
	}
	return renderCheckoutSummary(ctx, subject, claudeCodeContextCap)
}

// renderCheckoutSummary is the agent-facing view of a restored note: what
// the next agent needs to continue (intent, decisions, risks, next steps,
// files, folded contexts), without logicState or raw JSON. Every string is
// redacted whatever agit.redact says, because the note may be a teammate's
// written without redaction, and this text goes to a model. The result is
// at most limit UTF-16 code units.
func renderCheckoutSummary(ctx *RestoredCheckoutContext, subject string, limit int) string {
	var b strings.Builder
	b.WriteString("# ai-git restored checkout context\n\n")

	line := "Commit " + summaryText(shortSHA(ctx.Commit), claudeCodeMaxItemRunes)
	if ctx.Branch != "" {
		line += " on branch " + summaryText(ctx.Branch, claudeCodeMaxItemRunes)
	}
	if s := summaryText(subject, claudeCodeMaxItemRunes); s != "" {
		line += ": " + s
	}
	b.WriteString(line + "\n")
	if ctx.NoteRef != "" {
		fmt.Fprintf(&b, "Read from %s, a teammate's notes not merged yet (`agit fetch` merges them).\n", summaryText(ctx.NoteRef, claudeCodeMaxItemRunes))
	}

	sum, err := summarizeNote(ctx.Note)
	if err != nil {
		b.WriteString("\nThe AGIT note on this commit could not be read.\n")
		return capCheckoutSummary(b.String(), limit)
	}

	b.WriteString("\n")
	if p := summaryText(sum.Provider, claudeCodeMaxItemRunes); p != "" {
		fmt.Fprintf(&b, "- Agent: %s\n", p)
	}
	if intent := summaryText(sum.Intent, claudeCodeMaxIntentRunes); intent != "" {
		fmt.Fprintf(&b, "- Intent: %s\n", intent)
	}
	writeCheckoutSummaryList(&b, "Decisions", sum.Decisions, claudeCodeMaxListItems)
	writeCheckoutSummaryList(&b, "Risks", sum.Risks, claudeCodeMaxListItems)
	writeCheckoutSummaryList(&b, "Next steps", sum.NextSteps, claudeCodeMaxListItems)
	writeCheckoutSummaryList(&b, "Active files", sum.Files, claudeCodeMaxFiles)
	writeCarriedContexts(&b, ctx.Note)

	return capCheckoutSummary(b.String(), limit)
}

func writeCheckoutSummaryList(b *strings.Builder, title string, items []string, maxItems int) {
	var shown []string
	for _, item := range items {
		if text := summaryText(item, claudeCodeMaxItemRunes); text != "" {
			shown = append(shown, text)
		}
	}
	if len(shown) == 0 {
		return
	}
	fmt.Fprintf(b, "\n## %s\n", title)
	for i, item := range shown {
		if i == maxItems {
			fmt.Fprintf(b, "- … and %d more\n", len(shown)-maxItems)
			break
		}
		b.WriteString("- " + item + "\n")
	}
}

// writeCarriedContexts lists the contexts a combined note folds (rebase
// squash/fixup, union merge, agit context carry): the short SHA and intent
// of each, so the agent knows the commit stands for several units of work.
func writeCarriedContexts(b *strings.Builder, note json.RawMessage) {
	logical, err := parseAgitNote(note)
	if err != nil {
		return
	}
	var parsed struct {
		CarriedFrom []carriedContext `json:"carriedFrom"`
	}
	if json.Unmarshal(logical, &parsed) != nil || len(parsed.CarriedFrom) < 2 {
		return
	}

	fmt.Fprintf(b, "\n## Combined contexts (%d)\n", len(parsed.CarriedFrom))
	b.WriteString("This commit folds several recorded contexts; decisions, risks and files above cover all of them.\n")
	for i, e := range parsed.CarriedFrom {
		if i == claudeCodeMaxCarried {
			fmt.Fprintf(b, "- … and %d more\n", len(parsed.CarriedFrom)-claudeCodeMaxCarried)
			break
		}
		intent := e.Intent
		if len(e.AgentContext) > 0 {
			var ac struct {
				Intent string `json:"intentSummary"`
			}
			if json.Unmarshal(e.AgentContext, &ac) == nil && ac.Intent != "" {
				intent = ac.Intent
			}
		}
		text := summaryText(firstNonEmpty(intent, e.Subject, e.ContextID), claudeCodeMaxItemRunes)
		if e.Commit != "" {
			text = summaryText(shortSHA(e.Commit), claudeCodeMaxItemRunes) + ": " + text
		}
		b.WriteString("- " + text + "\n")
	}
}

// capCheckoutSummary appends the pointer to the full context and, when the
// summary would exceed limit, cuts it at a line boundary and says so.
func capCheckoutSummary(body string, limit int) string {
	full := body + "\n" + claudeCodeFullContextLine + "\n"
	if utf16Len(full) <= limit {
		return full
	}
	tail := "\n" + claudeCodeTruncatedLine + "\n"
	cut := utf16Prefix(body, limit-utf16Len(tail))
	if i := strings.LastIndexByte(cut, '\n'); i >= 0 {
		cut = cut[:i+1]
	}
	return cut + tail
}

// utf16Len is the length of s as a JavaScript string.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16Width(r)
	}
	return n
}

// utf16Prefix returns the longest prefix of s, cut between runes, that is
// at most max UTF-16 code units long.
func utf16Prefix(s string, max int) string {
	n := 0
	for i, r := range s {
		if n+utf16Width(r) > max {
			return s[:i]
		}
		n += utf16Width(r)
	}
	return s
}

func utf16Width(r rune) int {
	if r >= 0x10000 {
		return 2
	}
	return 1
}

const claudeCodeHookCommand = "agit bridge claude-code hook"

// installClaudeCodeSessionStartHook merges the agit hook into the native
// ~/.claude/settings.json, which works without the agit plugin (and some
// Claude Code versions dropped the context of plugin-defined SessionStart
// hooks); the plugin's copy steps aside while this one is registered.
// Existing settings are preserved; the install is idempotent. A corrupt
// settings file is an error, never silently overwritten.
func installClaudeCodeSessionStartHook() error {
	path, err := claudeCodeSettingsPath()
	if err != nil {
		return err
	}

	settings := map[string]any{}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if len(bytes.TrimSpace(raw)) == 0 {
			break
		}
		if err := json.Unmarshal(raw, &settings); err != nil {
			return fmt.Errorf("your %s is not valid JSON; fix it or move it aside, then re-run install: %w", path, err)
		}
		if settings == nil {
			return fmt.Errorf("your %s does not contain a JSON object; fix it or move it aside, then re-run install", path)
		}
	case os.IsNotExist(err):
		// Fresh install: settings map stays empty.
	default:
		return err
	}

	hooks, _ := settings["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
		settings["hooks"] = hooks
	}
	entries, _ := hooks["SessionStart"].([]any)
	for _, entry := range entries {
		if hookEntryHasCommand(entry, claudeCodeHookCommand) {
			return nil
		}
	}
	hooks["SessionStart"] = append(entries, map[string]any{
		"hooks": []any{
			map[string]any{"type": "command", "command": claudeCodeHookCommand},
		},
	})

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(out, '\n'), 0o644)
}

func claudeCodeSettingsPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot locate home directory for Claude Code settings: %w", err)
	}
	return filepath.Join(home, ".claude", "settings.json"), nil
}

// claudeCodeNativeHookInstalled reports whether ~/.claude/settings.json
// registers the bridge's SessionStart hook. A missing or unreadable file
// counts as not installed, so the plugin's hook then injects the summary.
func claudeCodeNativeHookInstalled() bool {
	path, err := claudeCodeSettingsPath()
	if err != nil {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var settings struct {
		Hooks struct {
			SessionStart []any `json:"SessionStart"`
		} `json:"hooks"`
	}
	if json.Unmarshal(raw, &settings) != nil {
		return false
	}
	for _, entry := range settings.Hooks.SessionStart {
		if hookEntryHasCommand(entry, claudeCodeHookCommand) {
			return true
		}
	}
	return false
}

// claudeCodePluginName is the name of the agit Claude Code plugin
// (plugins/agit). Claude Code keys it in enabledPlugins as
// "agit@<marketplace>".
const claudeCodePluginName = "agit"

// claudeCodePluginEnabled reports whether the agit Claude Code plugin is
// enabled, and in which settings file. Local project settings override
// shared project settings, which override user settings, so the first file
// that names the plugin decides. Unreadable files are skipped.
func claudeCodePluginEnabled() (enabled bool, where string) {
	var paths []string
	if top, err := gitTopLevel(); err == nil {
		dir := filepath.Join(filepath.FromSlash(top), ".claude")
		paths = append(paths, filepath.Join(dir, "settings.local.json"), filepath.Join(dir, "settings.json"))
	}
	if path, err := claudeCodeSettingsPath(); err == nil {
		paths = append(paths, path)
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var settings struct {
			EnabledPlugins map[string]any `json:"enabledPlugins"`
		}
		if json.Unmarshal(raw, &settings) != nil {
			continue
		}
		named := false
		for id, on := range settings.EnabledPlugins {
			if strings.HasPrefix(id, claudeCodePluginName+"@") {
				named = true
				if on == true {
					return true, path
				}
			}
		}
		if named {
			return false, path
		}
	}
	return false, ""
}

// claudeCodeUserMCPServer reports whether ~/.claude.json declares a
// user-scoped agit MCP server, which `claude mcp add --scope user agit`
// (the command `agit mcp install claude` prints) writes there.
func claudeCodeUserMCPServer() (path string, ok bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	path = filepath.Join(home, ".claude.json")
	found, _, err := jsonMCPHasAgit(path)
	return path, err == nil && found
}

// hookEntryHasCommand reports whether a SessionStart hook entry already
// runs the given command. It matches on the serialized entry so minor
// schema drift in settings.json does not break idempotency.
func hookEntryHasCommand(entry any, command string) bool {
	raw, err := json.Marshal(entry)
	if err != nil {
		return false
	}
	return strings.Contains(string(raw), command)
}
