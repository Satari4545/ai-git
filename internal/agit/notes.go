package agit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

// AGIT notes are JSON objects attached to commits under refs/notes/agit.
// Git can legitimately put several objects in one note: with
// notes.rewriteRef set, squash/fixup during a rebase concatenates the notes
// of the folded commits (notes.rewriteMode=concatenate, the default), and
// `git notes merge -s union` does the same for concurrent writers. Every
// note reader goes through parseAgitNote (or readAgitNote) so such notes
// read as one logical note instead of failing.
//
// The logical note keeps the newest source note's keys (contextID,
// logicState, agentContext, ...) unchanged at the top level, so readers that
// only know the original schema keep working, and lists every folded source
// context in the additive carriedFrom field.

// carriedContext is one source context folded into a note. AgentContext is
// copied verbatim from the source note. Intent, Files, and CreatedAt are a
// fallback taken from logicState, set only when the source had no
// agentContext (e.g. it was committed with --allow-missing-context).
type carriedContext struct {
	Commit       string          `json:"commit,omitempty"`
	Subject      string          `json:"subject,omitempty"`
	ContextID    string          `json:"contextID,omitempty"`
	Intent       string          `json:"intent,omitempty"`
	Files        []string        `json:"files,omitempty"`
	CreatedAt    string          `json:"createdAt,omitempty"`
	AgentContext json.RawMessage `json:"agentContext,omitempty"`
}

// noteObject is one decoded AGIT note object, keyed by top-level field.
type noteObject map[string]json.RawMessage

// readAgitNote reads the AGIT note on commit and returns it as one logical
// note. ok is false when the commit has no note (or an empty one), matching
// how the original readers treated a failed `git notes show`.
func readAgitNote(commit string) (note json.RawMessage, ok bool, err error) {
	return new(agitNotesReader).read(commit)
}

type gitRunner func(args ...string) (string, error)

// agitNotesReader reads AGIT notes the way every agit reader should see
// them: the local refs/notes/agit first, then, for a commit with no local
// note, the remote-tracking notes refs that plain `git fetch` updates (see
// notesync.go). Local wins because it already holds everything merged so
// far; the tracking refs only fill gaps until agit merges them. Reuse one
// reader per operation: it indexes the tracking refs once, on first miss.
type agitNotesReader struct {
	loaded   bool
	tracking map[string]noteLocation
}

// noteLocation is where a note lives: its notes ref and blob.
type noteLocation struct {
	ref  string
	blob string
}

// raw returns the raw note text on commit and the notes ref it came from.
func (r *agitNotesReader) raw(commit string) (raw string, ref string, ok bool) {
	if out, err := gitwrap.OutputQuiet("notes", "--ref=agit", "show", commit); err == nil && out != "" {
		return out, NotesRef, true
	}
	if !r.loaded {
		r.loaded = true
		r.tracking = map[string]noteLocation{}
		for _, ref := range notesTrackingRefs(gitwrap.OutputQuiet) {
			_ = indexNotes(gitwrap.OutputQuiet, ref, r.tracking)
		}
	}
	if len(r.tracking) == 0 {
		return "", "", false
	}
	sha := commit
	if !isCommitHex(sha) {
		resolved, err := gitwrap.OutputQuiet("rev-parse", "--verify", "--quiet", commit)
		if err != nil {
			return "", "", false
		}
		sha = resolved
	}
	loc, found := r.tracking[sha]
	if !found {
		return "", "", false
	}
	out, err := gitwrap.OutputQuiet("cat-file", "blob", loc.blob)
	if err != nil || out == "" {
		return "", "", false
	}
	return out, loc.ref, true
}

func (r *agitNotesReader) read(commit string) (json.RawMessage, bool, error) {
	raw, _, ok := r.raw(commit)
	if !ok {
		return nil, false, nil
	}
	note, err := parseAgitNote([]byte(raw))
	if err != nil {
		return nil, true, err
	}
	return note, true, nil
}

// indexNotes adds ref's notes (annotated object -> note blob) to index.
// Entries already present win, so index refs in priority order.
func indexNotes(run gitRunner, ref string, index map[string]noteLocation) error {
	out, err := run("notes", "--ref="+ref, "list")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		if _, ok := index[fields[1]]; !ok {
			index[fields[1]] = noteLocation{ref: ref, blob: fields[0]}
		}
	}
	return nil
}

// parseAgitNote decodes raw note text holding one or more concatenated JSON
// values. A single value is returned verbatim, exactly as the original
// json.Unmarshal-based readers saw it. Several values must all be objects;
// they are merged into one logical note (see mergeNoteObjects).
func parseAgitNote(raw []byte) (json.RawMessage, error) {
	note, _, err := parseAgitNoteCount(raw)
	return note, err
}

// parseAgitNoteCount is parseAgitNote that also reports how many distinct
// note objects the raw text held, for diagnostics such as `agit debug`.
func parseAgitNoteCount(raw []byte) (json.RawMessage, int, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var values []json.RawMessage
	for {
		var v json.RawMessage
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, err
		}
		values = append(values, v)
	}

	switch len(values) {
	case 0:
		return nil, 0, errors.New("empty note")
	case 1:
		return values[0], 1, nil
	}

	objs := make([]noteObject, 0, len(values))
	seen := map[string]bool{}
	for i, v := range values {
		var obj noteObject
		if err := json.Unmarshal(v, &obj); err != nil || obj == nil {
			return nil, 0, fmt.Errorf("note value %d of %d is not a JSON object", i+1, len(values))
		}
		// Identical copies (the same note concatenated twice) fold away.
		key := compactJSON(v)
		if seen[key] {
			continue
		}
		seen[key] = true
		objs = append(objs, obj)
	}
	if len(objs) == 1 {
		return values[0], 1, nil
	}

	sources := make([]noteSource, len(objs))
	for i, obj := range objs {
		sources[i] = noteSource{note: obj}
	}
	// git concatenates the note already on the commit first. After an amend
	// that is the note post-commit just attached, and the copied note of the
	// replaced commit follows it, often stamped in the same second.
	merged, err := json.Marshal(mergeNoteObjectsTies(sources, true))
	if err != nil {
		return nil, 0, err
	}
	return merged, len(objs), nil
}

// noteSource is a note object plus the commit (and subject) it was read
// from, when known. Objects split out of one concatenated note have no
// commit of their own.
type noteSource struct {
	commit  string
	subject string
	note    noteObject
}

// mergeNoteObjects folds several note objects into one logical note: the
// newest source's top-level keys stay primary and carriedFrom lists every
// folded source context (flattened, de-duplicated, in source order).
// Sources are expected oldest first, which is how git concatenates them.
func mergeNoteObjects(sources []noteSource) noteObject {
	return mergeNoteObjectsTies(sources, false)
}

// mergeNoteObjectsTies is mergeNoteObjects with a choice for two sources
// stamped in the same second: the later source wins by default (carry
// lists sources oldest commit first), the earlier one with firstWinsTies
// (a note git concatenated, where the commit's own note comes first).
func mergeNoteObjectsTies(sources []noteSource, firstWinsTies bool) noteObject {
	primary := 0
	for i := 1; i < len(sources); i++ {
		if noteOlder(sources[i].note, sources[primary].note) {
			continue
		}
		if firstWinsTies && noteSameTime(sources[i].note, sources[primary].note) {
			continue
		}
		primary = i
	}

	var entries []carriedContext
	for _, src := range sources {
		entries = appendCarriedEntries(entries, noteEntries(src)...)
	}

	merged := noteObject{}
	for k, v := range sources[primary].note {
		merged[k] = v
	}
	rawEntries, err := json.Marshal(entries)
	if err == nil {
		merged["carriedFrom"] = rawEntries
	}
	return merged
}

// noteEntries returns the source contexts a note object stands for: its
// carriedFrom list when it already folds several, otherwise itself.
func noteEntries(src noteSource) []carriedContext {
	if raw, ok := src.note["carriedFrom"]; ok {
		var carried []carriedContext
		if err := json.Unmarshal(raw, &carried); err == nil && len(carried) > 0 {
			return carried
		}
	}
	return []carriedContext{entryFromNote(src)}
}

func entryFromNote(src noteSource) carriedContext {
	e := carriedContext{Commit: src.commit, Subject: src.subject}
	_ = json.Unmarshal(src.note["contextID"], &e.ContextID)

	if ac, ok := src.note["agentContext"]; ok && !isJSONNull(ac) {
		e.AgentContext = json.RawMessage(compactJSON(ac))
		return e
	}

	var ls struct {
		AgentThinking *struct {
			IntentSummary string `json:"intentSummary"`
		} `json:"agentThinking"`
		CodeReality *struct {
			ActiveFiles []string `json:"activeFiles"`
		} `json:"codeReality"`
		CreatedAt string `json:"createdAt"`
	}
	if raw, ok := src.note["logicState"]; ok && json.Unmarshal(raw, &ls) == nil {
		if ls.AgentThinking != nil {
			e.Intent = ls.AgentThinking.IntentSummary
		}
		if ls.CodeReality != nil {
			e.Files = ls.CodeReality.ActiveFiles
		}
		e.CreatedAt = ls.CreatedAt
	}
	return e
}

// appendCarriedEntries appends entries not already present. Two entries are
// the same context when their context IDs match and their commits match or
// one of them is unknown; the entry with a known commit wins.
func appendCarriedEntries(list []carriedContext, entries ...carriedContext) []carriedContext {
	for _, e := range entries {
		dup := false
		for i := range list {
			if !sameCarriedContext(list[i], e) {
				continue
			}
			dup = true
			if list[i].Commit == "" && e.Commit != "" {
				list[i].Commit = e.Commit
				list[i].Subject = e.Subject
			}
			break
		}
		if !dup {
			list = append(list, e)
		}
	}
	return list
}

func sameCarriedContext(a, b carriedContext) bool {
	if a.ContextID != "" || b.ContextID != "" {
		if a.ContextID != b.ContextID {
			return false
		}
		return a.Commit == "" || b.Commit == "" || a.Commit == b.Commit
	}
	return a.Commit == b.Commit &&
		a.Intent == b.Intent &&
		compactJSON(a.AgentContext) == compactJSON(b.AgentContext)
}

// noteOlder reports whether a is strictly older than b. Notes without a
// parseable timestamp are never "older", so the later source wins.
func noteOlder(a, b noteObject) bool {
	ta, okA := noteTime(a)
	tb, okB := noteTime(b)
	return okA && okB && ta.Before(tb)
}

// noteSameTime reports whether both notes carry a timestamp and they are equal.
func noteSameTime(a, b noteObject) bool {
	ta, okA := noteTime(a)
	tb, okB := noteTime(b)
	return okA && okB && ta.Equal(tb)
}

func noteTime(obj noteObject) (time.Time, bool) {
	var stamped struct {
		CreatedAt string `json:"createdAt"`
	}
	for _, key := range []string{"agentContext", "logicState"} {
		raw, ok := obj[key]
		if !ok || json.Unmarshal(raw, &stamped) != nil || stamped.CreatedAt == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339, stamped.CreatedAt); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func compactJSON(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return string(raw)
	}
	return buf.String()
}

func isJSONNull(raw json.RawMessage) bool {
	return compactJSON(raw) == "null"
}
