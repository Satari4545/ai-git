package agit

import (
	"errors"
	"fmt"
	"strings"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

const NotesRef = "refs/notes/agit"

// Plain `git fetch` skips refs/notes/agit unless `agit init` configured the
// notes refspec, and even then only updates the remote-tracking notes ref.
// agit fetch and pull also merge the remote's notes into the local ref, so
// context reaches this machine without ever replacing unpushed local notes.
// They sync the remotes git fetched from: the named remote (each remote of
// a named group, every name with --multiple), the current branch's remote
// by default, and with --all every remote that has an agit notes refspec.
func Fetch(args []string) error {
	if err := keepLocalNotes(func() error { return gitwrap.Run(append([]string{"fetch"}, args...)...) }); err != nil {
		return err
	}
	return syncNotesAfterFetch(parseRemoteArgs(args, fetchValueFlags), true)
}

func Pull(args []string) error {
	if err := keepLocalNotes(func() error { return gitwrap.Run(append([]string{"pull"}, args...)...) }); err != nil {
		return err
	}
	return syncNotesAfterFetch(parseRemoteArgs(args, fetchValueFlags), false)
}

// fetchValueFlags are fetch/pull flags whose value may be the next
// argument, so that argument is not the remote name. (--flag=value and
// short options with the value attached need no entry.)
var fetchValueFlags = map[string]bool{
	"--depth": true, "--deepen": true, "--shallow-since": true, "--shallow-exclude": true,
	"-j": true, "--jobs": true, "--negotiation-tip": true, "-o": true, "--server-option": true,
	"--upload-pack": true, "--refmap": true, "--filter": true, "--submodule-prefix": true,
	"--recurse-submodules-default": true,
	// pull's merge and rebase options
	"-s": true, "--strategy": true, "-X": true, "--strategy-option": true, "--cleanup": true,
}

// pushValueFlags are the same for push.
var pushValueFlags = map[string]bool{
	"--repo": true, "-o": true, "--push-option": true, "--receive-pack": true, "--exec": true,
	"--recurse-submodules": true,
}

// remoteArgs is what fetch/pull/push arguments say about remotes.
type remoteArgs struct {
	positional []string // non-option arguments: the remote, then refspecs
	all        bool     // fetch/pull --all (for push it means all branches; unused)
	multiple   bool     // fetch --multiple: every positional is a remote or group
	repo       string   // push --repo
}

func parseRemoteArgs(args []string, valueFlags map[string]bool) remoteArgs {
	var r remoteArgs
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			r.positional = append(r.positional, args[i+1:]...)
			return r
		case a == "--all":
			r.all = true
		case a == "--no-all":
			r.all = false
		case a == "--multiple":
			r.multiple = true
		case strings.HasPrefix(a, "--repo="):
			r.repo = strings.TrimPrefix(a, "--repo=")
		case a == "--repo" && valueFlags[a]:
			if i+1 < len(args) {
				i++
				r.repo = args[i]
			}
		case a == "":
		case strings.HasPrefix(a, "-") && a != "-":
			if valueFlags[a] {
				i++
			}
		default:
			r.positional = append(r.positional, a)
		}
	}
	return r
}

// pushRemoteFromArgs returns the remote push args name (the repository
// argument, else --repo), or the remote git pushes to without one.
func pushRemoteFromArgs(args []string) string {
	r := parseRemoteArgs(args, pushValueFlags)
	if len(r.positional) > 0 {
		return r.positional[0]
	}
	if r.repo != "" {
		return r.repo
	}
	return defaultPushRemote()
}

// defaultFetchRemote is the remote `git fetch` and `git pull` use without
// one: the current branch's branch.<name>.remote, else the only remote,
// else origin.
func defaultFetchRemote() string {
	if remote := branchConfig("remote"); remote != "" {
		return remote
	}
	if names := remoteNames(); len(names) == 1 {
		return names[0]
	}
	return "origin"
}

// defaultPushRemote is the remote `git push` uses without one:
// branch.<name>.pushRemote, remote.pushDefault, then as for fetch.
func defaultPushRemote() string {
	if remote := branchConfig("pushRemote"); remote != "" {
		return remote
	}
	if remote, _ := gitwrap.OutputQuiet("config", "--get", "remote.pushDefault"); remote != "" && remote != "." {
		return remote
	}
	return defaultFetchRemote()
}

// branchConfig reads branch.<current>.<key>; "." (the local repository)
// counts as unset, since it has no notes to sync.
func branchConfig(key string) string {
	branch, _ := gitwrap.OutputQuiet("symbolic-ref", "--quiet", "--short", "HEAD")
	if branch == "" {
		return ""
	}
	value, _ := gitwrap.OutputQuiet("config", "--get", "branch."+branch+"."+key)
	if value == "." {
		return ""
	}
	return value
}

func remoteNames() []string {
	out, err := gitwrap.OutputQuiet("remote")
	if err != nil {
		return nil
	}
	return strings.Fields(out)
}

// syncNotesAfterFetch merges into the local notes the notes of the remotes
// the fetch or pull described by r fetched from.
func syncNotesAfterFetch(r remoteArgs, isFetch bool) error {
	if r.all {
		return fetchNotesFromAll()
	}
	names := r.positional
	switch {
	case len(names) == 0:
		names = []string{defaultFetchRemote()}
	case !(isFetch && r.multiple):
		names = names[:1] // the rest are refspecs
	}
	var failed []error
	for _, name := range expandRemoteGroups(names) {
		if err := fetchNotes(name); err != nil {
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

// expandRemoteGroups replaces each name that is not a remote but a
// remotes.<group> entry with the remotes of that group, as git fetch does.
func expandRemoteGroups(names []string) []string {
	var out []string
	for _, name := range names {
		if !hasRemote(name) {
			if group, _ := gitwrap.OutputQuiet("config", "--get", "remotes."+name); group != "" {
				out = append(out, strings.Fields(group)...)
				continue
			}
		}
		out = append(out, name)
	}
	return out
}

// fetchNotesFromAll syncs notes after `fetch --all`: every remote whose
// fetch refspecs bring agit notes (the one `agit init` configures, or an
// older one), skipping the rest and the ones git fetch --all skips.
func fetchNotesFromAll() error {
	names := remoteNames()
	if len(names) == 0 {
		fmt.Println("agit: no remotes configured, skipping logic notes")
		return nil
	}
	var failed []error
	for _, name := range names {
		if skip, _ := gitwrap.OutputQuiet("config", "--type=bool", "--get", "remote."+name+".skipFetchAll"); skip == "true" {
			fmt.Printf("agit: skipping logic notes from '%s': remote.%s.skipFetchAll is set\n", name, name)
			continue
		}
		if !remoteFetchesNotes(name) {
			fmt.Printf("agit: skipping logic notes from '%s': no agit notes refspec (run `agit init --remote %s` to add it)\n", name, name)
			continue
		}
		if err := fetchNotes(name); err != nil {
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

// remoteFetchesNotes reports whether any of the remote's fetch refspecs
// fetches refs/notes/agit.
func remoteFetchesNotes(remote string) bool {
	report := inspectNotesRefspecs(remote, remoteFetchRefspecs(remote))
	return report.tracking || report.legacy || len(report.direct) > 0
}

// fetchNotes merges the remote's agit notes into the local ref. A remote
// with no agit notes is not an error: it means no context exists yet.
func fetchNotes(remote string) error {
	if !hasRemote(remote) {
		fmt.Printf("agit: no '%s' remote configured, skipping logic notes\n", remote)
		return nil
	}
	fmt.Printf("agit: fetching logic notes from '%s'\n", remote)
	result, err := syncNotesFromRemote(remote)
	if err != nil {
		return err
	}
	switch result {
	case notesSyncNoRemoteNotes:
		fmt.Printf("agit: no logic notes on remote '%s'\n", remote)
	case notesSyncUpToDate:
		fmt.Printf("agit: logic notes from '%s' already up to date\n", remote)
	case notesSyncUpdated:
		fmt.Printf("agit: fetched logic notes from '%s'\n", remote)
	case notesSyncMerged:
		fmt.Printf("agit: merged remote logic notes from '%s' with your local ones\n", remote)
	}
	return nil
}

func hasRemote(remote string) bool {
	for _, r := range remoteNames() {
		if r == remote {
			return true
		}
	}
	return false
}
