package agit

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

const defaultContextLogCount = 20

type contextLogOptions struct {
	maxCount int
	asJSON   bool
	paths    []string
}

func ContextLog(args []string) error {
	opts, err := parseContextLogArgs(args)
	if err != nil {
		return err
	}

	entries, err := buildContextLog(opts)
	if err != nil {
		return err
	}

	if opts.asJSON {
		raw, err := json.MarshalIndent(entries, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(raw))
		return nil
	}

	printContextLog(entries)
	return nil
}

func parseContextLogArgs(args []string) (contextLogOptions, error) {
	opts := contextLogOptions{maxCount: defaultContextLogCount}

	pathsOnly := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if pathsOnly {
			opts.paths = append(opts.paths, a)
			continue
		}
		switch {
		case a == "--":
			pathsOnly = true
		case a == "--json":
			opts.asJSON = true
		case a == "-n" || a == "--max-count":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("flag %s requires a value", a)
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 {
				return opts, fmt.Errorf("invalid max count %q: must be a positive integer", args[i])
			}
			opts.maxCount = n
		case strings.HasPrefix(a, "--max-count="):
			n, err := strconv.Atoi(strings.TrimPrefix(a, "--max-count="))
			if err != nil || n < 1 {
				return opts, fmt.Errorf("invalid max count %q: must be a positive integer", a)
			}
			opts.maxCount = n
		case strings.HasPrefix(a, "-") && a != "-":
			return opts, fmt.Errorf("unknown flag %q (usage: agit context log [-n N] [--json] [-- <path>...])", a)
		default:
			opts.paths = append(opts.paths, a)
		}
	}

	return opts, nil
}

type contextLogEntry struct {
	Commit    string       `json:"commit"`
	Short     string       `json:"short"`
	Date      string       `json:"date"`
	Subject   string       `json:"subject"`
	HasNote   bool         `json:"hasNote"`
	NoteError string       `json:"noteError,omitempty"`
	Summary   *noteSummary `json:"summary,omitempty"`
}

// Parsed defensively: unknown or missing fields never fail the parse.
type noteSummary struct {
	ContextID string   `json:"contextID"`
	Intent    string   `json:"intent,omitempty"`
	Provider  string   `json:"provider,omitempty"`
	Files     []string `json:"files,omitempty"`
	Decisions []string `json:"decisions,omitempty"`
	Risks     []string `json:"risks,omitempty"`
	NextSteps []string `json:"nextSteps,omitempty"`
	CreatedAt string   `json:"createdAt,omitempty"`
	// Carried counts the source contexts folded into this note (rebase
	// squash/fixup or `agit context carry`); 0 for an ordinary note.
	Carried int `json:"carried,omitempty"`
}

// Only the needed fields are mirrored; the rest is ignored so schema
// additions stay compatible.
type agitNote struct {
	ContextID  string `json:"contextID"`
	LogicState *struct {
		AgentThinking *struct {
			IntentSummary string   `json:"intentSummary"`
			RiskFlags     []string `json:"riskFlags"`
		} `json:"agentThinking"`
		CodeReality *struct {
			ActiveFiles []string `json:"activeFiles"`
		} `json:"codeReality"`
		CreatedAt string `json:"createdAt"`
	} `json:"logicState"`
	AgentContext *struct {
		Provider    string   `json:"provider"`
		Intent      string   `json:"intentSummary"`
		Decisions   []string `json:"decisions"`
		Risks       []string `json:"risks"`
		NextSteps   []string `json:"nextSteps"`
		ActiveFiles []string `json:"activeFiles"`
		CreatedAt   string   `json:"createdAt"`
	} `json:"agentContext"`
	CarriedFrom []carriedContext `json:"carriedFrom"`
}

// A malformed or empty note returns an error; the caller decides how to show it.
// Concatenated notes (rebase squash/fixup) are merged by parseAgitNote first.
func summarizeNote(raw []byte) (*noteSummary, error) {
	logical, err := parseAgitNote(raw)
	if err != nil {
		return nil, fmt.Errorf("unreadable note: %w", err)
	}
	// Unmarshal into a pointer so a JSON null payload decodes to nil
	// instead of silently producing a zero-value note.
	var note *agitNote
	if err := json.Unmarshal(logical, &note); err != nil {
		return nil, fmt.Errorf("unreadable note: %w", err)
	}
	if note == nil {
		return nil, fmt.Errorf("unreadable note: null payload")
	}

	summary := &noteSummary{ContextID: note.ContextID}

	if note.LogicState != nil {
		if note.LogicState.AgentThinking != nil {
			summary.Intent = note.LogicState.AgentThinking.IntentSummary
			summary.Risks = append(summary.Risks, note.LogicState.AgentThinking.RiskFlags...)
		}
		if note.LogicState.CodeReality != nil {
			summary.Files = append(summary.Files, note.LogicState.CodeReality.ActiveFiles...)
		}
		if summary.CreatedAt == "" {
			summary.CreatedAt = note.LogicState.CreatedAt
		}
	}

	if note.AgentContext != nil {
		ac := note.AgentContext
		summary.Provider = ac.Provider
		if summary.Intent == "" {
			summary.Intent = ac.Intent
		}
		if len(summary.Files) == 0 {
			summary.Files = append(summary.Files, ac.ActiveFiles...)
		}
		summary.Decisions = append(summary.Decisions, ac.Decisions...)
		summary.Risks = append(summary.Risks, ac.Risks...)
		summary.NextSteps = append(summary.NextSteps, ac.NextSteps...)
		if summary.CreatedAt == "" {
			summary.CreatedAt = ac.CreatedAt
		}
	}

	// A note that folds several contexts keeps the newest one's intent and
	// next steps (above), and adds every folded context's files, decisions,
	// and risks: together they explain the combined commit.
	if len(note.CarriedFrom) > 0 {
		summary.Carried = len(note.CarriedFrom)
		for _, e := range note.CarriedFrom {
			files := e.Files
			if len(e.AgentContext) > 0 {
				var ac struct {
					ActiveFiles []string `json:"activeFiles"`
					Decisions   []string `json:"decisions"`
					Risks       []string `json:"risks"`
				}
				if json.Unmarshal(e.AgentContext, &ac) == nil {
					files = ac.ActiveFiles
					summary.Decisions = appendUnique(summary.Decisions, ac.Decisions...)
					summary.Risks = appendUnique(summary.Risks, ac.Risks...)
				}
			}
			summary.Files = appendUnique(summary.Files, files...)
		}
	}

	// Notes can come from teammates whose redaction was off, or from older
	// agit versions. Every reader of this summary shows it to a person or
	// an agent (agit why, context log, MCP get_history and
	// get_context_for_files, PR summaries, the Claude Code hook), so redact
	// on the way out regardless of agit.redact, like get_context does.
	// File paths are left alone.
	summary.Intent = RedactString(summary.Intent)
	summary.Decisions = redactList(summary.Decisions)
	summary.Risks = redactList(summary.Risks)
	summary.NextSteps = redactList(summary.NextSteps)

	return summary, nil
}

// appendUnique appends the items not already in list, keeping order.
func appendUnique(list []string, items ...string) []string {
	for _, item := range items {
		if item == "" {
			continue
		}
		found := false
		for _, existing := range list {
			if existing == item {
				found = true
				break
			}
		}
		if !found {
			list = append(list, item)
		}
	}
	return list
}

func buildContextLog(opts contextLogOptions) ([]contextLogEntry, error) {
	return walkContextLogEntries(opts.maxCount, "HEAD", "", opts.paths)
}

func printContextLog(entries []contextLogEntry) {
	if len(entries) == 0 {
		fmt.Println("No commits found.")
		return
	}

	for _, e := range entries {
		fmt.Printf("* %s %s %s\n", e.Short, e.Date, e.Subject)
		if !e.HasNote {
			fmt.Println("  no agit context")
			continue
		}
		if e.NoteError != "" {
			fmt.Println("  agit note unreadable:", e.NoteError)
			continue
		}
		s := e.Summary
		if s.ContextID != "" {
			fmt.Println("  context:", shortContextID(s.ContextID))
		}
		if s.Provider != "" {
			fmt.Println("  provider:", s.Provider)
		}
		if s.Intent != "" {
			fmt.Println("  intent:", truncateLine(s.Intent, 100))
		}
		if len(s.Files) > 0 {
			fmt.Println("  files:", strings.Join(truncateList(s.Files, 5), ", "))
		}
		if len(s.Decisions) > 0 {
			fmt.Println("  decisions:", strings.Join(truncateList(s.Decisions, 3), "; "))
		}
		if len(s.Risks) > 0 {
			fmt.Println("  risks:", strings.Join(truncateList(s.Risks, 3), "; "))
		}
		if len(s.NextSteps) > 0 {
			fmt.Println("  next:", strings.Join(truncateList(s.NextSteps, 3), "; "))
		}
	}
}

func shortContextID(id string) string {
	const prefix = "ctx_sha256:"
	if strings.HasPrefix(id, prefix) && len(id) > len(prefix)+12 {
		return id[:len(prefix)+12] + "..."
	}
	return id
}

func truncateLine(s string, max int) string {
	// Count runes, not bytes, so multi-byte characters are never split.
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max < 4 {
		return string(r[:max])
	}
	return string(r[:max-3]) + "..."
}

func truncateList(items []string, max int) []string {
	if len(items) <= max {
		return items
	}
	out := append([]string{}, items[:max]...)
	out = append(out, fmt.Sprintf("+%d more", len(items)-max))
	return out
}
