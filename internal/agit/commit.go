package agit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	gitwrap "github.com/Satari4545/ai-git/internal/git"
	"github.com/Satari4545/ai-git/internal/state"
)

// commitInProgressEnv is set on the `git commit` child of `agit commit`.
// The post-commit hook skips when it sees it, because agit commit attaches
// its own note (with the trailer) right after git commit returns.
const commitInProgressEnv = "AGIT_COMMIT_IN_PROGRESS"

func Commit(args []string) error {
	quiet := hasAgitFlag(args, "--quiet")

	if !quiet {
		fmt.Println("agit: preparing commit context")
	}

	refreshedCtx, err := RefreshContextFromProvider(args)
	providerMissing := error(nil)
	if errors.Is(err, errProviderNotFound) {
		providerMissing = err
	} else if err != nil {
		return err
	}
	if refreshedCtx && !quiet {
		fmt.Println("agit: refreshed agent context from provider")
	}

	agentCtx, hasAgentCtx, ctxDigest, err := loadAgentContextWithDigest()
	if err != nil {
		return err
	}

	commitArgs := stripAgitArgs(args)

	// The provider's CLI is not installed, so it could not be asked. Fresh,
	// unused context the agent recorded through MCP describes the change as
	// well, so commit with it; without such context, fail as before.
	if providerMissing != nil {
		if !recordedContextUsable(agentCtx, hasAgentCtx, ctxDigest, commitArgs, args) {
			return fmt.Errorf("%w. No fresh, unused agent context was recorded through MCP to use instead; record it (MCP record_context or 'agit mcp record-context ...'), or skip the provider with '--no-agent-context'", providerMissing)
		}
		fmt.Fprintf(os.Stderr, "agit: warning: %v; using the agent context recorded through MCP\n", providerMissing)
	}

	// Context already attached to a commit is not reused: treat it like
	// missing context. Exceptions: the provider just refreshed it, or this
	// is --amend of the very commit that consumed it (the amended commit
	// replaces that commit, so it inherits its context).
	if hasAgentCtx && !refreshedCtx {
		if marker, consumed := contextConsumption(ctxDigest); consumed && !amendsConsumingCommit(commitArgs, marker) {
			if !hasAgitFlag(args, "--allow-missing-context") {
				return fmt.Errorf("agent context was already attached to commit %s. Record new context for this commit (MCP record_context or 'agit mcp record-context ...') or commit with '--allow-missing-context'", shortSHA(marker.ConsumedBy))
			}
			if !quiet {
				fmt.Printf("agit: active agent context was already attached to %s; committing without agent context\n", shortSHA(marker.ConsumedBy))
			}
			agentCtx, hasAgentCtx = nil, false
		}
	}

	if !hasAgentCtx && !hasAgitFlag(args, "--allow-missing-context") {
		return fmt.Errorf("missing agent context. Configure an agent provider with 'git config agit.contextCommand <command>', connect the AGIT MCP server so your agent can call record_context, or commit with '--allow-missing-context'")
	}

	if hasAgentCtx {
		if err := validateContextFreshness(agentCtx, args); err != nil {
			return err
		}
	}

	msgArgs := parseCommitMessageArgs(commitArgs)
	if !msgArgs.hasMessageSource() && hasAgentCtx && agentCtx.CommitMessageSuggestion != "" {
		commitArgs = append(commitArgs, "-m", agentCtx.CommitMessageSuggestion)
	}

	intent := extractIntent(args)

	if intent == "" && hasAgentCtx {
		intent = agentCtx.IntentSummary
	}

	if intent == "" {
		intent = extractCommitMessage(commitArgs)
	}

	if !quiet {
		fmt.Println("agit: capturing staged Git state")
	}

	_, contextID, rawState, err := state.Capture(intent, sanitizeLogicDelta)
	if err != nil {
		return err
	}

	commitArgs, includedContextID := appendContextIDTrailer(commitArgs, contextID)

	if !quiet {
		fmt.Println("agit: creating Git commit")
	}

	if err := gitwrap.RunWithEnv([]string{commitInProgressEnv + "=1"}, append([]string{"commit"}, commitArgs...)...); err != nil {
		return err
	}

	head, err := gitwrap.Output("rev-parse", "HEAD")
	if err != nil {
		return err
	}

	if !quiet {
		fmt.Println("agit: attaching context note")
	}

	if err := attachContextNote(head, contextID, rawState, agentCtx, attachedByAgitCommit, true); err != nil {
		return err
	}

	fmt.Println("agit: attached context note")
	if includedContextID {
		fmt.Println("agit: embedded context ID in commit message")
	}
	fmt.Println("agit: ContextID:", contextID)

	if hasAgentCtx {
		if err := markContextConsumed(ctxDigest, agentCtx, head, contextID, attachedByAgitCommit); err != nil {
			fmt.Fprintf(os.Stderr, "agit: warning: could not mark agent context as used: %v\n", err)
		}
	}

	return nil
}

// recordedContextUsable reports whether the active context would pass the
// checks below as it is: present, not consumed by another commit (unless
// this amends that commit), and fresh (or --allow-stale-context).
func recordedContextUsable(ctx *AgentContext, ok bool, digest string, commitArgs, args []string) bool {
	if !ok {
		return false
	}
	if marker, consumed := contextConsumption(digest); consumed && !amendsConsumingCommit(commitArgs, marker) {
		return false
	}
	return validateContextFreshness(ctx, args) == nil
}

// amendsConsumingCommit reports whether commitArgs amend HEAD and HEAD is
// the commit that consumed the active context.
func amendsConsumingCommit(commitArgs []string, marker *consumedContextMarker) bool {
	if !hasAgitFlag(commitArgs, "--amend") {
		return false
	}
	head, err := gitwrap.OutputQuiet("rev-parse", "HEAD")
	return err == nil && head != "" && head == marker.ConsumedBy
}

// attachContextNote writes the AGIT note for commit. It is the single note
// writer shared by `agit commit` and the post-commit hook, so both produce
// the same payload shape: contextID, logicState, optional agentContext, and
// attachedBy naming the path that wrote it. force overwrites an existing
// note; the hook never forces.
func attachContextNote(commit, contextID string, logicState []byte, agentCtx *AgentContext, attachedBy string, force bool) error {
	notePayload := map[string]any{
		"contextID":  contextID,
		"logicState": json.RawMessage(logicState),
	}
	if agentCtx != nil {
		notePayload["agentContext"] = agentCtx
	}
	if attachedBy != "" {
		notePayload["attachedBy"] = attachedBy
	}

	noteBytes, err := json.MarshalIndent(notePayload, "", "  ")
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp("", "agit-note-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(noteBytes); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	args := []string{"notes", "--ref=agit", "add"}
	if force {
		args = append(args, "-f")
	}
	args = append(args, "-F", tmp.Name(), commit)
	return gitwrap.Run(args...)
}

func DebugHEAD() error {
	head, err := gitwrap.Output("rev-parse", "HEAD")
	if err != nil {
		return err
	}

	note, ref, ok := new(agitNotesReader).raw(head)
	if !ok {
		fmt.Println("No agit note found on HEAD.")
		return nil
	}

	fmt.Println("AGIT DEBUG")
	fmt.Println("Commit:", head)
	if ref != NotesRef {
		fmt.Printf("Source: %s (not merged into %s yet; run agit fetch)\n", ref, NotesRef)
	}

	merged, count, err := parseAgitNoteCount([]byte(note))
	switch {
	case err != nil:
		fmt.Println("Warning: note is not valid AGIT JSON:", err)
		fmt.Println(note)
	case count > 1:
		// Rebase squash/fixup (or a union notes merge) concatenated several
		// notes; show the merged view every agit reader uses.
		fmt.Printf("Note holds %d concatenated contexts; merged view:\n", count)
		var pretty bytes.Buffer
		if json.Indent(&pretty, merged, "", "  ") == nil {
			fmt.Println(pretty.String())
		} else {
			fmt.Println(string(merged))
		}
	default:
		fmt.Println(note)
	}
	return nil
}

func extractIntent(args []string) string {
	for i, a := range args {
		if a == "--intent" && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(a, "--intent=") {
			return strings.TrimPrefix(a, "--intent=")
		}
	}

	return os.Getenv("AGIT_INTENT")
}

func stripAgitArgs(args []string) []string {
	out := []string{}
	skip := false

	for _, a := range args {
		if skip {
			skip = false
			continue
		}

		if a == "--intent" {
			skip = true
			continue
		}

		if strings.HasPrefix(a, "--intent=") {
			continue
		}

		if a == "--allow-stale-context" {
			continue
		}

		if a == "--allow-missing-context" {
			continue
		}

		if a == "--no-agent-context" {
			continue
		}

		if a == "--quiet" {
			continue
		}

		out = append(out, a)
	}

	return out
}

// commitMessageArgs is what a git commit argument list says about the
// commit message.
type commitMessageArgs struct {
	messages      []string // -m/--message values, in order
	fromFile      bool     // -F/--file
	reusesMessage bool     // -C/-c/--reuse-message/--reedit-message
}

// hasMessageSource reports whether git will take the message from the
// arguments, so agit must not add its suggested -m (git also rejects -m
// combined with -F/-C/-c).
func (p commitMessageArgs) hasMessageSource() bool {
	return len(p.messages) > 0 || p.fromFile || p.reusesMessage
}

// Short options of git commit that take a value. Required values come
// from the rest of the cluster or, when the cluster ends there, from the
// next argument; optional values (-u<mode>, -S<keyid>) only from the rest
// of the cluster.
const (
	commitShortRequiredValue = "mFCct"
	commitShortOptionalValue = "uS"
)

// Long options of git commit whose required value may be the next argument.
var commitLongRequiredValue = map[string]bool{
	"message":            true,
	"file":               true,
	"reuse-message":      true,
	"reedit-message":     true,
	"author":             true,
	"date":               true,
	"fixup":              true,
	"squash":             true,
	"template":           true,
	"cleanup":            true,
	"trailer":            true,
	"pathspec-from-file": true,
}

// parseCommitMessageArgs parses commit args the way git's parse-options
// does for the message options: short options may be clustered
// (-am msg, -sm msg, -amsg), and the first option in a cluster that takes
// a value consumes the rest of the cluster as that value, or the next
// argument when the cluster ends there. Parsing stops at "--".
func parseCommitMessageArgs(args []string) commitMessageArgs {
	var p commitMessageArgs

	record := func(option string, value string) {
		switch option {
		case "m", "message":
			p.messages = append(p.messages, value)
		case "F", "file":
			p.fromFile = true
		case "C", "c", "reuse-message", "reedit-message":
			p.reusesMessage = true
		}
	}

	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}

		if strings.HasPrefix(a, "--") {
			name, value, hasValue := strings.Cut(a[2:], "=")
			if !hasValue && commitLongRequiredValue[name] {
				if i+1 >= len(args) {
					break
				}
				i++
				value, hasValue = args[i], true
			}
			if hasValue {
				record(name, value)
			}
			continue
		}

		if len(a) < 2 || a[0] != '-' {
			continue
		}

		cluster := a[1:]
		for j := 0; j < len(cluster); j++ {
			c := cluster[j]
			if strings.IndexByte(commitShortOptionalValue, c) >= 0 {
				break
			}
			if strings.IndexByte(commitShortRequiredValue, c) < 0 {
				continue
			}
			value := cluster[j+1:]
			if value == "" {
				if i+1 >= len(args) {
					return p
				}
				i++
				value = args[i]
			}
			record(string(c), value)
			break
		}
	}

	return p
}

func hasCommitMessage(args []string) bool {
	return len(parseCommitMessageArgs(args).messages) > 0
}

func appendContextIDTrailer(args []string, contextID string) ([]string, bool) {
	if contextID == "" || !hasCommitMessage(args) || hasCommitMessageFile(args) {
		return args, false
	}

	return append(args, "-m", "Agit-Context-ID: "+contextID), true
}

func hasCommitMessageFile(args []string) bool {
	return parseCommitMessageArgs(args).fromFile
}

func extractCommitMessage(args []string) string {
	if messages := parseCommitMessageArgs(args).messages; len(messages) > 0 {
		return messages[0]
	}
	return ""
}

func errorhandler(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "agit error:", err)
		os.Exit(1)
	}
}

// contextFreshnessWindow is how long recorded agent context may be attached
// to a commit without --allow-stale-context.
const contextFreshnessWindow = 10 * time.Minute

func validateContextFreshness(ctx *AgentContext, args []string) error {
	if hasAgitFlag(args, "--allow-stale-context") {
		return nil
	}

	if ctx.CreatedAt == "" {
		return fmt.Errorf("agent context has no createdAt timestamp. Refresh it with: agit mcp record-context ...")
	}

	createdAt, err := time.Parse(time.RFC3339, ctx.CreatedAt)
	if err != nil {
		return fmt.Errorf("invalid agent context createdAt timestamp: %s", ctx.CreatedAt)
	}

	age := time.Since(createdAt)

	if age > contextFreshnessWindow {
		return fmt.Errorf(
			"agent context is stale (%s old). Refresh it with 'agit mcp record-context ...' or commit with '--allow-stale-context'",
			age.Round(time.Minute),
		)
	}

	return nil
}

func hasAgitFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}
