package agit

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
	"github.com/Satari4545/ai-git/internal/state"
)

// What `agit commit` records must be what the commit contains. agit
// captures before it runs git commit, when the index is all there is to
// read, but git commit stages more than the index holds when it is given
// -a, -i/--include, -o/--only or pathspecs, and --amend replaces HEAD, so
// the commit's changes are relative to HEAD's parent. For those cases
// previewCommit replays git commit's staging into a throwaway copy of the
// index and captures from the copy. The user's index is never written:
// every staging command runs with GIT_INDEX_FILE pointing at the copy.

// previewCommit returns the snapshot state.CaptureSnapshot should read
// for a commit made with p, and a cleanup that removes any temporary
// index. On error the snapshot is the plain staged view (what agit
// recorded before), and cleanup is still safe to call.
func previewCommit(p commitArgs) (state.IndexSnapshot, func(), error) {
	var snap state.IndexSnapshot
	noop := func() {}

	head := resolveRevQuiet("HEAD")
	if p.amend && head != "" {
		base, err := amendBase(head)
		if err != nil {
			return state.IndexSnapshot{}, noop, err
		}
		snap.Base = base
	}

	// --patch/--interactive pick hunks by hand; there is nothing to
	// replay, so record the staged view.
	if p.interactive {
		return snap, noop, nil
	}

	pathspecs, err := p.allPathspecs()
	if err != nil {
		return snap, noop, err
	}
	partial := len(pathspecs) > 0 && !p.include
	if !p.all && !p.include && !p.only && !partial {
		return snap, noop, nil
	}
	if p.include && len(pathspecs) == 0 {
		// git refuses -i without paths; nothing to replay.
		return snap, noop, nil
	}

	index, cleanup, err := copyIndex()
	if err != nil {
		return snap, noop, err
	}
	env := []string{"GIT_INDEX_FILE=" + index}

	switch {
	case p.all:
		// git commit -a stages every modified and deleted tracked file,
		// exactly what `git add -u` does on the whole tree.
		err = gitStage(env, "add", "-u")
	case p.include:
		// -i stages the pathspecs' tracked files on top of the index.
		err = gitStage(env, append([]string{"add", "-u", "--"}, pathspecs...)...)
	default:
		// --only (the default with pathspecs, and --only --amend without
		// any) commits HEAD's tree plus the working tree contents of the
		// paths: those in the index or in HEAD matching the pathspecs.
		err = stagePartialCommit(env, head, pathspecs)
	}
	if err != nil {
		cleanup()
		return state.IndexSnapshot{Base: snap.Base}, noop, err
	}

	snap.IndexFile = index
	return snap, cleanup, nil
}

// stagePartialCommit fills the temporary index the way git builds a
// partial commit: start from HEAD's tree (empty before the first commit),
// then add each known path matching the pathspecs that exists in the
// working tree and remove each one that does not.
func stagePartialCommit(env []string, head string, pathspecs []string) error {
	var known []string
	if len(pathspecs) > 0 {
		args := []string{"ls-files", "-z", "--full-name"}
		if head != "" {
			// Paths deleted from the index since HEAD count too.
			args = append(args, "--with-tree="+head)
		}
		out, err := exec.Command("git", append(append(args, "--"), pathspecs...)...).Output()
		if err != nil {
			return fmt.Errorf("listing the paths to commit: %w", err)
		}
		for _, p := range strings.Split(string(out), "\x00") {
			if p != "" {
				known = append(known, p)
			}
		}
	}

	// --reset keeps the copied stat data for unchanged entries, so the
	// status capture does not rehash the whole tree.
	if head != "" {
		if err := gitStage(env, "read-tree", "--reset", head); err != nil {
			return err
		}
	} else if err := gitStage(env, "read-tree", "--empty"); err != nil {
		return err
	}
	if len(known) == 0 {
		return nil
	}

	top, err := gitTopLevel()
	if err != nil {
		return err
	}
	var present, gone []string
	for _, p := range known {
		if _, err := os.Lstat(filepath.Join(filepath.FromSlash(top), filepath.FromSlash(p))); err == nil {
			present = append(present, p)
		} else {
			gone = append(gone, p)
		}
	}
	// The paths are repository-relative names, not patterns: run from the
	// top level with literal pathspecs, reading them from stdin so a long
	// list cannot overflow the command line.
	if len(present) > 0 {
		input := strings.Join(present, "\x00") + "\x00"
		if err := gitStageInput(env, input, "-C", top, "--literal-pathspecs", "add", "-f", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return err
		}
	}
	if len(gone) > 0 {
		input := strings.Join(gone, "\x00") + "\x00"
		if err := gitStageInput(env, input, "-C", top, "update-index", "--force-remove", "-z", "--stdin"); err != nil {
			return err
		}
	}
	return nil
}

// allPathspecs returns the pathspecs from the command line and from
// --pathspec-from-file, which git reads one per line (C-quoted when the
// line starts with a double quote), or NUL-separated with
// --pathspec-file-nul.
func (p commitArgs) allPathspecs() ([]string, error) {
	specs := append([]string{}, p.pathspecs...)
	if p.pathspecFromFile == "" {
		return specs, nil
	}
	if p.pathspecFromFile == "-" {
		return nil, errors.New("--pathspec-from-file=- reads standard input, which agit cannot read ahead of git")
	}
	raw, err := os.ReadFile(p.pathspecFromFile)
	if err != nil {
		return nil, err
	}
	sep := "\n"
	if p.pathspecFileNul {
		sep = "\x00"
	}
	for _, line := range strings.Split(string(raw), sep) {
		if !p.pathspecFileNul {
			line = strings.TrimSuffix(line, "\r")
			if strings.HasPrefix(line, `"`) {
				unquoted, err := strconv.Unquote(line)
				if err != nil {
					return nil, fmt.Errorf("bad quoting in %s: %s", p.pathspecFromFile, line)
				}
				line = unquoted
			}
		}
		if line != "" {
			specs = append(specs, line)
		}
	}
	return specs, nil
}

// amendBase is what an amend of head is compared with: head's first
// parent, or the empty tree when head is a root commit.
func amendBase(head string) (string, error) {
	if parent := resolveRevQuiet(head + "^1"); parent != "" {
		return parent, nil
	}
	cmd := exec.Command("git", "hash-object", "-t", "tree", "--stdin")
	cmd.Stdin = strings.NewReader("")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("computing the empty tree: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// copyIndex copies the index git commit would read (GIT_INDEX_FILE, if
// the user set it) to a temporary file. A repository with no index yet
// gets a path that does not exist, which git reads as an empty index.
func copyIndex() (string, func(), error) {
	src, err := gitwrap.OutputQuiet("rev-parse", "--git-path", "index")
	if err != nil || src == "" {
		return "", nil, errors.New("cannot locate the git index")
	}
	if abs, err := filepath.Abs(filepath.FromSlash(src)); err == nil {
		src = abs
	}

	tmp, err := os.CreateTemp("", "agit-commit-index-*")
	if err != nil {
		return "", nil, err
	}
	name := tmp.Name()
	cleanup := func() {
		os.Remove(name)
		os.Remove(name + ".lock")
	}

	raw, err := os.ReadFile(src)
	switch {
	case os.IsNotExist(err):
		tmp.Close()
		os.Remove(name)
		return name, cleanup, nil
	case err != nil:
		tmp.Close()
		cleanup()
		return "", nil, err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		cleanup()
		return "", nil, err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return name, cleanup, nil
}

// gitStage runs a git command against the temporary index. Its output
// only shows up in the error.
func gitStage(env []string, args ...string) error {
	return gitStageInput(env, "", args...)
}

func gitStageInput(env []string, input string, args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), env...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
