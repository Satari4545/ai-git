package agit

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

func TestClaudeCodeBridgeRegistered(t *testing.T) {
	b, err := GetBridge("claude-code")
	if err != nil {
		t.Fatalf("claude-code bridge not registered: %v", err)
	}
	if b.Name() != "claude-code" {
		t.Errorf("Name = %q, want claude-code", b.Name())
	}
	if b.DisplayName() != "Claude Code" {
		t.Errorf("DisplayName = %q, want Claude Code", b.DisplayName())
	}

	found := false
	for _, name := range BridgeNames() {
		if name == "claude-code" {
			found = true
		}
	}
	if !found {
		t.Errorf("BridgeNames missing claude-code: %v", BridgeNames())
	}
}

// writeClaudeStub installs a fake `claude` executable on PATH that records
// its arguments and prints output verbatim.
func writeClaudeStub(t *testing.T, output string) (argsPath string) {
	t.Helper()

	return testutil.FakeCLIOnPath(t, "claude", testutil.FakeCLI{Stdout: output})
}

func TestClaudeCodeInstall(t *testing.T) {
	dir := testutil.InitRepo(t)
	home := t.TempDir()
	testutil.SetHome(t, home)

	b, err := GetBridge("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Install(); err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	if got := testutil.RunGit(t, dir, "config", "--get", "agit.contextCommand"); strings.TrimSpace(got) != "agit bridge claude-code provider" {
		t.Errorf("agit.contextCommand = %q", strings.TrimSpace(got))
	}
	if got := testutil.RunGit(t, dir, "config", "--get", "agit.bridge"); strings.TrimSpace(got) != "claude-code" {
		t.Errorf("agit.bridge = %q", strings.TrimSpace(got))
	}

	settingsPath := filepath.Join(home, ".claude", "settings.json")
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("settings.json not written: %v", err)
	}
	if strings.Count(string(raw), "agit bridge claude-code hook") != 1 {
		t.Errorf("expected exactly one hook registration, got:\n%s", raw)
	}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatalf("settings.json is not valid JSON: %v", err)
	}

	// Install is idempotent: a second run must not duplicate the hook.
	if err := b.Install(); err != nil {
		t.Fatalf("second Install failed: %v", err)
	}
	raw, err = os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), "agit bridge claude-code hook") != 1 {
		t.Errorf("Install is not idempotent:\n%s", raw)
	}
}

func TestClaudeCodeInstallPreservesExistingSettings(t *testing.T) {
	testutil.InitRepo(t)
	home := t.TempDir()
	testutil.SetHome(t, home)

	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	existing := `{"model": "opus", "hooks": {"SessionStart": []}}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := GetBridge("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Install(); err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatalf("settings.json is not valid JSON: %v", err)
	}
	if settings["model"] != "opus" {
		t.Errorf("existing settings key lost: %v", settings)
	}
	if strings.Count(string(raw), "agit bridge claude-code hook") != 1 {
		t.Errorf("hook not merged into existing hooks:\n%s", raw)
	}
}

func TestClaudeCodeInstallRefusesCorruptSettings(t *testing.T) {
	testutil.InitRepo(t)
	home := t.TempDir()
	testutil.SetHome(t, home)

	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := GetBridge("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	err = b.Install()
	if err == nil || !strings.Contains(err.Error(), "settings.json") {
		t.Errorf("expected error naming settings.json, got: %v", err)
	}
}

func TestClaudeCodeProvide(t *testing.T) {
	testutil.InitRepo(t)
	argsPath := writeClaudeStub(t, `{"type":"result","result":"{\"intent\":\"wire the hook\"}"}`)

	b, err := GetBridge("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := b.Provide()
	if err != nil {
		t.Fatalf("Provide failed: %v", err)
	}
	if !strings.Contains(string(raw), `"intent":"wire the hook"`) {
		t.Errorf("Provide did not extract the result JSON: %s", raw)
	}

	args := strings.Join(testutil.ReadFakeCLIArgs(t, argsPath), " ")
	if !strings.Contains(args, "-p") || !strings.Contains(args, "--output-format") {
		t.Errorf("claude was not invoked in print mode: %s", args)
	}
}

func TestClaudeCodeProvideErrors(t *testing.T) {
	testutil.InitRepo(t)

	b, err := GetBridge("claude-code")
	if err != nil {
		t.Fatal(err)
	}

	writeClaudeStub(t, `not json at all`)
	if _, err := b.Provide(); err == nil {
		t.Error("expected error for non-JSON envelope, got nil")
	}

	writeClaudeStub(t, `{"type":"result","result":""}`)
	if _, err := b.Provide(); err == nil {
		t.Error("expected error for empty result, got nil")
	}

	writeClaudeStub(t, `{"type":"result","result":"just prose, no object"}`)
	if _, err := b.Provide(); err == nil {
		t.Error("expected error when result has no JSON object, got nil")
	}
}

func TestClaudeCodeFeedWritesContextFile(t *testing.T) {
	dir := testutil.InitRepo(t)

	head := testutil.CommitFile(t, dir, "feat.go", "package x", "feature work")
	addAgitNote(t, dir, head, testCheckoutNote)
	if _, err := RestoreHEADContext(); err != nil {
		t.Fatalf("RestoreHEADContext failed: %v", err)
	}

	b, err := GetBridge("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := LoadCheckoutContext()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Feed(ctx); err != nil {
		t.Fatalf("Feed failed: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(".agit", "state", "claude-code-feed.md"))
	if err != nil {
		t.Fatalf("feed file not written: %v", err)
	}
	if !strings.Contains(string(raw), "work on feature branch") {
		t.Errorf("feed file missing intent:\n%s", raw)
	}
	// The feed file is the same compact summary the hook injects: short
	// SHA and subject, never the raw note.
	branch := strings.TrimSpace(testutil.RunGit(t, dir, "branch", "--show-current"))
	if !strings.Contains(string(raw), "Commit "+shortSHA(head)+" on branch "+branch+": feature work") {
		t.Errorf("feed file missing commit line for %s:\n%s", shortSHA(head), raw)
	}
	if strings.Contains(string(raw), "logicState") || strings.Contains(string(raw), "{") {
		t.Errorf("feed file must not dump the raw note:\n%s", raw)
	}
}

func TestClaudeCodeHookRendersContext(t *testing.T) {
	dir := testutil.InitRepo(t)

	// No restored context: the hook must stay silent, not inject stale text.
	out, err := renderClaudeCodeHookContext()
	if err != nil {
		t.Fatalf("hook render failed: %v", err)
	}
	if out != "" {
		t.Errorf("expected empty hook output without context, got %q", out)
	}

	head := testutil.CommitFile(t, dir, "feat.go", "package x", "feature work")
	addAgitNote(t, dir, head, testCheckoutNote)
	if _, err := RestoreHEADContext(); err != nil {
		t.Fatalf("RestoreHEADContext failed: %v", err)
	}

	out, err = renderClaudeCodeHookContext()
	if err != nil {
		t.Fatalf("hook render failed: %v", err)
	}
	if !strings.Contains(out, "ai-git") {
		t.Errorf("hook output missing ai-git marker:\n%s", out)
	}
	if !strings.Contains(out, "work on feature branch") {
		t.Errorf("hook output missing intent:\n%s", out)
	}
}

func TestBridgeDispatchClaudeCodeHook(t *testing.T) {
	dir := testutil.InitRepo(t)

	// Silent when there is no context.
	if err := Bridge([]string{"claude-code", "hook"}); err != nil {
		t.Fatalf("hook dispatch failed: %v", err)
	}

	head := testutil.CommitFile(t, dir, "feat.go", "package x", "feature work")
	addAgitNote(t, dir, head, testCheckoutNote)
	if _, err := RestoreHEADContext(); err != nil {
		t.Fatalf("RestoreHEADContext failed: %v", err)
	}
	if err := Bridge([]string{"claude-code", "hook"}); err != nil {
		t.Fatalf("hook dispatch with context failed: %v", err)
	}
}

// TestClaudeCodePluginHookDefersToNativeHook: the plugin's copy of the hook
// (--plugin) injects the same summary as the native hook, and stays silent
// while `agit bridge claude-code install` has the native hook registered,
// so a session never gets the summary twice.
func TestClaudeCodePluginHookDefersToNativeHook(t *testing.T) {
	dir := testutil.InitRepo(t)
	home := t.TempDir()
	testutil.SetHome(t, home)

	head := testutil.CommitFile(t, dir, "feat.go", "package x", "feature work")
	addAgitNote(t, dir, head, testCheckoutNote)
	if _, err := RestoreHEADContext(); err != nil {
		t.Fatalf("RestoreHEADContext failed: %v", err)
	}
	runHook := func(args ...string) string {
		t.Helper()
		return captureStdout(t, func() {
			if err := Bridge(append([]string{"claude-code", "hook"}, args...)); err != nil {
				t.Fatalf("hook %q failed: %v", args, err)
			}
		})
	}

	native := runHook()
	if !strings.Contains(native, "work on feature branch") {
		t.Fatalf("native hook output missing intent:\n%s", native)
	}
	if got := runHook("--plugin"); got != native {
		t.Errorf("plugin hook without the native hook = %q, want the native output %q", got, native)
	}
	// Unknown arguments are ignored (forward compatibility with newer plugins).
	if got := runHook("--plugin", "--future-flag"); got != native {
		t.Errorf("plugin hook with an unknown flag = %q, want %q", got, native)
	}

	// Settings that do not register the native hook change nothing.
	settingsPath := filepath.Join(home, ".claude", "settings.json")
	for _, settings := range []string{
		`not json`,
		`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}`,
		`{"hooks":"oops"}`,
	} {
		testutil.WriteFile(t, settingsPath, settings)
		if got := runHook("--plugin"); got != native {
			t.Errorf("plugin hook with settings %s = %q, want the summary", settings, got)
		}
	}

	b, err := GetBridge("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, settingsPath, `{"theme":"dark"}`)
	if err := b.Install(); err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if !claudeCodeNativeHookInstalled() {
		t.Fatal("claudeCodeNativeHookInstalled = false after Install")
	}
	if got := runHook("--plugin"); got != "" {
		t.Errorf("plugin hook with the native hook registered must print nothing, got:\n%s", got)
	}
	if got := runHook(); got != native {
		t.Errorf("native hook output changed after install: %q", got)
	}
}

// TestClaudeCodePluginRunsBridgeCommands: the Claude Code plugin in
// plugins/agit runs the same agit commands as the bridge's native hook and
// `agit mcp install claude`, so behavior stays identical, and Claude Code
// can recognize its MCP server as a duplicate of one added with
// `claude mcp add` (it matches plugin servers by command).
func TestClaudeCodePluginRunsBridgeCommands(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	pluginDir := filepath.Join(filepath.Dir(file), "..", "..", "plugins", "agit")
	readJSON := func(rel string, v any) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(pluginDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, v); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
	}

	var hooks struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	readJSON("hooks/hooks.json", &hooks)
	start := hooks.Hooks["SessionStart"]
	if len(hooks.Hooks) != 1 || len(start) != 1 || len(start[0].Hooks) != 1 {
		t.Fatalf("plugin hooks = %+v, want exactly one SessionStart command hook", hooks.Hooks)
	}
	// No matcher, like the native hook: startup, resume, clear and compact.
	if start[0].Matcher != "" {
		t.Errorf("plugin SessionStart matcher = %q, want none (the native hook has none)", start[0].Matcher)
	}
	// "; exit 0" is valid in sh, Git Bash and PowerShell, so a missing agit
	// exits 0 with no output instead of failing the hook.
	want := claudeCodeHookCommand + " " + claudeCodePluginFlag + "; exit 0"
	if h := start[0].Hooks[0]; h.Type != "command" || h.Command != want {
		t.Errorf("plugin SessionStart hook = %s %q, want command %q", h.Type, h.Command, want)
	}

	var mcp struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	readJSON(".mcp.json", &mcp)
	server, ok := mcp.MCPServers["agit"]
	if len(mcp.MCPServers) != 1 || !ok {
		t.Fatalf("plugin MCP servers = %+v, want one named agit", mcp.MCPServers)
	}
	if server.Command != "agit" || strings.Join(server.Args, " ") != "mcp serve" {
		t.Errorf("plugin MCP server = %q %q, want agit mcp serve", server.Command, server.Args)
	}
	if runtime.GOOS != "windows" && agitMCPCommand() != server.Command {
		t.Errorf("`agit mcp install claude` registers %q, the plugin %q: Claude Code would run both", agitMCPCommand(), server.Command)
	}
}

func TestActiveBridgeClaudeCode(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "agit.bridge", "claude-code")

	b, err := ActiveBridge()
	if err != nil {
		t.Fatalf("ActiveBridge failed: %v", err)
	}
	if b.Name() != "claude-code" {
		t.Errorf("bridge = %q, want claude-code", b.Name())
	}
}

func TestClaudeCodeInstallNullSettings(t *testing.T) {
	testutil.InitRepo(t)
	home := t.TempDir()
	testutil.SetHome(t, home)

	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Valid JSON, but not an object: must be a clean error, not a panic.
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte("null"), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := GetBridge("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Install(); err == nil || !strings.Contains(err.Error(), "settings.json") {
		t.Errorf("expected error naming settings.json, got: %v", err)
	}
}

func TestClaudeCodeInstallAllOrNothing(t *testing.T) {
	testutil.InitRepo(t) // chdirs into the temp repo; git commands below run there
	home := t.TempDir()
	testutil.SetHome(t, home)

	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := GetBridge("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Install(); err == nil {
		t.Fatal("expected Install to fail on corrupt settings, got nil")
	}

	// A failed hook install must not leave git config half-installed.
	// `git config --get` exits 1 for unset keys, which the test helper
	// treats as fatal, so shell out directly here.
	for _, key := range []string{"agit.contextCommand", "agit.bridge"} {
		out, err := exec.Command("git", "config", "--get", key).Output()
		if err == nil {
			t.Errorf("%s should be unset after failed install, got %q", key, strings.TrimSpace(string(out)))
		} else if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
			t.Errorf("unexpected error reading %s: %v", key, err)
		}
	}
}
