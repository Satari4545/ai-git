package agit

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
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

// zwsp is a zero-width space, written as an entity so it is visible in the
// raw Markdown. GitHub does not link a mention or reference it splits.
const zwsp = "&#8203;"

// mdInline makes untrusted text inert inside a list item or table cell.
// Note fields and commit subjects are written by whoever made the commits,
// which for a fork PR is anyone, and the comment is posted by a bot:
//
//   - One line: whitespace runs collapse to a single space, and control and
//     bidirectional-override characters are dropped.
//   - No structure: \ ` | [ ] $ are backslash-escaped, so the text cannot
//     end a table cell or code span, open a link, image, or math span, or
//     cancel one of these escapes with a backslash of its own.
//   - No HTML: < > & become entities, so the text cannot open a tag, close
//     the <details> block, forge the bot marker, or spell @, <, or # as an
//     entity that GitHub would decode before linking.
//   - No notifications or cross-references: a zero-width space follows @
//     (user and team mentions), # before a letter or digit and the GH of
//     GH- (issue references), a URL scheme's colon, and www (autolinks).
func mdInline(s string) string {
	// Drop invisible characters first, so the checks below see the text as
	// it will read: "#\u202e1" must still count as "#1".
	s = strings.Map(func(r rune) rune {
		if isBidiControl(r) || (unicode.IsControl(r) && !unicode.IsSpace(r)) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		rest := s[i+size:]
		switch {
		case strings.ContainsRune("\\`|[]$", r):
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r == '&':
			b.WriteString("&amp;")
		case r == '@':
			b.WriteString("@" + zwsp)
		case r == '#' && startsAlnum(rest):
			b.WriteString("#" + zwsp)
		case r == ':' && strings.HasPrefix(rest, "//"):
			b.WriteString(":" + zwsp)
		case (r == 'G' || r == 'g') && len(rest) >= 2 && (rest[0] == 'H' || rest[0] == 'h') && rest[1] == '-':
			b.WriteString(s[i:i+2] + zwsp + "-")
			i += 3
			continue
		case (r == 'W' || r == 'w') && len(s)-i >= 4 && strings.EqualFold(s[i:i+4], "www."):
			b.WriteString(s[i:i+3] + zwsp + ".")
			i += 4
			continue
		default:
			b.WriteRune(r)
		}
		i += size
	}
	return b.String()
}

func startsAlnum(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// isBidiControl reports the Unicode bidirectional formatting characters,
// which can make text display in a different order than it reads.
func isBidiControl(r rune) bool {
	return r == '\u061c' || r == '\u200e' || r == '\u200f' ||
		(r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069')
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
