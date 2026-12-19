package testutil

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// NpmShim is a fake npm-installed CLI on Windows: the <name>.cmd batch
// file npm writes for a package bin, which runs node.exe on the package's
// script through cmd.exe, as the real shims under an npm prefix do. Here
// node.exe is a fake CLI, so it records the script path followed by the
// arguments the shim was given.
type NpmShim struct {
	Path     string // the <name>.cmd shim
	Script   string // the package script the shim runs node on
	ArgsFile string // where the fake node.exe records its arguments
}

// NpmCmdShim is the batch file current npm writes for a bin whose script
// starts with #!/usr/bin/env node, with SCRIPT standing for the script's
// path relative to the shim's directory. It is byte for byte the shim npm
// installs for codex, for example.
const NpmCmdShim = "@ECHO off\r\n" +
	"GOTO start\r\n" +
	":find_dp0\r\n" +
	"SET dp0=%~dp0\r\n" +
	"EXIT /b\r\n" +
	":start\r\n" +
	"SETLOCAL\r\n" +
	"CALL :find_dp0\r\n" +
	"\r\n" +
	"IF EXIST \"%dp0%\\node.exe\" (\r\n" +
	"  SET \"_prog=%dp0%\\node.exe\"\r\n" +
	") ELSE (\r\n" +
	"  SET \"_prog=node\"\r\n" +
	"  SET PATHEXT=%PATHEXT:;.JS;=;%\r\n" +
	")\r\n" +
	"\r\n" +
	"endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & \"%_prog%\"  \"%dp0%\\SCRIPT\" %*\r\n"

// NpmLegacyCmdShim is the batch file older npm, yarn and pnpm write for
// the same bin, with SCRIPT as in NpmCmdShim.
const NpmLegacyCmdShim = "@IF EXIST \"%~dp0\\node.exe\" (\r\n" +
	"  \"%~dp0\\node.exe\"  \"%~dp0\\SCRIPT\" %*\r\n" +
	") ELSE (\r\n" +
	"  @SETLOCAL\r\n" +
	"  @SET PATHEXT=%PATHEXT:;.JS;=;%\r\n" +
	"  node  \"%~dp0\\SCRIPT\" %*\r\n" +
	")\r\n"

// NpmShimOnPath installs an npm shim for the CLI called name (a bare name
// such as "codex") in a fresh directory, puts that directory first on
// PATH for the rest of the test, and returns it. The fake node.exe beside
// the shim acts as cli. It skips the test on platforms other than Windows,
// where npm installs no batch files.
func NpmShimOnPath(t *testing.T, name string, cli FakeCLI) NpmShim {
	t.Helper()

	if runtime.GOOS != "windows" {
		t.Skip("npm installs .cmd shims on Windows only")
	}
	dir := t.TempDir()
	shim := WriteNpmShim(t, dir, name, NpmCmdShim, cli)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return shim
}

// WriteNpmShim writes <name>.cmd into dir from shimText, with SCRIPT in
// shimText standing for the package script's path relative to dir, and
// installs a fake node.exe beside it that acts as cli.
func WriteNpmShim(t *testing.T, dir, name, shimText string, cli FakeCLI) NpmShim {
	t.Helper()

	rel := filepath.Join("node_modules", "@fake", name, "bin", name+".js")
	script := filepath.Join(dir, rel)
	WriteFile(t, script, "#!/usr/bin/env node\n")

	shimPath := filepath.Join(dir, name+".cmd")
	WriteFile(t, shimPath, strings.ReplaceAll(shimText, "SCRIPT", rel))

	argsFile := InstallFakeCLI(t, dir, "node", cli)
	return NpmShim{Path: shimPath, Script: script, ArgsFile: argsFile}
}

// Args returns the arguments the shim was invoked with, failing the test
// if node.exe never ran or did not run the shim's script.
func (s NpmShim) Args(t *testing.T) []string {
	t.Helper()

	args := ReadFakeCLIArgs(t, s.ArgsFile)
	if len(args) == 0 || !samePath(args[0], s.Script) {
		t.Fatalf("node.exe ran %q, want the shim's script %s first", args, s.Script)
	}
	return args[1:]
}
