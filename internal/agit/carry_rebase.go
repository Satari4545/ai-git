package agit

import (
	"bytes"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

// Rebase merges. GitHub's "Rebase and merge" replays every PR commit onto
// the base branch as a new commit: author, author date, and message are
// kept; committer and SHA change; commits that were empty to begin with are
// dropped. `agit context carry --onto-range` maps each original commit to
// its rebased counterpart and gives each its own note, instead of folding
// every note onto the last commit. `--merged` works out from the commit
// graph whether a range was merged as a merge commit, a squash, or a
// rebase, because the pull_request event payload does not say.

const (
	matchByPatchID  = "patch-id"
	matchByIdentity = "author/date/subject"
)

// rebaseCommit is what matching compares: the patch (git patch-id
// --stable, which ignores line numbers and whitespace) and the identity a
// rebase keeps (author, author date, subject).
type rebaseCommit struct {
	Commit   string
	Short    string
	Subject  string
	Parents  []string
	Identity string
	PatchID  string // empty for an empty commit or a merge
}

// listRebaseCommits returns the commits in revs oldest first, with
// identities and patch IDs. Merge commits are left out.
func listRebaseCommits(revs string) ([]rebaseCommit, error) {
	out, err := gitwrap.OutputQuiet("log", "--reverse", "--topo-order", "--date=raw",
		"--format=%H%x1f%h%x1f%P%x1f%an%x1f%ae%x1f%ad%x1f%s%x1e", revs, "--")
	if err != nil {
		return nil, fmt.Errorf("git log %s failed: %w", revs, err)
	}
	var commits []rebaseCommit
	for _, rec := range strings.Split(out, "\x1e") {
		rec = strings.TrimLeft(rec, "\r\n")
		if rec == "" {
			continue
		}
		f := strings.SplitN(rec, "\x1f", 7)
		if len(f) != 7 {
			continue
		}
		c := rebaseCommit{
			Commit:   f[0],
			Short:    f[1],
			Parents:  strings.Fields(f[2]),
			Identity: strings.Join([]string{f[3], f[4], f[5], f[6]}, "\x1f"),
			Subject:  f[6],
		}
		if len(c.Parents) > 1 {
			continue
		}
		commits = append(commits, c)
	}
	if err := fillPatchIDs(commits); err != nil {
		return nil, err
	}
	return commits, nil
}

// fillPatchIDs runs the plumbing diff (no textconv, no external diff, no
// rename detection, whatever the user's config says) through
// `git patch-id --stable`.
func fillPatchIDs(commits []rebaseCommit) error {
	if len(commits) == 0 {
		return nil
	}
	var shas strings.Builder
	for _, c := range commits {
		shas.WriteString(c.Commit + "\n")
	}
	diff := exec.Command("git", "diff-tree", "--stdin", "-p", "--root", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames")
	diff.Stdin = strings.NewReader(shas.String())
	patches, err := diff.Output()
	if err != nil {
		return fmt.Errorf("git diff-tree failed: %w", err)
	}
	pid := exec.Command("git", "patch-id", "--stable")
	pid.Stdin = bytes.NewReader(patches)
	out, err := pid.Output()
	if err != nil {
		return fmt.Errorf("git patch-id failed: %w", err)
	}
	ids := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			ids[f[1]] = f[0]
		}
	}
	for i := range commits {
		commits[i].PatchID = ids[commits[i].Commit]
	}
	return nil
}

// matchRebasedCommits pairs each target with at most one source: first by
// patch ID, then, for a commit whose patch changed (conflict resolution, a
// fixup squashed into it, a shifted context line), by author, author date,
// and subject. Targets are matched newest first and take the newest free
// source with the same key, so repeated keys pair up in order and the
// commits nearest the tip win any tie. srcFor[i] is the index of target
// i's source, or -1.
func matchRebasedCommits(sources, targets []rebaseCommit) (srcFor []int, how []string) {
	srcFor = make([]int, len(targets))
	for i := range srcFor {
		srcFor[i] = -1
	}
	how = make([]string, len(targets))
	used := make([]bool, len(sources))

	pass := func(label string, key func(rebaseCommit) string) {
		free := map[string][]int{}
		for i := len(sources) - 1; i >= 0; i-- {
			if k := key(sources[i]); k != "" && !used[i] {
				free[k] = append(free[k], i)
			}
		}
		for t := len(targets) - 1; t >= 0; t-- {
			k := key(targets[t])
			if srcFor[t] >= 0 || k == "" || len(free[k]) == 0 {
				continue
			}
			s := free[k][0]
			free[k] = free[k][1:]
			used[s] = true
			srcFor[t], how[t] = s, label
		}
	}
	pass(matchByPatchID, func(c rebaseCommit) string { return c.PatchID })
	pass(matchByIdentity, func(c rebaseCommit) string { return c.Identity })
	return srcFor, how
}

// autosquashPrefixes are the subject prefixes `git rebase --autosquash`
// folds into an earlier commit.
var autosquashPrefixes = []string{"fixup! ", "squash! ", "amend! "}

// foldTarget picks the target for an unmatched source. A fixup!/squash!/
// amend! commit was most likely folded into the commit it names, so it
// follows that commit's target; anything else (a dropped commit, a squash
// merge) folds onto the last target. It returns the target index and
// whether it followed a fixup.
func foldTarget(src int, sources []rebaseCommit, targetOf map[int]int, last int) (int, bool) {
	subject := sources[src].Subject
	named := ""
	for stripped := true; stripped; {
		stripped = false
		for _, p := range autosquashPrefixes {
			if strings.HasPrefix(subject, p) {
				subject, named, stripped = subject[len(p):], subject[len(p):], true
			}
		}
	}
	if named == "" {
		return last, false
	}
	// Like git: the first earlier commit whose subject matches, else one
	// whose SHA starts with the name.
	for j := 0; j < src; j++ {
		if sources[j].Subject == named || (len(named) >= 4 && isCommitHexPrefix(named) && strings.HasPrefix(sources[j].Commit, named)) {
			if t, ok := targetOf[j]; ok {
				return t, true
			}
			break
		}
	}
	return last, false
}

func isCommitHexPrefix(s string) bool {
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

// listRebaseTargets returns the commits of a rebased range oldest first,
// after checking that they are what a rebase creates: a linear chain of
// single-parent commits sitting directly on the new base.
func listRebaseTargets(tr commitRange) ([]rebaseCommit, error) {
	if tr.base == tr.head {
		return nil, fmt.Errorf("target range %s is empty", tr.spec)
	}
	if !isAncestor(tr.base, tr.head) {
		return nil, fmt.Errorf("target range %s: %s is not an ancestor of %s", tr.spec, shortSHA(tr.base), shortSHA(tr.head))
	}
	countOut, err := gitwrap.OutputQuiet("rev-list", "--count", tr.revs())
	if err != nil {
		return nil, fmt.Errorf("git rev-list %s failed: %w", tr.spec, err)
	}
	total, _ := strconv.Atoi(countOut)
	if total > maxRangeCommits {
		return nil, fmt.Errorf("target range %s has %d commits (max %d); check the base", tr.spec, total, maxRangeCommits)
	}
	targets, err := listRebaseCommits(tr.revs())
	if err != nil {
		return nil, err
	}
	if len(targets) != total {
		return nil, fmt.Errorf("target range %s contains %d merge commit(s); a rebase creates single-parent commits only", tr.spec, total-len(targets))
	}
	parent := tr.base
	for _, t := range targets {
		if len(t.Parents) != 1 || t.Parents[0] != parent {
			return nil, fmt.Errorf("target range %s is not a linear chain on %s (at %s)", tr.spec, shortSHA(tr.base), t.Short)
		}
		parent = t.Commit
	}
	if parent != tr.head {
		return nil, fmt.Errorf("target range %s does not end at %s", tr.spec, shortSHA(tr.head))
	}
	return targets, nil
}

// carryOntoRange maps every commit of r to its rebased counterpart in tr
// and writes one note per rebased commit.
func carryOntoRange(r, tr commitRange, dryRun bool) (bool, error) {
	if isAncestor(r.head, tr.head) {
		fmt.Printf("agit: %s is already in the history of %s; its notes stay attached, nothing to carry\n", shortSHA(r.head), shortSHA(tr.head))
		return false, nil
	}
	targets, err := listRebaseTargets(tr)
	if err != nil {
		return false, err
	}
	commits, err := listRangeCommits(r)
	if err != nil {
		return false, err
	}
	cands, missing := carryCandidates(commits)
	reportMissingNotes(missing)
	if len(withNotes(cands)) == 0 {
		fmt.Printf("agit: no AGIT notes on the %d commit(s) in %s; nothing to carry\n", len(cands), r.spec)
		return false, nil
	}

	rebased, err := listRebaseCommits(r.revs())
	if err != nil {
		return false, err
	}
	byCommit := map[string]rebaseCommit{}
	for _, c := range rebased {
		byCommit[c.Commit] = c
	}
	isTarget := map[string]bool{}
	for _, t := range targets {
		isTarget[t.Commit] = true
	}
	// Sources in candidate order. A merge commit with a note has no patch
	// or identity to match: a rebase drops it, so its context folds.
	sources := make([]rebaseCommit, len(cands))
	for i, c := range cands {
		if isTarget[c.Commit] {
			return false, fmt.Errorf("%s is in both %s and %s; the target range must hold the rebased commits", c.Short, r.spec, tr.spec)
		}
		if rc, ok := byCommit[c.Commit]; ok {
			sources[i] = rc
		} else {
			sources[i] = rebaseCommit{Commit: c.Commit, Short: c.Short, Subject: c.Subject}
		}
	}

	srcFor, how := matchRebasedCommits(sources, targets)
	targetOf := map[int]int{}
	byPatch, byIdentity := 0, 0
	for t, s := range srcFor {
		if s < 0 {
			continue
		}
		targetOf[s] = t
		if how[t] == matchByPatchID {
			byPatch++
		} else {
			byIdentity++
		}
	}
	if len(targetOf) == 0 && len(targets) > 1 {
		return false, fmt.Errorf("none of the %d commit(s) in %s matches a commit in %s by patch or by author/date/subject; is that the rebased range? (use --onto for a squash commit)", len(cands), r.spec, tr.spec)
	}
	trShort := shortSHA(tr.base) + ".." + shortSHA(tr.head)
	fmt.Printf("agit: matched %d of %d commit(s) to rebased commits in %s (%d by patch-id, %d by author/date/subject)\n",
		len(targetOf), len(cands), trShort, byPatch, byIdentity)

	// Every noted source goes to its own target, or folds.
	last := len(targets) - 1
	perTarget := make([][]carryCandidate, len(targets))
	var dropped, fixups []string
	for i, c := range cands {
		t, matched := targetOf[i]
		if !matched {
			var followed bool
			t, followed = foldTarget(i, sources, targetOf, last)
			if c.obj != nil {
				entry := c.Short + " -> " + targets[t].Short
				if followed {
					fixups = append(fixups, entry)
				} else {
					dropped = append(dropped, entry)
				}
			}
		}
		if c.obj == nil {
			continue
		}
		if matched {
			fmt.Printf("agit:   %s -> %s (%s)\n", c.Short, targets[t].Short, how[t])
		}
		perTarget[t] = append(perTarget[t], c)
	}
	if len(fixups) > 0 {
		fmt.Printf("agit: %d fixup/squash commit(s) were folded by the rebase; their context joins the commit they fix up: %s\n", len(fixups), strings.Join(fixups, ", "))
	}
	if len(dropped) > 0 {
		fmt.Printf("agit: %d commit(s) have no rebased counterpart (dropped, or squashed into another commit); their context folds onto the last rebased commit: %s\n", len(dropped), strings.Join(dropped, ", "))
	}

	// Plan every note before writing any, so a refusal leaves no partial carry.
	var plans []notePlan
	unchanged := 0
	for t, srcs := range perTarget {
		if len(srcs) == 0 {
			continue
		}
		plan, err := planTargetNote(targets[t].Commit, srcs)
		if err != nil {
			return false, err
		}
		if plan.unchanged {
			unchanged++
			continue
		}
		plans = append(plans, plan)
	}
	if len(plans) == 0 {
		fmt.Printf("agit: all %d rebased commit(s) already carry their context; nothing to do\n", unchanged)
		return false, nil
	}
	if unchanged > 0 {
		fmt.Printf("agit: %d rebased commit(s) already carry their context\n", unchanged)
	}

	if dryRun {
		fmt.Printf("agit: dry run: would write context onto %d rebased commit(s):\n", len(plans))
		for _, p := range plans {
			fmt.Printf("agit: %s <- %s\n", shortSHA(p.target), joinShorts(p.sources))
			fmt.Println(string(p.payload))
		}
		return false, nil
	}
	for _, p := range plans {
		if err := writeAgitNote(p.target, p.payload); err != nil {
			return false, err
		}
	}
	fmt.Printf("agit: carried context onto %d rebased commit(s) in %s\n", len(plans), trShort)
	return true, nil
}

func joinShorts(cands []carryCandidate) string {
	shorts := make([]string, len(cands))
	for i, c := range cands {
		shorts[i] = c.Short
	}
	return strings.Join(shorts, ", ")
}

// Merge shapes `--merged` tells apart.
const (
	shapeMerge  = "merge"  // the range is in the commit's history: notes stay attached
	shapeSingle = "single" // one new commit: a squash (or a one-commit rebase)
	shapeRebase = "rebase" // a run of new commits ending at the commit
)

type mergeShape struct {
	kind    string
	merged  string
	newBase string // rebase: the base branch tip the PR was replayed onto
	commits int    // rebase: how many rebased commits
	reason  string
}

// detectMergeShape works out how r was merged into merged:
//
//   - merge: r's head is in merged's history (a merge commit or a
//     fast-forward), so its notes are already reachable.
//   - rebase: merged and at least one of its first-parent ancestors match
//     r's commits by patch or by author/date/subject. The run of matching
//     commits ending at merged is the rebased range.
//   - single: anything else, which is what a squash looks like. It is also
//     the fallback whenever the evidence is unclear: one combined note on
//     merged is what carry did before it knew about rebases.
func detectMergeShape(r commitRange, merged string) (mergeShape, error) {
	shape := mergeShape{kind: shapeSingle, merged: merged}
	ms := shortSHA(merged)
	if isAncestor(r.head, merged) {
		shape.kind = shapeMerge
		shape.reason = fmt.Sprintf("%s is already in the history of %s (merge commit or fast-forward)", shortSHA(r.head), ms)
		return shape, nil
	}
	parents, err := gitwrap.OutputQuiet("rev-list", "--parents", "-n", "1", merged)
	if err != nil {
		return shape, fmt.Errorf("git rev-list %s failed: %w", ms, err)
	}
	if n := len(strings.Fields(parents)) - 1; n != 1 {
		shape.reason = fmt.Sprintf("%s has %d parents but does not contain %s; carrying onto it as one note", ms, n, shortSHA(r.head))
		return shape, nil
	}

	if err := checkRangeSize(r); err != nil {
		return shape, err
	}
	sources, err := listRebaseCommits(r.revs())
	if err != nil {
		return shape, err
	}
	if len(sources) <= 1 {
		shape.reason = fmt.Sprintf("squash merge, or a rebase of a single commit: %s is one new commit", ms)
		return shape, nil
	}

	// The first-parent chain below merged, at most one commit per PR
	// commit, stopping at a merge commit or at history the PR shares.
	chain, err := firstParentChain(merged, r.head, len(sources))
	if err != nil {
		return shape, err
	}
	run := 0
	if len(chain) > 0 {
		if err := fillPatchIDs(chain); err != nil {
			return shape, err
		}
		srcFor, _ := matchRebasedCommits(sources, chain)
		for i := len(chain) - 1; i >= 0 && srcFor[i] >= 0; i-- {
			run++
		}
	}
	switch run {
	case 0:
		shape.reason = fmt.Sprintf("squash merge: %s matches none of the %d PR commits", ms, len(sources))
		return shape, nil
	case 1:
		shape.reason = fmt.Sprintf("only %s matches a PR commit; carrying onto it as one note", ms)
		return shape, nil
	}

	oldest := chain[len(chain)-run]
	newBase := oldest.Parents[0]
	tr := commitRange{spec: shortSHA(newBase) + ".." + ms, base: newBase, head: merged}
	targets, err := listRebaseTargets(tr)
	if err != nil || len(targets) != run {
		reason := "unexpected commit count"
		if err != nil {
			reason = err.Error()
		}
		shape.reason = fmt.Sprintf("found %d rebased-looking commits but could not verify them (%s); carrying onto %s as one note", run, reason, ms)
		return shape, nil
	}
	shape.kind, shape.newBase, shape.commits = shapeRebase, newBase, run
	shape.reason = fmt.Sprintf("rebase merge: %d new commits %s..%s", run, shortSHA(newBase), ms)
	return shape, nil
}

// firstParentChain returns up to max commits of merged's first-parent
// chain, oldest first, leaving out history shared with head and stopping
// at the first merge commit.
func firstParentChain(merged, head string, max int) ([]rebaseCommit, error) {
	out, err := gitwrap.OutputQuiet("log", "--first-parent", "--date=raw", "--max-count="+strconv.Itoa(max),
		"--format=%H%x1f%h%x1f%P%x1f%an%x1f%ae%x1f%ad%x1f%s%x1e", merged, "--not", head, "--")
	if err != nil {
		return nil, fmt.Errorf("git log --first-parent %s failed: %w", shortSHA(merged), err)
	}
	var newestFirst []rebaseCommit
	for _, rec := range strings.Split(out, "\x1e") {
		rec = strings.TrimLeft(rec, "\r\n")
		if rec == "" {
			continue
		}
		f := strings.SplitN(rec, "\x1f", 7)
		if len(f) != 7 {
			continue
		}
		c := rebaseCommit{
			Commit:   f[0],
			Short:    f[1],
			Parents:  strings.Fields(f[2]),
			Identity: strings.Join([]string{f[3], f[4], f[5], f[6]}, "\x1f"),
			Subject:  f[6],
		}
		if len(c.Parents) != 1 {
			break
		}
		newestFirst = append(newestFirst, c)
	}
	chain := make([]rebaseCommit, len(newestFirst))
	for i, c := range newestFirst {
		chain[len(chain)-1-i] = c
	}
	return chain, nil
}

// carryOntoMerged carries r onto however it was merged into merged.
func carryOntoMerged(r commitRange, merged string, dryRun bool) (bool, error) {
	shape, err := detectMergeShape(r, merged)
	if err != nil {
		return false, err
	}
	switch shape.kind {
	case shapeMerge:
		fmt.Printf("agit: %s; its notes stay attached, nothing to carry\n", shape.reason)
		return false, nil
	case shapeRebase:
		fmt.Printf("agit: detected %s\n", shape.reason)
		return carryOntoRange(r, commitRange{spec: shortSHA(shape.newBase) + ".." + shortSHA(merged), base: shape.newBase, head: merged}, dryRun)
	default:
		fmt.Printf("agit: detected %s\n", shape.reason)
		return carryOntoCommit(r, merged, dryRun)
	}
}
