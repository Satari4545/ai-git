package e2e

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/testutil"
)

// TestAgentTraceExport drives `agit context export` through the binary:
// context recorded with record-context and attached by `agit commit`, a
// plain commit without context, the default and explicit ranges, and
// --output. Every record must validate against the published Agent Trace
// schema, and a secret stored in the note must not reach the export, even
// with agit.redact off.
func TestAgentTraceExport(t *testing.T) {
	t.Parallel()

	root := tempDir(t)
	alice := newUser(t, "Alice")
	repo := alice.initRepo(filepath.Join(root, "repo"))
	alice.mustAgit(repo, "init")
	base := alice.commitFile(repo, "README.md", "hello\n", "seed")

	const secret = "sk-abcdefghijklmnopqrstuvwxyz0123456789"
	alice.mustAgit(repo, "config", "redact", "off")
	alice.recordContext(repo, map[string]string{"provider": "codex", "intent": "Add parser, key " + secret, "files": "parser.go"})
	testutil.WriteFile(t, filepath.Join(repo, "parser.go"), "package p\n\nfunc Parse() {}\n")
	testutil.WriteFile(t, filepath.Join(repo, "notes.txt"), "typed by a person\n")
	alice.git(repo, "add", "parser.go", "notes.txt")
	alice.mustAgit(repo, "commit", "-m", "Add parser")
	c1 := alice.git(repo, "rev-parse", "HEAD")
	if note := alice.git(repo, "notes", "--ref=agit", "show", c1); !strings.Contains(note, secret) {
		t.Fatalf("setup: the note should hold the unredacted intent:\n%s", note)
	}

	alice.commitFile(repo, "README.md", "hello\nagain\n", "plain commit")

	r := alice.mustAgit(repo, "context", "export", base+"..HEAD")
	lines := strings.Split(strings.TrimSuffix(r.stdout, "\n"), "\n")
	if len(lines) != 1 || lines[0] == "" {
		t.Fatalf("want one JSONL record (one commit has context):\n%s", r)
	}
	if err := testutil.ValidateAgentTraceRecord([]byte(lines[0])); err != nil {
		t.Fatalf("record fails the Agent Trace schema: %v\n%s", err, lines[0])
	}
	rec := decodeJSON(t, lines[0])
	if str(t, rec, "vcs", "revision") != c1 || str(t, rec, "tool", "name") != "agit" || str(t, rec, "tool", "version") != testVersion {
		t.Errorf("vcs/tool = %v / %v", field(t, rec, "vcs"), field(t, rec, "tool"))
	}
	files, _ := field(t, rec, "files").([]any)
	if len(files) != 2 || str(t, rec, "files", 0, "path") != "notes.txt" || str(t, rec, "files", 1, "path") != "parser.go" {
		t.Fatalf("files = %v", field(t, rec, "files"))
	}
	if kind := str(t, rec, "files", 0, "conversations", 0, "contributor", "type"); kind != "unknown" {
		t.Errorf("notes.txt is not in activeFiles: contributor %q, want unknown", kind)
	}
	if kind := str(t, rec, "files", 1, "conversations", 0, "contributor", "type"); kind != "mixed" {
		t.Errorf("parser.go is in activeFiles: contributor %q, want mixed", kind)
	}
	if end := field(t, rec, "files", 1, "conversations", 0, "ranges", 0, "end_line"); end != float64(3) {
		t.Errorf("parser.go range end = %v, want 3", end)
	}
	meta := field(t, rec, "metadata", "com.github.satari4545.ai-git")
	if str(t, meta, "provider") != "codex" || !strings.HasPrefix(str(t, meta, "contextID"), "ctx_sha256:") {
		t.Errorf("metadata = %v", meta)
	}
	mustContain(t, "export intent", str(t, meta, "intent"), "Add parser, key [REDACTED]")
	mustNotContain(t, "export", r.stdout, secret, "Parse()", "typed by a person")
	mustContain(t, "export summary", r.stderr, "Exported 1 Agent Trace record for "+base+"..HEAD (2 commits scanned; 1 without agit context).")

	// Default range without an upstream: HEAD alone, which has no context.
	r = alice.mustAgit(repo, "context", "export")
	if r.stdout != "" {
		t.Errorf("HEAD has no context; want no records, got:\n%s", r.stdout)
	}
	mustContain(t, "default range", r.stderr, "for HEAD (1 commit scanned; 1 without agit context)")

	out := filepath.Join(root, "trace out.jsonl")
	r = alice.mustAgit(repo, "context", "export", c1, "--output", out)
	if r.stdout != "" || readFile(t, out) != lines[0]+"\n" {
		t.Errorf("--output: stdout %q, file %q, want the same record as stdout", r.stdout, readFile(t, out))
	}

	bad := alice.failAgit(repo, "context", "export", "--format", "spdx")
	mustContain(t, "bad format", bad.stderr, "agit context export error:", "unsupported format")
}
