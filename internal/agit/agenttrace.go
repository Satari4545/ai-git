package agit

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

// `agit context export` writes the AGIT context of a commit range as Agent
// Trace records, so tools that read the vendor-neutral format can read
// agit's notes.
//
// Spec: Agent Trace v0.1.0 (RFC, January 2026), https://agent-trace.dev/
// JSON Schema: https://agent-trace.dev/schemas/v1/trace-record.json
//
// One record per non-merge commit that has an AGIT note, one JSON object
// per line (JSONL, the reference implementation's storage format). Where
// the spec is ambiguous we take the conservative reading:
//
//   - version: the published schema requires major.minor
//     (^[0-9]+\.[0-9]+$) while the prose examples write "0.1.0". We emit
//     "0.1": it validates and names the same spec version.
//   - tool: the spec describes it as "the tool that generated this trace"
//     (the hosted schema says "produced the code" and requires a version).
//     agit generates the record, so tool is agit and its version. The
//     agent that recorded the context goes to metadata as provider; agit
//     does not know the agent's version or model, so model_id is never set.
//   - ranges: 1-indexed, inclusive, new-side line numbers at vcs.revision
//     (spec 6.3, 6.5), taken from the commit's -U0 diff hunks. Deleted
//     files, binary files, submodules, and pure renames have no new-side
//     lines and are omitted. No diff content is emitted.
//   - content_hash: optional; omitted.
//   - contributor: agit knows an agent recorded context for the commit,
//     not who typed each line. See agentTraceAttributionRule.
//
// The published schema forbids extra properties everywhere except
// metadata, so agit's fields (context ID, provider, redacted intent,
// folded contexts) live under metadata[agentTraceMetadataKey].

const (
	agentTraceSpecVersion = "0.1"
	// The spec recommends reverse-domain metadata keys. agit has no domain
	// of its own; this is its canonical home, github.com/Satari4545/ai-git.
	agentTraceMetadataKey  = "com.github.satari4545.ai-git"
	agentTraceExportSchema = "agit.agent-trace-export.v0"

	agentTraceAttributionRule = "mixed: an agent's recorded context for this commit names the file in activeFiles; " +
		"unknown: every other changed file. agit does not record who typed each line, so it never claims ai or human."

	// manualProvider is the provider `agit mcp record-context` and
	// `agit agent write` record when none is given. A person may have
	// written that context, so it is not evidence of an agent.
	manualProvider = "manual-cli"
)

const exportUsage = "usage: agit context export [<base>..<head>|<commit>] [--format agent-trace] [--output <file>]"

// agentTraceIDNamespace is the UUIDv5 namespace for record IDs (random,
// fixed): the same commit and note always export with the same ID.
var agentTraceIDNamespace = [16]byte{0x23, 0x79, 0xe5, 0xf4, 0xe8, 0x63, 0x46, 0x7a, 0x9f, 0xcd, 0xb9, 0x60, 0x5f, 0x44, 0xb4, 0xd3}

// Agent Trace record, field names and nesting as the spec defines them.
type agentTraceRecord struct {
	Version   string                        `json:"version"`
	ID        string                        `json:"id"`
	Timestamp string                        `json:"timestamp"`
	VCS       *agentTraceVCS                `json:"vcs,omitempty"`
	Tool      *agentTraceTool               `json:"tool,omitempty"`
	Files     []agentTraceFile              `json:"files"`
	Metadata  map[string]agentTraceMetadata `json:"metadata,omitempty"`
}

type agentTraceVCS struct {
	Type     string `json:"type"`
	Revision string `json:"revision"`
}

type agentTraceTool struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type agentTraceFile struct {
	Path          string                   `json:"path"`
	Conversations []agentTraceConversation `json:"conversations"`
}

type agentTraceConversation struct {
	Contributor *agentTraceContributor `json:"contributor,omitempty"`
	Ranges      []agentTraceRange      `json:"ranges"`
}

type agentTraceContributor struct {
	Type string `json:"type"`
}

type agentTraceRange struct {
	StartLine int `json:"start_line"`
	EndLine   int `json:"end_line"`
}

// agentTraceMetadata is agit's vendor block. Every string is redacted and
// capped.
type agentTraceMetadata struct {
	SchemaVersion   string                 `json:"schemaVersion"`
	ContextID       string                 `json:"contextID,omitempty"`
	Provider        string                 `json:"provider,omitempty"`
	Intent          string                 `json:"intent,omitempty"`
	Attribution     string                 `json:"attribution"`
	Contexts        []agentTraceContextRef `json:"contexts,omitempty"`
	ContextsOmitted int                    `json:"contextsOmitted,omitempty"`
}

// agentTraceContextRef is one source context folded into the note
// (carriedFrom): a rebase squash/fixup or `agit context carry`.
type agentTraceContextRef struct {
	Commit    string `json:"commit,omitempty"`
	ContextID string `json:"contextID,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Intent    string `json:"intent,omitempty"`
}

type exportOptions struct {
	rangeSpec string
	output    string
}

func ContextExport(args []string) error {
	opts, err := parseExportArgs(args)
	if err != nil {
		return err
	}
	return exportAgentTrace(opts, os.Stdout, os.Stderr)
}

func parseExportArgs(args []string) (exportOptions, error) {
	var opts exportOptions
	format := "agent-trace"
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--format" || a == "--output" || a == "-o":
			if i+1 >= len(args) || args[i+1] == "" {
				return opts, fmt.Errorf("%s requires a value (%s)", a, exportUsage)
			}
			i++
			if a == "--format" {
				format = args[i]
			} else {
				opts.output = args[i]
			}
		case strings.HasPrefix(a, "--format="):
			format = strings.TrimPrefix(a, "--format=")
		case strings.HasPrefix(a, "--output="):
			opts.output = strings.TrimPrefix(a, "--output=")
			if opts.output == "" {
				return opts, fmt.Errorf("--output requires a value (%s)", exportUsage)
			}
		case strings.HasPrefix(a, "-"):
			return opts, fmt.Errorf("unknown flag %q (%s)", a, exportUsage)
		case opts.rangeSpec == "":
			opts.rangeSpec = a
		default:
			return opts, fmt.Errorf("unexpected argument %q (%s)", a, exportUsage)
		}
	}
	if format != "agent-trace" {
		return opts, fmt.Errorf("unsupported format %q: only agent-trace is supported", format)
	}
	return opts, nil
}

// exportPlan is what to export: a <base>..<head> range, or one commit.
type exportPlan struct {
	label       string
	base, head  string // base is empty for a single commit
	defaultUsed bool
}

// resolveExportPlan turns the range argument into commits. No argument
// means the commits HEAD has that its upstream does not (what a push or PR
// would carry), or HEAD alone when there is no upstream. A single revision
// means that one commit, not its history.
func resolveExportPlan(spec string) (exportPlan, error) {
	if spec == "" {
		head := resolveRevQuiet("HEAD")
		if head == "" {
			return exportPlan{}, errors.New("this repository has no commits yet")
		}
		if name, err := gitwrap.OutputQuiet("rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}"); err == nil && name != "" {
			if base := resolveRevQuiet("@{upstream}"); base != "" {
				return exportPlan{label: name + "..HEAD", base: base, head: head, defaultUsed: true}, nil
			}
		}
		return exportPlan{label: "HEAD", head: head, defaultUsed: true}, nil
	}
	if strings.Contains(spec, "..") {
		r, err := resolveCommitRange(spec)
		if err != nil {
			return exportPlan{}, err
		}
		return exportPlan{label: spec, base: r.base, head: r.head}, nil
	}
	sha, err := resolveCommit(spec)
	if err != nil {
		return exportPlan{}, err
	}
	return exportPlan{label: spec, head: sha}, nil
}

// traceCommit is one commit to export, oldest first.
type traceCommit struct {
	sha       string
	merge     bool
	committed string // committer date, RFC 3339 UTC
}

func listTraceCommits(p exportPlan) ([]traceCommit, error) {
	const format = "--format=%H%x1f%P%x1f%cI%x1e"
	var args []string
	if p.base == "" {
		args = []string{"log", "--no-show-signature", "--no-walk", format, p.head, "--"}
	} else {
		revs := p.base + ".." + p.head
		countOut, err := gitwrap.OutputQuiet("rev-list", "--count", revs)
		if err != nil {
			return nil, fmt.Errorf("git rev-list %s failed: %w", p.label, err)
		}
		if n, _ := strconv.Atoi(countOut); n > maxRangeCommits {
			return nil, fmt.Errorf("range %s has %d commits (max %d); narrow the range", p.label, n, maxRangeCommits)
		}
		args = []string{"log", "--no-show-signature", "--reverse", format, revs, "--"}
	}
	out, err := gitwrap.OutputQuiet(args...)
	if err != nil {
		return nil, fmt.Errorf("git log %s failed: %w", p.label, err)
	}

	var commits []traceCommit
	for _, rec := range strings.Split(out, "\x1e") {
		f := strings.Split(strings.TrimSpace(rec), "\x1f")
		if len(f) != 3 || !isCommitHex(f[0]) {
			continue
		}
		committed := f[2]
		if t, err := time.Parse(time.RFC3339, committed); err == nil {
			committed = t.UTC().Format(time.RFC3339)
		}
		commits = append(commits, traceCommit{sha: f[0], merge: len(strings.Fields(f[1])) > 1, committed: committed})
	}
	return commits, nil
}

func exportAgentTrace(opts exportOptions, stdout, stderr io.Writer) error {
	plan, err := resolveExportPlan(opts.rangeSpec)
	if err != nil {
		return err
	}
	commits, err := listTraceCommits(plan)
	if err != nil {
		return err
	}
	top, _ := gitTopLevel()

	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	notes := new(agitNotesReader)
	records, noContext, merges, unreadable := 0, 0, 0, 0
	for _, c := range commits {
		raw, ok, err := notes.read(c.sha)
		switch {
		case !ok:
			noContext++
			continue
		case err != nil:
			unreadable++
			fmt.Fprintf(stderr, "agit: skipping %s: unreadable AGIT note: %v\n", shortSHA(c.sha), err)
			continue
		case c.merge:
			merges++
			continue
		}
		rec, err := buildAgentTraceRecord(c, raw, top)
		if err != nil {
			return err
		}
		if err := enc.Encode(rec); err != nil {
			return err
		}
		records++
	}

	dest := ""
	if opts.output != "" {
		if err := os.WriteFile(opts.output, out.Bytes(), 0o644); err != nil {
			return err
		}
		dest = " to " + opts.output
	} else if _, err := stdout.Write(out.Bytes()); err != nil {
		return err
	}

	extra := ""
	if noContext > 0 {
		extra += fmt.Sprintf("; %d without agit context", noContext)
	}
	if merges > 0 {
		extra += fmt.Sprintf("; %s with context skipped", plural(merges, "merge commit"))
	}
	if unreadable > 0 {
		extra += fmt.Sprintf("; %d unreadable", unreadable)
	}
	fmt.Fprintf(stderr, "Exported %s%s for %s (%s scanned%s).\n",
		plural(records, "Agent Trace record"), dest, plan.label, plural(len(commits), "commit"), extra)
	if len(commits) == 0 && plan.defaultUsed {
		fmt.Fprintln(stderr, "HEAD has no commits its upstream lacks; pass a commit or a range, e.g. `agit context export HEAD~5..HEAD`.")
	}
	return nil
}

// buildAgentTraceRecord maps one commit and its logical AGIT note to an
// Agent Trace record.
func buildAgentTraceRecord(c traceCommit, rawNote json.RawMessage, top string) (agentTraceRecord, error) {
	note := decodeTraceNote(rawNote)
	changed, err := commitLineRanges(c.sha)
	if err != nil {
		return agentTraceRecord{}, err
	}
	declared := note.declaredFiles(top)

	files := make([]agentTraceFile, 0, len(changed))
	for _, f := range changed {
		kind := "unknown"
		if matchesDeclaredFile(f.path, declared) {
			kind = "mixed"
		}
		files = append(files, agentTraceFile{
			Path: f.path,
			Conversations: []agentTraceConversation{{
				Contributor: &agentTraceContributor{Type: kind},
				Ranges:      f.ranges,
			}},
		})
	}

	return agentTraceRecord{
		Version:   agentTraceSpecVersion,
		ID:        agentTraceRecordID(c.sha, rawNote),
		Timestamp: c.committed,
		VCS:       &agentTraceVCS{Type: "git", Revision: c.sha},
		Tool:      &agentTraceTool{Name: "agit", Version: buildVersion},
		Files:     files,
		Metadata:  map[string]agentTraceMetadata{agentTraceMetadataKey: note.metadata()},
	}, nil
}

// agentTraceRecordID is a UUIDv5 of the commit and its note, so exporting
// the same context twice yields the same record ID.
func agentTraceRecordID(commit string, rawNote json.RawMessage) string {
	noteDigest := sha256.Sum256([]byte(compactJSON(rawNote)))
	h := sha1.New()
	h.Write(agentTraceIDNamespace[:])
	h.Write([]byte(agentTraceExportSchema + "\x00" + commit + "\x00" + hex.EncodeToString(noteDigest[:])))
	var u [16]byte
	copy(u[:], h.Sum(nil))
	u[6] = (u[6] & 0x0f) | 0x50 // version 5
	u[8] = (u[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

// traceAgentContext mirrors the agentContext fields the export reads.
type traceAgentContext struct {
	Provider      string   `json:"provider"`
	IntentSummary string   `json:"intentSummary"`
	ActiveFiles   []string `json:"activeFiles"`
}

type traceNote struct {
	contextID    string
	intent       string
	agentContext *traceAgentContext
	carried      []carriedContext
}

// decodeTraceNote reads the note field by field, so one malformed field
// costs only that field, not the record.
func decodeTraceNote(raw json.RawMessage) traceNote {
	var obj map[string]json.RawMessage
	_ = json.Unmarshal(raw, &obj)

	var n traceNote
	_ = json.Unmarshal(obj["contextID"], &n.contextID)
	var ls struct {
		AgentThinking struct {
			IntentSummary string `json:"intentSummary"`
		} `json:"agentThinking"`
	}
	_ = json.Unmarshal(obj["logicState"], &ls)
	if ac, ok := obj["agentContext"]; ok {
		var parsed *traceAgentContext
		if json.Unmarshal(ac, &parsed) == nil {
			n.agentContext = parsed
		}
	}
	_ = json.Unmarshal(obj["carriedFrom"], &n.carried)

	// Same precedence as summarizeNote, so every reader shows one intent.
	n.intent = ls.AgentThinking.IntentSummary
	if n.intent == "" && n.agentContext != nil {
		n.intent = n.agentContext.IntentSummary
	}
	return n
}

// agentEvidence reports whether ac is context an agent recorded: it names
// a provider other than the CLI's manual default.
func (ac *traceAgentContext) agentEvidence() bool {
	if ac == nil {
		return false
	}
	p := strings.TrimSpace(ac.Provider)
	return p != "" && p != manualProvider
}

// declaredFiles returns the repo-relative paths (or directories and glob
// patterns) that agent-recorded contexts on the note name in activeFiles:
// the note's own agentContext and every folded context's. Files from
// logicState are what git status saw, not an agent's claim, so they do
// not count.
func (n traceNote) declaredFiles(top string) []string {
	contexts := []*traceAgentContext{n.agentContext}
	for _, e := range n.carried {
		if len(e.AgentContext) == 0 {
			continue
		}
		var ac *traceAgentContext
		if json.Unmarshal(e.AgentContext, &ac) == nil {
			contexts = append(contexts, ac)
		}
	}

	var declared []string
	for _, ac := range contexts {
		if !ac.agentEvidence() {
			continue
		}
		for _, f := range ac.ActiveFiles {
			declared = appendUnique(declared, normalizeDeclaredPath(f, top))
		}
	}
	return declared
}

// normalizeDeclaredPath turns an agent-written path into the repo-relative,
// slash-separated form git diff reports, or "" when it cannot name a path
// inside the repository.
func normalizeDeclaredPath(p, top string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
	if p == "" {
		return ""
	}
	if native := filepath.FromSlash(p); filepath.IsAbs(native) {
		if top == "" {
			return ""
		}
		rel, err := filepath.Rel(filepath.FromSlash(top), native)
		if err != nil {
			return ""
		}
		p = filepath.ToSlash(rel)
	}
	p = path.Clean(p)
	if p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
		return ""
	}
	return p
}

// matchesDeclaredFile reports whether a changed file is one an agent
// declared: the same path, a file under a declared directory, or a match
// for a declared glob pattern.
func matchesDeclaredFile(file string, declared []string) bool {
	for _, d := range declared {
		if file == d || strings.HasPrefix(file, d+"/") {
			return true
		}
		if strings.ContainsAny(d, "*?[") {
			if ok, _ := path.Match(d, file); ok {
				return true
			}
		}
	}
	return false
}

func (n traceNote) metadata() agentTraceMetadata {
	m := agentTraceMetadata{
		SchemaVersion: agentTraceExportSchema,
		ContextID:     summaryText(n.contextID, maxMetaRunes),
		Intent:        summaryText(n.intent, maxIntentRunes),
		Attribution:   agentTraceAttributionRule,
	}
	if n.agentContext != nil {
		m.Provider = summaryText(n.agentContext.Provider, maxMetaRunes)
	}
	for i, e := range n.carried {
		if i == maxListItems {
			m.ContextsOmitted = len(n.carried) - maxListItems
			break
		}
		ref := agentTraceContextRef{
			Commit:    summaryText(e.Commit, maxMetaRunes),
			ContextID: summaryText(e.ContextID, maxMetaRunes),
			Intent:    summaryText(e.Intent, maxIntentRunes),
		}
		var ac *traceAgentContext
		if len(e.AgentContext) > 0 && json.Unmarshal(e.AgentContext, &ac) == nil && ac != nil {
			ref.Provider = summaryText(ac.Provider, maxMetaRunes)
			if ac.IntentSummary != "" {
				ref.Intent = summaryText(ac.IntentSummary, maxIntentRunes)
			}
		}
		m.Contexts = append(m.Contexts, ref)
	}
	return m
}

// traceFileRanges is one file's new-side line ranges in a commit.
type traceFileRanges struct {
	path   string
	ranges []agentTraceRange
}

// commitLineRanges returns, per file, the lines the commit added or
// changed, numbered as in the commit's version of the file. Only the hunk
// headers' line numbers are kept; line content is discarded unread.
func commitLineRanges(commit string) ([]traceFileRanges, error) {
	out, err := runWhyGit("", "-c", "core.quotePath=true", "diff-tree", "-r", "--root", "-M", "-p", "-U0",
		"--no-commit-id", "--no-color", "--no-ext-diff", "--no-textconv",
		"--src-prefix=a/", "--dst-prefix=b/", commit, "--")
	if err != nil {
		return nil, fmt.Errorf("git diff-tree %s failed: %v", shortSHA(commit), err)
	}
	return parseNewSideRanges(out), nil
}

// The new side of a unified hunk header: +start[,count].
var hunkNewSideRe = regexp.MustCompile(`^@@ -[0-9]+(?:,[0-9]+)? \+([0-9]+)(?:,([0-9]+))? @@`)

// parseNewSideRanges reads `git diff -p -U0` output. Per file section the
// header names the new path on its "+++ " line ("+++ /dev/null" for a
// deletion; absent for binary files and pure renames), and each hunk
// header gives a new-side range. Hunk body lines always start with '+',
// '-', ' ' or '\', so they can never be mistaken for a "diff --git" or
// "@@" line; "+++ " is only a header before the section's first hunk.
func parseNewSideRanges(out string) []traceFileRanges {
	var files []traceFileRanges
	index := map[string]int{}

	type section struct {
		active, inHunks, gitlink bool
		path                     string
	}
	var cur section
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			cur = section{active: true}
		case !cur.active:
		case strings.HasPrefix(line, "@@"):
			cur.inHunks = true
			if cur.gitlink || cur.path == "" {
				continue
			}
			m := hunkNewSideRe.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			start, _ := strconv.Atoi(m[1])
			count := 1
			if m[2] != "" {
				count, _ = strconv.Atoi(m[2])
			}
			if count < 1 || start < 1 {
				continue // pure deletion: no lines on the new side
			}
			i, ok := index[cur.path]
			if !ok {
				i = len(files)
				index[cur.path] = i
				files = append(files, traceFileRanges{path: cur.path})
			}
			files[i].ranges = append(files[i].ranges, agentTraceRange{StartLine: start, EndLine: start + count - 1})
		case cur.inHunks:
		case strings.HasPrefix(line, "+++ "):
			cur.path = parseDiffNewPath(line[len("+++ "):])
		case strings.HasPrefix(line, "new file mode "), strings.HasPrefix(line, "new mode "):
			cur.gitlink = strings.HasSuffix(line, " 160000")
		case strings.HasPrefix(line, "index "):
			if f := strings.Fields(line); len(f) == 3 && f[2] == "160000" {
				cur.gitlink = true
			}
		}
	}
	return files
}

// parseDiffNewPath reads the path on a "+++ " line: "b/<path>", C-quoted
// when the path has special or non-ASCII bytes, with a trailing tab when
// it contains a space. It returns "" for /dev/null or anything else.
func parseDiffNewPath(s string) string {
	s = strings.TrimSuffix(s, "\t")
	if strings.HasPrefix(s, `"`) {
		unquoted, err := strconv.Unquote(s)
		if err != nil {
			return ""
		}
		s = unquoted
	}
	if !strings.HasPrefix(s, "b/") {
		return ""
	}
	return strings.TrimPrefix(s, "b/")
}
