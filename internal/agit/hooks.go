package agit

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
	"github.com/Satari4545/ai-git/internal/state"
)

// The post-commit hook lets plain `git commit` attach recorded agent
// context, so context is not lost when agents or humans skip `agit commit`.
//
// agit owns only a delimited block inside the hook file. It never replaces
// a user's hook: an existing sh hook gets the block inserted after its
// shebang, a non-sh hook is refused, and uninstall removes only the block
// (and the file, only when agit created it and nothing else remains).

const (
	postCommitHookName = "post-commit"
	hookBlockBegin     = "# >>> agit >>>"
	hookBlockEnd       = "# <<< agit <<<"
	hookCreatedMarker  = "# agit created this file; uninstall deletes it when nothing else remains."
	hookBinAssignment  = "  agit_hook_bin="
	hookShebang        = "#!/bin/sh"
)

// postCommitHookBlock is the sh snippet agit owns. It must never fail or
// block the commit: every command is guarded, it never exits (so it is
// safe at the top of a user's script), and it skips entirely under
// `agit commit`, which attaches its own note.
func postCommitHookBlock(binPath string, created bool) string {
	var b strings.Builder
	b.WriteString(hookBlockBegin + "\n")
	if created {
		b.WriteString(hookCreatedMarker + "\n")
	}
	b.WriteString(`# Installed by "agit hooks install"; remove with "agit hooks uninstall".
# Attaches recorded agent context to commits made with plain git commit.
# It never fails or blocks the commit.
if [ "${` + commitInProgressEnv + `:-}" != "1" ]; then
` + hookBinAssignment + shSingleQuote(binPath) + `
  if [ -n "$agit_hook_bin" ] && [ -x "$agit_hook_bin" ]; then
    "$agit_hook_bin" hook post-commit || true
  elif command -v agit >/dev/null 2>&1; then
    agit hook post-commit || true
  else
    echo "agit: post-commit hook skipped: agit not found (re-run agit hooks install)" >&2
  fi
  unset agit_hook_bin
fi
`)
	b.WriteString(hookBlockEnd + "\n")
	return b.String()
}

// shSingleQuote quotes s for POSIX sh. Windows paths use forward slashes,
// which Git for Windows' sh accepts, so backslashes need no escaping.
func shSingleQuote(s string) string {
	if runtime.GOOS == "windows" {
		s = filepath.ToSlash(s)
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func shSingleUnquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && strings.HasPrefix(s, "'") && strings.HasSuffix(s, "'") {
		return strings.ReplaceAll(s[1:len(s)-1], `'\''`, "'")
	}
	return s
}

// Hooks dispatches `agit hooks install|uninstall|status`.
func Hooks(args []string) error {
	if len(args) == 1 {
		switch args[0] {
		case "install":
			return HooksInstall()
		case "uninstall":
			return HooksUninstall()
		case "status":
			return HooksStatus()
		}
	}
	return errors.New("usage: agit hooks install|uninstall|status")
}

// HooksInstall installs the post-commit hook, invoking this binary by its
// absolute path (falling back to agit on PATH if that path disappears).
func HooksInstall() error {
	bin, err := os.Executable()
	if err != nil {
		return fmt.Errorf("cannot locate the agit binary: %w", err)
	}
	result, hookPath, err := installPostCommitHook(bin)
	if err != nil {
		return err
	}
	switch result {
	case hookCreated:
		fmt.Println("agit: installed post-commit hook:", hookPath)
	case hookInserted:
		fmt.Println("agit: added agit block to your existing post-commit hook:", hookPath)
	case hookUpdated:
		fmt.Println("agit: updated post-commit hook:", hookPath)
	case hookUnchanged:
		fmt.Println("agit: post-commit hook already installed:", hookPath)
	}
	printHooksPathNotes(filepath.Dir(hookPath))
	fmt.Println("agit: plain `git commit` now attaches fresh, unused agent context as a note")
	return nil
}

func HooksUninstall() error {
	result, hookPath, err := uninstallPostCommitHook()
	if err != nil {
		return err
	}
	switch result {
	case hookRemovedFile:
		fmt.Println("agit: removed post-commit hook:", hookPath)
	case hookRemovedBlock:
		fmt.Println("agit: removed agit block, kept the rest of your post-commit hook:", hookPath)
	case hookNotInstalled:
		fmt.Println("agit: post-commit hook not installed:", hookPath)
	}
	return nil
}

func HooksStatus() error {
	st, err := postCommitHookState()
	if err != nil {
		return err
	}
	fmt.Println("AGIT HOOKS STATUS")
	fmt.Println("Hooks dir:", st.Dir)
	if st.HooksPathConfig != "" {
		fmt.Println("core.hooksPath:", st.HooksPathConfig)
	}
	switch {
	case st.Installed:
		fmt.Println("post-commit: installed")
		fmt.Println("agit binary:", fallback(st.BinPath, "agit on PATH"))
		if st.BinPath != "" && !st.BinExists {
			fmt.Println("warning: that binary is missing; the hook falls back to agit on PATH (re-run agit hooks install)")
		}
	case st.Exists && !st.ShellScript:
		fmt.Println("post-commit: not installed (existing hook is not a sh script; agit will not modify it)")
	case st.Exists:
		fmt.Println("post-commit: not installed (existing hook found; agit hooks install adds a block to it)")
	default:
		fmt.Println("post-commit: not installed (run agit hooks install)")
	}
	return nil
}

func printHooksPathNotes(dir string) {
	hooksPath, _ := gitwrap.OutputQuiet("config", "--get", "core.hooksPath")
	if hooksPath == "" {
		return
	}
	if hooksDirVersioned(dir) {
		fmt.Println("agit: note: the hooks directory is inside the work tree and may be committed, so the hook calls agit from PATH")
	}
	fmt.Printf("agit: note: core.hooksPath is set (%s); the hook runs for every repository using that directory\n", hooksPath)
	if strings.Contains(filepath.ToSlash(dir), ".husky") {
		fmt.Println("agit: note: Husky may regenerate this directory; if the hook disappears, add `agit hook post-commit || true` to .husky/post-commit")
	}
}

type hookResult int

const (
	hookCreated hookResult = iota
	hookInserted
	hookUpdated
	hookUnchanged
	hookRemovedFile
	hookRemovedBlock
	hookNotInstalled
)

// gitHooksDir resolves the hooks directory the way git does, honoring
// core.hooksPath and linked worktrees (which share the common hooks dir).
// --git-path is resolved from the top level because a relative
// core.hooksPath is relative to the work tree root, where hooks run.
func gitHooksDir() (string, error) {
	top, err := gitTopLevel()
	if err != nil {
		return "", errors.New("not in a git work tree; run agit hooks inside a repository")
	}
	out, err := gitwrap.OutputQuiet("-C", top, "rev-parse", "--git-path", "hooks")
	if err != nil || out == "" {
		return "", errors.New("could not resolve the git hooks directory")
	}
	dir := filepath.FromSlash(out)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(filepath.FromSlash(top), dir)
	}
	return filepath.Clean(dir), nil
}

// hooksDirVersioned reports whether dir is inside the work tree but outside
// the git directory, i.e. a hooks dir that is likely committed and shared.
func hooksDirVersioned(dir string) bool {
	top, err := gitTopLevel()
	if err != nil {
		return false
	}
	top = filepath.FromSlash(top)
	common, err := gitwrap.OutputQuiet("-C", top, "rev-parse", "--git-common-dir")
	if err != nil || common == "" {
		return false
	}
	common = filepath.FromSlash(common)
	if !filepath.IsAbs(common) {
		common = filepath.Join(top, common)
	}
	return pathWithin(dir, top) && !pathWithin(dir, common)
}

func pathWithin(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func installPostCommitHook(binPath string) (hookResult, string, error) {
	dir, err := gitHooksDir()
	if err != nil {
		return 0, "", err
	}
	hookPath := filepath.Join(dir, postCommitHookName)

	// A hooks dir inside the work tree (core.hooksPath=.githooks) is
	// usually committed: never write this machine's binary path into it.
	if hooksDirVersioned(dir) {
		binPath = ""
	}

	raw, err := os.ReadFile(hookPath)
	if os.IsNotExist(err) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return 0, hookPath, err
		}
		content := hookShebang + "\n" + postCommitHookBlock(binPath, true)
		if err := writeFileAtomic(hookPath, []byte(content), 0o755); err != nil {
			return 0, hookPath, err
		}
		return hookCreated, hookPath, nil
	}
	if err != nil {
		return 0, hookPath, err
	}

	info, err := os.Stat(hookPath)
	if err != nil {
		return 0, hookPath, err
	}
	content := string(raw)

	lines := strings.Split(content, "\n")
	begin, end, err := findHookBlock(lines)
	if err != nil {
		return 0, hookPath, fmt.Errorf("%s: %w", hookPath, err)
	}

	if begin >= 0 {
		created := blockHasCreatedMarker(lines[begin : end+1])
		block := strings.Split(strings.TrimSuffix(postCommitHookBlock(binPath, created), "\n"), "\n")
		updated := append(append(append([]string{}, lines[:begin]...), block...), lines[end+1:]...)
		newContent := strings.Join(updated, "\n")
		if newContent == content {
			return hookUnchanged, hookPath, nil
		}
		if err := writeFileAtomic(hookPath, []byte(newContent), info.Mode().Perm()); err != nil {
			return 0, hookPath, err
		}
		return hookUpdated, hookPath, nil
	}

	if _, ok := hookShellInterpreter(content); !ok {
		return 0, hookPath, fmt.Errorf("existing post-commit hook %s is not a sh script, so agit will not modify it. Call `agit hook post-commit` from it yourself (ignore its exit status), or move it aside and re-run `agit hooks install`", hookPath)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		return 0, hookPath, fmt.Errorf("existing post-commit hook %s is not executable, so git does not run it and agit will not modify it. Make it executable (chmod +x) or remove it, then re-run `agit hooks install`", hookPath)
	}

	// Insert right after the shebang: the block never exits, so the
	// user's script still runs in full, and running first means a later
	// `exit` or `exec` in their script cannot skip it.
	first, rest, _ := strings.Cut(content, "\n")
	newContent := first + "\n" + postCommitHookBlock(binPath, false) + rest
	if err := writeFileAtomic(hookPath, []byte(newContent), info.Mode().Perm()); err != nil {
		return 0, hookPath, err
	}
	return hookInserted, hookPath, nil
}

func uninstallPostCommitHook() (hookResult, string, error) {
	dir, err := gitHooksDir()
	if err != nil {
		return 0, "", err
	}
	hookPath := filepath.Join(dir, postCommitHookName)

	raw, err := os.ReadFile(hookPath)
	if os.IsNotExist(err) {
		return hookNotInstalled, hookPath, nil
	}
	if err != nil {
		return 0, hookPath, err
	}

	lines := strings.Split(string(raw), "\n")
	begin, end, err := findHookBlock(lines)
	if err != nil {
		return 0, hookPath, fmt.Errorf("%s: %w", hookPath, err)
	}
	if begin < 0 {
		return hookNotInstalled, hookPath, nil
	}

	created := blockHasCreatedMarker(lines[begin : end+1])
	remaining := append(append([]string{}, lines[:begin]...), lines[end+1:]...)

	if created && onlyShebangOrBlank(remaining) {
		if err := os.Remove(hookPath); err != nil {
			return 0, hookPath, err
		}
		return hookRemovedFile, hookPath, nil
	}

	info, err := os.Stat(hookPath)
	if err != nil {
		return 0, hookPath, err
	}
	if err := writeFileAtomic(hookPath, []byte(strings.Join(remaining, "\n")), info.Mode().Perm()); err != nil {
		return 0, hookPath, err
	}
	return hookRemovedBlock, hookPath, nil
}

// findHookBlock returns the line indexes of agit's begin and end markers,
// or -1, -1 when there is no block.
func findHookBlock(lines []string) (int, int, error) {
	begin := -1
	for i, line := range lines {
		switch strings.TrimSpace(line) {
		case hookBlockBegin:
			if begin >= 0 {
				return -1, -1, errors.New("found a second agit block start marker; fix the hook by hand")
			}
			begin = i
		case hookBlockEnd:
			if begin < 0 {
				return -1, -1, errors.New("found an agit block end marker without a start marker; fix the hook by hand")
			}
			return begin, i, nil
		}
	}
	if begin >= 0 {
		return -1, -1, errors.New("found an agit block start marker without an end marker; fix the hook by hand")
	}
	return -1, -1, nil
}

func blockHasCreatedMarker(block []string) bool {
	for _, line := range block {
		if strings.TrimSpace(line) == hookCreatedMarker {
			return true
		}
	}
	return false
}

func onlyShebangOrBlank(lines []string) bool {
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || (i == 0 && strings.HasPrefix(line, "#!")) {
			continue
		}
		return false
	}
	return true
}

// hookShellInterpreter returns the interpreter named by the shebang when it
// is a POSIX-compatible shell, which is all agit's block needs.
func hookShellInterpreter(content string) (string, bool) {
	first, _, _ := strings.Cut(content, "\n")
	first = strings.TrimSpace(first)
	if !strings.HasPrefix(first, "#!") {
		return "", false
	}
	fields := strings.Fields(strings.TrimPrefix(first, "#!"))
	if len(fields) == 0 {
		return "", false
	}
	interp := path.Base(filepath.ToSlash(fields[0]))
	if interp == "env" {
		interp = ""
		for _, f := range fields[1:] {
			if !strings.HasPrefix(f, "-") {
				interp = path.Base(f)
				break
			}
		}
	}
	switch interp {
	case "sh", "bash", "dash", "zsh", "ksh", "ash", "mksh":
		return interp, true
	}
	return interp, false
}

// writeFileAtomic replaces path via a temp file in the same directory, so
// a failed write can never leave a user's hook half-written.
func writeFileAtomic(target string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(target), ".agit-hook-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), perm); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}

type postCommitHookStatus struct {
	Dir             string
	Path            string
	HooksPathConfig string
	Exists          bool
	ShellScript     bool
	Installed       bool
	BinPath         string
	BinExists       bool
}

func postCommitHookState() (*postCommitHookStatus, error) {
	dir, err := gitHooksDir()
	if err != nil {
		return nil, err
	}
	st := &postCommitHookStatus{Dir: dir, Path: filepath.Join(dir, postCommitHookName)}
	st.HooksPathConfig, _ = gitwrap.OutputQuiet("config", "--get", "core.hooksPath")

	raw, err := os.ReadFile(st.Path)
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	st.Exists = true
	_, st.ShellScript = hookShellInterpreter(string(raw))

	lines := strings.Split(string(raw), "\n")
	begin, end, err := findHookBlock(lines)
	if err != nil || begin < 0 {
		return st, nil
	}
	st.Installed = true
	for _, line := range lines[begin : end+1] {
		if value, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), hookBinAssignment); ok {
			st.BinPath = shSingleUnquote(value)
		}
	}
	if st.BinPath != "" {
		_, err := os.Stat(filepath.FromSlash(st.BinPath))
		st.BinExists = err == nil
	}
	return st, nil
}

// checkDoctorPostCommitHook is agit doctor's hook check: WARN when plain
// `git commit` cannot attach context.
func checkDoctorPostCommitHook() (doctorStatus, string) {
	st, err := postCommitHookState()
	if err != nil {
		return doctorWarn, fmt.Sprintf("could not inspect git hooks: %v", err)
	}
	if !st.Installed {
		return doctorWarn, "plain `git commit` will not attach agent context — run `agit hooks install`"
	}
	if st.BinPath != "" && !st.BinExists {
		if _, err := exec.LookPath("agit"); err != nil {
			return doctorWarn, fmt.Sprintf("hook calls %s, which is missing, and agit is not on PATH — re-run `agit hooks install`", st.BinPath)
		}
	}
	return doctorPass, st.Path
}

// postCommitHookHint is agit init's one-line nudge toward the hook; empty
// once it is installed.
func postCommitHookHint() string {
	if st, err := postCommitHookState(); err == nil && st.Installed {
		return ""
	}
	return "  Plain git commits:   agit hooks install"
}

// HookPostCommit is `agit hook post-commit`, run by the installed hook
// after every commit. It never fails the commit: problems are one stderr
// warning line, and the caller always exits 0.
func HookPostCommit() {
	if os.Getenv(commitInProgressEnv) == "1" {
		return
	}
	if err := runPostCommitHook(); err != nil {
		fmt.Fprintf(os.Stderr, "agit: warning: post-commit hook: %v\n", err)
	}
}

func runPostCommitHook() error {
	head, err := gitwrap.OutputQuiet("rev-parse", "--verify", "-q", "HEAD")
	if err != nil || head == "" {
		return nil
	}

	// Rebases and multi-commit picks replay existing work; the active
	// context does not describe those commits.
	if historyRewriteInProgress() {
		return nil
	}

	if _, err := gitwrap.OutputQuiet("notes", "--ref=agit", "list", head); err == nil {
		return nil
	}

	ctx, ok, digest, err := loadAgentContextWithDigest()
	if err != nil {
		return fmt.Errorf("could not read active agent context: %w", err)
	}
	if !ok {
		return nil
	}
	if _, consumed := contextConsumption(digest); consumed {
		return nil
	}
	if err := validateContextFreshness(ctx, nil); err != nil {
		printStaleContextHint(ctx)
		return nil
	}

	intent := ctx.IntentSummary
	if intent == "" {
		intent, _ = gitwrap.OutputQuiet("log", "-1", "--format=%s", head)
	}

	// Never call the provider/bridge here: that is an LLM call, and the
	// hook must stay fast and side-effect free beyond the note.
	_, contextID, rawState, err := state.CaptureCommit(intent, head, sanitizeLogicDelta)
	if err != nil {
		return err
	}

	if err := attachContextNote(head, contextID, rawState, ctx, attachedByHook, false); err != nil {
		return fmt.Errorf("could not attach context note: %w", err)
	}
	if err := markContextConsumed(digest, ctx, head, contextID, attachedByHook); err != nil {
		fmt.Fprintf(os.Stderr, "agit: warning: could not mark agent context as used: %v\n", err)
	}

	short, _ := gitwrap.OutputQuiet("rev-parse", "--short", head)
	fmt.Println("agit: attached context note to", fallback(short, shortSHA(head)))
	return nil
}

func historyRewriteInProgress() bool {
	out, err := gitwrap.OutputQuiet("rev-parse", "--git-path", "rebase-merge", "--git-path", "rebase-apply", "--git-path", "sequencer")
	if err != nil {
		return false
	}
	for _, p := range strings.Split(out, "\n") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// printStaleContextHint explains why recorded context was not attached.
// Only for context recorded within the last day, so an old leftover
// current.json does not nag on every commit.
func printStaleContextHint(ctx *AgentContext) {
	createdAt, err := time.Parse(time.RFC3339, ctx.CreatedAt)
	if err != nil {
		return
	}
	age := time.Since(createdAt)
	if age > 24*time.Hour {
		return
	}
	fmt.Fprintf(os.Stderr, "agit: agent context not attached: recorded %s ago (fresh for %dm); record fresh context before committing\n", age.Round(time.Minute), int(contextFreshnessWindow.Minutes()))
}
