package agit

import (
	"fmt"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

// Push pushes code, then the agit notes, to the remote git pushed to (the
// repository argument, --repo, or git's default push remote). The notes
// push is never forced: when a teammate pushed notes first it is rejected,
// and agit merges theirs (union) and retries instead of failing or
// overwriting them.
func Push(args []string) error {
	if err := gitwrap.Run(append([]string{"push"}, args...)...); err != nil {
		return err
	}

	remote := pushRemoteFromArgs(args)
	if local, _ := gitwrap.OutputQuiet("rev-parse", "--verify", "--quiet", NotesRef); local == "" {
		fmt.Println("agit: no local logic notes to push")
		return nil
	}

	fmt.Println("agit: pushing logic notes")
	return pushNotesWithRetry(remote, false, nil)
}
