package agit

import (
	"fmt"
	"strings"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

const NotesRef = "refs/notes/agit"

// Plain `git fetch` skips refs/notes/agit unless `agit init` configured the
// notes refspec, and even then only updates the remote-tracking notes ref.
// agit fetch and pull also merge the remote's notes into the local ref, so
// context reaches this machine without ever replacing unpushed local notes.
func Fetch(args []string) error {
	if err := keepLocalNotes(func() error { return gitwrap.Run(append([]string{"fetch"}, args...)...) }); err != nil {
		return err
	}
	return fetchNotes(remoteFromArgs(args))
}

func Pull(args []string) error {
	if err := keepLocalNotes(func() error { return gitwrap.Run(append([]string{"pull"}, args...)...) }); err != nil {
		return err
	}
	return fetchNotes(remoteFromArgs(args))
}

// valueFlags are fetch/pull flags that consume the following arg, so the
// next arg is not the remote name.
var valueFlags = map[string]bool{"--depth": true, "--deepen": true}

// remoteFromArgs returns the remote name from push/fetch/pull args,
// defaulting to "origin".
func remoteFromArgs(args []string) string {
	skipNext := false
	for _, a := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if a == "" {
			continue
		}
		if strings.HasPrefix(a, "-") {
			skipNext = valueFlags[a]
			continue
		}
		return a
	}
	return "origin"
}

// fetchNotes merges the remote's agit notes into the local ref. A remote
// with no agit notes is not an error: it means no context exists yet.
func fetchNotes(remote string) error {
	if !hasRemote(remote) {
		fmt.Printf("agit: no '%s' remote configured, skipping logic notes\n", remote)
		return nil
	}
	fmt.Println("agit: fetching logic notes")
	result, err := syncNotesFromRemote(remote)
	if err != nil {
		return err
	}
	switch result {
	case notesSyncNoRemoteNotes:
		fmt.Println("agit: no logic notes on remote")
	case notesSyncUpToDate:
		fmt.Println("agit: logic notes already up to date")
	case notesSyncUpdated:
		fmt.Println("agit: fetched logic notes")
	case notesSyncMerged:
		fmt.Println("agit: merged remote logic notes with your local ones")
	}
	return nil
}

func hasRemote(remote string) bool {
	out, err := gitwrap.OutputQuiet("remote")
	if err != nil {
		return false
	}
	for _, r := range strings.Fields(out) {
		if r == remote {
			return true
		}
	}
	return false
}
