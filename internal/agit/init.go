package agit

import (
	"errors"
	"fmt"
	"os/exec"
	"path"
	"strings"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

// Init is `agit init [--remote <name>]...`. Without --remote it configures
// the notes refspec on every remote; with it, only on the named ones (for
// example a fork's upstream added after the first agit init).
func Init(args ...string) error {
	var only []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--remote" && i+1 < len(args):
			i++
			only = append(only, args[i])
		case strings.HasPrefix(a, "--remote=") && a != "--remote=":
			only = append(only, strings.TrimPrefix(a, "--remote="))
		default:
			return fmt.Errorf("unknown argument %q. Usage: agit init [--remote <name>]...", a)
		}
	}

	if !inGitRepo() {
		if len(only) > 0 {
			return errors.New("not in a git repository; --remote needs an existing repository with that remote")
		}
		fmt.Println("agit: no git repo here, running git init")
		if err := gitwrap.Run("init", "-q"); err != nil {
			return err
		}
	}

	if len(only) > 0 {
		for _, name := range only {
			if !hasRemote(name) {
				return fmt.Errorf("no remote named %q (see `git remote -v`)", name)
			}
		}
		for _, name := range only {
			if err := ensureRemoteNotesRefspec(name); err != nil {
				return err
			}
		}
	} else if err := ensureNotesFetchRefspec(); err != nil {
		return err
	}

	if err := ensureNotesRewriteRef(); err != nil {
		return err
	}

	if changed, err := ensureAgitStateIgnored(); err != nil {
		return err
	} else if changed {
		fmt.Println("agit: added .agit/ to .git/info/exclude so local agent state is never committed")
	}

	printQuickstart()
	return nil
}

func inGitRepo() bool {
	out, err := gitwrap.OutputQuiet("rev-parse", "--git-dir")
	return err == nil && out != ""
}

func ensureNotesFetchRefspec() error {
	remotes, err := gitwrap.OutputQuiet("remote")
	if err != nil {
		return err
	}
	names := strings.Fields(remotes)
	if len(names) == 0 {
		fmt.Println("agit: no remotes, skipping notes refspec (agit fetch still syncs notes)")
		return nil
	}
	for _, name := range names {
		if err := ensureRemoteNotesRefspec(name); err != nil {
			return err
		}
	}
	return nil
}

// ensureRemoteNotesRefspec makes plain `git fetch` bring the remote's agit
// notes into its tracking ref (see notesync.go). It migrates the legacy
// forced refspec in place and leaves every other refspec alone.
func ensureRemoteNotesRefspec(name string) error {
	key := "remote." + name + ".fetch"
	report := inspectNotesRefspecs(name, remoteFetchRefspecs(name))
	switch {
	case report.legacy && report.tracking:
		if err := gitwrap.Run("config", "--unset-all", key, legacyNotesRefspecPattern); err != nil {
			return err
		}
		fmt.Printf("agit: removed the old forced notes refspec from '%s'\n", name)
	case report.legacy:
		if err := gitwrap.Run("config", "--replace-all", key, notesFetchRefspec(name), legacyNotesRefspecPattern); err != nil {
			return err
		}
		fmt.Printf("agit: migrated '%s' notes refspec: plain git fetch now updates %s instead of overwriting your local notes\n", name, notesTrackingRef(name))
	case report.tracking:
		fmt.Printf("agit: notes refspec already configured for '%s'\n", name)
	default:
		if err := gitwrap.Run("config", "--add", key, notesFetchRefspec(name)); err != nil {
			return err
		}
		fmt.Printf("agit: configured '%s' so plain git fetch brings teammates' agit notes into %s\n", name, notesTrackingRef(name))
	}
	for _, spec := range report.direct {
		fmt.Printf("agit: warning: %s %q fetches straight into %s, so plain git fetch can overwrite unpushed local notes; agit leaves your refspecs alone\n", key, spec, NotesRef)
	}
	return nil
}

// Without notes.rewriteRef covering the agit ref, `git commit --amend` and
// `git rebase` give commits new SHAs and silently leave their context notes
// behind on the old ones. The key is multi-valued: add, never replace.
func ensureNotesRewriteRef() error {
	if notesRewriteRefConfigured() {
		fmt.Println("agit: notes.rewriteRef already covers agit notes")
		return nil
	}
	if err := gitwrap.Run("config", "--add", "notes.rewriteRef", NotesRef); err != nil {
		return err
	}
	fmt.Println("agit: configured notes.rewriteRef so amend/rebase keep agit notes")
	return nil
}

// notesRewriteRefConfigured reports whether any notes.rewriteRef value
// (exact ref or glob such as refs/notes/*) covers the agit notes ref.
func notesRewriteRefConfigured() bool {
	existing, _ := gitwrap.OutputQuiet("config", "--get-all", "notes.rewriteRef")
	for _, line := range strings.Split(existing, "\n") {
		pattern := strings.TrimSpace(line)
		if pattern == "" {
			continue
		}
		if ok, err := path.Match(pattern, NotesRef); pattern == NotesRef || (err == nil && ok) {
			return true
		}
	}
	return false
}

func printQuickstart() {
	fmt.Println()
	fmt.Println("agit is ready.")
	fmt.Println()
	fmt.Println("  Connect your agent:  " + mcpInstallSuggestion())
	if hint := postCommitHookHint(); hint != "" {
		fmt.Println(hint)
	}
	fmt.Println("  Commit with context: git commit (with the hook) or agit commit -m \"...\"")
	fmt.Println("  Ask why code exists: agit why <file>[:<line>]")
	fmt.Println("  Share it:            agit push")
	fmt.Println()
	fmt.Println("Resume on a new session or machine: agit fetch && agit checkout <branch>")
	fmt.Println()
	fmt.Println("Run `agit --help` for all commands.")
}

// mcpInstallSuggestion suggests the `agit mcp install` target matching the
// agent CLIs found on PATH, so init points at the agent actually installed
// instead of guessing. It reuses the bridges' registered executables.
func mcpInstallSuggestion() string {
	var found []string
	for _, target := range MCPInstallTargets() {
		exe, err := mcpTargetExecutable(target)
		if err != nil {
			continue
		}
		if _, err := exec.LookPath(exe); err == nil {
			found = append(found, target)
		}
	}
	switch len(found) {
	case 1:
		return "agit mcp install " + found[0]
	case 0:
		return "agit mcp install <agent>   (e.g. " + strings.Join(MCPInstallTargets(), ", ") + ")"
	default:
		return "agit mcp install <agent>   (detected on PATH: " + strings.Join(found, ", ") + ")"
	}
}
