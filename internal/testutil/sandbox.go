package testutil

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// AgentCLIs are the executables agit can launch that tests must never
// reach for real: the agent CLIs behind the bridges, which make paid model
// calls and edit user config, and agit itself, which a configured
// agit.contextCommand runs.
var AgentCLIs = []string{"agit", "claude", "codex", "cursor-agent", "gemini", "opencode", "pi"}

// sandboxEnv is set, to the sandbox directory, in a test process running
// under Main and inherited by everything it starts.
const sandboxEnv = "AGIT_TEST_SANDBOX"

// sandboxDir is the sandbox directory of the running Main.
var sandboxDir string

// SandboxDir returns the sandbox directory of the running Main, for files
// that must outlive one test but not the test run, such as a binary built
// once for every test. Main removes it when the tests finish. It fails the
// test when the package does not use Main as its TestMain.
func SandboxDir(t *testing.T) string {
	t.Helper()

	if sandboxDir == "" {
		t.Fatal("testutil.SandboxDir needs testutil.Main as the package TestMain")
	}
	return sandboxDir
}

// Main is the TestMain for packages whose code can reach the user's home
// directory or run agent CLIs:
//
//	func TestMain(m *testing.M) { testutil.Main(m) }
//
// When the process was started as a fake CLI (see InstallFakeCLI), it acts
// as that CLI and exits. Otherwise, before any test runs, it moves the
// home directory and every home-derived variable (see SetHome) into a
// fresh temp sandbox, and removes from PATH every directory holding an
// agent CLI, so a test that forgets SetHome or a fake CLI still cannot
// touch the real home or launch a real agent. It refuses to run the tests
// if either guarantee does not hold.
func Main(m *testing.M) {
	runFakeCLIIfInstalled()
	os.Exit(runSandboxed(m))
}

func runSandboxed(m *testing.M) int {
	realHome, _ := os.UserHomeDir()
	realHomes := []string{realHome, os.Getenv("HOME"), os.Getenv("USERPROFILE")}
	pinGoEnv()

	dir, err := os.MkdirTemp("", "agit-test-sandbox-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "testutil: create sandbox: %v\n", err)
		return 2
	}
	defer os.RemoveAll(dir)
	sandboxDir = dir

	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "testutil: create sandbox home: %v\n", err)
		return 2
	}
	for _, kv := range homeEnv(home) {
		if kv[1] == "" {
			os.Unsetenv(kv[0])
		} else {
			os.Setenv(kv[0], kv[1])
		}
	}
	os.Setenv(sandboxEnv, dir)

	path, dropped := withoutAgentCLIs(os.Getenv("PATH"))
	os.Setenv("PATH", path)

	if err := checkSandbox(home, realHomes, dropped); err != nil {
		fmt.Fprintf(os.Stderr, "testutil: refusing to run tests: %v\n", err)
		return 2
	}
	return m.Run()
}

// checkSandbox verifies that the home directory resolves to the sandbox
// and that no agent CLI resolves on PATH.
func checkSandbox(home string, realHomes, dropped []string) error {
	got, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("cannot resolve the home directory: %w", err)
	}
	for _, real := range realHomes {
		if real != "" && samePath(got, real) {
			return fmt.Errorf("home directory still resolves to the real home %s", got)
		}
	}
	if !samePath(got, home) {
		return fmt.Errorf("home directory resolves to %s, not the sandbox %s", got, home)
	}
	for _, cli := range AgentCLIs {
		for _, name := range []string{cli, cli + ".cmd", cli + ".exe"} {
			if p, err := exec.LookPath(name); err == nil || errors.Is(err, exec.ErrDot) {
				return fmt.Errorf("agent CLI %s still resolves on PATH, at %s", name, p)
			}
		}
	}
	if _, err := exec.LookPath("git"); err != nil {
		return fmt.Errorf("git is not on PATH once directories holding agent CLIs are removed (%s)", strings.Join(dropped, ", "))
	}
	return nil
}

// withoutAgentCLIs drops from a PATH value every directory holding an
// agent CLI, plus empty and "." entries, which mean the working directory.
// dropped names the agent CLI found in each dropped directory.
func withoutAgentCLIs(pathList string) (kept string, dropped []string) {
	var keep []string
	for _, dir := range filepath.SplitList(pathList) {
		if dir == "" || dir == "." {
			continue
		}
		if cli := agentCLIIn(dir); cli != "" {
			dropped = append(dropped, filepath.Join(dir, cli))
			continue
		}
		keep = append(keep, dir)
	}
	return strings.Join(keep, string(os.PathListSeparator)), dropped
}

// agentCLIIn returns the file name of an agent CLI in dir, or "".
func agentCLIIn(dir string) string {
	exts := []string{"", ".exe", ".cmd", ".bat", ".com", ".ps1"}
	for _, ext := range filepath.SplitList(os.Getenv("PATHEXT")) {
		if ext != "" {
			exts = append(exts, strings.ToLower(ext))
		}
	}
	for _, cli := range AgentCLIs {
		for _, ext := range exts {
			if fi, err := os.Stat(filepath.Join(dir, cli+ext)); err == nil && !fi.IsDir() {
				return cli + ext
			}
		}
	}
	return ""
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// pinGoEnv fixes the Go build cache, module cache and env file at their
// current locations before the home directory moves, so tests that run
// `go build` keep the user's Go settings and warm caches.
func pinGoEnv() {
	keys := []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"}
	out, err := exec.Command("go", append([]string{"env"}, keys...)...).Output()
	if err != nil {
		return
	}
	values := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	if len(values) != len(keys) {
		return
	}
	for i, key := range keys {
		if v := strings.TrimSpace(values[i]); v != "" {
			os.Setenv(key, v)
		}
	}
}

// GitOnlyPATH returns a PATH value under which git resolves but no agent
// CLI does, for testing how agit behaves when an agent is not installed.
func GitOnlyPATH(t *testing.T) string {
	t.Helper()

	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not on PATH: %v", err)
	}
	if runtime.GOOS == "windows" {
		// Symlinks need a privilege on Windows, and Git for Windows loads
		// its DLLs and helpers relative to git.exe, so git cannot run from
		// a link or copy elsewhere. Use git's own directory instead, once
		// it is confirmed to hold no agent CLI.
		dir := filepath.Dir(git)
		if cli := agentCLIIn(dir); cli != "" {
			t.Fatalf("git's directory %s also holds agent CLI %s", dir, cli)
		}
		return dir
	}
	dir := t.TempDir()
	if err := os.Symlink(git, filepath.Join(dir, "git")); err != nil {
		t.Fatal(err)
	}
	return dir
}
