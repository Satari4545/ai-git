package e2e

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// TestSquashMergeCarry covers a GitHub-style squash merge: the squash
// commit is created server-side, so the PR commits' notes never reach it.
// `agit context carry --push` copies them onto it (the CI path), Bob sees
// both contexts on main, and `agit context summary` renders the PR.
func TestSquashMergeCarry(t *testing.T) {
	t.Parallel()

	root := tempDir(t)
	alice := newUser(t, "Alice")
	bob := newUser(t, "Bob")

	remote := alice.bareRemote(root)
	a := alice.clone(remote, filepath.Join(root, "alice"))
	alice.mustAgit(a, "init")
	base := alice.commitFile(a, "app.go", "package app\n", "seed")
	alice.git(a, "push", "-q", "-u", "origin", "main")
	alice.git(a, "checkout", "-q", "-b", "feature/cache")

	alice.recordContext(a, map[string]string{"provider": "codex", "intent": "Add LRU cache", "files": "cache.go", "decisions": "LRU with 1k entries"})
	testutil.WriteFile(t, filepath.Join(a, "cache.go"), "package app\n\ntype LRU struct{}\n")
	alice.git(a, "add", "cache.go")
	alice.mustAgit(a, "commit", "-m", "Add LRU cache")
	c1 := alice.git(a, "rev-parse", "HEAD")

	alice.recordContext(a, map[string]string{"provider": "codex", "intent": "Evict on memory pressure", "files": "cache.go", "decisions": "evict at 80% heap", "risks": "GC pauses under load"})
	testutil.WriteFile(t, filepath.Join(a, "cache.go"), "package app\n\ntype LRU struct{}\n\nfunc (LRU) Evict() {}\n")
	alice.git(a, "add", "cache.go")
	alice.mustAgit(a, "commit", "-m", "Evict on memory pressure")
	c2 := alice.git(a, "rev-parse", "HEAD")
	id1, id2 := alice.trailerID(a, c1), alice.trailerID(a, c2)
	alice.mustAgit(a, "push", "-u", "origin", "feature/cache")

	// GitHub squash merge: one new commit on main whose default message
	// concatenates the PR commit messages, trailers included.
	alice.git(a, "checkout", "-q", "main")
	tree := alice.git(a, "rev-parse", "feature/cache^{tree}")
	msg := "Feature cache (#12)\n\n* Add LRU cache\n\nAgit-Context-ID: " + id1 + "\n\n* Evict on memory pressure\n\nAgit-Context-ID: " + id2 + "\n"
	r := alice.run(a, msg, "git", "commit-tree", tree, "-p", "main", "-F", "-")
	if r.code != 0 {
		t.Fatalf("git commit-tree:\n%s", r)
	}
	squash := strings.TrimSpace(r.stdout)
	alice.git(a, "merge", "-q", "--ff-only", squash)
	alice.git(a, "push", "-q", "origin", "main")
	if alice.hasNote(a, squash) {
		t.Fatal("the squash commit must start without a note")
	}
	mustContain(t, "why before carry", alice.mustAgit(a, "why", "cache.go").stdout, "no AGIT context recorded for cache.go")

	prRange := base + "..origin/feature/cache"

	// Dry run prints the payload and writes nothing.
	dry := alice.mustAgit(a, "context", "carry", prRange, "--onto", "main", "--dry-run").stdout
	mustContain(t, "carry --dry-run", dry, "dry run: would write context from 2 of 2 commit(s)")
	if alice.hasNote(a, squash) {
		t.Fatal("--dry-run wrote a note")
	}

	// The CI path: sync remote notes, carry, push.
	out := alice.mustAgit(a, "context", "carry", prRange, "--onto", squash, "--push", "origin").stdout
	mustContain(t, "carry --push", out, "carried context from 2 of 2 commit(s)", "names 2 context ID(s); 2 carried", "pushed agit notes to origin")
	note := alice.noteJSON(a, squash)
	carried, _ := field(t, note, "carriedFrom").([]any)
	if len(carried) != 2 || str(t, note, "carriedFrom", 0, "commit") != c1 || str(t, note, "carriedFrom", 1, "commit") != c2 {
		t.Fatalf("carriedFrom must list %s then %s: %v", c1, c2, note["carriedFrom"])
	}
	if str(t, note, "carriedFrom", 0, "contextID") != id1 || str(t, note, "carriedFrom", 1, "contextID") != id2 {
		t.Errorf("carriedFrom context IDs must match the trailers: %v", note["carriedFrom"])
	}

	// Carrying again changes nothing.
	mustContain(t, "carry again", alice.mustAgit(a, "context", "carry", prRange, "--onto", squash, "--push", "origin").stdout, "already carries this context")

	// Bob clones main and sees both PR contexts on the squash commit.
	b := bob.clone(remote, filepath.Join(root, "bob"))
	bob.mustAgit(b, "init")
	bob.mustAgit(b, "fetch")
	why := bob.mustAgit(b, "why", "cache.go").stdout
	mustContain(t, "Bob why on main", why, "LRU with 1k entries", "evict at 80% heap", "GC pauses under load")
	whyJSON := decodeJSON(t, bob.mustAgit(b, "why", "--json", "cache.go").stdout)
	if str(t, whyJSON, "results", 0, "commits", 0, "commit") != squash {
		t.Errorf("why on main must point at the squash commit: %v", whyJSON)
	}
	if got := strs(t, whyJSON, "results", 0, "commits", 0, "decisions"); !slices.Contains(got, "LRU with 1k entries") || !slices.Contains(got, "evict at 80% heap") {
		t.Errorf("squash commit decisions = %q", got)
	}
	bob.mustAgit(b, "checkout", "--no-feed-context", "main")
	restored := decodeJSON(t, readFile(t, filepath.Join(b, ".agit", "state", "checkout.json")))
	if n := len(field(t, restored, "note", "carriedFrom").([]any)); n != 2 {
		t.Errorf("restored checkout context carries %d contexts, want 2", n)
	}

	// PR summary as Markdown: a well-formed bot comment.
	md := bob.mustAgit(b, "context", "summary", prRange, "--markdown").stdout
	if !strings.HasPrefix(md, "<!-- agit-context -->\n") {
		t.Errorf("summary must start with the bot marker:\n%s", md)
	}
	mustContain(t, "summary markdown", md,
		"### ai-git context",
		"**2 of 2 commits** in this PR carry agent context (codex).",
		"**Decisions**\n\n- LRU with 1k entries\n- evict at 80% heap\n",
		"**Risks**\n\n- GC pauses under load\n",
		"| Commit | Subject | Agent | Intent |\n| --- | --- | --- | --- |\n",
	)
	if strings.Count(md, "<details>") != 1 || strings.Count(md, "</details>") != 1 {
		t.Errorf("summary must have one balanced <details> block:\n%s", md)
	}
	var rows []string
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(line, "| `") {
			rows = append(rows, line)
		}
	}
	if len(rows) != 2 {
		t.Errorf("summary table: want 2 commit rows, got %d:\n%s", len(rows), md)
	}
	for _, row := range rows {
		if cells := strings.Count(row, "|") - strings.Count(row, `\|`); cells != 5 {
			t.Errorf("table row must have 4 cells: %q", row)
		}
	}
	sum := decodeJSON(t, bob.mustAgit(b, "context", "summary", prRange, "--json").stdout)
	if field(t, sum, "commits") != 2.0 || field(t, sum, "withContext") != 2.0 {
		t.Errorf("summary --json: %v", sum)
	}
	mustContain(t, "summary of main", bob.mustAgit(b, "context", "summary", base+"..main").stdout, "(carries 2 contexts)")
}

// TestRebaseAutosquashKeepsNotes: with the notes.rewriteRef agit init
// sets, amend and `rebase -i --autosquash` keep context, and the fixup's
// note is concatenated onto the target, which every reader merges.
func TestRebaseAutosquashKeepsNotes(t *testing.T) {
	t.Parallel()

	u := newUser(t, "Alice")
	repo := u.initRepo(filepath.Join(tempDir(t), "repo"))
	u.mustAgit(repo, "init")
	if got := u.git(repo, "config", "--get-all", "notes.rewriteRef"); got != "refs/notes/agit" {
		t.Fatalf("agit init must set notes.rewriteRef, got %q", got)
	}
	u.mustAgit(repo, "hooks", "install")
	base := u.commitFile(repo, "README.md", "readme\n", "seed")

	u.recordContext(repo, map[string]string{"provider": "codex", "intent": "Parse config", "files": "config.go", "decisions": "TOML over YAML"})
	testutil.WriteFile(t, filepath.Join(repo, "config.go"), "package config\n")
	u.git(repo, "add", "config.go")
	u.mustAgit(repo, "commit", "-m", "Parse config")

	u.recordContext(repo, map[string]string{"provider": "codex", "intent": "Fix config default", "files": "config.go", "decisions": "default port 8080"})
	testutil.WriteFile(t, filepath.Join(repo, "config.go"), "package config\n\nconst Port = 8080\n")
	u.git(repo, "add", "config.go")
	u.git(repo, "commit", "-q", "-m", "fixup! Parse config")
	if got := str(t, u.noteJSON(repo, "HEAD"), "agentContext", "intentSummary"); got != "Fix config default" {
		t.Fatalf("hook note on the fixup commit: intent %q", got)
	}

	// Amend keeps the note on the rewritten commit.
	u.git(repo, "commit", "-q", "--amend", "--no-edit")
	if got := str(t, u.noteJSON(repo, "HEAD"), "agentContext", "intentSummary"); got != "Fix config default" {
		t.Fatalf("note after amend: intent %q", got)
	}

	u.env = append(u.env, "GIT_SEQUENCE_EDITOR=true")
	u.git(repo, "rebase", "-q", "-i", "--autosquash", base)
	if n := u.git(repo, "rev-list", "--count", base+"..HEAD"); n != "1" {
		t.Fatalf("autosquash left %s commits, want 1", n)
	}

	mustContain(t, "agit debug", u.mustAgit(repo, "debug").stdout, "Note holds 2 concatenated contexts")
	mustContain(t, "why after autosquash", u.mustAgit(repo, "why", "config.go").stdout, "TOML over YAML", "default port 8080")
	log := decodeJSON(t, u.mustAgit(repo, "context", "log", "--json", "-n", "1").stdout)
	if got := field(t, log, 0, "summary", "carried"); got != 2.0 {
		t.Errorf("context log carried = %v, want 2", got)
	}
	u.mustAgit(repo, "checkout", "--no-feed-context", "main")
	restored := decodeJSON(t, readFile(t, filepath.Join(repo, ".agit", "state", "checkout.json")))
	if n := len(field(t, restored, "note", "carriedFrom").([]any)); n != 2 {
		t.Errorf("restored context carries %d contexts, want 2", n)
	}
}
