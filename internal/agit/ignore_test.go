package agit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

func readExclude(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, ".git", "info", "exclude"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

func TestInitIgnoresAgitStateIdempotently(t *testing.T) {
	dir := testutil.InitRepo(t)

	for i := 0; i < 2; i++ {
		if err := Init(); err != nil {
			t.Fatalf("Init() run %d = %v", i+1, err)
		}
	}

	if got := strings.Count(readExclude(t, dir), "\n.agit/\n"); got != 1 {
		t.Fatalf("info/exclude has %d .agit/ entries after two inits, want 1:\n%s", got, readExclude(t, dir))
	}

	testutil.WriteFile(t, filepath.Join(dir, ".agit", "state", "current.json"), "{}")
	testutil.WriteFile(t, filepath.Join(dir, "a.txt"), "a")
	testutil.RunGit(t, dir, "add", ".")
	staged := testutil.RunGit(t, dir, "diff", "--cached", "--name-only")
	if strings.Contains(staged, ".agit") {
		t.Fatalf("git add . staged agit state:\n%s", staged)
	}
	if !strings.Contains(staged, "a.txt") {
		t.Fatalf("git add . did not stage a.txt:\n%s", staged)
	}
}

func TestEnsureAgitStateIgnoredRespectsExistingGitignore(t *testing.T) {
	dir := testutil.InitRepo(t)
	testutil.WriteFile(t, filepath.Join(dir, ".gitignore"), ".agit/\n")

	changed, err := ensureAgitStateIgnored()
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("ensureAgitStateIgnored changed info/exclude although .gitignore already covers .agit/")
	}
	if strings.Contains(readExclude(t, dir), ".agit/") {
		t.Fatal("info/exclude gained a duplicate .agit/ rule")
	}
}

func TestEnsureAgitStateIgnoredKeepsExistingRules(t *testing.T) {
	dir := testutil.InitRepo(t)
	excludePath := filepath.Join(dir, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(excludePath, []byte("*.log"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := ensureAgitStateIgnored(); err != nil {
		t.Fatal(err)
	}

	got := readExclude(t, dir)
	if !strings.HasPrefix(got, "*.log\n") || !strings.HasSuffix(got, "\n.agit/\n") {
		t.Fatalf("unexpected info/exclude:\n%q", got)
	}
}

func TestSaveAgentContextIgnoresAgitStateWithoutInit(t *testing.T) {
	dir := testutil.InitRepo(t)

	if err := SaveAgentContext(&AgentContext{IntentSummary: "x"}); err != nil {
		t.Fatal(err)
	}

	testutil.RunGit(t, dir, "add", ".")
	if staged := testutil.RunGit(t, dir, "diff", "--cached", "--name-only"); strings.Contains(staged, ".agit") {
		t.Fatalf("agit state is stageable after record_context without init:\n%s", staged)
	}
}
