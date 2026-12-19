package agit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// `agit why` is git blame for rationale: for a file or line range it returns
// the AGIT context (intent, decisions, risks, next steps) recorded on the
// commits that shaped that code, so an agent learns why before it edits.

const (
	whySchemaVersion = "agit.why.v0"
	defaultWhyCount  = 10
	// Same bound as get_history: one query must never flood an agent's
	// context window.
	maxWhyCount = 50
	// Commits examined per path (git log for files, distinct blame commits
	// for line ranges). Bounds cost on large repos.
	whyScanLimit = 200
	// Paths per MCP call; with maxWhyCount this bounds the response size.
	maxWhyPaths = 20
)

const whyUsage = "usage: agit why <path>[:<line>|:<start>-<end>]... [-n N] [--json]"

type WhyReport struct {
	SchemaVersion string      `json:"schemaVersion"`
	MaxCommits    int         `json:"maxCommits"`
	Results       []WhyResult `json:"results"`
}

// One result per requested path. Error is set (and Commits empty) when the
// path could not be resolved; the other results are still valid.
type WhyResult struct {
	Query string `json:"query"`
	// Repo-relative, forward slashes.
	Path      string `json:"path,omitempty"`
	StartLine int    `json:"startLine,omitempty"`
	EndLine   int    `json:"endLine,omitempty"`
	// Commits examined, and how many of them carry an AGIT note. Commits
	// lists at most maxCommits of the noted ones, newest first.
	CommitsScanned   int         `json:"commitsScanned"`
	CommitsWithNotes int         `json:"commitsWithNotes"`
	ScanLimit        int         `json:"scanLimit"`
	ScanTruncated    bool        `json:"scanTruncated"`
	Commits          []WhyCommit `json:"commits"`
	Error            string      `json:"error,omitempty"`
}

type WhyCommit struct {
	Commit      string   `json:"commit"`
	Short       string   `json:"short"`
	Date        string   `json:"date"`
	Subject     string   `json:"subject"`
	ContextID   string   `json:"contextID,omitempty"`
	Provider    string   `json:"provider,omitempty"`
	Intent      string   `json:"intent,omitempty"`
	Decisions   []string `json:"decisions,omitempty"`
	Risks       []string `json:"risks,omitempty"`
	NextSteps   []string `json:"nextSteps,omitempty"`
	ActiveFiles []string `json:"activeFiles,omitempty"`
}

type whyOptions struct {
	specs      []string
	maxCommits int
	asJSON     bool
}

func Why(args []string) error {
	opts, err := parseWhyArgs(args)
	if err != nil {
		return err
	}

	report, err := BuildWhyReport(opts.specs, opts.maxCommits)
	if err != nil {
		return err
	}

	if opts.asJSON {
		raw, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(raw))
	} else {
		printWhyReport(report)
	}

	return whyResultErrors(report)
}

func parseWhyArgs(args []string) (whyOptions, error) {
	opts := whyOptions{maxCommits: defaultWhyCount}

	pathsOnly := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if pathsOnly {
			opts.specs = append(opts.specs, a)
			continue
		}
		switch {
		case a == "--":
			pathsOnly = true
		case a == "--json":
			opts.asJSON = true
		case a == "-n" || a == "--max-count":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("flag %s requires a value", a)
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 {
				return opts, fmt.Errorf("invalid max count %q: must be a positive integer", args[i])
			}
			opts.maxCommits = n
		case strings.HasPrefix(a, "--max-count="):
			v := strings.TrimPrefix(a, "--max-count=")
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return opts, fmt.Errorf("invalid max count %q: must be a positive integer", v)
			}
			opts.maxCommits = n
		case strings.HasPrefix(a, "-") && a != "-":
			return opts, fmt.Errorf("unknown flag %q (%s)", a, whyUsage)
		default:
			opts.specs = append(opts.specs, a)
		}
	}

	if len(opts.specs) == 0 {
		return opts, errors.New(whyUsage)
	}
	return opts, nil
}

// BuildWhyReport resolves each spec (<path>, <path>:<line> or
// <path>:<start>-<end>) and collects the AGIT context recorded on the commits
// that shaped it. Repo-level problems return an error; per-path problems are
// reported in that path's result so one bad path does not hide the others.
func BuildWhyReport(specs []string, maxCommits int) (*WhyReport, error) {
	if maxCommits < 1 {
		return nil, fmt.Errorf("invalid max commits %d: must be a positive integer", maxCommits)
	}
	if maxCommits > maxWhyCount {
		maxCommits = maxWhyCount
	}

	repo, err := openWhyRepo()
	if err != nil {
		return nil, err
	}

	report := &WhyReport{
		SchemaVersion: whySchemaVersion,
		MaxCommits:    maxCommits,
		Results:       make([]WhyResult, 0, len(specs)),
	}
	for _, spec := range specs {
		result := WhyResult{
			Query:     spec,
			ScanLimit: whyScanLimit,
			Commits:   []WhyCommit{},
		}
		if err := repo.explain(spec, maxCommits, &result); err != nil {
			result.Error = err.Error()
			result.Commits = []WhyCommit{}
		}
		report.Results = append(report.Results, result)
	}
	return report, nil
}

type whyRepo struct {
	top     string // repo root, native separators
	prefix  string // cwd relative to top, forward slashes, "" at the root
	hasHead bool
	notes   map[string]string // commit SHA -> note blob SHA
}

func openWhyRepo() (*whyRepo, error) {
	out, err := runWhyGit("", "rev-parse", "--show-toplevel", "--show-prefix")
	if err != nil {
		if strings.Contains(err.Error(), "not a git repository") {
			return nil, errors.New("not a git repository")
		}
		return nil, fmt.Errorf("not a git work tree: %v", err)
	}
	lines := strings.Split(strings.TrimRight(out, "\r\n"), "\n")
	top := strings.TrimSpace(lines[0])
	if top == "" {
		return nil, errors.New("not a git repository (or no work tree)")
	}
	repo := &whyRepo{top: filepath.FromSlash(top)}
	if len(lines) > 1 {
		repo.prefix = strings.TrimSpace(lines[1])
	}

	if _, err := runWhyGit(repo.top, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err == nil {
		repo.hasHead = true
	}

	notes, err := loadWhyNotesMap(repo.top)
	if err != nil {
		return nil, err
	}
	repo.notes = notes
	return repo, nil
}

// One `git notes list` per notes ref for the whole report instead of one
// `notes show` per candidate commit. Like agitNotesReader, local notes win
// and remote-tracking notes fill commits that have no local note.
func loadWhyNotesMap(top string) (map[string]string, error) {
	run := func(args ...string) (string, error) { return runWhyGit(top, args...) }
	index := map[string]noteLocation{}
	if err := indexNotes(run, NotesRef, index); err != nil {
		return nil, fmt.Errorf("could not list AGIT notes: %v", err)
	}
	for _, ref := range notesTrackingRefs(run) {
		_ = indexNotes(run, ref, index)
	}
	notes := make(map[string]string, len(index))
	for commit, loc := range index {
		notes[commit] = loc.blob
	}
	return notes, nil
}

func (r *whyRepo) explain(spec string, maxCommits int, result *WhyResult) error {
	rawPath, start, end, err := parseWhySpec(spec)
	if err != nil {
		return err
	}
	rel, err := r.resolvePath(rawPath)
	if err != nil {
		return err
	}
	result.Path = rel
	result.StartLine = start
	result.EndLine = end

	info, statErr := os.Stat(filepath.Join(r.top, filepath.FromSlash(rel)))
	onDisk := statErr == nil
	isDir := onDisk && info.IsDir()

	var candidates []string
	if start > 0 {
		if !onDisk {
			return fmt.Errorf("%s: no such file in the working tree (line ranges need an existing file)", rel)
		}
		if isDir {
			return fmt.Errorf("%s is a directory; line ranges need a file", rel)
		}
		// Not in HEAD (untracked or only staged): every line is uncommitted,
		// so there is no history yet, and git blame would refuse the path.
		if !r.hasHead {
			return nil
		}
		if _, err := runWhyGit(r.top, "cat-file", "-e", "HEAD:"+rel); err != nil {
			return nil
		}
		candidates, err = r.blameCommits(rel, start, end)
	} else {
		if !r.hasHead {
			if !onDisk {
				return fmt.Errorf("%s: no such path in the working tree or in history", rel)
			}
			return nil
		}
		candidates, err = r.logCommits(rel, isDir || rel == ".")
		if err == nil && len(candidates) == 0 && !onDisk {
			return fmt.Errorf("%s: no such path in the working tree or in history", rel)
		}
	}
	if err != nil {
		return err
	}

	if len(candidates) > whyScanLimit {
		candidates = candidates[:whyScanLimit]
		result.ScanTruncated = true
	}
	result.CommitsScanned = len(candidates)

	noted := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if r.notes[c] != "" {
			noted = append(noted, c)
		}
	}
	result.CommitsWithNotes = len(noted)

	commits, err := r.collectContext(noted, maxCommits)
	if err != nil {
		return err
	}
	result.Commits = commits
	return nil
}

// parseWhySpec splits "<path>[:<line>|:<start>-<end>]". Only an all-digit
// suffix is read as a range, so Windows drive letters ("C:\x.go") survive.
func parseWhySpec(spec string) (string, int, int, error) {
	s := strings.TrimSpace(spec)
	if s == "" {
		return "", 0, 0, errors.New("empty path")
	}

	i := strings.LastIndex(s, ":")
	if i < 0 {
		return s, 0, 0, nil
	}
	suffix := s[i+1:]
	if suffix == "" || strings.Trim(suffix, "0123456789-") != "" {
		return s, 0, 0, nil
	}

	p := s[:i]
	if p == "" {
		return "", 0, 0, fmt.Errorf("missing path before line range in %q", spec)
	}
	badRange := fmt.Errorf("invalid line range %q in %q: use <line> or <start>-<end> with 1 <= start <= end", suffix, spec)
	startText, endText, isRange := strings.Cut(suffix, "-")
	start, err := strconv.Atoi(startText)
	if err != nil || start < 1 {
		return "", 0, 0, badRange
	}
	end := start
	if isRange {
		end, err = strconv.Atoi(endText)
		if err != nil || end < start {
			return "", 0, 0, badRange
		}
	}
	return p, start, end, nil
}

// resolvePath turns a user path (relative to the cwd or absolute, either
// slash style) into a clean repo-relative path with forward slashes.
func (r *whyRepo) resolvePath(p string) (string, error) {
	original := p
	p = strings.ReplaceAll(p, `\`, "/")

	var rel string
	native := filepath.FromSlash(p)
	if filepath.IsAbs(native) {
		r2, err := filepath.Rel(canonicalWhyPath(r.top), canonicalWhyPath(filepath.Clean(native)))
		if err != nil {
			return "", fmt.Errorf("%s is outside the repository (%s)", original, filepath.ToSlash(r.top))
		}
		rel = path.Clean(filepath.ToSlash(r2))
	} else {
		rel = path.Join(r.prefix, p)
	}

	if rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("%s is outside the repository (%s)", original, filepath.ToSlash(r.top))
	}
	return rel, nil
}

// Resolves symlinks and, on Windows, 8.3 short names and case, so an absolute
// path compares cleanly with the repo root. Falls back to the parent directory
// for paths that no longer exist (deleted files still have history).
func canonicalWhyPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(dir, filepath.Base(p))
	}
	return p
}

// Newest first, following renames for single files. Asks for one more than
// the scan limit so the caller can tell the scan was truncated.
func (r *whyRepo) logCommits(rel string, isDir bool) ([]string, error) {
	args := []string{"--literal-pathspecs", "log", "--format=%H", "-n", strconv.Itoa(whyScanLimit + 1)}
	if !isDir {
		args = append(args, "--follow")
	}
	args = append(args, "HEAD", "--", rel)

	out, err := runWhyGit(r.top, args...)
	if err != nil {
		return nil, fmt.Errorf("git log for %s failed: %v", rel, err)
	}
	return strings.Fields(out), nil
}

// Distinct commits that last touched the range in the working-tree file
// (the line numbers an agent sees), newest committer time first. Lines not
// yet committed carry the all-zero SHA and are skipped.
func (r *whyRepo) blameCommits(rel string, start, end int) ([]string, error) {
	out, err := runWhyGit(r.top, "blame", "--porcelain", "-L", fmt.Sprintf("%d,%d", start, end), "--", rel)
	if err != nil {
		return nil, fmt.Errorf("git blame %s:%d-%d failed: %v", rel, start, end, err)
	}

	var order []string
	times := map[string]int64{}
	seen := map[string]bool{}
	current := ""
	for _, line := range strings.Split(out, "\n") {
		if line == "" || line[0] == '\t' {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 3 && isCommitHex(fields[0]) {
			current = fields[0]
			if !seen[current] && strings.Trim(current, "0") != "" {
				seen[current] = true
				order = append(order, current)
			}
			continue
		}
		if len(fields) == 2 && fields[0] == "committer-time" && current != "" {
			if t, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
				times[current] = t
			}
		}
	}

	sort.SliceStable(order, func(i, j int) bool { return times[order[i]] > times[order[j]] })
	return order, nil
}

func isCommitHex(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

// collectContext reads notes for the noted commits in order until maxCommits
// readable ones are found. Notes are parsed by summarizeNote, the same parser
// `agit context log` and get_history use, so legacy notes without
// agentContext fall back to logicState's intent.
func (r *whyRepo) collectContext(noted []string, maxCommits int) ([]WhyCommit, error) {
	selected := make([]string, 0, maxCommits)
	summaries := map[string]*noteSummary{}

	for i := 0; i < len(noted) && len(selected) < maxCommits; {
		chunk := noted[i:min(i+maxCommits-len(selected), len(noted))]
		i += len(chunk)

		blobIDs := make([]string, 0, len(chunk))
		for _, c := range chunk {
			blobIDs = append(blobIDs, r.notes[c])
		}
		blobs, err := readWhyBlobs(r.top, blobIDs)
		if err != nil {
			return nil, err
		}

		for _, c := range chunk {
			raw, ok := blobs[r.notes[c]]
			if !ok {
				continue
			}
			summary, err := summarizeNote(raw)
			if err != nil {
				// Same policy as get_history: unreadable notes are skipped.
				continue
			}
			summaries[c] = summary
			selected = append(selected, c)
		}
	}

	if len(selected) == 0 {
		return []WhyCommit{}, nil
	}

	meta, err := loadWhyCommitMeta(r.top, selected)
	if err != nil {
		return nil, err
	}

	commits := make([]WhyCommit, 0, len(selected))
	for _, c := range selected {
		m := meta[c]
		s := summaries[c]
		commits = append(commits, WhyCommit{
			Commit:      c,
			Short:       m.short,
			Date:        m.date,
			Subject:     m.subject,
			ContextID:   s.ContextID,
			Provider:    s.Provider,
			Intent:      s.Intent,
			Decisions:   s.Decisions,
			Risks:       s.Risks,
			NextSteps:   s.NextSteps,
			ActiveFiles: s.Files,
		})
	}
	return commits, nil
}

type whyCommitMeta struct {
	short, date, subject string
}

func loadWhyCommitMeta(top string, commits []string) (map[string]whyCommitMeta, error) {
	args := []string{"log", "--no-walk=unsorted", "--format=%H%x00%h%x00%ad%x00%s", "--date=short"}
	args = append(args, commits...)
	out, err := runWhyGit(top, args...)
	if err != nil {
		return nil, fmt.Errorf("git log failed: %v", err)
	}
	meta := map[string]whyCommitMeta{}
	for _, line := range strings.Split(strings.TrimRight(out, "\r\n"), "\n") {
		fields := strings.Split(line, "\x00")
		if len(fields) != 4 {
			continue
		}
		meta[fields[0]] = whyCommitMeta{short: fields[1], date: fields[2], subject: fields[3]}
	}
	return meta, nil
}

// readWhyBlobs reads note blobs in one `git cat-file --batch` process.
func readWhyBlobs(top string, ids []string) (map[string][]byte, error) {
	blobs := map[string][]byte{}
	unique := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	if len(unique) == 0 {
		return blobs, nil
	}

	cmd := exec.Command("git", "-C", top, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(strings.Join(unique, "\n") + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("could not read AGIT notes: %v", gitErrorText(err, stderr.String()))
	}

	br := bufio.NewReader(bytes.NewReader(out))
	for range unique {
		header, err := br.ReadString('\n')
		if err != nil {
			break
		}
		// "<oid> <type> <size>" or "<oid> missing".
		fields := strings.Fields(header)
		if len(fields) != 3 {
			continue
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 {
			return nil, fmt.Errorf("could not read AGIT notes: bad cat-file header %q", strings.TrimSpace(header))
		}
		body := make([]byte, size)
		if _, err := io.ReadFull(br, body); err != nil {
			return nil, fmt.Errorf("could not read AGIT notes: %v", err)
		}
		_, _ = br.ReadByte() // trailing LF after each object
		blobs[fields[0]] = body
	}
	return blobs, nil
}

// runWhyGit runs git (in dir when set) and folds stderr into the error, so
// path and range problems reach CLI users and MCP agents verbatim instead of
// only landing on the server's stderr.
func runWhyGit(dir string, args ...string) (string, error) {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command("git", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", errors.New(gitErrorText(err, stderr.String()))
	}
	return stdout.String(), nil
}

func gitErrorText(err error, stderr string) string {
	msg := strings.TrimSpace(stderr)
	if msg == "" {
		return err.Error()
	}
	if i := strings.LastIndex(msg, "\n"); i >= 0 {
		msg = strings.TrimSpace(msg[i+1:])
	}
	return strings.TrimPrefix(msg, "fatal: ")
}

func whyLabel(r WhyResult) string {
	label := r.Path
	if label == "" {
		label = r.Query
	}
	switch {
	case r.StartLine > 0 && r.EndLine > r.StartLine:
		label += fmt.Sprintf(":%d-%d", r.StartLine, r.EndLine)
	case r.StartLine > 0:
		label += fmt.Sprintf(":%d", r.StartLine)
	}
	return label
}

func whyCheckedText(r WhyResult) string {
	if r.ScanTruncated {
		return fmt.Sprintf("checked the newest %d commits", r.CommitsScanned)
	}
	return fmt.Sprintf("checked %d %s", r.CommitsScanned, pluralWhy(r.CommitsScanned, "commit", "commits"))
}

func pluralWhy(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func printWhyReport(report *WhyReport) {
	printed := 0
	for _, r := range report.Results {
		if r.Error != "" {
			continue // reported on stderr through the returned error
		}
		if printed > 0 {
			fmt.Println()
		}
		printed++

		label := whyLabel(r)
		if len(r.Commits) == 0 {
			if r.CommitsWithNotes > 0 {
				fmt.Printf("no readable AGIT context for %s (%d unreadable %s, %s)\n",
					label, r.CommitsWithNotes, pluralWhy(r.CommitsWithNotes, "note", "notes"), whyCheckedText(r))
				continue
			}
			fmt.Printf("no AGIT context recorded for %s (%s)\n", label, whyCheckedText(r))
			continue
		}

		count := fmt.Sprintf("%d %s with AGIT context", len(r.Commits), pluralWhy(len(r.Commits), "commit", "commits"))
		if r.CommitsWithNotes > len(r.Commits) {
			count = fmt.Sprintf("showing %d of %d commits with AGIT context", len(r.Commits), r.CommitsWithNotes)
		}
		fmt.Printf("%s (%s, %s)\n", label, count, whyCheckedText(r))

		for _, c := range r.Commits {
			fmt.Printf("\n* %s %s %s\n", c.Short, c.Date, c.Subject)
			printWhyField("provider:", c.Provider)
			printWhyField("intent:", truncateLine(c.Intent, 120))
			printWhyField("decisions:", strings.Join(truncateList(c.Decisions, 5), "; "))
			printWhyField("risks:", strings.Join(truncateList(c.Risks, 5), "; "))
			printWhyField("next:", strings.Join(truncateList(c.NextSteps, 3), "; "))
			printWhyField("files:", strings.Join(truncateList(c.ActiveFiles, 5), ", "))
			printWhyField("context:", shortContextID(c.ContextID))
		}
	}
}

func printWhyField(label, value string) {
	if value != "" {
		fmt.Printf("  %-10s %s\n", label, value)
	}
}

func whyResultErrors(report *WhyReport) error {
	var msgs []string
	for _, r := range report.Results {
		if r.Error != "" {
			msgs = append(msgs, r.Error)
		}
	}
	if len(msgs) == 0 {
		return nil
	}
	return errors.New(strings.Join(msgs, "; "))
}

// Lives here rather than inline in mcp.go's tools/list to keep that file's
// diff small.
func whyToolSpec() map[string]any {
	return map[string]any{
		"name": "get_context_for_files",
		"description": "Call this BEFORE modifying files: returns the decisions, risks, intent and next steps that " +
			"earlier agents recorded (AGIT notes) on the commits that shaped those files or line ranges, newest first. " +
			"Use it to learn why the code is the way it is and which known risks to respect before you change it. " +
			"Only commits with recorded AGIT context are returned; per-path problems appear in that path's \"error\" field.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"paths": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": fmt.Sprintf("Files or directories, repo-relative or absolute (max %d). Append :<line> or :<start>-<end> to use git blame for just those lines, e.g. \"internal/auth.go\", \"cmd/main.go:10-40\".", maxWhyPaths),
				},
				"maxCommits": map[string]any{
					"type":        "integer",
					"description": fmt.Sprintf("Max commits with context to return per path, newest first. Defaults to %d, capped at %d.", defaultWhyCount, maxWhyCount),
				},
			},
			"required": []string{"paths"},
		},
	}
}

func (s *mcpSession) handleGetContextForFiles(id any, arguments map[string]any) {
	list, ok := arguments["paths"].([]any)
	if !ok || len(list) == 0 {
		s.writeError(id, -32602, "invalid params: paths must be a non-empty array of strings")
		return
	}
	if len(list) > maxWhyPaths {
		s.writeError(id, -32602, fmt.Sprintf("invalid params: at most %d paths per call", maxWhyPaths))
		return
	}
	specs := make([]string, 0, len(list))
	for _, v := range list {
		p, ok := v.(string)
		if !ok || strings.TrimSpace(p) == "" {
			s.writeError(id, -32602, "invalid params: paths must be a non-empty array of strings")
			return
		}
		specs = append(specs, p)
	}

	maxCommits := defaultWhyCount
	if v, ok := arguments["maxCommits"]; ok && v != nil {
		f, ok := v.(float64)
		if !ok {
			s.writeError(id, -32602, "invalid params: maxCommits must be a number")
			return
		}
		maxCommits = int(f)
	}

	report, err := BuildWhyReport(specs, maxCommits)
	if err != nil {
		s.writeError(id, -32000, err.Error())
		return
	}

	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		s.writeError(id, -32000, err.Error())
		return
	}
	s.writeTextResult(id, string(raw))
}
