package agit

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// providerShellOnPath makes the provider shell resolvable: agit runs
// agit.contextCommand through PowerShell on Windows, and the sandbox PATH
// does not include it.
func providerShellOnPath(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		ps := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0")
		t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+ps)
	}
}

// commitWithBridgeCLIMissing sets up a repo whose provider is the Claude
// Code bridge, with no claude CLI on PATH.
func commitWithBridgeCLIMissing(t *testing.T) string {
	t.Helper()
	t.Setenv("AGIT_CONTEXT_COMMAND", "")
	dir := testutil.InitRepo(t)
	testutil.RunGit(t, dir, "config", "agit.contextCommand", "agit bridge claude-code provider")
	testutil.RunGit(t, dir, "config", "agit.bridge", "claude-code")
	t.Setenv("PATH", testutil.GitOnlyPATH(t))
	return dir
}

func TestCommitFallsBackToMCPContextWhenBridgeCLIMissing(t *testing.T) {
	dir := commitWithBridgeCLIMissing(t)

	recordTestContext(t, "recorded through MCP")
	testutil.StageFile(t, dir, "feat.go", "package feat\n")

	var err error
	stderr := captureStderr(t, func() {
		captureStdout(t, func() { err = Commit([]string{"--quiet", "-m", "feat"}) })
	})
	if err != nil {
		t.Fatalf("Commit with fresh MCP context and no claude CLI: %v", err)
	}
	if lines := strings.Split(strings.TrimSpace(stderr), "\n"); len(lines) != 1 ||
		!strings.Contains(stderr, "warning") || !strings.Contains(stderr, "Claude Code CLI") || !strings.Contains(stderr, "recorded through MCP") {
		t.Errorf("want one warning line naming the missing CLI and the fallback, got:\n%s", stderr)
	}
	note, ok := readNote(t, dir, "HEAD")
	if !ok || note.AgentContext == nil || note.AgentContext.IntentSummary != "recorded through MCP" {
		t.Fatalf("commit must carry the recorded context, note = %+v, %v", note, ok)
	}
}

func TestCommitBridgeCLIMissingWithoutUsableContextFails(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string){
		"no context": func(t *testing.T, dir string) {},
		"stale context": func(t *testing.T, dir string) {
			ctx := &AgentContext{Provider: "test-agent", IntentSummary: "old", CreatedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}
			if err := SaveAgentContext(ctx); err != nil {
				t.Fatal(err)
			}
		},
		"consumed context": func(t *testing.T, dir string) {
			recordTestContext(t, "used once")
			testutil.StageFile(t, dir, "first.go", "package feat\n")
			captureStderr(t, func() {
				captureStdout(t, func() {
					if err := Commit([]string{"--quiet", "-m", "first"}); err != nil {
						t.Fatalf("first Commit: %v", err)
					}
				})
			})
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			dir := commitWithBridgeCLIMissing(t)
			setup(t, dir)
			before := testutil.RunGit(t, dir, "rev-list", "--count", "--branches")
			testutil.StageFile(t, dir, "feat.go", "package feat\n")

			var err error
			captureStdout(t, func() { err = Commit([]string{"--quiet", "-m", "feat"}) })
			if !errors.Is(err, errProviderNotFound) || !strings.Contains(err.Error(), "Claude Code CLI") || !strings.Contains(err.Error(), "--no-agent-context") {
				t.Fatalf("want a provider-not-found error naming the CLI, got %v", err)
			}
			if after := testutil.RunGit(t, dir, "rev-list", "--count", "--branches"); after != before {
				t.Error("a refused commit still created a commit")
			}
		})
	}
}

// A provider command the shell cannot find (sh exit 127, PowerShell
// CommandNotFoundException) is a missing provider too.
func TestCommitFallsBackWhenProviderCommandNotFound(t *testing.T) {
	providerShellOnPath(t)
	t.Setenv("AGIT_CONTEXT_COMMAND", "agit-no-such-provider-cli --json")
	dir := testutil.InitRepo(t)

	_, err := runContextProvider("agit-no-such-provider-cli --json")
	if !errors.Is(err, errProviderNotFound) {
		t.Fatalf("runContextProvider for a missing command: want errProviderNotFound, got %v", err)
	}

	recordTestContext(t, "recorded through MCP")
	testutil.StageFile(t, dir, "feat.go", "package feat\n")
	stderr := captureStderr(t, func() {
		captureStdout(t, func() { err = Commit([]string{"--quiet", "-m", "feat"}) })
	})
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if !strings.Contains(stderr, "command not found") {
		t.Errorf("warning should say the command was not found, got:\n%s", stderr)
	}
	if note, ok := readNote(t, dir, "HEAD"); !ok || note.AgentContext == nil || note.AgentContext.IntentSummary != "recorded through MCP" {
		t.Errorf("note = %+v, %v", note, ok)
	}
}

// A provider that ran and failed (non-zero exit, bad output) is not
// masked: the recorded context may predate what the provider would say.
func TestCommitDoesNotMaskOtherProviderFailures(t *testing.T) {
	providerShellOnPath(t)
	for name, cli := range map[string]testutil.FakeCLI{
		"exit 3":   {Stderr: "provider exploded\n", ExitCode: 3},
		"exit 127": {Stderr: "inner tool exploded\n", ExitCode: 127},
		"bad JSON": {Stdout: "not json"},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "exit 127" && runtime.GOOS != "windows" {
				t.Skip("on POSIX, a provider exiting 127 is indistinguishable from sh's command-not-found")
			}
			testutil.FakeCLIOnPath(t, "ctxprovider", cli)
			t.Setenv("AGIT_CONTEXT_COMMAND", "ctxprovider")
			dir := testutil.InitRepo(t)
			recordTestContext(t, "recorded through MCP")
			testutil.StageFile(t, dir, "feat.go", "package feat\n")

			var err error
			captureStdout(t, func() { err = Commit([]string{"--quiet", "-m", "feat"}) })
			if err == nil || errors.Is(err, errProviderNotFound) {
				t.Fatalf("want the provider failure, got %v", err)
			}
		})
	}
}
