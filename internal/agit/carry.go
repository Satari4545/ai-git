package agit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

// `agit context carry` copies context onto commits that rewrote others:
// a GitHub squash merge or rebase merge creates new commits server-side and
// notes never follow them, so without this the context is missing on main,
// exactly where a teammate's agent looks for it.

const (
	// A PR range far beyond this almost always means a wrong base.
	maxRangeCommits = 500

	carryPushAttempts = 5

	// Scratch ref for the remote notes during `--push`; deleted afterwards.
	notesIncomingRef = "refs/notes/agit-carry-incoming"
)

// carryPushBackoff waits between push attempts; tests replace it.
var carryPushBackoff = func(attempt int) {
	time.Sleep(time.Duration(attempt)*time.Second + time.Duration(rand.Intn(1000))*time.Millisecond)
}

// carryBeforePush runs right before each notes push; tests use it to
// simulate a concurrent merge pushing notes first.
var carryBeforePush = func() {}

// GitHub's default squash message concatenates the PR's commit messages, so
// a squash commit can carry several of these trailers.
var contextIDTrailerRe = regexp.MustCompile(`(?mi)^[ \t]*Agit-Context-ID:[ \t]*(\S+)[ \t]*$`)

const carryUsage = "usage: agit context carry <base>..<head> --onto <commit> [--dry-run] [--push <remote>]"

type carryOptions struct {
	rangeSpec string
	onto      string
	dryRun    bool
	pushTo    string
}

// commitRange is a <base>..<head> range resolved to commit SHAs.
type commitRange struct {
	spec string
	base string
	head string
}

func (r commitRange) revs() string { return r.base + ".." + r.head }

type rangeCommit struct {
	Commit     string
	Short      string
	Subject    string
	Merge      bool
	TrailerIDs []string
	HasNote    bool
	Note       json.RawMessage
	NoteErr    error
}

// Commit statuses shared by carry diagnostics and the PR summary.
const (
	statusContext     = "context"
	statusMissingNote = "missing-note"
	statusNoContext   = "no-context"
	statusUnreadable  = "unreadable"
	statusMerge       = "merge"
)

// status classifies a range commit. missing-note means the commit message
// names an Agit-Context-ID but no note is present locally: the author
// committed with agit but never pushed the notes (or they were not fetched).
// Merge commits without context are not counted as missing context.
func (c rangeCommit) status() string {
	switch {
	case c.NoteErr != nil:
		return statusUnreadable
	case c.HasNote:
		return statusContext
	case len(c.TrailerIDs) > 0:
		return statusMissingNote
	case c.Merge:
		return statusMerge
	default:
		return statusNoContext
	}
}

func ContextCarry(args []string) error {
	opts, err := parseCarryArgs(args)
	if err != nil {
		return err
	}
	if opts.pushTo != "" {
		return carryAndPush(opts)
	}
	_, err = carryNotes(opts)
	return err
}

func parseCarryArgs(args []string) (carryOptions, error) {
	var opts carryOptions
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--onto" || a == "--push":
			if i+1 >= len(args) || args[i+1] == "" {
				return opts, fmt.Errorf("%s requires a value (%s)", a, carryUsage)
			}
			i++
			if a == "--onto" {
				opts.onto = args[i]
			} else {
				opts.pushTo = args[i]
			}
		case strings.HasPrefix(a, "--onto="):
			opts.onto = strings.TrimPrefix(a, "--onto=")
		case strings.HasPrefix(a, "--push="):
			opts.pushTo = strings.TrimPrefix(a, "--push=")
		case a == "--dry-run" || a == "-n":
			opts.dryRun = true
		case strings.HasPrefix(a, "-"):
			return opts, fmt.Errorf("unknown flag %q (%s)", a, carryUsage)
		case opts.rangeSpec == "":
			opts.rangeSpec = a
		default:
			return opts, fmt.Errorf("unexpected argument %q (%s)", a, carryUsage)
		}
	}
	if opts.rangeSpec == "" || opts.onto == "" {
		return opts, errors.New(carryUsage)
	}
	if opts.dryRun && opts.pushTo != "" {
		return opts, errors.New("--dry-run and --push cannot be combined")
	}
	return opts, nil
}

// resolveCommitRange accepts <base>..<head> (an empty side means HEAD).
func resolveCommitRange(spec string) (commitRange, error) {
	if strings.Contains(spec, "...") {
		return commitRange{}, fmt.Errorf("symmetric range %q is not supported; use <base>..<head>", spec)
	}
	idx := strings.Index(spec, "..")
	if idx < 0 {
		return commitRange{}, fmt.Errorf("range %q must look like <base>..<head>", spec)
	}
	base, err := resolveCommit(fallback(spec[:idx], "HEAD"))
	if err != nil {
		return commitRange{}, err
	}
	head, err := resolveCommit(fallback(spec[idx+2:], "HEAD"))
	if err != nil {
		return commitRange{}, err
	}
	return commitRange{spec: spec, base: base, head: head}, nil
}

func resolveCommit(rev string) (string, error) {
	if strings.HasPrefix(rev, "-") {
		return "", fmt.Errorf("invalid revision %q", rev)
	}
	sha, err := gitwrap.OutputQuiet("rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil || sha == "" {
		return "", fmt.Errorf("unknown commit %q (fetch it first?)", rev)
	}
	return sha, nil
}

// listRangeCommits returns the commits in the range oldest first, each
// with its logical AGIT note (if any) and Agit-Context-ID trailers.
func listRangeCommits(r commitRange) ([]rangeCommit, error) {
	countOut, err := gitwrap.OutputQuiet("rev-list", "--count", r.revs())
	if err != nil {
		return nil, fmt.Errorf("git rev-list %s failed: %w", r.spec, err)
	}
	if n, _ := strconv.Atoi(countOut); n > maxRangeCommits {
		return nil, fmt.Errorf("range %s has %d commits (max %d); check the base", r.spec, n, maxRangeCommits)
	}

	out, err := gitwrap.OutputQuiet("log", "--reverse", "--format=%H%x1f%h%x1f%P%x1f%s%x1f%B%x1e", r.revs(), "--")
	if err != nil {
		return nil, fmt.Errorf("git log %s failed: %w", r.spec, err)
	}

	var commits []rangeCommit
	for _, rec := range strings.Split(out, "\x1e") {
		rec = strings.TrimLeft(rec, "\r\n")
		if rec == "" {
			continue
		}
		f := strings.SplitN(rec, "\x1f", 5)
		if len(f) != 5 {
			continue
		}
		c := rangeCommit{
			Commit:     f[0],
			Short:      f[1],
			Merge:      len(strings.Fields(f[2])) > 1,
			Subject:    f[3],
			TrailerIDs: contextIDTrailers(f[4]),
		}
		c.Note, c.HasNote, c.NoteErr = readAgitNote(c.Commit)
		commits = append(commits, c)
	}
	return commits, nil
}

func contextIDTrailers(message string) []string {
	var ids []string
	for _, m := range contextIDTrailerRe.FindAllStringSubmatch(message, -1) {
		ids = appendUnique(ids, m[1])
	}
	return ids
}

// carryNotes writes (or, with dryRun, prints) one combined note on the
// target. It reports whether the local notes ref changed.
func carryNotes(opts carryOptions) (bool, error) {
	r, err := resolveCommitRange(opts.rangeSpec)
	if err != nil {
		return false, err
	}
	target, err := resolveCommit(opts.onto)
	if err != nil {
		return false, err
	}
	targetShort := shortSHA(target)

	// Merge commits and fast-forwards keep the original commits (and their
	// notes) in the target's history: there is nothing to carry.
	if isAncestor(r.head, target) {
		fmt.Printf("agit: %s is already in the history of %s; its notes stay attached, nothing to carry\n", shortSHA(r.head), targetShort)
		return false, nil
	}

	commits, err := listRangeCommits(r)
	if err != nil {
		return false, err
	}

	var sources []noteSource
	existing, hasExisting, err := readAgitNote(target)
	if err != nil {
		return false, fmt.Errorf("existing AGIT note on %s is unreadable (%v); refusing to overwrite it", targetShort, err)
	}
	if hasExisting {
		var obj noteObject
		if err := json.Unmarshal(existing, &obj); err != nil || obj == nil {
			return false, fmt.Errorf("existing AGIT note on %s is not a JSON object; refusing to overwrite it", targetShort)
		}
		subject, _ := gitwrap.OutputQuiet("log", "-1", "--format=%s", target)
		sources = append(sources, noteSource{commit: target, subject: subject, note: obj})
	}

	carried, considered := 0, 0
	var missing []string
	for _, c := range commits {
		switch c.status() {
		case statusMerge:
			continue
		case statusUnreadable:
			fmt.Fprintf(os.Stderr, "agit: warning: skipping unreadable note on %s: %v\n", c.Short, c.NoteErr)
		case statusMissingNote:
			missing = append(missing, c.Short)
		case statusContext:
			var obj noteObject
			if err := json.Unmarshal(c.Note, &obj); err != nil || obj == nil {
				fmt.Fprintf(os.Stderr, "agit: warning: skipping non-object note on %s\n", c.Short)
				break
			}
			sources = append(sources, noteSource{commit: c.Commit, subject: c.Subject, note: obj})
			carried++
		}
		considered++
	}

	if len(missing) > 0 {
		fmt.Printf("agit: %d commit(s) name an Agit-Context-ID but have no note here (not pushed?): %s\n", len(missing), strings.Join(missing, ", "))
	}
	if carried == 0 {
		fmt.Printf("agit: no AGIT notes on the %d commit(s) in %s; nothing to carry\n", considered, r.spec)
		return false, nil
	}

	payload, merged, err := buildCarriedNote(sources)
	if err != nil {
		return false, err
	}
	reportTargetTrailers(target, merged)

	if hasExisting && compactJSON(existing) == compactJSON(payload) {
		fmt.Printf("agit: %s already carries this context; nothing to do\n", targetShort)
		return false, nil
	}

	if opts.dryRun {
		fmt.Printf("agit: dry run: would write context from %d of %d commit(s) onto %s:\n", carried, considered, targetShort)
		fmt.Println(string(payload))
		return false, nil
	}

	if err := writeAgitNote(target, payload); err != nil {
		return false, err
	}
	fmt.Printf("agit: carried context from %d of %d commit(s) onto %s\n", carried, considered, targetShort)
	return true, nil
}

// buildCarriedNote merges the sources and recomputes contextID over the
// combined payload, so it identifies exactly this set of contexts. The
// output is deterministic, which makes carrying idempotent.
func buildCarriedNote(sources []noteSource) ([]byte, noteObject, error) {
	merged := mergeNoteObjects(sources)
	delete(merged, "contextID")
	body, err := json.Marshal(merged)
	if err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(body)
	idRaw, err := json.Marshal("ctx_sha256:" + hex.EncodeToString(sum[:]))
	if err != nil {
		return nil, nil, err
	}
	merged["contextID"] = idRaw
	payload, err := json.MarshalIndent(merged, "", "  ")
	return payload, merged, err
}

// reportTargetTrailers cross-checks the target's Agit-Context-ID trailers
// (a GitHub squash message lists one per PR commit) against what was
// carried, so a missing context is visible rather than silent.
func reportTargetTrailers(target string, merged noteObject) {
	message, err := gitwrap.OutputQuiet("log", "-1", "--format=%B", target)
	if err != nil {
		return
	}
	ids := contextIDTrailers(message)
	if len(ids) == 0 {
		return
	}
	var entries []carriedContext
	_ = json.Unmarshal(merged["carriedFrom"], &entries)
	have := map[string]bool{}
	for _, e := range entries {
		have[e.ContextID] = true
	}
	var unmatched []string
	for _, id := range ids {
		if !have[id] {
			unmatched = append(unmatched, shortContextID(id))
		}
	}
	fmt.Printf("agit: %s names %d context ID(s); %d carried\n", shortSHA(target), len(ids), len(ids)-len(unmatched))
	if len(unmatched) > 0 {
		fmt.Printf("agit: no note found for: %s\n", strings.Join(unmatched, ", "))
	}
}

func writeAgitNote(commit string, payload []byte) error {
	tmp, err := os.CreateTemp("", "agit-note-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(payload); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if _, err := gitwrap.OutputQuiet("notes", "--ref=agit", "add", "-f", "-F", tmp.Name(), commit); err != nil {
		return fmt.Errorf("writing AGIT note on %s failed: %w", shortSHA(commit), err)
	}
	return nil
}

// carryAndPush is the CI path: sync the remote notes, carry, push; when a
// concurrent merge pushed notes first, the push is rejected and the whole
// sync-carry-push cycle repeats on top of the newer remote notes.
func carryAndPush(opts carryOptions) error {
	remote := opts.pushTo
	if !hasRemote(remote) {
		return fmt.Errorf("no remote named %q", remote)
	}

	pending := false
	for attempt := 1; ; attempt++ {
		if err := syncNotesFromRemote(remote); err != nil {
			return err
		}
		wrote, err := carryNotes(opts)
		if err != nil {
			return err
		}
		pending = pending || wrote
		if !pending {
			return nil
		}

		carryBeforePush()
		out, err := gitOutputCombined("push", remote, NotesRef+":"+NotesRef)
		if err == nil {
			fmt.Printf("agit: pushed agit notes to %s\n", remote)
			return nil
		}
		if attempt >= carryPushAttempts {
			return fmt.Errorf("pushing %s to %s failed after %d attempts: %v\n%s", NotesRef, remote, attempt, err, out)
		}
		fmt.Printf("agit: notes push to %s rejected (concurrent update?); retrying (%d/%d)\n", remote, attempt, carryPushAttempts)
		carryPushBackoff(attempt)
	}
}

// syncNotesFromRemote brings the remote's agit notes into the local notes
// ref without discarding local ones: fast-forward when possible, otherwise
// a union notes merge (same-commit conflicts concatenate, which every agit
// reader parses). --refmap= stops a configured `+refs/notes/agit` fetch
// refspec from force-overwriting local notes as a side effect.
func syncNotesFromRemote(remote string) error {
	out, err := gitwrap.OutputQuiet("ls-remote", remote, NotesRef)
	if err != nil {
		return fmt.Errorf("cannot read notes from remote %q: %w", remote, err)
	}
	if strings.TrimSpace(out) == "" {
		return nil
	}

	if out, err := gitOutputCombined("fetch", "-q", "--no-tags", "--refmap=", remote, "+"+NotesRef+":"+notesIncomingRef); err != nil {
		return fmt.Errorf("fetching %s from %s failed: %v\n%s", NotesRef, remote, err, out)
	}
	defer func() { _, _ = gitwrap.OutputQuiet("update-ref", "-d", notesIncomingRef) }()

	incoming, err := gitwrap.OutputQuiet("rev-parse", "--verify", "--quiet", notesIncomingRef)
	if err != nil {
		return err
	}
	local, err := gitwrap.OutputQuiet("rev-parse", "--verify", "--quiet", NotesRef)
	switch {
	case err != nil || local == "":
		_, err = gitwrap.OutputQuiet("update-ref", NotesRef, incoming)
		return err
	case local == incoming:
		return nil
	case isAncestor(incoming, local):
		return nil
	case isAncestor(local, incoming):
		_, err = gitwrap.OutputQuiet("update-ref", NotesRef, incoming, local)
		return err
	default:
		if out, err := gitOutputCombined("notes", "--ref=agit", "merge", "-q", "-s", "union", notesIncomingRef); err != nil {
			return fmt.Errorf("merging remote agit notes failed: %v\n%s", err, out)
		}
		return nil
	}
}

func isAncestor(ancestor, descendant string) bool {
	_, err := gitwrap.OutputQuiet("merge-base", "--is-ancestor", ancestor, descendant)
	return err == nil
}

// gitOutputCombined runs git and returns stdout+stderr for error reports,
// without echoing either to the user.
func gitOutputCombined(args ...string) (string, error) {
	out, err := exec.Command("git", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
