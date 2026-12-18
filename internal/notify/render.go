package notify

import (
	"fmt"
	"strings"
	"time"
)

// RunFacts is everything one message needs about a finished run.
//
// It is a plain struct rather than a run manifest or an app verdict so this
// package stays free of the packages that own those: the caller assembles the
// facts from whatever it already has, and the message renderer cannot invent a
// field it was not given.
type RunFacts struct {
	// RunID identifies the run. Every button carries it, so a callback never
	// has to be trusted to know which run it is about.
	RunID string

	// Topic is what the run was asked for.
	Topic string

	// Recipe is the recipe the run used ("" when it was not a recipe run).
	Recipe string

	// Status is the run's own terminal status: succeeded, failed, cancelled.
	Status string

	// Ready is the readiness verdict, and Reason explains it in the
	// operator's language. Together they are the one line a reader acts on.
	Ready  bool
	Reason string

	// Findings is the deterministic fact check's output, per post. A reader
	// who is deciding whether to look at the article wants to know what was
	// flagged and where, not a count.
	Findings []Finding

	// Warnings and Errors are the run-level messages, oldest first.
	Warnings []string
	Errors   []string

	// Artifact is the rendered article text. It is the point of the message:
	// a reader on a phone wants to read what was written, not to be told a
	// file exists.
	Artifact string

	// ArtifactTruncated reports whether Artifact was cut to fit. A message
	// that ends mid-sentence with no hint is worse than a shorter one that
	// says what it left out.
	ArtifactTruncated bool

	// FinishedAt is when the run reached its terminal status.
	FinishedAt time.Time
}

// Finding is one deterministic fact-check finding, located.
type Finding struct {
	// Check is the rule that flagged it ("numbers", "names", "quotes", ...).
	Check string
	// Field is the part of the artifact it was found in ("title", "body", ...).
	Field string
	// Post is the post index it was found in, or -1 when it is not in a post.
	Post int
	// Span is the text that was flagged.
	Span string
	// Message explains the finding.
	Message string
}

// Locate renders where the finding is, in a form a reader can act on.
func (f Finding) Locate() string {
	switch {
	case f.Post >= 0 && f.Field != "":
		return fmt.Sprintf("post %d · %s", f.Post+1, f.Field)
	case f.Post >= 0:
		return fmt.Sprintf("post %d", f.Post+1)
	case f.Field != "":
		return f.Field
	default:
		return "artifact"
	}
}

// Succeeded reports whether the run finished successfully.
func (f RunFacts) Succeeded() bool { return f.Status == StatusSucceeded }

// Run statuses this surface reports. They mirror the run package's own
// statuses; they are repeated here as strings because a message is text and
// the renderer must not import the run package to spell a word.
const (
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

// maxArtifactBytes is how much of the article a message carries.
//
// Telegram caps a message at 4096 characters, and a message that is nothing but
// article leaves no room for the verdict, the findings or the buttons. The
// bound is the whole message budget less the parts that must fit, and the rest
// of the article is one tap away behind the artifact button.
const maxArtifactBytes = 1800

// maxListItems is how many findings or warnings a message lists before it says
// how many it left out. A hundred findings is a run that failed, and a message
// that scrolls forever is a message nobody reads.
const maxListItems = 5

// Render builds the message for one run.
//
// The order is the order a reader acts in: what happened, whether it is
// usable, what was flagged, what it says. A reader who stops after the first
// line has the verdict; a reader who wants more scrolls into the text.
func Render(f RunFacts, buttons []Button) (Message, error) {
	if strings.TrimSpace(f.RunID) == "" {
		return Message{}, fmt.Errorf("notify: cannot render a message for a run with no id")
	}
	var b strings.Builder

	b.WriteString(header(f))
	b.WriteString("\n\n")
	b.WriteString(verdict(f))

	if len(f.Findings) > 0 {
		b.WriteString("\n\n")
		b.WriteString(findingsBlock(f.Findings))
	}
	if msgs := append(append([]string{}, f.Errors...), f.Warnings...); len(msgs) > 0 {
		b.WriteString("\n\n")
		b.WriteString(listBlock("Run messages", msgs))
	}
	if strings.TrimSpace(f.Artifact) != "" {
		b.WriteString("\n\n")
		b.WriteString(artifactBlock(f))
	}

	return Message{
		Text:      b.String(),
		ParseMode: ParseModeHTML,
		Buttons:   buttons,
	}, nil
}

// header is the first block: what ran, and how it ended.
func header(f RunFacts) string {
	var b strings.Builder
	b.WriteString("<b>")
	b.WriteString(escapeHTML(outcome(f)))
	b.WriteString("</b>\n")
	b.WriteString(escapeHTML(f.Topic))
	if f.Recipe != "" {
		b.WriteString("\n<i>")
		b.WriteString(escapeHTML(f.Recipe))
		b.WriteString("</i>")
	}
	if !f.FinishedAt.IsZero() {
		b.WriteString("\n<code>")
		b.WriteString(escapeHTML(f.FinishedAt.UTC().Format(time.RFC3339)))
		b.WriteString("</code>")
	}
	return b.String()
}

// outcome is the one word a reader scans for.
func outcome(f RunFacts) string {
	switch f.Status {
	case StatusSucceeded:
		return "Run finished"
	case StatusFailed:
		return "Run failed"
	case StatusCancelled:
		return "Run cancelled"
	default:
		if f.Status == "" {
			return "Run finished"
		}
		return "Run " + f.Status
	}
}

// verdict is the line the decision is made on.
func verdict(f RunFacts) string {
	if strings.TrimSpace(f.Reason) == "" {
		if f.Ready {
			return "✅ Ready to review"
		}
		return "⚠️ Not ready"
	}
	mark := "⚠️"
	if f.Ready {
		mark = "✅"
	}
	return mark + " " + escapeHTML(f.Reason)
}

// findingsBlock lists what the deterministic check flagged.
func findingsBlock(findings []Finding) string {
	var b strings.Builder
	b.WriteString("<b>Fact check</b>\n")
	shown := findings
	truncated := 0
	if len(shown) > maxListItems {
		shown = shown[:maxListItems]
		truncated = len(findings) - len(shown)
	}
	for _, f := range shown {
		b.WriteString("• ")
		b.WriteString(escapeHTML(f.Locate()))
		b.WriteString(": ")
		b.WriteString(escapeHTML(f.Message))
		b.WriteString("\n")
	}
	if truncated > 0 {
		fmt.Fprintf(&b, "• …and %d more\n", truncated)
	}
	return strings.TrimRight(b.String(), "\n")
}

// listBlock renders a bounded list under a heading.
func listBlock(title string, items []string) string {
	var b strings.Builder
	b.WriteString("<b>")
	b.WriteString(escapeHTML(title))
	b.WriteString("</b>\n")
	shown := items
	truncated := 0
	if len(shown) > maxListItems {
		shown = shown[:maxListItems]
		truncated = len(items) - len(shown)
	}
	for _, it := range shown {
		b.WriteString("• ")
		b.WriteString(escapeHTML(it))
		b.WriteString("\n")
	}
	if truncated > 0 {
		fmt.Fprintf(&b, "• …and %d more\n", truncated)
	}
	return strings.TrimRight(b.String(), "\n")
}

// artifactBlock renders the article, cut to the message budget.
func artifactBlock(f RunFacts) string {
	var b strings.Builder
	b.WriteString("<b>Article</b>\n")
	text := strings.TrimSpace(f.Artifact)
	truncated := false
	if len(text) > maxArtifactBytes {
		// A message ending in half a character looks broken rather than cut,
		// and the two are not the same complaint.
		text = truncate(text, maxArtifactBytes)
		truncated = true
	}
	b.WriteString(escapeHTML(text))
	if truncated || f.ArtifactTruncated {
		b.WriteString("\n<i>…cut for length; the full text is behind the button.</i>")
	}
	return b.String()
}

// Message is the rendered message.
type Message struct {
	// ChatID is the chat it goes to. Empty means the notifier's own chat.
	ChatID string
	// Text is the message body.
	Text string
	// ParseMode is the markup the text is written in.
	ParseMode string
	// Buttons are the inline buttons under the message.
	Buttons []Button
	// ReplyTo threads the message under another one in the same chat (0 for
	// nothing). A chat surface uses it so an answer is visibly the answer to one
	// question rather than to whichever was asked last.
	ReplyTo int
}

// ParseModeHTML is the markup Telegram is told to interpret. HTML rather than
// Markdown v2 because HTML is the subset that cannot be broken by an article
// containing an underscore: every character that could end an entity is
// escaped, and no article text can introduce markup.
const ParseModeHTML = "HTML"
