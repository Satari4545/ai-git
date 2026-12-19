package agit

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

type ContextStatus struct {
	HasActiveContext    bool          `json:"hasActiveContext"`
	ActiveContext       *AgentContext `json:"activeContext,omitempty"`
	ActiveContextAge    string        `json:"activeContextAge,omitempty"`
	ActiveContextFresh  bool          `json:"activeContextFresh"`
	HasCheckoutContext  bool          `json:"hasCheckoutContext"`
	CheckoutContextPath string        `json:"checkoutContextPath,omitempty"`
	GitState            GitState      `json:"gitState"`

	// ActiveContextConsumed is true once the active context has been
	// attached to a commit; it will not be attached again, so record new
	// context before the next commit.
	ActiveContextConsumed bool   `json:"activeContextConsumed"`
	ConsumedBy            string `json:"consumedBy,omitempty"`
	ConsumedAt            string `json:"consumedAt,omitempty"`
}

type GitState struct {
	Repo       string   `json:"repo,omitempty"`
	Branch     string   `json:"branch,omitempty"`
	Head       string   `json:"head,omitempty"`
	Status     string   `json:"status,omitempty"`
	Staged     []string `json:"staged,omitempty"`
	Unstaged   []string `json:"unstaged,omitempty"`
	Untracked  []string `json:"untracked,omitempty"`
	RemoteHead string   `json:"remoteHead,omitempty"`
}

func PrintContextStatus() error {
	status, err := BuildContextStatus()
	if err != nil {
		return err
	}

	fmt.Println("AGIT CONTEXT STATUS")
	fmt.Println("Repo:", fallback(status.GitState.Repo, "unknown"))
	fmt.Println("Branch:", fallback(status.GitState.Branch, "detached-or-unknown"))
	fmt.Println("HEAD:", fallback(status.GitState.Head, "unknown"))

	if !status.HasActiveContext {
		fmt.Println("Active context: missing")
	} else {
		fmt.Println("Active context: present")
		fmt.Println("Provider:", status.ActiveContext.Provider)
		fmt.Println("Intent:", status.ActiveContext.IntentSummary)
		fmt.Println("Age:", status.ActiveContextAge)
		fmt.Println("Fresh:", status.ActiveContextFresh)
		if status.ActiveContextConsumed {
			fmt.Printf("Consumed: true (attached to %s at %s; record new context before the next commit)\n", shortSHA(status.ConsumedBy), status.ConsumedAt)
		} else {
			fmt.Println("Consumed: false")
		}
		if len(status.ActiveContext.ActiveFiles) > 0 {
			fmt.Println("Files:", strings.Join(status.ActiveContext.ActiveFiles, ", "))
		}
	}

	if status.HasCheckoutContext {
		fmt.Println("Checkout context:", status.CheckoutContextPath)
	} else {
		fmt.Println("Checkout context: missing")
	}

	if status.GitState.Status != "" {
		fmt.Println()
		fmt.Println("Git status:")
		fmt.Println(status.GitState.Status)
	}

	return nil
}

func BuildContextStatus() (*ContextStatus, error) {
	gitState := BuildGitState()
	activeCtx, hasActiveCtx, digest, err := loadAgentContextWithDigest()
	if err != nil {
		return nil, err
	}

	_, hasCheckoutCtx, err := LoadCheckoutContextRaw()
	if err != nil {
		return nil, err
	}

	status := &ContextStatus{
		HasActiveContext:   hasActiveCtx,
		ActiveContext:      activeCtx,
		ActiveContextFresh: false,
		HasCheckoutContext: hasCheckoutCtx,
		GitState:           gitState,
	}

	if hasCheckoutCtx {
		status.CheckoutContextPath = ".agit/state/checkout.json"
	}

	if hasActiveCtx && activeCtx.CreatedAt != "" {
		createdAt, err := time.Parse(time.RFC3339, activeCtx.CreatedAt)
		if err == nil {
			age := time.Since(createdAt)
			status.ActiveContextAge = age.Round(time.Second).String()
			status.ActiveContextFresh = age <= contextFreshnessWindow
		}
	}

	if marker, consumed := contextConsumption(digest); hasActiveCtx && consumed {
		status.ActiveContextConsumed = true
		status.ConsumedBy = marker.ConsumedBy
		status.ConsumedAt = marker.ConsumedAt
	}

	return status, nil
}

// BuildGitState is what get_git_state shows the agent. Unresolvable
// revisions are left empty: plain `git rev-parse <rev>` echoes the
// argument on failure, which reported "HEAD" in a repo with no commits and
// "origin/<branch>" for every unpushed branch. The remote URL is redacted:
// it can embed a token (https://user:token@host/...).
func BuildGitState() GitState {
	repo, _ := gitwrap.OutputQuiet("config", "--get", "remote.origin.url")
	branch, _ := gitwrap.OutputQuiet("branch", "--show-current")
	head := resolveRevQuiet("HEAD")
	status, _ := gitwrap.OutputQuiet("-c", "core.quotePath=false", "status", "--short")
	remoteHead := ""
	if branch != "" {
		remoteHead = resolveRevQuiet("refs/remotes/origin/" + branch)
	}

	return GitState{
		Repo:       RedactString(repo),
		Branch:     branch,
		Head:       head,
		Status:     status,
		Staged:     gitPathsQuiet("diff", "--name-only", "--cached"),
		Unstaged:   gitPathsQuiet("diff", "--name-only"),
		Untracked:  gitPathsQuiet("ls-files", "--others", "--exclude-standard"),
		RemoteHead: remoteHead,
	}
}

// resolveRevQuiet returns the commit rev names, or "" when it does not
// resolve.
func resolveRevQuiet(rev string) string {
	sha, err := gitwrap.OutputQuiet("rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil {
		return ""
	}
	return sha
}

func PrintGitStateJSON() error {
	raw, err := json.MarshalIndent(BuildGitState(), "", "  ")
	if err != nil {
		return err
	}

	fmt.Println(string(raw))
	return nil
}

// gitPathsQuiet lists file names verbatim: -z stops git from C-quoting
// names with non-ASCII characters ("src/\303\274.go"). args[0] is the git
// subcommand; -z goes right after it.
func gitPathsQuiet(args ...string) []string {
	out, err := exec.Command("git", append([]string{args[0], "-z"}, args[1:]...)...).Output()
	paths := []string{}
	if err != nil {
		return paths
	}
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

func fallback(value string, defaultValue string) string {
	if value == "" {
		return defaultValue
	}
	return value
}
