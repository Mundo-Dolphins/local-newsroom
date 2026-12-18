package telegram

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/audit"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
)

// profiles answers /profiles.
func (c *Chat) profiles(b Binding) string {
	rows := make([]Binding, 0, 4)
	for _, r := range c.table.Rows() {
		if r.ChatID == b.ChatID {
			rows = append(rows, r)
		}
	}
	return Profiles(rows, b)
}

// recipes answers /recipes.
//
// The author layer is the bound one, never one the message named: a chat asking
// for another layer's recipes is the path the binding exists to close.
func (c *Chat) recipes(ctx context.Context, b Binding) string {
	opts, err := c.svc.Recipes(b.Profile)
	if err != nil {
		return fmt.Sprintf("The recipes of <code>%s</code> could not be read: %s",
			escapeHTML(b.Profile), escapeHTML(err.Error()))
	}
	return Recipes(opts, b.DefaultRecipe)
}

// suggest answers /suggest.
//
// It validates without starting a run: the point of the command is to find out
// what a recipe wants before spending model time on a run that would be
// refused for a missing input.
func (c *Chat) suggest(ctx context.Context, b Binding, topic string) string {
	id := b.DefaultRecipe
	if id == "" {
		return fmt.Sprintf("This chat has no default recipe, so there is nothing to suggest for <code>%s</code>. "+
			"Start a standard run with <code>/new %s</code>, or read <code>/recipes</code>.",
			escapeHTML(topic), escapeHTML(topic))
	}
	v, err := c.svc.ValidateRecipeInputs(id, b.Profile, nil)
	if err != nil {
		return fmt.Sprintf("<code>%s</code> could not be read: %s", escapeHTML(id), escapeHTML(err.Error()))
	}
	return Suggestion(id, v)
}

// startRun starts a run for a chat.
//
// The profile is always the bound one and never one the message named. That is
// the whole isolation rule: a topic typed into a chat selects a subject, not an
// author layer.
//
// A recipe's inputs are validated before the run is claimed, so a run with a
// missing input is never created and then failed inside the pipeline.
func (c *Chat) startRun(ctx context.Context, t thread, b Binding, topic, recipeID string, inputs map[string]string) error {
	format := b.DefaultFormat
	intent := app.NewRunIntent{
		Topic:   topic,
		Profile: b.Profile,
		Format:  format,
		// The chat's own language, so a chat bound to Spanish writes in Spanish
		// even where the newsroom's defaults.language says otherwise. The plan
		// gives the publication preset the last word: the preset is the author
		// layer's declaration of what this publication writes in.
		Language: b.Language,
		Recipe:   recipeID,
	}
	if recipeID == "" {
		recipeID = b.DefaultRecipe
		intent.Recipe = recipeID
	}
	if intent.Recipe != "" {
		v, err := c.svc.ValidateRecipeInputs(intent.Recipe, b.Profile, inputs)
		if err != nil {
			return t.refuse(ctx, fmt.Sprintf("<code>%s</code> could not be read: %s",
				escapeHTML(intent.Recipe), escapeHTML(err.Error())))
		}
		if !v.Valid {
			return t.refuse(ctx, refusedInputs(intent.Recipe, v))
		}
		intent.RecipeInputs = inputs
		if intent.Format == "" {
			intent.Format = v.Format
		}
	}

	id, err := c.svc.StartNewRun(ctx, intent)
	if err != nil {
		return t.refuse(ctx, startRefused(err))
	}
	// The record says the run exists and who asked for it. This is the outcome
	// that costs model time, so it is the one worth being able to answer for.
	t.note(audit.OutcomeStarted, id, "run %s started as %s", id, recipeLabel(intent))
	c.log("telegram: run %s started from %s (%s)", id, b.Describe(), recipeLabel(intent))
	subject := topic
	if subject == "" {
		subject = intent.Recipe
	}
	detail, derr := c.svc.RunDetail(ctx, id)
	if derr != nil {
		return t.reply(ctx, fmt.Sprintf("▶️ Run <code>%s</code> started for %s.",
			escapeHTML(id), escapeHTML(subject)))
	}
	return c.showState(ctx, t, id, detail, true)
}

// recipeLabel names what a started run was started as.
func recipeLabel(i app.NewRunIntent) string {
	if i.Recipe != "" {
		return "recipe " + i.Recipe
	}
	return "standard"
}

// startRefused explains why a run could not be started.
//
// The single-in-flight refusal names the run in flight: an operator who pressed
// /new while a run is going wants to know which run and what to do about it,
// not to read a generic error.
func startRefused(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "already") || strings.Contains(msg, "in flight"):
		return fmt.Sprintf("⏳ A run is already in flight, so this one was not started: %s", escapeHTML(msg))
	default:
		return fmt.Sprintf("⛔ The run was not started: %s", escapeHTML(msg))
	}
}

// refusedInputs reports the inputs a recipe would refuse.
func refusedInputs(id string, v app.RecipeValidation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "⛔ <code>%s</code> was not started: its inputs are not right.\n\n", escapeHTML(id))
	for _, e := range v.Errors {
		fmt.Fprintf(&b, "  <code>%s</code>: %s\n", escapeHTML(e.Name), escapeHTML(e.Message))
	}
	b.WriteString("\nFix them with <code>/recipe " + escapeHTML(id) + " key=value</code>, " +
		"or read them with <code>/suggest</code>.")
	return b.String()
}

// runs answers /runs.
func (c *Chat) runs(ctx context.Context, b Binding) string {
	all, err := c.svc.ListRuns(ctx)
	if err != nil {
		return fmt.Sprintf("The runs could not be read: %s", escapeHTML(err.Error()))
	}
	// Only this chat's author layer. A run from another profile is another
	// author's work, and listing it would answer the question the binding
	// exists to prevent.
	mine := make([]app.RunInfo, 0, len(all))
	for _, r := range all {
		if r.Profile == b.Profile {
			mine = append(mine, r)
		}
	}
	return RunList(mine)
}

// showRun answers /status and /follow.
func (c *Chat) showRun(ctx context.Context, t thread, b Binding, id string, follow bool) error {
	resolved, err := c.resolveRun(ctx, b, id)
	if err != nil {
		return t.refuse(ctx, escapeHTML(err.Error()))
	}
	t.note("", resolved, "")
	detail, err := c.svc.RunDetail(ctx, resolved)
	if err != nil {
		return t.refuse(ctx, fmt.Sprintf("Run <code>%s</code> could not be read: %s",
			escapeHTML(resolved), escapeHTML(err.Error())))
	}
	if !follow {
		return c.showState(ctx, t, resolved, detail, false)
	}
	return c.follow(ctx, t, resolved, detail)
}

// resolveRun turns an optional run argument into a run id.
//
// With no argument the answer is the newest run of this chat's profile — what
// an operator on a phone means by /status — and never the newest run in the
// workspace, which may belong to another author layer.
func (c *Chat) resolveRun(ctx context.Context, b Binding, id string) (string, error) {
	if trimmed := strings.TrimSpace(id); trimmed != "" {
		return expandRun(ctx, c.svc, b, trimmed)
	}
	all, err := c.svc.ListRuns(ctx)
	if err != nil {
		return "", errors.New("the runs could not be read")
	}
	for _, r := range all {
		if r.Profile == b.Profile {
			return r.ID, nil
		}
	}
	return "", fmt.Errorf("no runs yet for %s; start one with /new <topic>", b.Profile)
}

// expandRun accepts a run id or the short form /runs lists.
//
// A short id that matches exactly one run is resolved; one that matches none or
// several is refused rather than guessed at, because starting or cancelling the
// wrong run is not a thing to be clever about.
func expandRun(ctx context.Context, svc Service, b Binding, id string) (string, error) {
	all, err := svc.ListRuns(ctx)
	if err != nil {
		return "", errors.New("the runs could not be read")
	}
	for _, r := range all {
		if r.ID == id {
			if r.Profile != b.Profile {
				return "", fmt.Errorf("run %s belongs to another author layer", id)
			}
			return r.ID, nil
		}
	}
	matches := make([]string, 0, 2)
	for _, r := range all {
		if r.Profile == b.Profile && strings.HasPrefix(r.ID, id) {
			matches = append(matches, r.ID)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return "", fmt.Errorf("no run of %s starts with %s", b.Profile, id)
	default:
		sort.Strings(matches)
		return "", fmt.Errorf("%s matches %d runs of this profile; give more of the id", id, len(matches))
	}
}

// showState answers /status and confirms a started run.
func (c *Chat) showState(ctx context.Context, t thread, id string, detail app.RunDetail, withButtons bool) error {
	state := RunState{Detail: detail}
	if v, err := c.svc.Review(id); err == nil {
		state.Verdict = &v
	} else {
		state.VerdictError = err.Error()
	}
	return t.reply(ctx, RunStatus(state))
}

// follow watches one run and edits one message as it moves.
//
// # Why one message
//
// A run on a Raspberry Pi takes minutes. A message per stage is a notification
// storm that buries the run that actually finished, so the message the operator
// is left with is one message that grows, and it is rewritten only when the
// state line changes — which happens at a stage boundary, not on every read.
func (c *Chat) follow(ctx context.Context, t thread, id string, detail app.RunDetail) error {
	if terminalStatus(detail.Status) {
		return c.followEdit(ctx, t, detail)
	}
	line := Progress(detail)
	mid, err := c.bot.SendText(ctx, t.chatID, line, t.messageID)
	if err != nil {
		return err
	}
	messageID, err := strconv.Atoi(mid)
	if err != nil || messageID == 0 {
		return fmt.Errorf("the progress message has no id to edit")
	}

	done := c.svc.Done()
	ticker := time.NewTicker(c.followEvery)
	defer ticker.Stop()
	last := line
	for {
		ended := false
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			// The cycle ended. Read once more so the message the operator is
			// left with is the finished run and not the last stage seen, and
			// then stop following.
			//
			// The newsroom's own signal is the thing that ends this, and not a
			// status the surface recognises: a run can end in a state this list
			// does not call terminal, and a loop that only stops on a status it
			// knows would re-read the same manifest forever.
			done = nil
			ended = true
		case <-ticker.C:
		}
		d, err := c.svc.RunDetail(ctx, id)
		if err != nil {
			return err
		}
		line := Progress(d)
		if line != last {
			last = line
			err := c.bot.EditMessage(ctx, notify.Edit{
				ChatID:    t.chatID,
				MessageID: messageID,
				Body:      notify.Message{Text: line, ParseMode: notify.ParseModeHTML},
			})
			if err != nil {
				return err
			}
		}
		if ended || terminalStatus(d.Status) {
			return nil
		}
	}
}

// followEdit sends the first progress message when there is nothing to follow.
func (c *Chat) followEdit(ctx context.Context, t thread, detail app.RunDetail) error {
	return t.reply(ctx, Progress(detail))
}
