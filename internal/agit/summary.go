package agit

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// `agit context summary` renders the context of a commit range (a PR) for
// humans and bots: Markdown for a PR comment, JSON for automation. Every
// string goes through RedactString regardless of agit.redact, because a PR
// comment is a new, possibly public, publication surface.

// summaryMarker opens the Markdown so a bot can find and update its one
// comment in place instead of posting a new one on every push.
const summaryMarker = "<!-- agit-context -->"

const (
	maxSummaryListItems     = 10
	maxSummaryItemRunes     = 200
	maxSummarySubjectRunes  = 100
	maxSummaryJSONEntries   = 100
	maxSummaryMarkdownRows  = 50
	maxSummaryMarkdownBytes = 60000 // GitHub caps comments at 65536 chars
)

const summaryUsage = "usage: agit context summary <base>..<head> [--markdown|--json]"

type PRContextSummary struct {
	SchemaVersion  string                `json:"schemaVersion"`
	Range          string                `json:"range"`
	Base           string                `json:"base"`
	Head           string                `json:"head"`
	Commits        int                   `json:"commits"`
	WithContext    int                   `json:"withContext"`
	MissingNotes   int                   `json:"missingNotes"`
	WithoutContext int                   `json:"withoutContext"`
	Unreadable     int                   `json:"unreadable,omitempty"`
	Providers      []string              `json:"providers,omitempty"`
	Intents        []string              `json:"intents,omitempty"`
	Decisions      []string              `json:"decisions,omitempty"`
	Risks          []string              `json:"risks,omitempty"`
	NextSteps      []string              `json:"nextSteps,omitempty"`
	Entries        []PRContextSummaryRow `json:"entries"`
	Truncated      bool                  `json:"truncated,omitempty"`
}

type PRContextSummaryRow struct {
	Commit    string `json:"commit"`
	Short     string `json:"short"`
	Subject   string `json:"subject"`
	Status    string `json:"status"`
	ContextID string `json:"contextID,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Intent    string `json:"intent,omitempty"`
	Carried   int    `json:"carried,omitempty"`
}

func ContextSummary(args []string) error {
	rangeSpec, asJSON, err := parseSummaryArgs(args)
	if err != nil {
		return err
	}
	s, err := BuildPRContextSummary(rangeSpec)
	if err != nil {
		return err
	}
	if asJSON {
		raw, err := json.MarshalIndent(s.capped(), "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(raw))
		return nil
	}
	fmt.Print(s.Markdown())
	return nil
}

func parseSummaryArgs(args []string) (string, bool, error) {
	rangeSpec, asJSON := "", false
	for _, a := range args {
		switch {
		case a == "--json":
			asJSON = true
		case a == "--markdown" || a == "--md":
			asJSON = false
		case strings.HasPrefix(a, "-"):
			return "", false, fmt.Errorf("unknown flag %q (%s)", a, summaryUsage)
		case rangeSpec == "":
			rangeSpec = a
		default:
			return "", false, fmt.Errorf("unexpected argument %q (%s)", a, summaryUsage)
		}
	}
	if rangeSpec == "" {
		return "", false, errors.New(summaryUsage)
	}
	return rangeSpec, asJSON, nil
}

// BuildPRContextSummary aggregates the context notes in the range. Lists
// are de-duplicated and every string is redacted and length-capped; list
// counts are capped only when rendering.
func BuildPRContextSummary(rangeSpec string) (*PRContextSummary, error) {
	r, err := resolveCommitRange(rangeSpec)
	if err != nil {
		return nil, err
	}
	commits, err := listRangeCommits(r)
	if err != nil {
		return nil, err
	}

	s := &PRContextSummary{
		SchemaVersion: "agit.pr-context-summary.v0",
		Range:         rangeSpec,
		Base:          r.base,
		Head:          r.head,
		Entries:       []PRContextSummaryRow{},
	}

	var latestNextSteps []string
	for _, c := range commits {
		status := c.status()
		if status == statusMerge {
			continue
		}
		row := PRContextSummaryRow{
			Commit:  c.Commit,
			Short:   c.Short,
			Subject: summaryText(c.Subject, maxSummarySubjectRunes),
			Status:  status,
		}
		s.Commits++

		switch status {
		case statusMissingNote:
			s.MissingNotes++
			row.ContextID = c.TrailerIDs[0]
		case statusNoContext:
			s.WithoutContext++
		case statusUnreadable:
			s.Unreadable++
		case statusContext:
			sum, err := summarizeNote(c.Note)
			if err != nil {
				row.Status = statusUnreadable
				s.Unreadable++
				break
			}
			s.WithContext++
			row.ContextID = sum.ContextID
			row.Provider = summaryText(sum.Provider, maxSummaryItemRunes)
			row.Intent = summaryText(sum.Intent, maxSummaryItemRunes)
			row.Carried = sum.Carried
			s.Providers = appendUnique(s.Providers, row.Provider)
			s.Intents = appendUnique(s.Intents, row.Intent)
			s.Decisions = appendUnique(s.Decisions, summaryTexts(sum.Decisions)...)
			s.Risks = appendUnique(s.Risks, summaryTexts(sum.Risks)...)
			// Next steps go stale as later commits land: keep the latest.
			if steps := summaryTexts(sum.NextSteps); len(steps) > 0 {
				latestNextSteps = steps
			}
		}
		s.Entries = append(s.Entries, row)
	}
	s.NextSteps = appendUnique(nil, latestNextSteps...)
	return s, nil
}

func summaryText(s string, maxRunes int) string {
	return truncateLine(strings.Join(strings.Fields(RedactString(s)), " "), maxRunes)
}

func summaryTexts(items []string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, summaryText(item, maxSummaryItemRunes))
	}
	return out
}

// capped is the JSON form: lists and entries bounded, truncation flagged.
func (s *PRContextSummary) capped() *PRContextSummary {
	c := *s
	capList := func(items []string) []string {
		if len(items) > maxSummaryListItems {
			c.Truncated = true
			return items[:maxSummaryListItems]
		}
		return items
	}
	c.Intents = capList(s.Intents)
	c.Decisions = capList(s.Decisions)
	c.Risks = capList(s.Risks)
	c.NextSteps = capList(s.NextSteps)
	if len(s.Entries) > maxSummaryJSONEntries {
		c.Truncated = true
		c.Entries = s.Entries[:maxSummaryJSONEntries]
	}
	return &c
}

// Markdown renders the PR comment body, starting with summaryMarker. It
// drops per-commit rows until the body fits GitHub's comment size limit.
func (s *PRContextSummary) Markdown() string {
	rows := maxSummaryMarkdownRows
	for {
		md := s.renderMarkdown(rows)
		if len(md) <= maxSummaryMarkdownBytes || rows == 0 {
			return md
		}
		rows /= 2
	}
}

func (s *PRContextSummary) renderMarkdown(maxRows int) string {
	var b strings.Builder
	b.WriteString(summaryMarker + "\n")
	b.WriteString("### ai-git context\n\n")

	if s.Commits == 0 {
		b.WriteString("This range has no commits to summarize.\n")
		return b.String()
	}

	if s.WithContext == 0 {
		fmt.Fprintf(&b, "None of the %s in this PR carry ai-git context.\n\n", plural(s.Commits, "commit"))
	} else {
		fmt.Fprintf(&b, "**%d of %s** in this PR carry agent context", s.WithContext, plural(s.Commits, "commit"))
		if len(s.Providers) > 0 {
			fmt.Fprintf(&b, " (%s)", mdInline(strings.Join(s.Providers, ", ")))
		}
		b.WriteString(".\n\n")
	}

	if s.MissingNotes > 0 {
		var shorts []string
		for _, e := range s.Entries {
			if e.Status == statusMissingNote {
				shorts = append(shorts, "`"+e.Short+"`")
			}
		}
		b.WriteString("> [!WARNING]\n")
		fmt.Fprintf(&b, "> %s an `Agit-Context-ID` but the note was never pushed: %s. The author can publish it with `agit push`.\n\n",
			pluralVerb(s.MissingNotes, "commit names", "commits name"), strings.Join(truncateList(shorts, maxSummaryListItems), ", "))
	}
	if s.WithoutContext > 0 && s.WithContext > 0 {
		fmt.Fprintf(&b, "%s no agent context.\n\n", pluralVerb(s.WithoutContext, "commit has", "commits have"))
	}
	if s.Unreadable > 0 {
		fmt.Fprintf(&b, "%s an unreadable AGIT note.\n\n", pluralVerb(s.Unreadable, "commit has", "commits have"))
	}

	writeMarkdownList(&b, "Intent", "", s.Intents)
	writeMarkdownList(&b, "Decisions", "", s.Decisions)
	writeMarkdownList(&b, "Risks", "", s.Risks)
	writeMarkdownList(&b, "Next steps", "_From the latest context._", s.NextSteps)

	if len(s.Entries) > 0 && maxRows > 0 {
		fmt.Fprintf(&b, "<details>\n<summary>Per-commit context (%s)</summary>\n\n", plural(len(s.Entries), "commit"))
		b.WriteString("| Commit | Subject | Agent | Intent |\n| --- | --- | --- | --- |\n")
		for i, e := range s.Entries {
			if i == maxRows {
				fmt.Fprintf(&b, "\n_…and %d more._\n", len(s.Entries)-maxRows)
				break
			}
			intent := mdInline(e.Intent)
			switch e.Status {
			case statusMissingNote:
				intent = "_note not pushed_"
			case statusNoContext:
				intent = "_no context_"
			case statusUnreadable:
				intent = "_unreadable note_"
			}
			if e.Carried > 1 {
				intent += fmt.Sprintf(" _(carries %d contexts)_", e.Carried)
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", e.Short, mdInline(e.Subject), mdInline(e.Provider), intent)
		}
		b.WriteString("\n</details>\n\n")
	}

	b.WriteString("<sub>Generated by <code>agit context summary</code> from <code>refs/notes/agit</code>. Common secret patterns are redacted.</sub>\n")
	return b.String()
}

func writeMarkdownList(b *strings.Builder, title, note string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "**%s**\n", title)
	if note != "" {
		b.WriteString(note + "\n")
	}
	b.WriteString("\n")
	shown := items
	if len(items) > maxSummaryListItems {
		shown = items[:maxSummaryListItems]
	}
	for _, item := range shown {
		b.WriteString("- " + mdInline(item) + "\n")
	}
	if len(items) > len(shown) {
		fmt.Fprintf(b, "- _…and %d more_\n", len(items)-len(shown))
	}
	b.WriteString("\n")
}

// mdInline makes agent-written text inert inside a list item or table
// cell: one line, no table breaks, no raw HTML (which could also forge the
// marker), and no @mentions that would ping people from a bot comment.
var mdInlineReplacer = strings.NewReplacer(
	"|", `\|`,
	"`", "\\`",
	"<", "&lt;",
	">", "&gt;",
	"@", "@&#8203;",
)

func mdInline(s string) string {
	return mdInlineReplacer.Replace(strings.Join(strings.Fields(s), " "))
}

func plural(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func pluralVerb(n int, singular, pluralForm string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, pluralForm)
}
