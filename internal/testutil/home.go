package testutil

import (
	"os"
	"path/filepath"
	"testing"
)

// homeEnv lists the variables that decide where the user's home and
// per-user config live, for agit and for the agent CLIs it runs, with the
// values that move all of them under home. An empty value means unset.
func homeEnv(home string) [][2]string {
	return [][2]string{
		// os.UserHomeDir reads HOME on Unix but USERPROFILE on Windows.
		{"HOME", home},
		{"USERPROFILE", home},
		{"XDG_CONFIG_HOME", filepath.Join(home, ".config")},
		{"XDG_DATA_HOME", filepath.Join(home, ".local", "share")},
		{"XDG_STATE_HOME", filepath.Join(home, ".local", "state")},
		{"XDG_CACHE_HOME", filepath.Join(home, ".cache")},
		{"APPDATA", filepath.Join(home, "AppData", "Roaming")},
		{"LOCALAPPDATA", filepath.Join(home, "AppData", "Local")},
		// Agent-specific overrides are cleared so they resolve under home.
		{"CODEX_HOME", ""},
		{"PI_CODING_AGENT_DIR", ""},
		{"PI_CODING_AGENT_SESSION_DIR", ""},
	}
}

// SetHome makes dir the user's home directory for the rest of the test:
// HOME and USERPROFILE, the XDG and AppData directories beneath dir, and
// the agent-specific overrides (CODEX_HOME, PI_CODING_AGENT_DIR,
// PI_CODING_AGENT_SESSION_DIR) cleared so they resolve under dir too. A
// test that needs one of those overrides sets it after SetHome.
//
// Use SetHome, never t.Setenv("HOME", ...): on Windows os.UserHomeDir
// reads USERPROFILE, so setting HOME alone leaves agit on the old home.
func SetHome(t *testing.T, dir string) {
	t.Helper()

	for _, kv := range homeEnv(dir) {
		t.Setenv(kv[0], kv[1])
		if kv[1] == "" {
			// t.Setenv still restores the previous value on cleanup.
			os.Unsetenv(kv[0])
		}
	}
}
