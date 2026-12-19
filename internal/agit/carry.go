package agit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

// `agit context carry` copies context onto commits that rewrote others:
// a GitHub squash merge or rebase merge creates new commits server-side and
// notes never follow them, so without this the context is missing on main,
// exactly where a teammate's agent looks for it.

// A PR range far beyond this almost always means a wrong base.
const maxRangeCommits = 500

// GitHub's default squash message concatenates the PR's commit messages, so
// a squash commit can carry several of these trailers.
var contextIDTrailerRe = regexp.MustCompile(`(?mi)^[ \t]*Agit-Context-ID:[ \t]*(\S+)[ \t]*$`)

const carryUsage = "usage: agit context carry <base>..<head> (--onto <commit> | --onto-range <newbase>..<newhead> | --merged <commit>) [--dry-run] [--push <remote>]"

type carryOptions struct {
	rangeSpec string
	onto      string // one combined note on this commit (squash)
	ontoRange string // one note per rebased commit in this range
	merged    string // detect how the range was merged into this commit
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
	valueFlags := map[string]*string{
		"--onto":       &opts.onto,
		"--onto-range": &opts.ontoRange,
		"--merged":     &opts.merged,
		"--push":       &opts.pushTo,
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, value, hasValue := strings.Cut(a, "=")
		if dst, ok := valueFlags[name]; ok {
			if !hasValue {
				if i+1 >= len(args) || args[i+1] == "" {
					return opts, fmt.Errorf("%s requires a value (%s)", name, carryUsage)
				}
				i++
				value = args[i]
			}
			*dst = value
			continue
		}
		switch {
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
	targets := 0
	for _, v := range []string{opts.onto, opts.ontoRange, opts.merged} {
		if v != "" {
			targets++
		}
	}
	if opts.rangeSpec == "" || targets == 0 {
		return opts, errors.New(carryUsage)
	}
	if targets > 1 {
		return opts, fmt.Errorf("use only one of --onto, --onto-range, and --merged (%s)", carryUsage)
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
	if err := checkRangeSize(r); err != nil {
		return nil, err
	}

	out, err := gitwrap.OutputQuiet("log", "--reverse", "--format=%H%x1f%h%x1f%P%x1f%s%x1f%B%x1e", r.revs(), "--")
	if err != nil {
		return nil, fmt.Errorf("git log %s failed: %w", r.spec, err)
	}

	var commits []rangeCommit
	notes := new(agitNotesReader)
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
		c.Note, c.HasNote, c.NoteErr = notes.read(c.Commit)
		commits = append(commits, c)
	}
	return commits, nil
}

// checkRangeSize rejects ranges far larger than any PR, which almost
// always means a wrong base.
func checkRangeSize(r commitRange) error {
	countOut, err := gitwrap.OutputQuiet("rev-list", "--count", r.revs())
	if err != nil {
		return fmt.Errorf("git rev-list %s failed: %w", r.spec, err)
	}
	if n, _ := strconv.Atoi(countOut); n > maxRangeCommits {
		return fmt.Errorf("range %s has %d commits (max %d); check the base", r.spec, n, maxRangeCommits)
	}
	return nil
}

func contextIDTrailers(message string) []string {
	var ids []string
	for _, m := range contextIDTrailerRe.FindAllStringSubmatch(message, -1) {
		ids = appendUnique(ids, m[1])
	}
	return ids
}

// carryNotes writes (or, with dryRun, prints) the carried notes. It
// reports whether the local notes ref changed.
func carryNotes(opts carryOptions) (bool, error) {
	r, err := resolveCommitRange(opts.rangeSpec)
	if err != nil {
		return false, err
	}
	switch {
	case opts.ontoRange != "":
		targets, err := resolveCommitRange(opts.ontoRange)
		if err != nil {
			return false, err
		}
		return carryOntoRange(r, targets, opts.dryRun)
	case opts.merged != "":
		merged, err := resolveCommit(opts.merged)
		if err != nil {
			return false, err
		}
		return carryOntoMerged(r, merged, opts.dryRun)
	default:
		target, err := resolveCommit(opts.onto)
		if err != nil {
			return false, err
		}
		return carryOntoCommit(r, target, opts.dryRun)
	}
}

// carryOntoCommit writes one combined note on target: the squash case.
func carryOntoCommit(r commitRange, target string, dryRun bool) (bool, error) {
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
	cands, missing := carryCandidates(commits)
	reportMissingNotes(missing)
	sources := withNotes(cands)
	if len(sources) == 0 {
		fmt.Printf("agit: no AGIT notes on the %d commit(s) in %s; nothing to carry\n", len(cands), r.spec)
		return false, nil
	}

	plan, err := planTargetNote(target, sources)
	if err != nil {
		return false, err
	}
	reportTargetTrailers(target, plan.merged)

	if plan.unchanged {
		fmt.Printf("agit: %s already carries this context; nothing to do\n", targetShort)
		return false, nil
	}

	if dryRun {
		fmt.Printf("agit: dry run: would write context from %d of %d commit(s) onto %s:\n", len(sources), len(cands), targetShort)
		fmt.Println(string(plan.payload))
		return false, nil
	}

	if err := writeAgitNote(target, plan.payload); err != nil {
		return false, err
	}
	fmt.Printf("agit: carried context from %d of %d commit(s) onto %s\n", len(sources), len(cands), targetShort)
	return true, nil
}

// carryCandidate is a commit a squash or rebase rewrites, with its decoded
// note when it has one that can be carried.
type carryCandidate struct {
	rangeCommit
	obj noteObject // nil: no note, or one that cannot be carried
}

// carryCandidates returns the range's commits that can carry context
// (merge commits without a note are not counted) and the commits whose
// trailer names a context that has no note here. Unreadable notes are
// reported and skipped.
func carryCandidates(commits []rangeCommit) ([]carryCandidate, []string) {
	var cands []carryCandidate
	var missing []string
	for _, c := range commits {
		cand := carryCandidate{rangeCommit: c}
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
			cand.obj = obj
		}
		cands = append(cands, cand)
	}
	return cands, missing
}

func withNotes(cands []carryCandidate) []carryCandidate {
	var out []carryCandidate
	for _, c := range cands {
		if c.obj != nil {
			out = append(out, c)
		}
	}
	return out
}

func reportMissingNotes(missing []string) {
	if len(missing) > 0 {
		fmt.Printf("agit: %d commit(s) name an Agit-Context-ID but have no note here (not pushed?): %s\n", len(missing), strings.Join(missing, ", "))
	}
}

// notePlan is the note one target commit should end up with.
type notePlan struct {
	target    string
	sources   []carryCandidate
	payload   []byte
	merged    noteObject // the logical note the target will hold
	unchanged bool       // the target already carries every source
}

// planTargetNote computes the note target gets when sources (oldest first)
// are carried onto it. An existing note on target is merged in, never
// dropped, and an unreadable one stops the carry rather than being
// overwritten.
func planTargetNote(target string, sources []carryCandidate) (notePlan, error) {
	plan := notePlan{target: target, sources: sources}
	existing, hasExisting, err := readAgitNote(target)
	if err != nil {
		return plan, fmt.Errorf("existing AGIT note on %s is unreadable (%v); refusing to overwrite it", shortSHA(target), err)
	}

	var noteSources []noteSource
	if hasExisting {
		var obj noteObject
		if err := json.Unmarshal(existing, &obj); err != nil || obj == nil {
			return plan, fmt.Errorf("existing AGIT note on %s is not a JSON object; refusing to overwrite it", shortSHA(target))
		}
		if noteCovers(obj, sources) {
			plan.merged, plan.unchanged = obj, true
			return plan, nil
		}
		// A verbatim copy of a source note (what notes.rewriteRef leaves
		// after a local rebase) is that source, not a context of its own.
		if !copiesASource(existing, sources) {
			subject, _ := gitwrap.OutputQuiet("log", "-1", "--format=%s", target)
			noteSources = append(noteSources, noteSource{commit: target, subject: subject, note: obj})
		}
	}
	for _, c := range sources {
		noteSources = append(noteSources, noteSource{commit: c.Commit, subject: c.Subject, note: c.obj})
	}

	plan.payload, plan.merged, err = buildCarriedNote(noteSources)
	if err != nil {
		return plan, err
	}
	plan.unchanged = hasExisting && compactJSON(existing) == compactJSON(plan.payload)
	return plan, nil
}

// noteCovers reports whether the note already holds every context the
// sources carry, by context ID. That makes carrying idempotent, including
// over an overlapping range and onto a commit whose note git already
// copied during a local rebase. Sources without a context ID are never
// covered: their payloads are compared instead.
func noteCovers(note noteObject, sources []carryCandidate) bool {
	have := map[string]bool{}
	var own string
	_ = json.Unmarshal(note["contextID"], &own)
	have[own] = true
	for _, e := range noteEntries(noteSource{note: note}) {
		have[e.ContextID] = true
	}
	for _, c := range sources {
		for _, e := range noteEntries(noteSource{commit: c.Commit, note: c.obj}) {
			if e.ContextID == "" || !have[e.ContextID] {
				return false
			}
		}
	}
	return true
}

func copiesASource(existing json.RawMessage, sources []carryCandidate) bool {
	want := compactJSON(existing)
	for _, c := range sources {
		if compactJSON(c.Note) == want {
			return true
		}
	}
	return false
}

// buildCarriedNote merges the sources. With several contexts it recomputes
// contextID over the combined payload, so it identifies exactly this set of
// contexts. The output is deterministic, which makes carrying idempotent.
func buildCarriedNote(sources []noteSource) ([]byte, noteObject, error) {
	merged := mergeNoteObjects(sources)
	var entries []carriedContext
	_ = json.Unmarshal(merged["carriedFrom"], &entries)
	if len(entries) == 1 && entries[0].ContextID != "" {
		// One context keeps its own ID, so it still matches the
		// Agit-Context-ID trailer a rebase or a one-commit squash kept.
		idRaw, err := json.Marshal(entries[0].ContextID)
		if err != nil {
			return nil, nil, err
		}
		merged["contextID"] = idRaw
		payload, err := json.MarshalIndent(merged, "", "  ")
		return payload, merged, err
	}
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
	have := map[string]bool{}
	for _, e := range noteEntries(noteSource{note: merged}) {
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
	return pushNotesWithRetry(remote, true, func() (bool, error) { return carryNotes(opts) })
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
