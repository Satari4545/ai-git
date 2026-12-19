package agit

import (
	"os"
	"path/filepath"
	"strings"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

// agitStateIgnoreBlock is appended to .git/info/exclude so `git add .` never
// stages agit's transient local state (.agit/state/*.json). That state can
// hold the agent's in-progress intent and must not be committed or pushed by
// accident. info/exclude is local to the clone, so the user's tracked
// .gitignore is never modified.
const agitStateIgnoreBlock = "\n# agit: local agent state, never commit\n.agit/\n"

// The leading newline separates the block from existing exclude rules; a
// file that does not end in a newline gets one more so the previous rule
// is not merged into the comment line.

// agitStateDir is .agit/state at the root of the current work tree. Every
// reader and writer of local state goes through it, so agit run from a
// subdirectory (an MCP client started in web/app, agit checkout from src/)
// uses the same files as the post-commit hook, which git runs from the
// root. Outside a work tree it falls back to the working directory.
func agitStateDir() string {
	if top, err := gitTopLevel(); err == nil {
		return filepath.Join(filepath.FromSlash(top), ".agit", "state")
	}
	return filepath.Join(".agit", "state")
}

// ensureAgitStateIgnored makes .agit/ ignored in the current repository.
// It is a no-op when any ignore rule already covers it (a .gitignore entry,
// a global excludes file, or a previous run). It reports whether it changed
// anything.
func ensureAgitStateIgnored() (bool, error) {
	if _, err := gitwrap.OutputQuiet("check-ignore", "-q", filepath.Join(agitStateDir(), "current.json")); err == nil {
		return false, nil
	}

	excludePath, err := gitwrap.OutputQuiet("rev-parse", "--git-path", "info/exclude")
	if err != nil || excludePath == "" {
		return false, err
	}

	existing, err := os.ReadFile(excludePath)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	for _, line := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(line) == ".agit/" {
			return false, nil
		}
	}

	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return false, err
	}
	f, err := os.OpenFile(excludePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return false, err
	}
	block := agitStateIgnoreBlock
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		block = "\n" + block
	}
	if _, err := f.WriteString(block); err != nil {
		f.Close()
		return false, err
	}
	return true, f.Close()
}
