package agit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
	"github.com/Satari4545/ai-git/internal/state"
)

// The commit-msg hook gives plain `git commit` the Agit-Context-ID trailer
// `agit commit` adds, so a commit shows it has context even where its note
// was never pushed.
//
// The trailer must name the note post-commit attaches, but the context ID
// hashes the logic delta and the commit does not exist yet when the
// message is final. commit-msg therefore computes the whole note from the
// index git is about to commit (GIT_INDEX_FILE), stores it in
// .agit/state/pending-note.json, and appends the trailer; post-commit then
// attaches exactly those bytes. It does so only when the new commit carries
// that trailer and has the tree the note was computed for, so a payload
// left by an aborted commit, or skipped with --no-verify, never lands on an
// unrelated commit. Without a usable payload post-commit falls back to
// attaching context with no trailer, as before.

const pendingNoteSchemaVersion = "agit.pending-note.v0"

// pendingNote is the note commit-msg promised in its trailer.
type pendingNote struct {
	SchemaVersion    string `json:"schemaVersion"`
	ContextID        string `json:"contextID"`
	Tree             string `json:"tree"`             // tree of the commit the note describes
	Parent           string `json:"parent,omitempty"` // HEAD when the message was written
	ContextDigest    string `json:"contextDigest"`    // digest of the current.json attached
	ContextCreatedAt string `json:"contextCreatedAt,omitempty"`
	CreatedAt        string `json:"createdAt"`
	Note             string `json:"note"` // the note, byte for byte
}

func pendingNotePath() string {
	return filepath.Join(agitStateDir(), "pending-note.json")
}

func loadPendingNote() (*pendingNote, error) {
	raw, err := os.ReadFile(pendingNotePath())
	if err != nil {
		return nil, err
	}
	var p pendingNote
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.ContextID == "" || p.Tree == "" || p.Note == "" {
		return nil, errors.New("incomplete pending note")
	}
	return &p, nil
}

func removePendingNote() {
	_ = os.Remove(pendingNotePath())
}

func savePendingNote(p *pendingNote) error {
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	dir := agitStateDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "pending-note-*.json.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), pendingNotePath())
}

// HookCommitMsg is `agit hook commit-msg <message-file>`, run by the
// installed hook before git creates the commit. Like post-commit it never
// fails the commit: problems are one stderr warning line, and the caller
// always exits 0.
func HookCommitMsg(args []string) {
	if os.Getenv(commitInProgressEnv) == "1" {
		return
	}
	if len(args) < 1 || args[0] == "" {
		fmt.Fprintln(os.Stderr, "agit: warning: commit-msg hook: no message file given (re-run agit hooks install)")
		return
	}
	if err := runCommitMsgHook(args[0]); err != nil {
		fmt.Fprintf(os.Stderr, "agit: warning: commit-msg hook: %v\n", err)
	}
}

func runCommitMsgHook(msgFile string) error {
	// Whatever an earlier, aborted commit left is void now: this commit
	// either makes a new promise or none.
	previous, _ := loadPendingNote()
	removePendingNote()

	// Rebases and picks replay existing work, and `git merge` runs
	// commit-msg but never post-commit, so its trailer would name a note
	// nobody attaches. post-commit still handles a `git commit` that
	// concludes a merge, without a trailer, as before.
	if historyRewriteInProgress() || gitPathExists("MERGE_HEAD") {
		return nil
	}

	raw, err := os.ReadFile(msgFile)
	if err != nil {
		return err
	}
	msg := string(raw)
	comment := commitCommentPrefix()

	// A trailer agit added for an aborted commit can come back in a reused
	// message (git commit -F .git/COMMIT_EDITMSG): drop it and decide
	// afresh, so the trailer always matches this commit's note.
	if previous != nil {
		msg = removeContextIDTrailer(msg, previous.ContextID)
	}
	writeBack := func() error {
		if msg == string(raw) {
			return nil
		}
		return os.WriteFile(msgFile, []byte(msg), 0o644)
	}

	body := commitMessageBody(msg, comment)
	// An empty message aborts the commit; a trailer would make it commit.
	if strings.TrimSpace(body) == "" {
		return writeBack()
	}
	// Never a second trailer: agit commit's, an amended commit's, or one
	// the author wrote.
	if contextIDTrailerRe.MatchString(body) {
		return writeBack()
	}

	ctx, ok, digest, err := loadAgentContextWithDigest()
	if err != nil {
		if wbErr := writeBack(); wbErr != nil {
			return wbErr
		}
		return fmt.Errorf("could not read active agent context: %w", err)
	}
	if !ok {
		return writeBack()
	}
	if _, consumed := contextConsumption(digest); consumed {
		return writeBack()
	}
	if validateContextFreshness(ctx, nil) != nil {
		// post-commit prints the stale-context hint.
		return writeBack()
	}

	pending, err := buildPendingNote(ctx, digest, body)
	if err != nil {
		if wbErr := writeBack(); wbErr != nil {
			return wbErr
		}
		return err
	}
	if err := writeBack(); err != nil {
		return err
	}
	if err := savePendingNote(pending); err != nil {
		return fmt.Errorf("could not save the pending context note: %w", err)
	}
	if out, err := gitOutputCombined("interpret-trailers", "--in-place", "--no-divider",
		"--where", "end", "--if-exists", "add", "--if-missing", "add",
		"--trailer", "Agit-Context-ID: "+pending.ContextID, msgFile); err != nil {
		removePendingNote()
		return fmt.Errorf("could not add the Agit-Context-ID trailer: %v: %s", err, out)
	}
	return nil
}

// buildPendingNote computes the note post-commit will attach, from a copy
// of the index git is committing, so neither git's locked index nor the
// user's is ever written.
func buildPendingNote(ctx *AgentContext, digest, body string) (*pendingNote, error) {
	index, cleanup, err := copyIndex()
	if err != nil {
		return nil, err
	}
	defer cleanup()

	head := resolveRevQuiet("HEAD")
	intent := ctx.IntentSummary
	if intent == "" {
		intent = firstLine(body)
	}
	// Compared with HEAD: for an amend that is the commit being replaced,
	// so the note lists what the amend changed.
	_, contextID, rawState, err := state.CaptureSnapshot(intent, state.IndexSnapshot{IndexFile: index, Base: head}, sanitizeLogicDelta)
	if err != nil {
		return nil, err
	}

	cmd := exec.Command("git", "write-tree")
	cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+index)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("could not compute the commit's tree: %w", err)
	}
	tree := strings.TrimSpace(string(out))

	note, err := buildContextNote(contextID, rawState, ctx, attachedByHook)
	if err != nil {
		return nil, err
	}
	return &pendingNote{
		SchemaVersion:    pendingNoteSchemaVersion,
		ContextID:        contextID,
		Tree:             tree,
		Parent:           head,
		ContextDigest:    digest,
		ContextCreatedAt: ctx.CreatedAt,
		CreatedAt:        time.Now().UTC().Format(time.RFC3339),
		Note:             string(note),
	}, nil
}

// attachPendingNote is post-commit's first step: attach the note
// commit-msg promised, when head is the commit it was promised for.
// promised reports whether head's message names the pending note's context
// ID; when it does but the note no longer fits head, nothing is attached,
// because a note under another ID would contradict the trailer. The
// pending file is consumed either way.
func attachPendingNote(head string) (attached bool, promised bool, err error) {
	pending, err := loadPendingNote()
	removePendingNote()
	if err != nil {
		return false, false, nil
	}

	msg, err := gitwrap.OutputQuiet("log", "-1", "--format=%B", head)
	if err != nil {
		return false, false, nil
	}
	for _, m := range contextIDTrailerRe.FindAllStringSubmatch(msg, -1) {
		if m[1] == pending.ContextID {
			promised = true
		}
	}
	if !promised || !pendingNoteFits(pending, head) {
		return false, promised, nil
	}

	if err := writeNote(head, []byte(pending.Note), false); err != nil {
		return false, true, fmt.Errorf("could not attach context note: %w", err)
	}
	marked := &AgentContext{CreatedAt: pending.ContextCreatedAt}
	if err := markContextConsumed(pending.ContextDigest, marked, head, pending.ContextID, attachedByHook); err != nil {
		fmt.Fprintf(os.Stderr, "agit: warning: could not mark agent context as used: %v\n", err)
	}
	return true, true, nil
}

// pendingNoteFits reports whether pending still describes head: it is
// recent, its context was not used by another commit, and head has the
// tree it was computed for.
func pendingNoteFits(pending *pendingNote, head string) bool {
	if created, err := time.Parse(time.RFC3339, pending.CreatedAt); err != nil || time.Since(created) > contextFreshnessWindow {
		return false
	}
	if _, consumed := contextConsumption(pending.ContextDigest); consumed {
		return false
	}
	tree, err := gitwrap.OutputQuiet("rev-parse", "--verify", "-q", head+"^{tree}")
	return err == nil && tree == pending.Tree
}

// commitCommentPrefix is the prefix git strips comment lines by
// (core.commentString, core.commentChar, default "#"). With "auto" git
// picks a character per message; "#" is its first choice.
func commitCommentPrefix() string {
	for _, key := range []string{"core.commentString", "core.commentChar"} {
		if v, _ := gitwrap.OutputQuiet("config", "--get", key); v != "" && v != "auto" {
			return v
		}
	}
	return "#"
}

// commitMessageBody is the part of a message file git will keep: lines
// before the scissors line, without comment lines.
func commitMessageBody(msg, comment string) string {
	scissors := comment + " ------------------------ >8 ------------------------"
	var kept []string
	for _, line := range strings.Split(msg, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == scissors {
			break
		}
		if strings.HasPrefix(line, comment) {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// removeContextIDTrailer drops the lines naming id as Agit-Context-ID.
func removeContextIDTrailer(msg, id string) string {
	re := regexp.MustCompile(`(?mi)^[ \t]*Agit-Context-ID:[ \t]*` + regexp.QuoteMeta(id) + `[ \t]*\r?\n?`)
	return re.ReplaceAllString(msg, "")
}

func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

// gitPathExists reports whether $GIT_DIR/<name> exists.
func gitPathExists(name string) bool {
	p, err := gitwrap.OutputQuiet("rev-parse", "--git-path", name)
	if err != nil || p == "" {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}
