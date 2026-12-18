package telegram

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/audit"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
)

// ApprovalNote is what the newsroom records on an approval made from a chat.
//
// The note is the operator's own words wherever they had any, and this is where
// they did not: a receipt that says "approved" without saying from where would
// make a chat approval and a browser approval indistinguishable in the record.
const ApprovalNote = "approved from the Telegram chat"

// RejectionNote is what the newsroom records on a rejection made from a chat.
const RejectionNote = "rejected from the Telegram chat"

// decide answers /approve and /reject.
func (c *Chat) decide(ctx context.Context, t thread, b Binding, id string, approve bool) error {
	if c.pub == nil {
		return t.refuse(ctx, noPublisher(approve))
	}
	resolved, err := c.resolveRun(ctx, b, id)
	if err != nil {
		return t.refuse(ctx, escapeHTML(err.Error()))
	}
	// The run the decision is about, recorded before the decision is made: an
	// approval that then fails is the record an operator most needs, and it is
	// the one that would have no run id.
	t.note("", resolved, "")
	note := ApprovalNote
	if !approve {
		note = RejectionNote
	}
	if err := decidePublication(ctx, c.pub, resolved, approve, note); err != nil {
		return t.refuse(ctx, fmt.Sprintf("⛔ Run <code>%s</code> was not %s: %s",
			escapeHTML(resolved), verb(approve), escapeHTML(err.Error())))
	}
	c.log("telegram: run %s %s from %s", resolved, verb(approve), b.Describe())
	return c.confirmDecision(ctx, t, resolved, approve)
}

// decidePublication is the one call the two decisions share.
func decidePublication(ctx context.Context, pub Publisher, id string, approve bool, note string) error {
	if approve {
		return pub.ApprovePublication(ctx, id, note)
	}
	return pub.RejectPublication(ctx, id, note)
}

// verb names the decision for a message.
func verb(approve bool) string {
	if approve {
		return "approved"
	}
	return "rejected"
}

// noPublisher explains what is missing when no review surface is configured.
func noPublisher(approve bool) string {
	if approve {
		return "This newsroom has no publication surface configured, so a run cannot be approved from here. " +
			"The newsroom does not publish either way: approving marks a run approved for another service to publish."
	}
	return "This newsroom has no publication surface configured, so there is no approval to withdraw."
}

// confirmDecision reads the run back after a decision.
//
// Reading it back is the point: an operator who pressed /approve wants to know
// the run is now ready, and an approval that leaves the run not ready is the
// kind of thing that is only visible if somebody looks.
func (c *Chat) confirmDecision(ctx context.Context, t thread, id string, approve bool) error {
	detail, err := c.svc.RunDetail(ctx, id)
	if err != nil {
		return t.reply(ctx, fmt.Sprintf("%s Run <code>%s</code>, but its state could not be read back: %s",
			decisionMark(approve), escapeHTML(id), escapeHTML(err.Error())))
	}
	state := RunState{Detail: detail}
	if v, err := c.svc.Review(id); err == nil {
		state.Verdict = &v
	} else {
		state.VerdictError = err.Error()
	}
	prefix := fmt.Sprintf("%s Run %s.\n\n", decisionMark(approve), escapeHTML(id))
	if approve {
		prefix += "The newsroom does not publish. Approving hands the run to the service that does.\n\n"
	}
	return t.reply(ctx, prefix+RunStatus(state))
}

// decisionMark is the character a decision's reply starts with.
func decisionMark(approve bool) string {
	if approve {
		return "✅"
	}
	return "🚫"
}

// retry answers /retry.
func (c *Chat) retry(ctx context.Context, t thread, b Binding, req Request) error {
	resolved, err := c.resolveRun(ctx, b, req.RunID)
	if err != nil {
		return t.refuse(ctx, escapeHTML(err.Error()))
	}
	t.note("", resolved, "")
	if err := c.svc.RetryStage(ctx, resolved, req.Stage); err != nil {
		return t.refuse(ctx, fmt.Sprintf("⛔ %s was not re-run for <code>%s</code>: %s",
			escapeHTML(req.Stage), escapeHTML(resolved), escapeHTML(err.Error())))
	}
	// The retry is recorded as started here rather than by the answer that
	// follows, because a retry is the one command that costs the newsroom
	// something: work has begun whether or not its state can still be read, and
	// the record has to say the same thing from either end of the action.
	t.note(audit.OutcomeStarted, "", "")
	c.log("telegram: re-running %s of run %s from %s", req.Stage, resolved, b.Describe())
	detail, derr := c.svc.RunDetail(ctx, resolved)
	if derr != nil {
		return t.reply(ctx, fmt.Sprintf("🔁 Re-running %s for <code>%s</code>.",
			escapeHTML(req.Stage), escapeHTML(resolved)))
	}
	return c.showState(ctx, t, resolved, detail, false)
}

// cancel answers /cancel.
//
// It refuses when nothing is in flight rather than cancelling the newest run:
// a cancel that stops something the operator did not mean to stop is worse than
// a cancel that does nothing.
func (c *Chat) cancel(ctx context.Context, t thread, b Binding, id string) error {
	inFlight := c.svc.InFlight()
	if inFlight == "" {
		return t.refuse(ctx, "No run is in flight, so there is nothing to cancel.")
	}
	// The run that was cancelled is the one in flight, whether or not the command
	// named it: an explicit id that does not match is refused below.
	t.note("", inFlight, "")
	if trimmed := strings.TrimSpace(id); trimmed != "" {
		resolved, err := expandRun(ctx, c.svc, b, trimmed)
		if err != nil {
			return t.refuse(ctx, escapeHTML(err.Error()))
		}
		if resolved != inFlight {
			return t.refuse(ctx, fmt.Sprintf("Run <code>%s</code> is not the one in flight (<code>%s</code>), "+
				"so nothing was cancelled.", escapeHTML(resolved), escapeHTML(inFlight)))
		}
	}
	c.svc.Cancel()
	c.log("telegram: cancelled run %s from %s", inFlight, b.Describe())
	return t.reply(ctx, fmt.Sprintf("🛑 Cancelling run <code>%s</code>. It stays resumable.",
		escapeHTML(inFlight)))
}

// ---------------------------------------------------------------------------
// Button presses
// ---------------------------------------------------------------------------

// handlePress answers a button press.
//
// # Why the chat surface answers presses at all
//
// Telegram delivers each update to exactly one place. A newsroom that listens
// for updates by polling is the place, so the buttons #250 put on a finished
// run's message arrive here and must be acted on here — a press that is
// acknowledged and ignored reads as a broken button.
//
// The rule #250 set still holds: the press carries a signed token and not an
// action, so nothing that reads an update can act on a token this newsroom did
// not write, and the action set is closed.
//
// Every exit writes the record (issue #253), including the refusals: a press
// this newsroom would not act on is exactly the press an operator asks about
// afterwards.
func (c *Chat) handlePress(ctx context.Context, cb *notify.CallbackQuery, ev *audit.Event) error {
	if !c.servesChat(cb.ChatID) {
		// The press is still answered: a button left spinning tells the operator
		// nothing about why nothing happened, whatever the newsroom decided.
		ev.Outcome = audit.OutcomeRefused
		if aerr := c.bot.AnswerCallbackQuery(ctx, cb.QueryID, c.bot.Answer(notify.Callback{}, ErrUnboundChat)); aerr != nil {
			return aerr
		}
		return thread{c: c, chatID: cb.ChatID, messageID: cb.MessageID, ev: ev}.reply(ctx, UnboundChat())
	}
	// The allowlist check comes first, and it covers the keyboard-driven run's
	// buttons as much as it covers #250's: a conversation opened in a chat this
	// newsroom serves may only be answered from that chat. (issue #254, requirement 9)
	if isFlowPress(cb.Data) {
		return c.answerFlowPress(ctx, cb, ev)
	}
	// The chat's own review buttons come next. They are a second router over the
	// same chat, and the rule that keeps the two honest is the one the reference
	// repository's chain follows: each claims only its own prefix.
	if isReviewPress(cb.Data) {
		return c.answerReviewPress(ctx, cb, ev)
	}
	verified, err := c.bot.VerifyCallback(cb.Data)
	if err != nil {
		// The press is still answered: an unanswered button spins on the
		// operator's phone whatever the newsroom decided. The record of the
		// refusal is left to remember, which records any error out of the
		// dispatcher as refused; saying it twice here would be two rules for one
		// fact.
		_ = c.bot.AnswerCallbackQuery(ctx, cb.QueryID, c.bot.Answer(notify.Callback{}, err))
		return err
	}
	// The run the press was about is known only now: the token is what carries
	// it, and a press whose token this newsroom did not write names no run.
	ev.RunID = verified.RunID
	err = c.act(ctx, verified)
	answer := c.bot.Answer(verified, err)
	if aerr := c.bot.AnswerCallbackQuery(ctx, cb.QueryID, answer); aerr != nil {
		return aerr
	}
	if err != nil {
		// The operator was told on their own phone, and the log says the same
		// thing where an operator who did not see the toast can still find it.
		// The record is written by remember, which turns this error into a
		// refused record carrying the run the press named.
		c.log("telegram: press on %s of run %s refused: %v", verified.Action, verified.RunID, err)
		return err
	}
	c.log("telegram: press on %s of run %s from chat %s", verified.Action, verified.RunID, cb.ChatID)
	// A retry is the one press that costs the newsroom something: it starts work
	// again. Every other button reads state or decides a run, and is answered.
	if verified.Action == notify.ActionRetry {
		ev.Outcome = audit.OutcomeStarted
	} else {
		ev.Outcome = audit.OutcomeAnswered
	}
	ev.Detail = string(verified.Action)
	return nil
}

// ErrUnboundChat is the refusal for a press in a chat the surface does not serve.
var ErrUnboundChat = errors.New("this chat is not bound to a profile")

// servesChat reports whether the surface answers this chat.
//
// A bound chat is served. So is the notification chat when it is a different
// chat from any bound one: the buttons on a finished run's message are #250's,
// and an operator who points notify.chat_id at a group and the bindings at a
// private chat has told the newsroom that group is theirs to act in.
func (c *Chat) servesChat(chatID string) bool {
	if c.table.ChatBound(chatID) {
		return true
	}
	notifyChat := c.bot.ChatID()
	return notifyChat != "" && chatID == notifyChat
}

// act performs one verified action and reports the refusal reason, if any.
//
// # Why the action set is written twice
//
// The review surface (internal/webapi) answers the same buttons over HTTP and
// this surface answers them over the Bot API. The two cannot share the switch:
// one turns an effect into a JSON body and the other into a toast, and the
// package that would hold the table — internal/notify — imports nothing from
// the application on purpose. So the table is written twice, and the rule that
// keeps the copies honest is that a press means the same thing on both
// surfaces: the same five actions do the same five things, and a button never
// becomes a path.
//
// The switch is over the closed action set and never over anything the press
// carried. A press supplies a run id and a stage; nothing else it contains can
// reach the newsroom.
func (c *Chat) act(ctx context.Context, cb notify.Callback) error {
	switch cb.Action {
	case notify.ActionOpenRun:
		detail, err := c.svc.RunDetail(ctx, cb.RunID)
		if err != nil {
			return err
		}
		c.log("telegram: read run %s from a button (%s)", detail.ID, detail.Status)
		return nil

	case notify.ActionReview:
		// The button reads the verdict; it does not approve anything. The
		// newsroom's rule is that reviewing is a read, and a button that
		// approved a run from a notification would be an approval nobody
		// looked at.
		_, err := c.svc.Review(cb.RunID)
		return err

	case notify.ActionArtifact:
		// The article is confirmed rather than quoted back: pasting a whole
		// article into a conversation is not reviewable, and the bytes are
		// already available to the service that publishes.
		art, err := c.svc.RunArtifact(cb.RunID, "article")
		if err != nil {
			return err
		}
		c.log("telegram: confirmed the article of run %s (%d bytes)", cb.RunID, art.Size)
		return nil

	case notify.ActionCancel:
		// Cancel signals the in-flight run. Nothing being in flight is not an
		// error: the button was honest about what it does and the run's state
		// is unchanged, which the answer says.
		c.svc.Cancel()
		return nil

	case notify.ActionRetry:
		return c.svc.RetryStage(ctx, cb.RunID, cb.Stage)

	default:
		return errors.New("unknown action")
	}
}
