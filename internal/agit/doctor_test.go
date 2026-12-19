package agit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

func TestBridgeExecutableRegistered(t *testing.T) {
	for _, name := range BridgeNames() {
		exe, err := BridgeExecutable(name)
		if err != nil {
			t.Errorf("BridgeExecutable(%q) = %v, want nil", name, err)
			continue
		}
		if exe == "" {
			t.Errorf("BridgeExecutable(%q) = empty, want non-empty", name)
		}
	}
}

func TestBridgeExecutableUnknown(t *testing.T) {
	if _, err := BridgeExecutable("no-such-bridge"); err == nil {
		t.Error("BridgeExecutable(unknown) = nil error, want error")
	}
}

func TestMCPInstallTargets(t *testing.T) {
	want := []string{"codex", "claude", "pi", "cursor", "gemini", "opencode"}
	got := MCPInstallTargets()
	if len(got) != len(want) {
		t.Fatalf("MCPInstallTargets() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("MCPInstallTargets() = %v, want %v", got, want)
		}
	}
}

func setupHealthyDoctorRepo(t *testing.T) string {
	t.Helper()

	home := t.TempDir()
	testutil.SetHome(t, home)

	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "remote", "add", "origin", "https://example.com/repo.git")
	if err := Init(); err != nil {
		t.Fatalf("Init() = %v, want nil", err)
	}
	testutil.RunGit(t, dir, "config", "agit.bridge", "codex")

	testutil.FakeCLIOnPath(t, "codex", testutil.FakeCLI{})

	configPath, err := codexMCPConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("[mcp_servers.agit]\ncommand = \"agit\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	testutil.RunGit(t, dir, "commit", "--allow-empty", "-m", "test")
	sha := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))
	testutil.RunGit(t, dir, "update-ref", NotesRef, sha)
	installTestPostCommitHook(t)

	stateDir := filepath.Join(dir, ".agit", "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	checkoutJSON := `{"schemaVersion":"1","commit":"abc","restoredAt":"now","note":{}}`
	if err := os.WriteFile(filepath.Join(stateDir, "checkout.json"), []byte(checkoutJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDoctorHealthyRepo(t *testing.T) {
	setupHealthyDoctorRepo(t)

	out := captureStdout(t, func() {
		if err := Doctor(); err != nil {
			t.Fatalf("Doctor() = %v, want nil", err)
		}
	})

	for _, want := range []string{
		"[PASS] git repository",
		"[PASS] agit init (notes refspec)",
		"[PASS] bridge configured",
		"[PASS] bridge CLI on PATH",
		"[PASS] MCP server installed",
		"[PASS] post-commit hook",
		"[PASS] local agit notes",
		"[PASS] restored checkout context",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output missing %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "[WARN]") || strings.Contains(out, "[FAIL]") {
		t.Errorf("healthy repo produced WARN/FAIL:\n%s", out)
	}
}

func TestDoctorNotARepo(t *testing.T) {
	dir := t.TempDir()
	chdirTo(t, dir)

	out := captureStdout(t, func() {
		if err := Doctor(); err == nil {
			t.Fatal("Doctor() = nil outside a repo, want error")
		}
	})
	if !strings.Contains(out, "[FAIL] git repository") {
		t.Errorf("doctor output missing [FAIL] git repository:\n%s", out)
	}
}

func TestDoctorMissingRefspecWarns(t *testing.T) {
	home := t.TempDir()
	testutil.SetHome(t, home)

	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "remote", "add", "origin", "https://example.com/repo.git")
	testutil.RunGit(t, dir, "config", "agit.bridge", "codex")

	testutil.FakeCLIOnPath(t, "codex", testutil.FakeCLI{})

	out := captureStdout(t, func() {
		if err := Doctor(); err != nil {
			t.Fatalf("Doctor() = %v, want nil (WARNs only)", err)
		}
	})
	for _, want := range []string{
		"[WARN] agit init (notes refspec)",
		"run `agit init`",
		"[WARN] MCP server installed",
		"[WARN] post-commit hook",
		"agit mcp install codex",
		"[WARN] local agit notes",
		"[WARN] restored checkout context",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output missing %q\n%s", want, out)
		}
	}
}

func TestDoctorBridgeCLIMissing(t *testing.T) {
	home := t.TempDir()
	testutil.SetHome(t, home)
	t.Setenv("PATH", testutil.GitOnlyPATH(t))

	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "agit.bridge", "codex")

	out := captureStdout(t, func() {
		if err := Doctor(); err != nil {
			t.Fatalf("Doctor() = %v, want nil (WARNs only)", err)
		}
	})
	if !strings.Contains(out, "[WARN] bridge CLI on PATH") {
		t.Errorf("doctor output missing [WARN] bridge CLI on PATH:\n%s", out)
	}
	if !strings.Contains(out, "not found on PATH") {
		t.Errorf("doctor output missing hint about missing CLI:\n%s", out)
	}
}

func TestDoctorInvalidBridge(t *testing.T) {
	testutil.SetHome(t, t.TempDir())

	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "agit.bridge", "bogus")

	out := captureStdout(t, func() {
		if err := Doctor(); err == nil {
			t.Fatal("Doctor() = nil with invalid agit.bridge, want error")
		}
	})
	if !strings.Contains(out, "[FAIL] bridge configured") {
		t.Errorf("doctor output missing [FAIL] bridge configured:\n%s", out)
	}
	if !strings.Contains(out, "invalid agit.bridge") {
		t.Errorf("doctor output missing invalid agit.bridge hint:\n%s", out)
	}
}

// No bridge is a supported setup (MCP-only, or not chosen yet): doctor
// explains how to pick one instead of failing, and skips per-bridge checks.
func TestDoctorNoBridgeWarnsWithoutFailing(t *testing.T) {
	testutil.SetHome(t, t.TempDir())
	testutil.InitRepo(t)
	testutil.FakeCLIOnPath(t, "codex", testutil.FakeCLI{})

	out := captureStdout(t, func() {
		if err := Doctor(); err != nil {
			t.Fatalf("Doctor() = %v with no bridge, want nil", err)
		}
	})
	for _, want := range []string{
		"[WARN] bridge configured",
		"no agent bridge configured",
		"agit bridge <agent> install",
		"[SKIP] bridge CLI on PATH",
		"[SKIP] MCP server installed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output missing %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "[FAIL]") || strings.Contains(out, "codex") {
		t.Errorf("no bridge must not FAIL or imply codex:\n%s", out)
	}
}

func TestDoctorInfersLegacyBridge(t *testing.T) {
	testutil.SetHome(t, t.TempDir())
	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "agit.contextCommand", "agit bridge codex provider")
	testutil.FakeCLIOnPath(t, "codex", testutil.FakeCLI{})

	out := captureStdout(t, func() { _ = Doctor() })
	if !strings.Contains(out, "[PASS] bridge configured") || !strings.Contains(out, "inferred from agit.contextCommand") {
		t.Errorf("doctor should report the inferred codex bridge:\n%s", out)
	}
	if !strings.Contains(out, "[PASS] bridge CLI on PATH") {
		t.Errorf("inferred bridge should get its CLI checked:\n%s", out)
	}
}

func TestDoctorClaudeMCPViaCLI(t *testing.T) {
	home := t.TempDir()
	testutil.SetHome(t, home)

	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "agit.bridge", "claude-code")

	testutil.FakeCLIOnPath(t, "claude", testutil.FakeCLI{Stdout: "agit: agit mcp serve (stdio)\n"})

	out := captureStdout(t, func() {
		if err := Doctor(); err != nil {
			t.Fatalf("Doctor() = %v, want nil", err)
		}
	})
	if !strings.Contains(out, "[PASS] MCP server installed") {
		t.Errorf("doctor output missing [PASS] MCP server installed:\n%s", out)
	}
}

func TestInitSuggestsDetectedBridge(t *testing.T) {
	testutil.SetHome(t, t.TempDir())
	testutil.InitRepo(t)

	bin := t.TempDir()
	testutil.InstallFakeCLI(t, bin, "gemini", testutil.FakeCLI{})
	t.Setenv("PATH", bin+string(os.PathListSeparator)+testutil.GitOnlyPATH(t))

	out := captureStdout(t, func() {
		if err := Init(); err != nil {
			t.Fatalf("Init() = %v, want nil", err)
		}
	})
	if !strings.Contains(out, "agit mcp install gemini") {
		t.Errorf("init output missing detected bridge suggestion:\n%s", out)
	}
}

func TestInitSuggestsMultipleDetectedBridges(t *testing.T) {
	testutil.SetHome(t, t.TempDir())
	testutil.InitRepo(t)

	bin := t.TempDir()
	testutil.InstallFakeCLI(t, bin, "codex", testutil.FakeCLI{})
	testutil.InstallFakeCLI(t, bin, "gemini", testutil.FakeCLI{})
	t.Setenv("PATH", bin+string(os.PathListSeparator)+testutil.GitOnlyPATH(t))

	out := captureStdout(t, func() {
		if err := Init(); err != nil {
			t.Fatalf("Init() = %v, want nil", err)
		}
	})
	if !strings.Contains(out, "detected on PATH: codex, gemini") {
		t.Errorf("init output missing multi-bridge suggestion:\n%s", out)
	}
}

func TestInitSuggestsGenericWhenNoneDetected(t *testing.T) {
	testutil.SetHome(t, t.TempDir())
	t.Setenv("PATH", testutil.GitOnlyPATH(t))
	testutil.InitRepo(t)

	out := captureStdout(t, func() {
		if err := Init(); err != nil {
			t.Fatalf("Init() = %v, want nil", err)
		}
	})
	if !strings.Contains(out, "agit mcp install <agent>") {
		t.Errorf("init output missing generic suggestion:\n%s", out)
	}
}

func TestDoctorOpencodeMCPViaMCPKey(t *testing.T) {
	home := t.TempDir()
	testutil.SetHome(t, home)

	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "agit.bridge", "opencode")

	testutil.FakeCLIOnPath(t, "opencode", testutil.FakeCLI{})

	configDir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	config := `{"mcp": {"agit": {"type": "local", "command": ["agit", "mcp", "serve"], "enabled": true}}}`
	if err := os.WriteFile(filepath.Join(configDir, "opencode.json"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}

	installed, where, err := bridgeMCPInstalled("opencode")
	if err != nil {
		t.Fatalf("bridgeMCPInstalled(opencode) = %v, want nil", err)
	}
	if !installed {
		t.Error("bridgeMCPInstalled(opencode) = false, want true")
	}
	if !strings.HasSuffix(where, "opencode.json") {
		t.Errorf("bridgeMCPInstalled(opencode) where = %q, want opencode.json path", where)
	}
}

func TestDoctorOpencodeMCPMissingWarns(t *testing.T) {
	home := t.TempDir()
	testutil.SetHome(t, home)

	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "agit.bridge", "opencode")

	testutil.FakeCLIOnPath(t, "opencode", testutil.FakeCLI{})

	installed, _, err := bridgeMCPInstalled("opencode")
	if err != nil {
		t.Fatalf("bridgeMCPInstalled(opencode) = %v, want nil", err)
	}
	if installed {
		t.Error("bridgeMCPInstalled(opencode) = true with no config file, want false")
	}
}

func TestDoctorOpencodeMCPKeyNotMcpServers(t *testing.T) {
	home := t.TempDir()
	testutil.SetHome(t, home)

	configDir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	config := `{"mcpServers": {"agit": {"command": "agit", "args": ["mcp", "serve"]}}}`
	if err := os.WriteFile(filepath.Join(configDir, "opencode.json"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}

	installed, _, err := bridgeMCPInstalled("opencode")
	if err != nil {
		t.Fatalf("bridgeMCPInstalled(opencode) = %v, want nil", err)
	}
	if installed {
		t.Error("bridgeMCPInstalled(opencode) = true for mcpServers-key config, want false (OpenCode uses the mcp key)")
	}
}

// TestDoctorClaudeCodePlugin: doctor recognizes the agit Claude Code
// plugin (enabledPlugins, local over project over user settings), counts
// it as delivering checkout context without a bridge, and warns when the
// native hook or a `claude mcp add` server duplicates it.
func TestDoctorClaudeCodePlugin(t *testing.T) {
	home := t.TempDir()
	testutil.SetHome(t, home)
	dir := testutil.InitRepo(t)
	userSettings := filepath.Join(home, ".claude", "settings.json")

	doctor := func() string {
		t.Helper()
		return captureStdout(t, func() {
			if err := Doctor(); err != nil {
				t.Fatalf("Doctor() = %v, want nil (duplicates are WARN, not FAIL)", err)
			}
		})
	}

	out := doctor()
	if !strings.Contains(out, "[SKIP] Claude Code plugin") || !strings.Contains(out, "[WARN] bridge configured") {
		t.Errorf("without the plugin: want SKIP plugin and WARN bridge\n%s", out)
	}

	testutil.WriteFile(t, userSettings, `{"enabledPlugins":{"other@x":true,"agit@ai-git":true}}`)
	out = doctor()
	for _, want := range []string{
		"[PASS] Claude Code plugin",
		"enabled in " + userSettings,
		"[PASS] bridge configured",
		"plugin injects checkout context",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("plugin enabled: doctor output missing %q\n%s", want, out)
		}
	}

	// Project-local settings that turn the plugin off win over user settings.
	testutil.WriteFile(t, filepath.Join(dir, ".claude", "settings.local.json"), `{"enabledPlugins":{"agit@ai-git":false}}`)
	if out = doctor(); !strings.Contains(out, "[SKIP] Claude Code plugin") {
		t.Errorf("plugin disabled in local settings: want SKIP\n%s", out)
	}
	if err := os.Remove(filepath.Join(dir, ".claude", "settings.local.json")); err != nil {
		t.Fatal(err)
	}

	// The native hook and a user-scoped MCP server duplicate the plugin.
	b, err := GetBridge("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Install(); err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	claudeJSON := filepath.Join(home, ".claude.json")
	testutil.WriteFile(t, claudeJSON, `{"mcpServers":{"agit":{"type":"stdio","command":"agit","args":["mcp","serve"]}}}`)
	testutil.FakeCLIOnPath(t, "claude", testutil.FakeCLI{Stdout: "agit: agit mcp serve (stdio)\n"})
	out = doctor()
	for _, want := range []string{
		"[WARN] Claude Code plugin",
		"agit bridge claude-code install",
		"claude mcp remove agit --scope user",
		claudeJSON,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("duplicates: doctor output missing %q\n%s", want, out)
		}
	}
}
