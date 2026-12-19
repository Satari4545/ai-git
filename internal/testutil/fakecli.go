package testutil

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// A fake CLI is the running test binary, linked or copied into a
// directory under the CLI's name, next to a JSON spec. When agit executes
// it, Main finds the spec beside the executable and acts as the CLI
// instead of running tests. Real executables behave the same on every
// platform, unlike #!/bin/sh stubs, which Windows cannot run, and .cmd
// stubs, which cannot receive multi-line arguments such as agit's prompts.

// FakeCLI describes what a fake CLI does when invoked. The zero value
// prints nothing and exits 0. Every invocation records its arguments in
// the args file InstallFakeCLI returns, overwriting the previous record.
type FakeCLI struct {
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	ExitCode int    `json:"exitCode,omitempty"`

	// When OutputFlag appears in the arguments, OutputContent is written
	// to the path that follows it, as `codex exec --output-last-message
	// <path>` does.
	OutputFlag    string `json:"outputFlag,omitempty"`
	OutputContent string `json:"outputContent,omitempty"`

	// Sleep delays the CLI after it records its arguments, for timeout
	// tests.
	Sleep time.Duration `json:"sleep,omitempty"`
}

type fakeCLISpec struct {
	FakeCLI
	ArgsFile string `json:"argsFile"`
}

const fakeCLISpecSuffix = ".fakecli.json"

// InstallFakeCLI installs a fake CLI called name (a bare name such as
// "codex", without extension) into dir, and returns the file its
// arguments are recorded in; read it with ReadFakeCLIArgs. The package
// must use Main as its TestMain.
func InstallFakeCLI(t *testing.T, dir, name string, cli FakeCLI) (argsFile string) {
	t.Helper()

	if strings.ContainsAny(name, `./\`) {
		t.Fatalf("fake CLI name %q must be a bare name without extension", name)
	}
	src := fakeCLIBinary(t)

	argsFile = filepath.Join(dir, name+".args.json")
	spec, err := json.Marshal(fakeCLISpec{FakeCLI: cli, ArgsFile: argsFile})
	if err != nil {
		t.Fatal(err)
	}
	WriteFile(t, filepath.Join(dir, name+fakeCLISpecSuffix), string(spec))

	for _, file := range fakeCLIFileNames(name) {
		dst := filepath.Join(dir, file)
		if err := os.Link(src, dst); err != nil {
			if err := copyExecutable(src, dst); err != nil {
				t.Fatalf("install fake CLI %s: %v", dst, err)
			}
		}
	}
	return argsFile
}

// FakeCLIOnPath installs a fake CLI in a fresh directory and puts that
// directory first on PATH for the rest of the test.
func FakeCLIOnPath(t *testing.T, name string, cli FakeCLI) (argsFile string) {
	t.Helper()

	dir := t.TempDir()
	argsFile = InstallFakeCLI(t, dir, name, cli)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsFile
}

// ReadFakeCLIArgs returns the arguments of a fake CLI's latest
// invocation, failing the test if it was never invoked.
func ReadFakeCLIArgs(t *testing.T, argsFile string) []string {
	t.Helper()

	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("fake CLI was not invoked: %v", err)
	}
	var args []string
	if err := json.Unmarshal(raw, &args); err != nil {
		t.Fatalf("fake CLI args record %s: %v", argsFile, err)
	}
	return args
}

// fakeCLIFileNames lists the file names a fake CLI is installed under.
func fakeCLIFileNames(name string) []string {
	if runtime.GOOS != "windows" {
		return []string{name}
	}
	// agit runs most bridge CLIs on Windows by their npm shim name, such
	// as codex.cmd. exec.LookPath("codex.cmd") also tries the PATHEXT
	// extensions, so a real executable named codex.cmd.exe answers it.
	return []string{name + ".exe", name + ".cmd.exe"}
}

var (
	fakeCLIOnce sync.Once
	fakeCLIPath string
	fakeCLIErr  error
)

// fakeCLIBinary returns a copy of the test binary inside the sandbox, to
// link fake CLIs to. Linking to the copy rather than to the running binary
// keeps the links deletable on Windows, which refuses to delete any name
// of a running executable, so t.TempDir cleanup can remove them.
func fakeCLIBinary(t *testing.T) string {
	t.Helper()

	if sandboxDir == "" {
		t.Fatal("fake CLIs need testutil.Main as the package TestMain")
	}
	fakeCLIOnce.Do(func() {
		self, err := os.Executable()
		if err != nil {
			fakeCLIErr = err
			return
		}
		dst := filepath.Join(sandboxDir, "fakecli", "fakecli"+filepath.Ext(self))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			fakeCLIErr = err
			return
		}
		fakeCLIPath, fakeCLIErr = dst, copyExecutable(self, dst)
	})
	if fakeCLIErr != nil {
		t.Fatalf("prepare fake CLI binary: %v", fakeCLIErr)
	}
	return fakeCLIPath
}

func copyExecutable(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// runFakeCLIIfInstalled acts as a fake CLI and exits when this process was
// started through one InstallFakeCLI installed. Otherwise it returns.
func runFakeCLIIfInstalled() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	stem, _, _ := strings.Cut(filepath.Base(exe), ".")
	specPath := filepath.Join(filepath.Dir(exe), stem+fakeCLISpecSuffix)
	raw, err := os.ReadFile(specPath)
	if err != nil {
		if os.Getenv(sandboxEnv) != "" {
			// Started from inside a test run, so this must be a fake CLI
			// whose spec is gone. Running the tests here would recurse.
			fmt.Fprintf(os.Stderr, "testutil: %s has no fake CLI spec at %s\n", exe, specPath)
			os.Exit(127)
		}
		return
	}
	os.Exit(runFakeCLI(raw))
}

func runFakeCLI(raw []byte) int {
	var spec fakeCLISpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		fmt.Fprintf(os.Stderr, "testutil: invalid fake CLI spec: %v\n", err)
		return 127
	}

	args := append([]string{}, os.Args[1:]...)
	recorded, err := json.Marshal(args)
	if err == nil {
		err = os.WriteFile(spec.ArgsFile, recorded, 0o644)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "testutil: record fake CLI args: %v\n", err)
		return 127
	}

	time.Sleep(spec.Sleep)

	if spec.OutputFlag != "" {
		out := ""
		for i := 0; i+1 < len(args); i++ {
			if args[i] == spec.OutputFlag {
				out = args[i+1]
			}
		}
		if out != "" {
			if err := os.WriteFile(out, []byte(spec.OutputContent), 0o644); err != nil {
				fmt.Fprintf(os.Stderr, "testutil: write %s: %v\n", out, err)
				return 127
			}
		}
	}

	os.Stdout.WriteString(spec.Stdout)
	os.Stderr.WriteString(spec.Stderr)
	return spec.ExitCode
}
