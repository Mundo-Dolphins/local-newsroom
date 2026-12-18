package telegram

import (
	"fmt"
	"html"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
)

// maxReplyRunes is the longest reply the surface sends.
//
// Telegram refuses a message over 4096 characters, and a reply that is refused
// is a reply the operator never sees. The bound leaves room for the markup and
// for a topic that is itself long, and the cut lands on a rune boundary so it
// cannot cut a character in half.
const maxReplyRunes = 3500

// maxListItems is how many entries a list reply shows.
//
// A chat is not a table view: an operator on a phone wants the handful of runs
// they care about, and a hundred-line answer is a wall they scroll past.
const maxListItems = 8

// clampReply bounds a reply to what Telegram will accept.
func clampReply(text string) string {
	runes := []rune(text)
	if len(runes) <= maxReplyRunes {
		return text
	}
	kept := string(runes[:maxReplyRunes])
	return kept + "\n… (truncated)"
}

// escapeHTML makes text safe to put in an HTML-parsed message.
//
// A topic is the operator's own words and a recipe id comes from a message on
// somebody's phone, so every reply that quotes one escapes it. Unescaped text
// from a chat is how a message ends up rendering as somebody else's markup.
func escapeHTML(s string) string { return html.EscapeString(s) }

// Help lists the commands.
func Help() string {
	var b strings.Builder
	b.WriteString("<b>What this newsroom answers</b>\n\n")
	for _, c := range Commands {
		fmt.Fprintf(&b, "<code>%s</code> — %s\n", escapeHTML(c.Name), escapeHTML(c.About))
	}
	b.WriteString("\nA run starts only from /new or /recipe. Free text is not a topic.")
	return b.String()
}

// DryRun is what newsroom telegram --dry-run answers a bound chat.
//
// It is the message an operator sends themselves to check the wiring: that the
// credential works, that this chat id is one the newsroom can reach, and what
// the surface would answer. It says nothing about a run because a dry run
// starts none, and it repeats the binding the newsroom read so a row that binds
// the wrong profile is visible before a run is ever started from it.
func DryRun(row Binding) string {
	var b strings.Builder
	b.WriteString("<b>This chat is bound.</b>\n\n")
	fmt.Fprintf(&b, "Profile: <code>%s</code>\n", escapeHTML(row.Profile))
	if row.DefaultRecipe != "" {
		fmt.Fprintf(&b, "Default recipe: <code>%s</code>\n", escapeHTML(row.DefaultRecipe))
	}
	if row.DefaultFormat != "" {
		fmt.Fprintf(&b, "Default format: <code>%s</code>\n", escapeHTML(row.DefaultFormat))
	}
	if row.Language != "" {
		fmt.Fprintf(&b, "Language: <code>%s</code>\n", escapeHTML(row.Language))
	}
	b.WriteString("\n")
	b.WriteString(Help())
	b.WriteString("\n\nNo run was started by this message.")
	return b.String()
}

// UnboundChat is the refusal for a chat the table does not know.
func UnboundChat() string {
	return "This chat is not bound to a profile, so it cannot start a run.\n\n" +
		"Ask the operator to add a row to <code>telegram.bindings</code> with this chat's id and the " +
		"profile it should run under. Nothing here reaches another author layer's voice, examples or " +
		"recipes, so a chat with no row is refused rather than defaulted."
}

// FreeTextRefused is the refusal for a message that is not a command.
func FreeTextRefused() string {
	return "I only act on commands. A run starts from <code>/new &lt;topic&gt;</code> or " +
		"<code>/recipe &lt;id&gt;</code>; anything else costs nothing.\n\n" + Help()
}

// UnknownCommand is the refusal for a slash command the surface does not know.
func UnknownCommand(name string) string {
	return fmt.Sprintf("I do not know <code>/%s</code>.\n\n%s", escapeHTML(name), Help())
}

// Profiles lists the profiles bound to one chat.
//
// It lists the chat's own rows and not the newsroom's whole profile tree: a
// chat is bound to an author layer precisely so it cannot reach another one's,
// and a list of every profile would answer the question the binding exists to
// prevent.
func Profiles(rows []Binding, resolved Binding) string {
	if len(rows) == 0 {
		return "This chat is not bound to a profile."
	}
	var b strings.Builder
	b.WriteString("<b>Profiles for this chat</b>\n\n")
	for _, r := range rows {
		mark := "  "
		if r.ChatID == resolved.ChatID && r.Profile == resolved.Profile && r.UserID == resolved.UserID {
			mark = "→ "
		}
		fmt.Fprintf(&b, "%s<code>%s</code> — %s\n", mark, escapeHTML(r.Profile), escapeHTML(r.Describe()))
	}
	b.WriteString("\n→ is the row a run from this chat would use.")
	return b.String()
}

// Recipes lists the recipes of one author layer.
func Recipes(opts []app.RecipeOption, def string) string {
	if len(opts) == 0 {
		return "This author layer has no recipes. <code>/new &lt;topic&gt;</code> starts a standard run."
	}
	var b strings.Builder
	b.WriteString("<b>Recipes for this author layer</b>\n\n")
	shown := opts
	if len(shown) > maxListItems {
		shown = shown[:maxListItems]
	}
	for _, o := range shown {
		mark := "  "
		if def != "" && o.ID == def {
			mark = "→ "
		}
		line := fmt.Sprintf("%s<code>%s</code>", mark, escapeHTML(o.ID))
		if o.Title != "" && o.Title != o.ID {
			line += " — " + escapeHTML(o.Title)
		}
		if def != "" && o.ID == def {
			line += " (this chat's default)"
		}
		b.WriteString(line + "\n")
	}
	if len(opts) > len(shown) {
		fmt.Fprintf(&b, "\n…and %d more.\n", len(opts)-len(shown))
	}
	b.WriteString("\nStart one with <code>/recipe &lt;id&gt; key=value …</code>.")
	return b.String()
}

// Suggestion shows what a recipe would ask for, without starting a run.
func Suggestion(id string, v app.RecipeValidation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<b>%s</b>\n\n", escapeHTML(id))
	if v.Topic != "" {
		fmt.Fprintf(&b, "Topic: %s\n", escapeHTML(v.Topic))
	}
	if v.Format != "" {
		fmt.Fprintf(&b, "Format: %s\n", escapeHTML(v.Format))
	}
	if len(v.Inputs) > 0 {
		b.WriteString("\nInputs:\n")
		for _, in := range v.Inputs {
			source := "default"
			if in.Provided {
				source = "given"
			}
			fmt.Fprintf(&b, "  <code>%s</code> = %s (%s)\n", escapeHTML(in.Name), escapeHTML(in.Value), source)
		}
	}
	if !v.Valid {
		b.WriteString("\nThese would be refused:\n")
		for _, e := range v.Errors {
			fmt.Fprintf(&b, "  <code>%s</code>: %s\n", escapeHTML(e.Name), escapeHTML(e.Message))
		}
		b.WriteString("\nStart the run once they are right with <code>/recipe " +
			escapeHTML(id) + " key=value</code>.")
		return b.String()
	}
	b.WriteString("\nNo run was started. Start it with <code>/recipe " + escapeHTML(id) + "</code>.")
	return b.String()
}

// RunList lists the recent runs of one profile.
func RunList(runs []app.RunInfo) string {
	if len(runs) == 0 {
		return "No runs yet for this profile."
	}
	var b strings.Builder
	b.WriteString("<b>Recent runs</b>\n\n")
	shown := runs
	if len(shown) > maxListItems {
		shown = shown[:maxListItems]
	}
	for _, r := range shown {
		topic := r.Topic
		if topic == "" {
			topic = r.Recipe
		}
		if topic == "" {
			topic = "(no topic)"
		}
		line := fmt.Sprintf("<code>%s</code> · %s · %s\n", shortRun(r.ID), escapeHTML(truncate(topic, 60)), escapeHTML(r.Status))
		b.WriteString(line)
	}
	if len(runs) > len(shown) {
		fmt.Fprintf(&b, "\n…and %d more.\n", len(runs)-len(shown))
	}
	b.WriteString("\nRead one with <code>/status &lt;run&gt;</code>.")
	return b.String()
}

// RunState is one run's state, ready to review.
type RunState struct {
	// Detail is the run.
	Detail app.RunDetail
	// Verdict is the readiness gate, when the chat could read it.
	Verdict *app.ReviewVerdict
	// VerdictError explains why the gate could not be read.
	VerdictError string
}

// RunStatus renders one run's state.
func RunStatus(s RunState) string {
	d := s.Detail
	var b strings.Builder
	fmt.Fprintf(&b, "<b>%s</b> · %s\n", escapeHTML(d.ID), escapeHTML(d.Status))
	if d.Topic != "" {
		fmt.Fprintf(&b, "Topic: %s\n", escapeHTML(d.Topic))
	}
	if d.Profile != "" {
		fmt.Fprintf(&b, "Profile: %s\n", escapeHTML(d.Profile))
	}
	if d.Recipe != "" {
		fmt.Fprintf(&b, "Recipe: %s\n", escapeHTML(d.Recipe))
	}

	b.WriteString("\n")
	for _, st := range d.Stages {
		fmt.Fprintf(&b, "  %s %s\n", stageMark(st.Status), escapeHTML(st.Name))
	}

	if d.Reason != "" {
		fmt.Fprintf(&b, "\n%s\n", escapeHTML(d.Reason))
	}
	if s.Verdict != nil {
		if s.Verdict.Ready {
			fmt.Fprintf(&b, "\n✅ Ready to review (%d findings).\n", s.Verdict.Findings)
		} else {
			fmt.Fprintf(&b, "\n⛔ Not ready: %s\n", escapeHTML(s.Verdict.Reason))
		}
	} else if s.VerdictError != "" {
		fmt.Fprintf(&b, "\nThe readiness gate could not be read: %s\n", escapeHTML(s.VerdictError))
	}
	b.WriteString("\n<code>/approve</code> · <code>/reject</code> · <code>/retry &lt;stage&gt;</code> · <code>/cancel</code>")
	return b.String()
}

// stageMark is the one character a stage's status gets in a chat message.
func stageMark(status string) string {
	switch status {
	case "succeeded":
		return "✅"
	case "running":
		return "⏳"
	case "failed":
		return "❌"
	case "cancelled":
		return "🛑"
	case "skipped":
		return "➖"
	default:
		return "⬜"
	}
}

// Progress is the one line a followed run's message is edited to.
func Progress(d app.RunDetail) string {
	done, total := 0, len(d.Stages)
	for _, st := range d.Stages {
		if st.Status == "succeeded" || st.Status == "skipped" {
			done++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<b>%s</b> · %s\n", escapeHTML(d.ID), escapeHTML(d.Status))
	if d.Topic != "" {
		fmt.Fprintf(&b, "%s\n", escapeHTML(truncate(d.Topic, 80)))
	}
	fmt.Fprintf(&b, "%d/%d stages\n\n", done, total)
	for _, st := range d.Stages {
		fmt.Fprintf(&b, "%s %s\n", stageMark(st.Status), escapeHTML(st.Name))
	}
	if d.Reason != "" {
		fmt.Fprintf(&b, "\n%s", escapeHTML(d.Reason))
	}
	return b.String()
}

// Checks renders one run's readiness verdict for the "Show checks" button.
//
// # Why it is a read and not a decision
//
// The button says what the newsroom's own rule concluded and what the numbers
// behind it are, and nothing else. An approval made from a notification would be
// an approval nobody looked at, so the verdict is shown and the decision is left
// to the buttons beside it.
//
// The rule is quoted rather than summarised: "ready" with no reason is a word,
// and the reason is the sentence an operator acts on.
func Checks(v app.ReviewVerdict) string {
	mark := "❌"
	if v.Ready {
		mark = "✅"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s <b>%s</b> \u00b7 %s\n", mark, escapeHTML(v.RunID), escapeHTML(v.Status))
	if v.Topic != "" {
		// The operator is deciding on a phone, often away from the terminal that
		// started the run: the story is what they remember, not the run id.
		fmt.Fprintf(&b, "%s\n", escapeHTML(v.Topic))
	}
	if v.Reason != "" {
		fmt.Fprintf(&b, "%s\n", escapeHTML(v.Reason))
	}
	check := v.FinalCheck
	if check == "" {
		check = "not reached"
	}
	fmt.Fprintf(&b, "\nFinal check: %s\n", escapeHTML(check))
	fmt.Fprintf(&b, "Findings: %d\n", v.Findings)
	if v.Quality != nil {
		fmt.Fprintf(&b, "Quality: %.2f\n", *v.Quality)
	}
	for _, name := range v.OutputMissing {
		fmt.Fprintf(&b, "\u26a0 Missing output: %s\n", escapeHTML(name))
	}
	for _, note := range v.BuildNotes {
		fmt.Fprintf(&b, "\u26a0 %s\n", escapeHTML(note))
	}
	for _, w := range v.Warnings {
		fmt.Fprintf(&b, "\u26a0 %s\n", escapeHTML(truncate(w, 200)))
	}
	for _, e := range v.Errors {
		fmt.Fprintf(&b, "\u274c %s\n", escapeHTML(truncate(e, 200)))
	}
	return clampReply(b.String())
}

// terminalStatus reports whether a run has stopped moving.
func terminalStatus(status string) bool {
	switch status {
	case "succeeded", "failed", "cancelled":
		return true
	default:
		return false
	}
}

// shortRun shortens a run id for a list.
//
// Run ids are long enough that a list of eight of them is mostly id. The short
// form is what an operator recognises, and /status accepts it.
func shortRun(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}

// truncate bounds s to n runes on a rune boundary.
func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}
