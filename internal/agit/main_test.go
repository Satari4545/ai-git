package agit

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// TestMain runs every test in a sandboxed home with agent CLIs removed
// from PATH, so no test can edit the user's real agent config or launch a
// real agent. Tests still isolate themselves: testutil.SetHome for the home
// directory, testutil.FakeCLIOnPath or testutil.InstallFakeCLI for agent
// CLIs.
func TestMain(m *testing.M) {
	testutil.Main(m)
}

// TestSandboxGuardsEveryBridgeCLI keeps TestMain's PATH guard in step with
// the bridges: every CLI agit can run must be one the guard removes.
func TestSandboxGuardsEveryBridgeCLI(t *testing.T) {
	for _, name := range BridgeNames() {
		exe, err := BridgeExecutable(name)
		if err != nil {
			t.Fatal(err)
		}
		stem := strings.TrimSuffix(exe, filepath.Ext(exe))
		if !slices.Contains(testutil.AgentCLIs, stem) {
			t.Errorf("bridge %s runs %q, which testutil.AgentCLIs does not guard", name, exe)
		}
	}
}
