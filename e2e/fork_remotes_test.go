package e2e

import (
	"path/filepath"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// TestForkRemotes: in a fork setup (origin = the fork, upstream = the base
// repository, added after `agit init`), `agit init --remote upstream`
// configures the notes refspec there, and `agit fetch --all` brings notes
// from both remotes instead of origin only.
func TestForkRemotes(t *testing.T) {
	t.Parallel()

	root := tempDir(t)
	maintainer := newUser(t, "Maya")
	alice := newUser(t, "Alice")

	// The base repository, with context on its history.
	upstream := maintainer.bareRemote(root)
	m := maintainer.clone(upstream, filepath.Join(root, "maya"))
	maintainer.mustAgit(m, "init")
	maintainer.commitFile(m, "README.md", "# app\n", "seed")
	maintainer.git(m, "push", "-q", "-u", "origin", "main")
	maintainer.recordContext(m, map[string]string{"provider": "codex", "intent": "Add the parser", "files": "parser.go"})
	testutil.WriteFile(t, filepath.Join(m, "parser.go"), "package app\n")
	maintainer.git(m, "add", "parser.go")
	maintainer.mustAgit(m, "commit", "-m", "Add the parser")
	base := maintainer.git(m, "rev-parse", "HEAD")
	maintainer.mustAgit(m, "push", "-q")

	// Alice's fork starts as a copy of upstream (code only), then she
	// adds her own context there.
	fork := filepath.Join(root, "fork.git")
	alice.git(root, "clone", "-q", "--bare", upstream, fork)
	a := alice.clone(fork, filepath.Join(root, "alice"))
	alice.mustAgit(a, "init")
	alice.recordContext(a, map[string]string{"provider": "claude", "intent": "Speed up the parser", "files": "parser.go"})
	testutil.WriteFile(t, filepath.Join(a, "parser.go"), "package app // faster\n")
	alice.git(a, "add", "parser.go")
	alice.mustAgit(a, "commit", "-m", "Speed up the parser")
	mine := alice.git(a, "rev-parse", "HEAD")
	alice.mustAgit(a, "push", "-q")

	// A second clone of her fork, which also tracks upstream.
	a2 := alice.clone(fork, filepath.Join(root, "alice-laptop"))
	alice.mustAgit(a2, "init")
	alice.git(a2, "remote", "add", "upstream", upstream)
	mustContain(t, "agit init --remote upstream", alice.mustAgit(a2, "init", "--remote", "upstream").stdout, "configured 'upstream'")
	alice.failAgit(a2, "init", "--remote", "nope")

	out := alice.mustAgit(a2, "fetch", "--all").stdout
	mustContain(t, "agit fetch --all", out, "fetched logic notes from 'origin'", "logic notes from 'upstream'")
	if got := str(t, alice.noteJSON(a2, base), "agentContext", "intentSummary"); got != "Add the parser" {
		t.Errorf("upstream's context after fetch --all: %q", got)
	}
	if got := str(t, alice.noteJSON(a2, mine), "agentContext", "intentSummary"); got != "Speed up the parser" {
		t.Errorf("the fork's context after fetch --all: %q", got)
	}
}
