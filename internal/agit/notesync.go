package agit

import (
	"fmt"
	"math/rand"
	"regexp"
	"sort"
	"strings"
	"time"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

// Team notes sync. refs/notes/agit is the local, writable notes ref, and no
// fetch ever overwrites it. Each remote's notes land in a remote-tracking
// notes ref, refs/notes/remotes/<remote>/agit, the way branches land in
// refs/remotes/<remote>/*:
//
//   - plain `git fetch`/`git pull`, with the refspec `agit init` configures,
//     only update the tracking ref, so unpushed local notes are never lost;
//   - `agit fetch`, `agit pull`, `agit push` and `agit context carry --push`
//     merge the tracking ref into the local ref: a fast-forward when
//     possible, otherwise `git notes merge -s union`, which concatenates the
//     two notes of a commit annotated on both sides (parseAgitNote reads
//     that as one logical note);
//   - readers (agitNotesReader, `agit why`) fall back to the tracking refs
//     for commits with no local note, so a teammate's context is visible
//     right after a plain `git fetch`, before anything merges it.

const (
	notesTrackingPrefix = "refs/notes/remotes/"

	// legacyNotesFetchRefspec is what `agit init` configured before: a
	// forced fetch straight into the local ref, so a plain `git fetch`
	// replaced local notes with the remote's and dropped unpushed ones.
	legacyNotesFetchRefspec = "+" + NotesRef + ":" + NotesRef

	// notesScratchRef stages a URL remote's notes during a sync (a URL has
	// no tracking ref). It is deleted afterwards.
	notesScratchRef = "refs/notes/agit-sync-incoming"

	// notesPreFetchRef pins the local notes while a user's git fetch/pull
	// runs, so keepLocalNotes can merge them back if git replaced them.
	notesPreFetchRef = "refs/notes/agit-prefetch"

	notesPushAttempts = 5
)

// notesPushBackoff waits between notes push attempts; tests replace it.
var notesPushBackoff = func(attempt int) {
	time.Sleep(time.Duration(attempt)*time.Second + time.Duration(rand.Intn(1000))*time.Millisecond)
}

// notesBeforePush runs right before each notes push attempt; tests use it
// to simulate a teammate pushing notes first.
var notesBeforePush = func() {}

func notesTrackingRef(remote string) string {
	return notesTrackingPrefix + remote + "/agit"
}

// notesFetchRefspec maps a remote's refs/notes/agit onto its tracking ref.
// It is a glob on purpose: `git fetch` dies with "couldn't find remote ref"
// on an exact refspec the remote lacks, which would break plain `git fetch`
// in every repo whose remote has no agit notes yet. The glob matches the
// empty string, so refs/notes/agit maps exactly to notesTrackingRef.
func notesFetchRefspec(remote string) string {
	return "+" + NotesRef + "*:" + notesTrackingPrefix + remote + "/agit*"
}

// notesRefspecTarget reports where a fetch refspec stores the remote's
// refs/notes/agit; ok is false when the refspec does not fetch it.
func notesRefspecTarget(spec string) (dst string, forced bool, ok bool) {
	spec = strings.TrimSpace(spec)
	if spec == "" || strings.HasPrefix(spec, "^") {
		return "", false, false
	}
	if strings.HasPrefix(spec, "+") {
		forced = true
		spec = spec[1:]
	}
	src, dst, found := strings.Cut(spec, ":")
	if !found || dst == "" {
		return "", false, false
	}
	srcPrefix, srcSuffix, srcGlob := strings.Cut(src, "*")
	if !srcGlob {
		if src != NotesRef {
			return "", false, false
		}
		return dst, forced, true
	}
	if !strings.HasPrefix(NotesRef, srcPrefix) || !strings.HasSuffix(NotesRef[len(srcPrefix):], srcSuffix) {
		return "", false, false
	}
	star := NotesRef[len(srcPrefix) : len(NotesRef)-len(srcSuffix)]
	dstPrefix, dstSuffix, _ := strings.Cut(dst, "*")
	return dstPrefix + star + dstSuffix, forced, true
}

// notesRefspecReport classifies one remote's fetch refspecs for agit notes.
type notesRefspecReport struct {
	tracking bool     // fetches refs/notes/agit into the remote's tracking ref
	legacy   bool     // holds the forced refspec older `agit init` wrote
	direct   []string // other refspecs that fetch straight into refs/notes/agit
}

func inspectNotesRefspecs(remote string, specs []string) notesRefspecReport {
	var r notesRefspecReport
	for _, spec := range specs {
		spec = strings.TrimSpace(spec)
		if spec == legacyNotesFetchRefspec {
			r.legacy = true
			continue
		}
		dst, _, ok := notesRefspecTarget(spec)
		switch {
		case !ok:
		case dst == notesTrackingRef(remote):
			r.tracking = true
		case dst == NotesRef:
			r.direct = append(r.direct, spec)
		}
	}
	return r
}

func remoteFetchRefspecs(remote string) []string {
	out, _ := gitwrap.OutputQuiet("config", "--get-all", "remote."+remote+".fetch")
	var specs []string
	for _, line := range strings.Split(out, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			specs = append(specs, s)
		}
	}
	return specs
}

// legacyNotesRefspecPattern matches exactly the legacy refspec as a
// `git config` value pattern, so only that value is touched.
var legacyNotesRefspecPattern = "^" + regexp.QuoteMeta(legacyNotesFetchRefspec) + "$"

type notesSyncResult int

const (
	notesSyncNoRemoteNotes notesSyncResult = iota
	notesSyncUpToDate
	notesSyncUpdated // the local ref was created or fast-forwarded
	notesSyncMerged  // a union notes merge commit joined both histories
)

// syncNotesFromRemote fetches the remote's agit notes into its tracking
// ref and merges them into the local notes ref without discarding local
// ones. A remote with no agit notes is not an error.
func syncNotesFromRemote(remote string) (notesSyncResult, error) {
	ref := notesTrackingRef(remote)
	if !hasRemote(remote) {
		ref = notesScratchRef
		defer func() { _, _ = gitwrap.OutputQuiet("update-ref", "-d", notesScratchRef) }()
	}
	found, err := fetchRemoteNotes(remote, ref)
	if err != nil || !found {
		return notesSyncNoRemoteNotes, err
	}
	return mergeNotesIntoLocal(ref)
}

// fetchRemoteNotes fetches the remote's refs/notes/agit into ref. --refmap=
// stops a configured refspec into refs/notes/agit (the legacy one) from
// overwriting the local notes as a side effect of this fetch.
func fetchRemoteNotes(remote, ref string) (bool, error) {
	out, err := gitOutputCombined("ls-remote", remote, NotesRef)
	if err != nil {
		return false, fmt.Errorf("cannot read notes from remote %q: %v\n%s", remote, err, out)
	}
	if strings.TrimSpace(out) == "" {
		return false, nil
	}
	if out, err := gitOutputCombined("fetch", "-q", "--no-tags", "--refmap=", remote, "+"+NotesRef+":"+ref); err != nil {
		return false, fmt.Errorf("fetching %s from %s failed: %v\n%s", NotesRef, remote, err, out)
	}
	return true, nil
}

// mergeNotesIntoLocal folds the notes at ref into the local notes ref:
// create or fast-forward when possible, otherwise a union notes merge, which
// keeps both sides and concatenates the notes of a commit annotated on
// both. Never cat_sort_uniq: it sorts lines and corrupts pretty JSON.
func mergeNotesIntoLocal(ref string) (notesSyncResult, error) {
	incoming, err := gitwrap.OutputQuiet("rev-parse", "--verify", "--quiet", ref)
	if err != nil || incoming == "" {
		return notesSyncUpToDate, fmt.Errorf("notes ref %s not found", ref)
	}
	local, err := gitwrap.OutputQuiet("rev-parse", "--verify", "--quiet", NotesRef)
	switch {
	case err != nil || local == "":
		// The empty old value makes this fail rather than overwrite notes
		// written concurrently.
		if _, err := gitOutputCombined("update-ref", NotesRef, incoming, ""); err != nil {
			return notesSyncUpToDate, fmt.Errorf("creating %s failed: %v", NotesRef, err)
		}
		return notesSyncUpdated, nil
	case local == incoming, isAncestor(incoming, local):
		return notesSyncUpToDate, nil
	case isAncestor(local, incoming):
		if _, err := gitOutputCombined("update-ref", NotesRef, incoming, local); err != nil {
			return notesSyncUpToDate, fmt.Errorf("fast-forwarding %s failed: %v", NotesRef, err)
		}
		return notesSyncUpdated, nil
	default:
		if out, err := gitOutputCombined("notes", "--ref=agit", "merge", "-q", "-s", "union", ref); err != nil {
			return notesSyncUpToDate, fmt.Errorf("merging %s into %s failed: %v\n%s", ref, NotesRef, err, out)
		}
		return notesSyncMerged, nil
	}
}

// pushNotesWithRetry pushes the local notes ref to remote, never forced. A
// rejection means someone pushed notes first: merge theirs and push again,
// up to notesPushAttempts. prepare, when set, runs after every sync and
// reports whether it changed the local notes; with nothing pending there is
// nothing to push. syncFirst syncs before the first attempt too, for
// callers that must build on the remote's notes.
func pushNotesWithRetry(remote string, syncFirst bool, prepare func() (bool, error)) error {
	pending := prepare == nil
	for attempt := 1; ; attempt++ {
		synced := syncFirst || attempt > 1
		if synced {
			if _, err := syncNotesFromRemote(remote); err != nil {
				return err
			}
		}
		if prepare != nil {
			wrote, err := prepare()
			if err != nil {
				return err
			}
			pending = pending || wrote
		}
		if !pending {
			return nil
		}

		notesBeforePush()
		out, err := gitOutputCombined("push", remote, NotesRef+":"+NotesRef)
		if err == nil {
			fmt.Printf("agit: pushed agit notes to %s\n", remote)
			return nil
		}
		if !notesPushRejected(out) {
			return fmt.Errorf("pushing %s to %s failed: %v\n%s", NotesRef, remote, err, out)
		}
		if attempt >= notesPushAttempts {
			return fmt.Errorf("pushing %s to %s failed after %d attempts: %v\n%s", NotesRef, remote, attempt, err, out)
		}
		fmt.Printf("agit: notes push to %s rejected (someone pushed notes first); merging and retrying (%d/%d)\n", remote, attempt, notesPushAttempts)
		// Rejected right after a sync means a concurrent push raced us:
		// back off. The first rejection of an unsynced push is the
		// ordinary "teammate pushed earlier" case and retries at once.
		if synced {
			notesPushBackoff(attempt)
		}
	}
}

// notesPushRejected reports whether a failed push lost a race for the notes
// ref (worth a sync and retry) rather than failing for good (auth, network,
// a server hook). git prints these markers untranslated.
func notesPushRejected(out string) bool {
	if strings.Contains(out, "[rejected]") {
		return true
	}
	return strings.Contains(out, "[remote rejected]") &&
		(strings.Contains(out, "cannot lock ref") || strings.Contains(out, "failed to update ref") || strings.Contains(out, "incorrect old value"))
}

// keepLocalNotes runs a user's `git fetch`/`git pull` and merges back any
// local notes it replaced. A forced refspec into refs/notes/agit (the one
// older `agit init` wrote) makes git overwrite the local notes with the
// remote's; agit's own fetch and pull must not lose unpushed context
// whatever the config says.
func keepLocalNotes(run func() error) error {
	before, _ := gitwrap.OutputQuiet("rev-parse", "--verify", "--quiet", NotesRef)
	if before == "" {
		return run()
	}
	if _, err := gitOutputCombined("update-ref", notesPreFetchRef, before); err != nil {
		return fmt.Errorf("pinning local agit notes failed: %v", err)
	}
	keepPin := false
	defer func() {
		if !keepPin {
			_, _ = gitwrap.OutputQuiet("update-ref", "-d", notesPreFetchRef)
		}
	}()

	runErr := run()

	after, _ := gitwrap.OutputQuiet("rev-parse", "--verify", "--quiet", NotesRef)
	if after == before || (after != "" && isAncestor(before, after)) {
		return runErr
	}
	if _, err := mergeNotesIntoLocal(notesPreFetchRef); err != nil {
		keepPin = true
		return fmt.Errorf("git replaced your local agit notes and merging them back failed; they are kept at %s: %w", notesPreFetchRef, err)
	}
	fmt.Println("agit: git overwrote your local agit notes during the fetch; merged your unpushed notes back")
	fmt.Println("agit: run `agit init` so plain git fetch stops overwriting them")
	return runErr
}

// notesTrackingRefs lists the remote-tracking agit notes refs, origin's
// first, then by name.
func notesTrackingRefs(run gitRunner) []string {
	out, err := run("for-each-ref", "--format=%(refname)", notesTrackingPrefix)
	if err != nil {
		return nil
	}
	var refs []string
	for _, line := range strings.Split(out, "\n") {
		ref := strings.TrimSpace(line)
		if strings.HasSuffix(ref, "/agit") {
			refs = append(refs, ref)
		}
	}
	origin := notesTrackingRef("origin")
	sort.SliceStable(refs, func(i, j int) bool {
		if (refs[i] == origin) != (refs[j] == origin) {
			return refs[i] == origin
		}
		return refs[i] < refs[j]
	})
	return refs
}
