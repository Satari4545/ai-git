package agit

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// On Windows, npm installs agent CLIs as .cmd shims, and a batch file
// runs its arguments through cmd.exe. These tests run the bridges against
// a real npm shim whose node.exe is a fake CLI, so they see what reaches
// the agent after cmd.exe, not just what agit meant to send.

// hostileArg holds every character cmd.exe gives meaning to. Through a
// batch file, the quoted & ends the command and starts `echo PWNED>marker`.
const hostileArg = `ok "&echo PWNED>marker&" %PATH% %COMSPEC% !PATH! ^ | < > ( ) end`

// hostileNote is a teammate-written note whose intent spans lines and
// carries cmd.exe metacharacters, as one arriving through `git fetch`
// could.
const hostileNote = `{
  "contextID": "ctx_sha256:hostile",
  "logicState": {
    "schemaVersion": "agit.logic-delta.v0",
    "agentThinking": {"intentSummary": "line one\nline two \"&echo PWNED>marker&\" %PATH% ^ | < >"},
    "codeReality": {"activeFiles": ["feat.go"]}
  }
}`

// assertNoMarker fails the test if cmd.exe ran the payload's
// `echo PWNED>marker` in the working directory.
func assertNoMarker(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("marker"); err == nil {
		t.Fatal("cmd.exe executed a command embedded in an argument: marker file was created")
	}
}

// restoreHostileCheckout commits, attaches hostileNote, restores it as the
// checkout context and returns that context, as `agit checkout` would.
func restoreHostileCheckout(t *testing.T) *RestoredCheckoutContext {
	t.Helper()

	dir := testutil.InitRepo(t)
	testutil.SetHome(t, t.TempDir())
	head := testutil.CommitFile(t, dir, "feat.go", "package x", "feature work")
	addAgitNote(t, dir, head, hostileNote)
	if _, err := RestoreHEADContext(); err != nil {
		t.Fatalf("RestoreHEADContext failed: %v", err)
	}
	ctx, err := LoadCheckoutContext()
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

// shimBridge is a bridge whose CLI npm installs as a .cmd shim on
// Windows, with the fake output its Provide needs and the prompt Provide
// sends.
type shimBridge struct {
	bridge AgentBridge
	stem   string // the CLI's name without .cmd, e.g. "claude"
	cli    testutil.FakeCLI
	prompt string
}

func shimBridges(t *testing.T) []shimBridge {
	t.Helper()

	const answer = `{"intent":"via npm shim"}`
	envelope, _ := json.Marshal(map[string]string{"result": answer})
	bridges := []shimBridge{
		{bridge: codexBridge{}, cli: testutil.FakeCLI{OutputFlag: "--output-last-message", OutputContent: answer}, prompt: codexContextPrompt()},
		{bridge: claudeCodeBridge{}, cli: testutil.FakeCLI{Stdout: string(envelope)}, prompt: claudeCodeContextPrompt()},
		{bridge: geminiBridge{}, cli: testutil.FakeCLI{Stdout: answer}, prompt: geminiContextPrompt()},
		{bridge: opencodeBridge{}, cli: testutil.FakeCLI{Stdout: answer}, prompt: opencodeContextPrompt()},
		{bridge: piBridge{}, cli: testutil.FakeCLI{Stdout: answer}, prompt: piContextPrompt()},
	}
	for i, b := range bridges {
		exe, err := BridgeExecutable(b.bridge.Name())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.EqualFold(filepath.Ext(exe), ".cmd") {
			t.Fatalf("bridge %s runs %s, expected an npm .cmd shim on Windows", b.bridge.Name(), exe)
		}
		bridges[i].stem = strings.TrimSuffix(exe, filepath.Ext(exe))
	}
	return bridges
}

func TestNpmShimProvideDeliversPromptVerbatim(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("npm installs .cmd shims on Windows only")
	}
	for _, tt := range shimBridges(t) {
		t.Run(tt.bridge.Name(), func(t *testing.T) {
			testutil.InitRepo(t)
			testutil.SetHome(t, t.TempDir())
			shim := testutil.NpmShimOnPath(t, tt.stem, tt.cli)

			raw, err := tt.bridge.Provide()
			if err != nil {
				t.Fatalf("Provide through npm shim failed: %v", err)
			}
			if !strings.Contains(string(raw), "via npm shim") {
				t.Errorf("Provide returned %s, want the agent's answer", raw)
			}

			args := shim.Args(t)
			if got := args[len(args)-1]; got != tt.prompt {
				t.Errorf("prompt reached the agent as\n%q\nwant\n%q", got, tt.prompt)
			}
		})
	}
}

func TestNpmShimFeedDeliversHostileNoteVerbatim(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("npm installs .cmd shims on Windows only")
	}
	for _, tt := range shimBridges(t) {
		if tt.bridge.Name() == "claude-code" {
			continue // Feed writes a file and runs no CLI.
		}
		t.Run(tt.bridge.Name(), func(t *testing.T) {
			ctx := restoreHostileCheckout(t)
			shim := testutil.NpmShimOnPath(t, tt.stem, testutil.FakeCLI{})
			want, err := feedPromptContext(ctx)
			if err != nil {
				t.Fatal(err)
			}

			if err := tt.bridge.Feed(ctx); err != nil {
				t.Fatalf("Feed through npm shim failed: %v", err)
			}

			assertNoMarker(t)
			args := shim.Args(t)
			if got := args[len(args)-1]; got != want {
				t.Errorf("feed prompt reached the agent as\n%q\nwant\n%q", got, want)
			}
		})
	}
}

func TestNpmShimArgumentsAreNeverExecuted(t *testing.T) {
	testutil.InitRepo(t)
	shim := testutil.NpmShimOnPath(t, "codex", testutil.FakeCLI{})

	for _, arg := range []string{hostileArg, "first line\r\n" + hostileArg + "\nlast line"} {
		err := runBridgeFeed(codexBridge{}, []string{"exec", "resume", "--last", arg}, nil)
		assertNoMarker(t)
		if err != nil {
			t.Fatalf("runBridgeFeed through npm shim failed: %v", err)
		}
		args := shim.Args(t)
		want := []string{"exec", "resume", "--last", arg}
		if strings.Join(args, "\x00") != strings.Join(want, "\x00") {
			t.Errorf("args reached the agent as\n%q\nwant\n%q", args, want)
		}
	}
}

func TestParseCmdShimLayouts(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("batch files run on Windows only")
	}
	const script = `node_modules\@fake\tool\bin\tool.js`
	const nativeBin = `node_modules\@fake\tool\bin\tool.exe`
	const head = "@ECHO off\r\nGOTO start\r\n:find_dp0\r\nSET dp0=%~dp0\r\nEXIT /b\r\n:start\r\nSETLOCAL\r\nCALL :find_dp0\r\n"
	shimNode, pathNode := "shim-node", "path-node"

	tests := []struct {
		name  string
		text  string
		files []string // created beside the shim
		node  string   // which node.exe exists: shimNode, pathNode or ""
		want  []string // "<dir>" and "<path>" stand for the shim's and PATH's directories
		err   string
	}{
		{
			name: "npm, node.exe beside shim", text: testutil.NpmCmdShim, node: shimNode,
			want: []string{`<dir>\node.exe`, `<dir>\` + script},
		},
		{
			name: "npm, node on PATH", text: testutil.NpmCmdShim, node: pathNode,
			want: []string{`<path>\node.exe`, `<dir>\` + script},
		},
		{
			name: "npm, shebang arguments", node: shimNode,
			text: strings.Replace(testutil.NpmCmdShim, `"%_prog%"  "`, `"%_prog%" --no-warnings "`, 1),
			want: []string{`<dir>\node.exe`, "--no-warnings", `<dir>\` + script},
		},
		{
			name: "npm, native bin", files: []string{nativeBin},
			text: head + `"%dp0%\` + nativeBin + `"   %*` + "\r\n",
			want: []string{`<dir>\` + nativeBin},
		},
		{
			name: "legacy, node.exe beside shim", text: testutil.NpmLegacyCmdShim, node: shimNode,
			want: []string{`<dir>\node.exe`, `<dir>\` + script},
		},
		{
			name: "legacy, node on PATH", text: testutil.NpmLegacyCmdShim, node: pathNode,
			want: []string{`<path>\node.exe`, `<dir>\` + script},
		},
		{
			name: "pnpm, arguments after the script", node: shimNode,
			text: `@SETLOCAL` + "\r\n" + `@IF EXIST "%~dp0\node.exe" (` + "\r\n" +
				`  "%~dp0\node.exe"  "%~dp0\SCRIPT" --flag %*` + "\r\n" + `) ELSE (` + "\r\n" +
				`  node  "%~dp0\SCRIPT" --flag %*` + "\r\n)\r\n",
			want: []string{`<dir>\node.exe`, `<dir>\` + script, "--flag"},
		},
		{name: "no node anywhere", text: testutil.NpmCmdShim, err: "program it runs was not found"},
		{name: "script missing", text: strings.ReplaceAll(testutil.NpmCmdShim, "SCRIPT", `gone\x.js`), node: shimNode, err: "does not exist"},
		{name: "other variable", text: `@"%NODE_EXE%" "%~dp0\SCRIPT" %*`, node: shimNode, err: "unrecognized variable"},
		{name: "no %*", text: `@"%~dp0\node.exe" "%~dp0\SCRIPT" %1`, node: shimNode, err: "no line forwards"},
		{name: "pipe", text: `"%~dp0\node.exe" "%~dp0\SCRIPT" %* | more`, node: shimNode, err: "unrecognized command line"},
		{name: "unknown prefix", text: `set X=1 & "%~dp0\node.exe" "%~dp0\SCRIPT" %*`, node: shimNode, err: "unrecognized command line"},
		{name: "wraps a batch file", text: `@"%~dp0\inner.cmd" %*`, files: []string{"inner.cmd"}, err: "not an executable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, pathDir := t.TempDir(), t.TempDir()
			t.Setenv("PATH", pathDir+string(os.PathListSeparator)+testutil.GitOnlyPATH(t))
			testutil.WriteFile(t, filepath.Join(dir, script), "")
			for _, f := range tt.files {
				testutil.WriteFile(t, filepath.Join(dir, f), "")
			}
			switch tt.node {
			case shimNode:
				testutil.WriteFile(t, filepath.Join(dir, "node.exe"), "")
			case pathNode:
				testutil.WriteFile(t, filepath.Join(pathDir, "node.exe"), "")
			}
			shim := filepath.Join(dir, "tool.cmd")
			testutil.WriteFile(t, shim, strings.ReplaceAll(tt.text, "SCRIPT", script))

			got, err := resolveCmdShim(shim)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("resolveCmdShim = %q, %v; want error containing %q", got, err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveCmdShim failed: %v", err)
			}
			var want []string
			for _, w := range tt.want {
				w = strings.Replace(w, "<dir>", dir, 1)
				want = append(want, strings.Replace(w, "<path>", pathDir, 1))
			}
			if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
				t.Errorf("resolveCmdShim =\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// unresolvableShimOnPath installs <name>.cmd, a batch file agit cannot
// resolve because it passes a variable of its own, in a fresh directory
// first on PATH. It runs a fake CLI beside it through cmd.exe, with
// AGIT_TEST_SHIM_FLAG's value as the first argument.
func unresolvableShimOnPath(t *testing.T, name string) (argsFile string) {
	t.Helper()

	dir := t.TempDir()
	argsFile = testutil.InstallFakeCLI(t, dir, "inner", testutil.FakeCLI{})
	testutil.WriteFile(t, filepath.Join(dir, name+".cmd"), "@echo off\r\n\"%~dp0\\inner.exe\" %AGIT_TEST_SHIM_FLAG% %*\r\n")
	t.Setenv("AGIT_TEST_SHIM_FLAG", "--via-cmd")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsFile
}

func TestAgentCommandRefusesUnsafeArgsForUnresolvableBatchFile(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("batch files run on Windows only")
	}
	testutil.InitRepo(t)
	argsFile := unresolvableShimOnPath(t, "agent")

	for _, arg := range []string{"two\nlines", hostileArg, `quote"`, "50%"} {
		cmd, err := agentCommand(context.Background(), "agent.cmd", "exec", arg)
		if err == nil || !strings.Contains(err.Error(), "refusing to run") {
			t.Errorf("agentCommand(%q) = %v, %v; want a refusal", arg, cmd, err)
		}
	}
	assertNoMarker(t)
	if _, err := os.Stat(argsFile); err == nil {
		t.Fatal("the batch file ran although agit refused it")
	}

	// Arguments cmd.exe passes through unchanged still run it.
	cmd, err := agentCommand(context.Background(), "agent.cmd", "mcp", "add", `C:\Program Files\agit\agit.exe`, "sess-1.2_3")
	if err != nil {
		t.Fatalf("agentCommand refused safe arguments: %v", err)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("batch file failed: %v\n%s", err, out)
	}
	got := testutil.ReadFakeCLIArgs(t, argsFile)
	want := []string{"--via-cmd", "mcp", "add", `C:\Program Files\agit\agit.exe`, "sess-1.2_3"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("batch file got %q, want %q", got, want)
	}
}

func TestCheckoutWarnsWhenFeedWouldPassThroughCmd(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("batch files run on Windows only")
	}
	dir := testutil.InitRepo(t)
	testutil.SetHome(t, t.TempDir())
	t.Setenv("AGIT_MCP_SILENT", "1")
	testutil.RunGit(t, dir, "config", "agit.bridge", "codex")
	argsFile := unresolvableShimOnPath(t, "codex")

	head := testutil.CommitFile(t, dir, "feat.go", "package x", "feature work")
	addAgitNote(t, dir, head, hostileNote)
	testutil.RunGit(t, dir, "checkout", "-qb", "other")
	testutil.CommitFile(t, dir, "other.go", "package x", "other work")

	if err := Checkout([]string{"--feed-context", "-q", "-"}); err != nil {
		t.Fatalf("Checkout failed: %v", err)
	}
	assertNoMarker(t)
	if _, err := os.Stat(argsFile); err == nil {
		t.Fatal("the feed ran an unresolvable batch file with the restored note")
	}
	if _, ok, err := LoadCheckoutContextRaw(); err != nil || !ok {
		t.Fatalf("checkout context not restored: ok=%v err=%v", ok, err)
	}
}

func TestAgentCommandLeavesNonWindowsAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("covers the non-Windows path")
	}
	cmd, err := agentCommand(context.Background(), "codex", "exec", hostileArg+"\nmore")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"codex", "exec", hostileArg + "\nmore"}
	if strings.Join(cmd.Args, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("Args = %q, want %q", cmd.Args, want)
	}
}

func TestCmdSafeArg(t *testing.T) {
	for arg, want := range map[string]bool{
		"":                                true,
		"--last":                          true,
		"019a2b3c-sess":                   true,
		`C:\Program Files\agit\agit.exe`:  true,
		`C:\Users\x\AppData\Local\Temp\a`: true,
		"ünïcode, commas; equals=":        true,
		"two\nlines":                      false,
		"cr\r":                            false,
		"tab\t":                           false,
		`say "hi"`:                        false,
		"%PATH%":                          false,
		"!PATH!":                          false,
		"a^b":                             false,
		"a&b":                             false,
		"a|b":                             false,
		"a<b":                             false,
		"a>b":                             false,
		`C:\Program Files (x86)\x`:        false,
	} {
		if got := cmdSafeArg(arg); got != want {
			t.Errorf("cmdSafeArg(%q) = %v, want %v", arg, got, want)
		}
	}
}
