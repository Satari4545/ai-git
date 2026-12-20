package agit

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

func RefreshContextFromProvider(args []string) (bool, error) {
	if hasAgitFlag(args, "--no-agent-context") {
		return false, nil
	}

	command := os.Getenv("AGIT_CONTEXT_COMMAND")
	if command == "" {
		command, _ = gitwrap.OutputQuiet("config", "--get", "agit.contextCommand")
	}

	if command == "" {
		return false, nil
	}

	// A bridge provider runs the agent CLI from a child agit process. When
	// that CLI is not installed, say so up front instead of spawning it.
	if name := bridgeNameFromCommand(command); name != "" {
		if err := bridgeCLIAvailable(name); err != nil {
			return false, err
		}
	}

	fmt.Printf("agit: asking agent provider for context (timeout %s)\n", contextProviderTimeout())

	raw, err := runContextProvider(command)
	if err != nil {
		return false, err
	}

	ctx, err := ParseAgentContextJSON(raw)
	if err != nil {
		return false, fmt.Errorf("invalid agent context provider output: %w", err)
	}

	if err := SaveAgentContext(ctx); err != nil {
		return false, err
	}

	return true, nil
}

// errProviderNotFound marks a provider that could not run because its
// executable, or the agent CLI behind a bridge provider, is not installed.
// agit commit then falls back to fresh context the agent recorded through
// MCP. Every other provider failure (non-zero exit, timeout, bad output)
// still fails the commit: the provider ran and did not vouch for the
// change, so silently using older context could misattribute it.
var errProviderNotFound = errors.New("agent context provider not found")

// bridgeCLIAvailable reports, as errProviderNotFound, a bridge whose agent
// CLI does not resolve on PATH the way the bridge would run it.
func bridgeCLIAvailable(name string) error {
	b, err := GetBridge(name)
	if err != nil {
		return nil
	}
	executable, err := BridgeExecutable(name)
	if err != nil {
		return nil
	}
	if _, err := exec.LookPath(executable); err != nil {
		return fmt.Errorf("%w: the %s CLI (%s) is not on PATH", errProviderNotFound, b.DisplayName(), executable)
	}
	return nil
}

// providerCommandNotFound reports whether the provider shell could not
// find the command: the shell itself is missing, a POSIX shell exited 127,
// or PowerShell (which exits 1 either way) raised CommandNotFoundException,
// an exception name it never localizes.
func providerCommandNotFound(err error, stderr string) bool {
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.Contains(stderr, "CommandNotFoundException")
	}
	return exitErr.ExitCode() == 127
}

func runContextProvider(command string) ([]byte, error) {
	cmd := shellCommand(command)
	cmd.Env = append(os.Environ(), providerEnv()...)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	done := make(chan error, 1)
	go func() {
		done <- cmd.Run()
	}()

	select {
	case err := <-done:
		if err != nil {
			if providerCommandNotFound(err, stderr.String()) {
				return nil, fmt.Errorf("%w: %q could not run (command not found)", errProviderNotFound, command)
			}
			message := strings.TrimSpace(stderr.String())
			if message == "" {
				message = err.Error()
			}
			return nil, fmt.Errorf("agent context provider failed: %s", message)
		}
	case <-time.After(contextProviderTimeout()):
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("agent context provider timed out after %s", contextProviderTimeout())
	}

	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return nil, fmt.Errorf("agent context provider returned no JSON")
	}

	return raw, nil
}

func contextProviderTimeout() time.Duration {
	if value := os.Getenv("AGIT_CONTEXT_TIMEOUT_SEC"); value != "" {
		if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
			return time.Duration(seconds) * time.Second
		}
	}

	value, _ := gitwrap.OutputQuiet("config", "--get", "agit.contextTimeoutSec")
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}

	return 60 * time.Second
}

func shellCommand(command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.Command("powershell", "-NoProfile", "-Command", command)
	}

	return exec.Command("sh", "-c", command)
}

func providerEnv() []string {
	gitState := BuildGitState()
	return []string{
		"AGIT_REPO=" + gitState.Repo,
		"AGIT_BRANCH=" + gitState.Branch,
		"AGIT_HEAD=" + gitState.Head,
	}
}
