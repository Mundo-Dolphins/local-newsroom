package telegram

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/audit"
	"github.com/Mundo-Dolphins/local-newsroom/internal/flow"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
	"github.com/Mundo-Dolphins/local-newsroom/internal/orchestrator"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
	"github.com/Mundo-Dolphins/local-newsroom/internal/sourceimport"
)

// This file is the adapter between the pending-state machine (internal/flow) and
// the Bot API.
//
// # Why the split
//
// The machine decides what "the third button" means; it knows nothing about
// Telegram. This file renders a question as a message with buttons under it,
// turns a press back into a code, and says what happened. Neither half can be
// tested without the other if they are one half: a machine that imports the Bot
// API needs a network to be driven, and a renderer that owns the state machine
// can only be tested through a phone.
//
// # Why nothing typed is ever needed
//
// Every question in the main path is answered with a button. Free text still
// works — #251's follow-up questions and every other command — but a run started
// from /start never asks the operator to type, which is the point of the ticket.
//
// # Why a topic is not one of the questions
//
// A run needs a topic, and a topic is prose. The ticket's menu list has no topic
// step and its acceptance criterion is "no typed text beyond the first command",
// so the recipe is what carries the topic here: a recipe declares one, and a
// profile with no recipes gets a refusal that points at /new <topic> rather than
// a menu with one dead end in it.

// UnknownButton is what the chat answers a press it cannot read (issue #254,
// requirement 8).
//
// The wording is the ticket's own — "no entiendo ese botón" — in the language
// every other message on this surface is written in. It says what happened and
// what it cost, which is nothing.
const UnknownButton = "That button is not one this newsroom wrote, so nothing was done. " +
	"The buttons under a message are the only ones it understands; /help lists the commands."

// ExpiredButton is what a press on a question whose time ran out earns.
const ExpiredButton = "That question is no longer open: the conversation timed out and its buttons were " +
	"taken away. Send /start to ask again."

// ErrForeignPress is the refusal for a press from a person who did not open the
// conversation it answers.
var ErrForeignPress = errors.New("the press is from another person")

// WrongPersonButton is what a press from somebody else earns.
//
// A group where two people can both see the keyboard is the case this exists
// for. Answering one person's press with another person's question would be a
// conversation the two of them are not having.
const WrongPersonButton = "That question belongs to somebody else in this chat. Send /start to ask your own."

// FlowTimeout is what the chat says when a conversation timed out (issue #254,
// requirement 7).
//
// It names what was lost and what to do next, because an operator who comes back
// to a dead keyboard needs to know whether the run started.
func FlowTimeout(f *flow.Flow) string {
	var b strings.Builder
	b.WriteString("⌛ The keyboard-driven run was cancelled: no answer arrived within ")
	fmt.Fprintf(&b, "%s.", flowTimeoutOf(f))
	if f.Profile != "" || f.Recipe != "" {
		fmt.Fprintf(&b, "\n\nIt had got as far as profile <code>%s</code>", escapeHTML(f.Profile))
		if f.Recipe != "" {
			fmt.Fprintf(&b, " and recipe <code>%s</code>", escapeHTML(f.Recipe))
		}
		b.WriteString(". Nothing was started.")
	} else {
		b.WriteString("\n\nNo run was started.")
	}
	b.WriteString("\n\nSend /start to ask again.")
	return b.String()
}

// flowTimeoutOf names the timeout a flow waited out, for its own message.
func flowTimeoutOf(f *flow.Flow) string {
	waited := f.Expires.Sub(f.Created)
	if waited <= 0 {
		return "the configured time"
	}
	minutes := int(waited.Minutes())
	if minutes < 1 {
		return "under a minute"
	}
	if minutes == 1 {
		return "one minute"
	}
	return fmt.Sprintf("%d minutes", minutes)
}

// ---------------------------------------------------------------------------
// Starting a conversation
// ---------------------------------------------------------------------------

// beginFlow answers /start and /run with the first question.
//
// The conversation is registered before the first message is sent, because a
// message with buttons under it that the newsroom cannot answer is worse than
// no message: the operator presses the first button and nothing happens.
func (c *Chat) beginFlow(ctx context.Context, t thread, b Binding, userID string) error {
	f, menu, err := c.flows.Begin(t.chatID, userID, &flowNewsroom{c: c, b: b, ctx: ctx})
	if err != nil {
		// The refusal is a refusal of the whole conversation, not of one
		// question: a newsroom with no profiles cannot ask the first question,
		// and one that cannot list recipes will not be able to ask the second.
		return t.refuse(ctx, fmt.Sprintf("⛔ The keyboard-driven run cannot start: %s", escapeHTML(err.Error())))
	}
	text, buttons := renderMenu(f.ID, menu)
	if _, err := c.bot.SendMenu(ctx, t.chatID, text, buttons, t.messageID); err != nil {
		// The conversation is dropped when the question could not be asked: a
		// flow whose first message never arrived can never be answered, and
		// keeping it would only make the registry fill up with questions nobody
		// can press.
		c.flows.Drop(f.ID)
		return err
	}
	c.log("telegram: keyboard-driven run started for chat %s (question %s)", t.chatID, menu.Step)
	t.note(audit.OutcomeStarted, "", "keyboard-driven run: %s", menu.Step)
	return nil
}

// ---------------------------------------------------------------------------
// Answering a press
// ---------------------------------------------------------------------------

// isFlowPress reports whether a callback belongs to a keyboard-driven run.
//
// The prefix is what tells the two kinds of button apart. The buttons #250 put
// on a finished run carry a token signed with the bot credential; the buttons a
// conversation carries are "nr:<id>:<code>" and are proved by the registry that
// minted the id. One check on the prefix keeps the two from being decoded as
// each other.
func isFlowPress(data string) bool {
	return strings.HasPrefix(strings.TrimSpace(data), flow.Prefix+":")
}

// answerFlowPress answers one press on a keyboard-driven run.
//
// # Why the question is edited rather than answered with a new message
//
// A conversation that sends a message per question is a wall of six messages on
// a phone, and the keyboard that belongs to the last question sits under the
// first. Editing the bot's own question message keeps one keyboard on screen,
// which is also the rule requirement 3 sets for the progress message.
//
// The message being edited is the one the button is on, and the only messages
// carrying these buttons are messages this newsroom sent. The operator's own
// message is never edited.
func (c *Chat) answerFlowPress(ctx context.Context, cb *notify.CallbackQuery, ev *audit.Event) error {
	press, err := flow.Parse(cb.Data)
	if err != nil {
		return c.answerFlowMistake(ctx, cb, ev, err)
	}
	f, ok := c.flows.Get(press.ID)
	if !ok {
		return c.answerFlowMistake(ctx, cb, ev, flow.ErrNoFlow)
	}
	// The conversation belongs to the person who started it. The check is on
	// the recorded user and not on the binding, because a chat bound to one
	// profile can be shared by people the table has no row for.
	if f.UserID != "" && f.UserID != cb.UserID {
		return c.answerFlowMistake(ctx, cb, ev, ErrForeignPress)
	}
	binding, ok := c.table.Resolve(cb.ChatID, cb.UserID)
	if !ok {
		return c.answerFlowMistake(ctx, cb, ev, ErrUnboundChat)
	}

	// From here the press is one this newsroom understands and acted on, so the
	// record says "answered" whatever the next step turns out to be: a refusal
	// from here on overwrites it. (issue #253's outcome set is closed.)
	ev.Outcome = audit.OutcomeAnswered
	menu, result, err := f.Answer(press, &flowNewsroom{c: c, b: binding, ctx: ctx})
	if err != nil {
		if operatorMistake(err) {
			return c.answerFlowMistake(ctx, cb, ev, err)
		}
		return c.answerFlowStuck(ctx, cb, ev, err)
	}

	switch result {
	case flow.ResultAsked:
		return c.answerFlowAsked(ctx, cb, ev, f.ID, menu)
	case flow.ResultCancelled:
		c.flows.Drop(f.ID)
		ev.Detail = "keyboard-driven run cancelled"
		return c.editFlow(ctx, cb, "🚫 Cancelled. Nothing was started. Send /start to ask again.", nil)
	case flow.ResultStarted:
		return c.answerFlowStarted(ctx, cb, ev, binding, f)
	default:
		return c.answerFlowStuck(ctx, cb, ev, errors.New("the press did nothing"))
	}
}

// answerFlowAsked shows the next question in the same message.
func (c *Chat) answerFlowAsked(ctx context.Context, cb *notify.CallbackQuery, ev *audit.Event, id string, menu flow.Menu) error {
	ev.Detail = "keyboard-driven run: " + menu.Step.String()
	text, buttons := renderMenu(id, menu)
	if err := c.editFlow(ctx, cb, text, buttons); err != nil {
		return err
	}
	return c.bot.AnswerCallbackQuery(ctx, cb.QueryID, toast(menu.Question))
}

// answerFlowStarted starts the assembled run and watches it in place.
//
// The flow is taken rather than read: a double tap on "Yes, start it" must not
// start two runs, and the registry drops the conversation at the moment the run
// begins rather than at the moment the run finishes.
func (c *Chat) answerFlowStarted(ctx context.Context, cb *notify.CallbackQuery, ev *audit.Event, b Binding, f *flow.Flow) error {
	run, ok := c.flows.Take(f.ID)
	if !ok {
		return c.answerFlowMistake(ctx, cb, ev, flow.ErrNoFlow)
	}
	intent := app.NewRunIntent{
		Topic:       "",
		Profile:     run.Profile,
		Format:      run.Format,
		Language:    b.Language,
		Recipe:      run.Recipe,
		MaterialRef: materialRefFor(run),
	}
	id, err := c.svc.StartNewRun(ctx, intent)
	if err != nil {
		// The conversation is gone, so the operator is told the run did not
		// start and what to do: leaving the keyboard on screen would invite
		// another press that confirms a run the newsroom refused.
		ev.Detail = err.Error()
		return c.editFlow(ctx, cb, fmt.Sprintf("⛔ The run was not started: %s\n\nSend /start to ask again.",
			escapeHTML(err.Error())), nil)
	}
	ev.RunID = id
	ev.Detail = "keyboard-driven run started"
	c.log("telegram: keyboard-driven run %s started for chat %s", id, cb.ChatID)
	if err := c.bot.AnswerCallbackQuery(ctx, cb.QueryID, toast("Starting the run")); err != nil {
		return err
	}
	detail, derr := c.svc.RunDetail(ctx, id)
	if derr != nil {
		return c.editFlow(ctx, cb, fmt.Sprintf("🚦 Run <code>%s</code> started, but its state could not be read yet.",
			escapeHTML(id)), nil)
	}
	return c.followRun(ctx, thread{c: c, chatID: cb.ChatID, ev: ev, messageID: cb.MessageID}, id, detail, cb.MessageID)
}

// answerFlowMistake answers a press the newsroom cannot act on and records it.
//
// Requirement 8 is explicit that a malformed callback is answered rather than
// swallowed, and #253 is explicit that the answer is recorded. Both happen
// here, once, for every kind of press this surface declines.
func (c *Chat) answerFlowMistake(ctx context.Context, cb *notify.CallbackQuery, ev *audit.Event, err error) error {
	ev.Outcome = audit.OutcomeRefused
	ev.Detail = err.Error()
	// The toast is short and the message carries the reason: a toast the
	// operator has already scrolled past is not where an explanation belongs.
	if aerr := c.bot.AnswerCallbackQuery(ctx, cb.QueryID, toast(flowMistake(err))); aerr != nil {
		return aerr
	}
	c.log("telegram: press on a keyboard-driven run refused from chat %s: %v", cb.ChatID, err)
	return thread{c: c, chatID: cb.ChatID, messageID: cb.MessageID, ev: ev}.refuse(ctx, flowMistake(err))
}

// answerFlowStuck answers a press this newsroom understood and could not act on.
//
// # Why this is not the same message as a mistake
//
// "That button could not be used" tells an operator their press was wrong. When
// the press was fine and the *newsroom* could not ask the next question — a
// recipe that needs a value no keyboard can carry, an archive that will not open
// — blaming the button sends them to press a different button forever. The
// conversation is rolled back to the question it was for, so what they are told
// is that the answer landed and the next question could not be asked.
func (c *Chat) answerFlowStuck(ctx context.Context, cb *notify.CallbackQuery, ev *audit.Event, err error) error {
	ev.Outcome = audit.OutcomeRefused
	ev.Detail = err.Error()
	message := flowStuck(err)
	if aerr := c.bot.AnswerCallbackQuery(ctx, cb.QueryID, toast(message)); aerr != nil {
		return aerr
	}
	c.log("telegram: the keyboard-driven run for chat %s could not ask its next question: %v", cb.ChatID, err)
	return thread{c: c, chatID: cb.ChatID, messageID: cb.MessageID, ev: ev}.refuse(ctx, message)
}

// operatorMistake reports whether a refusal is the operator's to correct: a
// prefix that is not ours, a malformed payload, an id the registry does not
// hold, a press from somebody else, or a code no button of the question sends.
//
// A malformed payload is parsed before this is ever consulted, so it is not
// listed here: an error this function cannot be handed is a branch that reads as
// if it mattered and does not.
//
// Everything else a refusal can be is a failure to ask the next question, and
// the two deserve different messages for the reason answerFlowStuck gives.
func operatorMistake(err error) bool {
	switch {
	case errors.Is(err, flow.ErrNoFlow),
		errors.Is(err, flow.ErrWrongPrefix),
		errors.Is(err, flow.ErrBadShape),
		errors.Is(err, flow.ErrUnknownCode),
		errors.Is(err, ErrForeignPress),
		errors.Is(err, ErrUnboundChat):
		return true
	default:
		return false
	}
}

// flowStuck is what the operator is told when their answer landed and the next
// question could not be asked.
func flowStuck(err error) string {
	return fmt.Sprintf("⛔ Your answer was understood, but the newsroom could not ask the next question: %s\n\n"+
		"The keyboard above is still the question it was for: press it again, or Cancel.",
		escapeHTML(err.Error()))
}

// flowMistake is what the operator is told for a press that could not be used.
//
// The three cases the acceptance criteria name — a wrong prefix, an id the
// registry does not hold, a code no button of this question sends — are three
// different things to be told, and one message for all three would tell an
// operator with a stale keyboard that their payload was malformed.
func flowMistake(err error) string {
	switch {
	case errors.Is(err, flow.ErrNoFlow):
		return ExpiredButton
	case errors.Is(err, ErrForeignPress):
		return WrongPersonButton
	case errors.Is(err, flow.ErrWrongPrefix), errors.Is(err, flow.ErrBadShape):
		return UnknownButton
	case errors.Is(err, flow.ErrUnknownCode):
		return UnknownButton
	case errors.Is(err, ErrUnboundChat):
		return UnboundChat()
	default:
		return fmt.Sprintf("⛔ That button could not be used: %s", escapeHTML(err.Error()))
	}
}

// editFlow replaces the bot's own message in place.
func (c *Chat) editFlow(ctx context.Context, cb *notify.CallbackQuery, text string, buttons []notify.Button) error {
	return c.bot.EditMessage(ctx, notify.Edit{
		ChatID:    cb.ChatID,
		MessageID: cb.MessageID,
		Body:      notify.Message{Text: text, ParseMode: notify.ParseModeHTML, Buttons: buttons},
	})
}

// toast bounds a callback answer to what the Bot API accepts.
//
// answerCallbackQuery's text is "0-200 characters", and a toast that is refused
// is a button that spins: the operator sees nothing happen even though the
// newsroom did the thing.
func toast(text string) string {
	runes := []rune(text)
	if len(runes) <= flow.MaxToastRunes {
		return text
	}
	return string(runes[:flow.MaxToastRunes-1]) + "…"
}

// ---------------------------------------------------------------------------
// Rendering a question
// ---------------------------------------------------------------------------

// renderMenu builds the message and the buttons for one question.
//
// The buttons carry "nr:<id>:<code>" and nothing else: a profile spec is thirty
// characters and a recipe id can be longer, and callback data is capped at 64
// bytes. What a code means is resolved against the buttons the flow last put on
// screen, which is also what makes a stale index safe — it means the option the
// operator actually saw.
//
// A button whose payload cannot be built is dropped rather than sent truncated:
// a payload cut at 64 bytes parses as a shorter, different code, and a button
// that starts a run nobody confirmed is worse than a menu that lost an entry.
func renderMenu(id string, m flow.Menu) (string, []notify.Button) {
	var b strings.Builder
	fmt.Fprintf(&b, "<b>%s</b>\n", escapeHTML(m.Question))
	if m.Note != "" {
		fmt.Fprintf(&b, "<i>%s</i>\n", escapeHTML(m.Note))
	}
	if len(m.Choices) > 0 {
		b.WriteString("\n")
		for i, ch := range m.Choices {
			fmt.Fprintf(&b, "%d. %s\n", i+1, escapeHTML(ch.Label))
		}
	}
	buttons := make([]notify.Button, 0, len(m.Choices))
	for _, ch := range m.Choices {
		data, err := flow.Data(id, ch.Code)
		if err != nil {
			continue
		}
		buttons = append(buttons, notify.Button{Label: ch.Label, Token: data})
	}
	return clampReply(b.String()), buttons
}

// ---------------------------------------------------------------------------
// Watching the run
// ---------------------------------------------------------------------------

// followRun watches one run and edits one message as it moves, ending with the
// run's buttons (issue #254, requirement 3).
//
// It is the loop /follow already runs, with two things added: the message it
// edits is the message the keyboard was already on, so the conversation stays
// one message from first question to review, and the message carries buttons
// from the first render, so "cancel" is a press rather than a command somebody
// has to type while the run is still going.
func (c *Chat) followRun(ctx context.Context, t thread, id string, detail app.RunDetail, messageID int) error {
	line, buttons := c.runMessage(detail)
	if messageID == 0 {
		sent, err := c.bot.SendMenu(ctx, t.chatID, line, buttons, t.messageID)
		if err != nil {
			return err
		}
		parsed, cerr := strconv.Atoi(sent)
		if cerr != nil || parsed == 0 {
			return errors.New("the progress message has no id to edit")
		}
		messageID = parsed
	}

	done := c.svc.Done()
	ticker := time.NewTicker(c.followEvery)
	defer ticker.Stop()
	// The first read always edits: the message on screen is the confirm
	// question, and leaving it there would leave a "Yes, start it" button under a
	// run that has already started.
	last := ""
	for {
		ended := false
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			// The cycle ended. Read once more so the message the operator is
			// left with is the finished run and not the last stage seen, and
			// then stop following. The newsroom's own signal ends this rather
			// than a status the surface recognises: a run can end in a state
			// this list does not call terminal.
			done = nil
			ended = true
		case <-ticker.C:
		}
		d, err := c.svc.RunDetail(ctx, id)
		if err != nil {
			return err
		}
		line, buttons := c.runMessage(d)
		if line != last {
			last = line
			if err := c.bot.EditMessage(ctx, notify.Edit{
				ChatID:    t.chatID,
				MessageID: messageID,
				Body:      notify.Message{Text: line, ParseMode: notify.ParseModeHTML, Buttons: buttons},
			}); err != nil {
				return err
			}
		}
		// A run that finished before the conversation confirmed it is still
		// followed once, so the message the operator is left with carries the
		// review buttons: a finished run is the one they most need to decide on.
		if ended || terminalStatus(d.Status) {
			return nil
		}
	}
}

// runMessage is the progress line and the buttons a watched run's message
// carries.
func (c *Chat) runMessage(d app.RunDetail) (string, []notify.Button) {
	return Progress(d), c.runButtons(d)
}

// runButtons signs the buttons the watched run's message carries.
//
// The signing needs the bot credential, which lives in the notification path, so
// the buttons come from there rather than being minted here. The facts are the
// two the button set is a function of: the run's id and how it ended.
func (c *Chat) runButtons(d app.RunDetail) []notify.Button {
	buttons := c.bot.Buttons(notify.RunFacts{RunID: d.ID, Status: d.Status})
	if d.Status != notify.StatusSucceeded {
		// The review buttons are for a run that finished its work. A failed run
		// gets the retry buttons the notification path signs, and an unfinished
		// one gets cancel: a decision about a run that has nothing to decide is a
		// button that refuses.
		return buttons
	}
	return append(buttons, c.threadReviewButtons(d.ID)...)
}

// threadReviewButtons are the review buttons of a finished run.
//
// The paging buttons depend on how many pages the thread has, which is only
// known by reading it, and a run that produced no thread is not an error: the
// decisions and the two reads still apply, and the newsroom refuses the source
// button on a run that has no source selection.
func (c *Chat) threadReviewButtons(id string) []notify.Button {
	thread, err := c.svc.RunArtifact(id, "thread")
	if err != nil {
		return reviewButtons(id, 0, 0)
	}
	_, _, pages := pageWindow(string(thread.Data), 1)
	buttons := reviewButtons(id, pages, 1)
	if len(buttons) == 0 {
		// The run is real and finished; only its id is too long to name on a
		// button. Saying so beats a message that looks like it has no buttons.
		c.log("telegram: run %s is too long to name on a review button, so the finished run carries none", id)
	}
	return buttons
}

// ---------------------------------------------------------------------------
// Answering the machine's questions
// ---------------------------------------------------------------------------

// flowNewsroom is the flow.Options implementation the chat drives a
// conversation with.
//
// It answers each question from the newsroom the chat already talks to, so the
// menus can only ever offer what a run started from the browser could ask for:
// the profiles the table binds to this chat, the recipes that author layer wrote,
// the formats the orchestrator has, and the days the imported archive actually
// holds material for.
type flowNewsroom struct {
	c *Chat
	b Binding
	// ctx is the update being answered. The machine takes no context — it is
	// pure state and stays testable without one — and the questions that read
	// the archive need one, so the one belonging to the update being answered
	// travels with the implementation rather than through the machine.
	ctx context.Context
}

// For answers one question.
func (o *flowNewsroom) For(step flow.Step, f *flow.Flow) (flow.Answers, error) {
	switch step {
	case flow.StepProfile:
		return o.profiles()
	case flow.StepRecipe:
		return o.recipes(f.Profile)
	case flow.StepFormat:
		if err := o.checkRecipe(f); err != nil {
			return flow.Answers{}, err
		}
		return o.formats(f), nil
	case flow.StepSource:
		return o.sources(f)
	case flow.StepDay:
		return o.days(f)
	case flow.StepConfirm:
		return flow.Answers{Note: confirmNote(f)}, nil
	default:
		return flow.Answers{}, fmt.Errorf("telegram: the flow asks %s, which is not a question this surface asks", step)
	}
}

// profiles lists the profiles this chat may run under.
//
// # Why the menu is usually one button
//
// The table binds a chat to a profile and a chat runs under that profile and no
// other, so the honest answer to "which profile?" for most chats is the one the
// row names. The menu still exists because the answer is not always one: a chat
// bound to two rows serves two people under two profiles, and a keyboard that
// names them is worth more than a keyboard that assumes.
//
// A profile the newsroom can no longer load is not offered. The table is a list
// an operator edits by hand and a profile directory moves underneath it.
func (o *flowNewsroom) profiles() (flow.Answers, error) {
	allowed := map[string]bool{}
	for _, row := range o.c.table.Rows() {
		if row.ChatID == o.b.ChatID {
			allowed[row.Profile] = true
		}
	}
	options, err := o.c.svc.Profiles()
	if err != nil {
		return flow.Answers{}, err
	}
	answers := flow.Answers{}
	for _, p := range options {
		if !allowed[p.Spec] {
			continue
		}
		label := p.Spec
		if p.Detail != "" {
			label = p.Spec + " — " + p.Detail
		}
		answers.Options = append(answers.Options, flow.Option{Label: label, Value: p.Spec})
	}
	if len(answers.Options) == 0 {
		return flow.Answers{}, fmt.Errorf("no profile this chat may run under can be loaded (%s)", o.b.Profile)
	}
	return answers, nil
}

// checkRecipe refuses a recipe this keyboard cannot fill, at the question that
// chose it.
//
// A keyboard-driven run supplies no input values: it asks which recipe, and
// everything else comes from the recipe, the format answer and the day answer.
// A recipe that requires a value of some other kind — a topic typed by hand, a
// URL pasted in — cannot be started from a keyboard, and finding that out at the
// confirm question would have the operator answer four questions to be told the
// one thing that was wrong all along.
//
// The refusal names the command that can run it, because "this recipe needs
// prose" is a fact about the recipe and the operator is entitled to know what to
// type instead.
//
// # Why the material input does not count
//
// A recipe input of type material is the one input a keyboard *can* answer: the
// day and source questions are what fill it (#248). Counting it as a demand for
// prose would refuse exactly the recipes the corpus path exists for.
func (o *flowNewsroom) checkRecipe(f *flow.Flow) error {
	detail, err := o.c.svc.Recipe(f.Recipe, f.Profile)
	if err != nil {
		return err
	}
	for _, in := range detail.Inputs {
		if !in.Required || in.Default != "" || in.Type == recipes.InputTypeMaterial {
			continue
		}
		return fmt.Errorf(
			"recipe %q needs a value for %q, and a keyboard has nowhere to type one: run /recipe %s %s=…",
			detail.ID, in.Name, detail.ID, in.Name)
	}
	return nil
}

// recipes lists the recipes the chosen profile can run.
func (o *flowNewsroom) recipes(profile string) (flow.Answers, error) {
	options, err := o.c.svc.Recipes(profile)
	if err != nil {
		return flow.Answers{}, err
	}
	answers := flow.Answers{Note: "A recipe is what carries the topic: a run asked for with buttons has none of its own."}
	for _, r := range options {
		label := r.ID
		if r.Title != "" {
			label = r.Title
		}
		answers.Options = append(answers.Options, flow.Option{Label: label, Value: r.ID})
	}
	return answers, nil
}

// formats lists the output shapes the orchestrator has, marking the one the
// binding already chose.
func (o *flowNewsroom) formats(f *flow.Flow) flow.Answers {
	answers := flow.Answers{}
	for _, format := range []string{orchestrator.FormatArticle, orchestrator.FormatThread, orchestrator.FormatHybrid} {
		label := format
		if format == o.b.DefaultFormat {
			label = format + " (this chat's default)"
		}
		answers.Options = append(answers.Options, flow.Option{Label: label, Value: format})
	}
	if f.Recipe != "" {
		answers.Note = "A recipe may preset the format; the choice here wins."
	}
	return answers
}

// sources lists where the material comes from, and says which of the two this
// newsroom can actually do.
func (o *flowNewsroom) sources(_ *flow.Flow) (flow.Answers, error) {
	options := flow.SourceOptions()
	answers := flow.Answers{Options: options}
	if o.c.material == nil {
		// The corpus button is dropped rather than offered and refused: an
		// operator who presses it and is told the archive is unconfigured has
		// been given a keyboard that lies.
		answers.Options = options[:1]
		answers.Note = "This newsroom has no imported archive (archive.db_path), so the run searches live."
		return answers, nil
	}
	answers.Note = "Live search reads the web now; the imported corpus reads what newsroom import already collected."
	return answers, nil
}

// days lists the days the imported archive holds material for, plus today.
//
// A day with no material is not offered, because a button for it would start a
// run that finds nothing and says so an hour later. Today is always offered: it
// is the day an operator means when they do not think about the day.
func (o *flowNewsroom) days(f *flow.Flow) (flow.Answers, error) {
	answers := flow.Answers{}
	if f.Source != flow.SourceCorpus || o.c.material == nil {
		// A live run reads no day, so the question has nothing to ask. Skipping
		// is how the machine learns that: an empty menu would be a refusal.
		answers.Skip = true
		return answers, nil
	}
	listed, err := o.c.material.ImportedDays(o.ctx, app.DefaultImportedDays)
	if err != nil {
		return flow.Answers{}, err
	}
	today := time.Now().UTC().Format("2006-01-02")
	hasToday := false
	for _, d := range listed {
		day := d.Date.UTC().Format("2006-01-02")
		label := fmt.Sprintf("%s (%d)", day, d.Count)
		if day == today {
			// Today is the day an operator means when they do not think about the
			// day, so it is named that rather than by its date.
			label = "Today (" + fmt.Sprint(d.Count) + ")"
			hasToday = true
		}
		answers.Options = append(answers.Options, flow.Option{Label: label, Value: day})
	}
	if len(listed) == 0 {
		return flow.Answers{}, errors.New("the imported archive holds no dated material yet; run newsroom import first")
	}
	if !hasToday {
		// An archive with nothing from today still has a today to ask about: the
		// run reads no material for it and says so, which is a better answer than
		// a menu that cannot express "now".
		answers.Options = append([]flow.Option{{Label: "Today", Value: ""}}, answers.Options...)
	}
	answers.Note = fmt.Sprintf("%d day(s) with imported material, newest first.", len(listed))
	return answers, nil
}

// confirmNote is the one line the confirm question shows about the assembled run.
func confirmNote(f *flow.Flow) string {
	parts := []string{}
	for _, part := range []string{f.Profile, f.Recipe, f.Format} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	day := f.Day
	if day == "" {
		day = "today"
	}
	if f.Source == flow.SourceCorpus {
		parts = append(parts, day, "imported corpus")
	} else {
		parts = append(parts, "live search")
	}
	return strings.Join(parts, " · ")
}

// materialRefFor renders the flow's answers as the material reference the run
// reads its sources from.
//
// An empty reference means "discover the material", which is what a live run
// asks for. A day the flow never asked for leaves the reference unbounded, and
// the archive's own default limit bounds how much one run takes.
func materialRefFor(f *flow.Flow) string {
	if f.Source != flow.SourceCorpus {
		return ""
	}
	sel := sourceimport.MaterialSelection{Limit: sourceimport.DefaultMaterialLimit}
	if f.Day != "" {
		day, err := time.Parse("2006-01-02", f.Day)
		if err != nil {
			// A day the machine recorded is a day it rendered, so this cannot
			// happen; rendering the failure instead of guessing keeps a bug
			// here from turning into a run over the whole corpus.
			return ""
		}
		sel.From = day
		sel.To = day
	}
	return sel.Ref()
}
