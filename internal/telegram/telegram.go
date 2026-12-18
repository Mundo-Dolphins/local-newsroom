package telegram

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/audit"
	"github.com/Mundo-Dolphins/local-newsroom/internal/flow"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
)

// Service is the newsroom the chat surface drives.
//
// It is the same projection internal/webapi makes: the chat transport adds no
// pipeline logic, so a run started from a phone and a run started from the
// browser are the same run with the same gates.
type Service interface {
	// Profiles lists every profile the newsroom can run under.
	Profiles() ([]app.ProfileOption, error)
	// Recipes lists the recipes of one author layer.
	Recipes(profile string) ([]app.RecipeOption, error)
	// Recipe reads one recipe of one author layer.
	Recipe(id, profile string) (app.RecipeDetail, error)
	// ValidateRecipeInputs resolves a recipe's inputs without starting a run.
	ValidateRecipeInputs(id, profile string, values map[string]string) (app.RecipeValidation, error)

	// StartNewRun claims and starts a run, returning its ID.
	StartNewRun(ctx context.Context, intent app.NewRunIntent) (string, error)
	// ListRuns returns the workspace's runs, most recently updated first.
	ListRuns(ctx context.Context) ([]app.RunInfo, error)
	// RunDetail reads one run's full state.
	RunDetail(ctx context.Context, id string) (app.RunDetail, error)
	// RetryStage re-runs one stage and continues the run.
	RetryStage(ctx context.Context, id, stage string) error
	// ResumeRun sends an interrupted or failed run round again, under the
	// approvals it already holds.
	ResumeRun(ctx context.Context, id string) error
	// Cancel stops the run in flight.
	Cancel()
	// InFlight reports the run currently executing ("" when none).
	InFlight() string
	// Done is closed when the in-flight cycle reaches a terminal state.
	Done() <-chan struct{}

	// Review reads one run's readiness to be reviewed.
	Review(id string) (app.ReviewVerdict, error)
	// RunArtifact reads one artifact of one run.
	RunArtifact(id, kind string) (app.RunArtifact, error)
}

// Publisher is the review surface.
//
// The chat marks a run approved and withdraws approvals; it never publishes.
// That is the rule #250 set for the review surface and the chat surface obeys
// the same one: the credential that publishes lives in phins-news-bot, and a
// surface that reached it would be a second way to publish that nobody
// reviewed.
type Publisher interface {
	// ApprovePublication records the approval and starts the publication cycle.
	ApprovePublication(ctx context.Context, runID, note string) error
	// RejectPublication withdraws every approval the run holds.
	RejectPublication(ctx context.Context, runID, note string) error
}

// Bot is the notification path the chat answers on.
//
// It is a seam because the chat's behaviour is worth testing without a network:
// which chat got the answer, whether a followed run edited one message or sent
// ten, whether a press was answered at all. *notify.Notifier satisfies it, and
// the fact that the chat never touches the Bot API directly is what keeps the
// credential in one place.
type Bot interface {
	// SendText answers one chat and returns the message's ID.
	SendText(ctx context.Context, chatID, text string, replyTo int) (string, error)
	// SendMenu answers one chat with a question and the buttons that answer
	// it, and returns the message's ID so the message can be edited in place.
	SendMenu(ctx context.Context, chatID, text string, buttons []notify.Button, replyTo int) (string, error)
	// Buttons signs the buttons a run carries, for the message the run is
	// watched in. Signing needs the bot token, which only the notification
	// path holds.
	Buttons(facts notify.RunFacts) []notify.Button
	// EditMessage replaces a message the newsroom sent.
	EditMessage(ctx context.Context, e notify.Edit) error
	// AnswerCallbackQuery tells Telegram the press was received.
	AnswerCallbackQuery(ctx context.Context, queryID, text string) error
	// VerifyCallback decodes and checks one button token.
	VerifyCallback(token string) (notify.Callback, error)
	// Answer renders what the newsroom says back after a press.
	Answer(cb notify.Callback, err error) string
	// WebhookInfo reports where Telegram is delivering this bot's updates.
	WebhookInfo(ctx context.Context) (notify.Webhook, error)
	// ReceiveUpdates asks for the updates waiting for this bot.
	ReceiveUpdates(ctx context.Context, offset int64) ([]notify.Update, error)
	// ChatID is the notification chat, if one is configured.
	ChatID() string
}

// The notification path is the chat's Bot.
var _ Bot = (*notify.Notifier)(nil)

// Config builds the chat surface.
type Config struct {
	// Table is the chat → profile table. An empty table answers every chat with
	// the same refusal, which is the correct behaviour for a newsroom that has
	// not bound any chat yet.
	Table *Table
	// Service is the newsroom.
	Service Service
	// Publisher is the review surface (optional: without one, /approve and
	// /reject say what is missing instead of failing).
	Publisher Publisher
	// Bot is the notification path this surface shares.
	Bot Bot
	// Logf records what the surface did. Nil discards.
	Logf func(string, ...any)
	// Out receives the reply of a chat the operator has not bound, so a
	// dry-run style start still shows what the newsroom would have answered.
	// Nil sends it to the chat like any other reply.
	Out io.Writer
	// Recorder keeps the record of what this surface was asked (issue #253).
	// Nil records nothing, which is what a chat surface driven by a test wants:
	// the record is a feature of the running newsroom, not of the routing.
	Recorder Recorder
	// Material is the imported archive (issue #248), which the day menu of a
	// keyboard-driven run reads. Nil offers no days: a newsroom that never
	// imported anything says so rather than offering a day that would come back
	// empty.
	Material Material
	// FlowTimeout is how long a keyboard-driven run waits for its next answer.
	// Zero takes DefaultFlowTimeout.
	FlowTimeout time.Duration
}

// Material is the imported corpus a keyboard-driven run reads its day menu
// from (issue #248).
//
// It is one method rather than the archive's whole surface because the menu
// asks exactly one question: which days hold material worth a button? The
// application answers it, so the chat surface never opens a database.
type Material interface {
	// ImportedDays lists the days the imported corpus holds material for,
	// newest first.
	ImportedDays(ctx context.Context, limit int) ([]app.ImportedDay, error)
}

// Chat is the chat surface.
type Chat struct {
	table       *Table
	svc         Service
	pub         Publisher
	bot         Bot
	logf        func(string, ...any)
	out         io.Writer
	recorder    Recorder
	followEvery time.Duration
	// pollBackoff is how long to wait after a failed poll.
	pollBackoff time.Duration
	// material is the imported archive, or nil (issue #248).
	material Material
	// flows holds the keyboard-driven conversations waiting for an answer
	// (issue #254). It is in memory on purpose: a half-answered question is not
	// worth a file on disk.
	flows *flow.Registry
	// sweepEvery is how often expired flows are dropped and reported.
	sweepEvery time.Duration
}

// NewChat builds the chat surface.
func NewChat(cfg Config) (*Chat, error) {
	switch {
	case cfg.Service == nil:
		return nil, errors.New("telegram: the chat surface needs a newsroom to drive")
	case cfg.Bot == nil:
		return nil, errors.New("telegram: the chat surface needs a notification path to answer on")
	}
	// The sweep runs as often as the patience: sweeping less often than a
	// conversation is kept would leave an operator answering an expired keyboard,
	// and sweeping more often would read the registry for nothing.
	registry := newFlowRegistry(cfg.FlowTimeout)
	return &Chat{
		table:       cfg.Table,
		svc:         cfg.Service,
		pub:         cfg.Publisher,
		bot:         cfg.Bot,
		logf:        cfg.Logf,
		out:         cfg.Out,
		recorder:    cfg.Recorder,
		followEvery: DefaultFollowEvery,
		pollBackoff: DefaultPollBackoff,
		material:    cfg.Material,
		flows:       registry,
		sweepEvery:  registry.TTL(),
	}, nil
}

// newFlowRegistry builds the pending-conversation registry with the operator's
// timeout, or the default when none was configured.
func newFlowRegistry(timeout time.Duration) *flow.Registry {
	r := flow.NewRegistry()
	if timeout > 0 {
		r.WithTimeout(timeout)
	}
	return r
}

// DefaultFlowTimeout is how long a keyboard-driven run waits for its next
// answer before the newsroom gives up on it (issue #254, requirement 7).
//
// The same number serves as the sweep interval: a conversation cannot outlive
// the timeout that expires it, so checking more often than that would only
// find nothing, and checking less often would leave an expired question answerable
// for a while after it had been cancelled.
const DefaultFlowTimeout = 15 * time.Minute

// DefaultFollowEvery is how often a followed run is re-read.
//
// The reads are cheap (one manifest on disk) and the *edits* are the thing that
// is rate limited: the message is only rewritten when the state line changes,
// which happens at a stage boundary. A run on a Raspberry Pi takes minutes, so
// a read every few seconds costs nothing and makes a stage appear promptly.
const DefaultFollowEvery = 3 * time.Second

// Table exposes the chat's binding table.
func (c *Chat) Table() *Table { return c.table }

// Run polls the bot until the context ends.
//
// # Why it does not start while a webhook is registered
//
// Telegram delivers each update to exactly one place. A bot with a webhook
// registered — the review surface of #250, say — never sees a getUpdates call,
// and the newsroom would sit there answering nothing while looking healthy.
// One check at startup turns that silence into a refusal that names the
// webhook.
func (c *Chat) Run(ctx context.Context) error {
	if c.table.Len() == 0 {
		return errors.New("telegram: no chat is bound; add a telegram.bindings entry")
	}
	hook, err := c.bot.WebhookInfo(ctx)
	if err != nil {
		// The credential is the likeliest thing wrong here: the Bot API answers
		// 404 to a token it does not recognise, and an operator who has just
		// typed one needs to be told that rather than "checking failed".
		return fmt.Errorf("telegram: checking how the bot delivers (a rejected token answers here): %w", err)
	}
	if hook.URL != "" {
		return fmt.Errorf("telegram: the bot delivers to the webhook %s, so long polling would receive nothing; "+
			"remove the webhook to use the chat surface", hook.URL)
	}
	c.log("telegram: listening for %d bound chat(s)", c.table.Len())
	offset := int64(0)
	// The conversations nobody is answering are swept as the loop turns: a
	// long poll blocks, so the sweep hangs off the iteration that returns
	// rather than off a timer nobody would select on.
	nextSweep := time.Now().Add(c.sweepEvery)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		updates, err := c.bot.ReceiveUpdates(ctx, offset)
		if err != nil {
			// A failed poll is not a reason to stop: Telegram is reachable
			// again, and a newsroom that exited on the first 502 would be down
			// until somebody noticed.
			if ctx.Err() != nil {
				return ctx.Err()
			}
			c.log("telegram: poll failed: %v", err)
			if !sleepCtx(ctx, c.pollBackoff) {
				return ctx.Err()
			}
			continue
		}
		for _, u := range updates {
			// The offset advances before the update is handled: an update that
			// cannot be handled must not be replayed forever, and the operator
			// is told what went wrong either way.
			if u.ID >= offset {
				offset = u.ID + 1
			}
			if err := c.Handle(ctx, u); err != nil {
				c.log("telegram: update %d: %v", u.ID, err)
			}
		}
		if !time.Now().Before(nextSweep) {
			c.sweepFlows(ctx)
			nextSweep = time.Now().Add(c.sweepEvery)
		}
	}
}

// sweepFlows cancels the keyboard-driven conversations nobody answered and says
// so in the chat that was waiting (issue #254, requirement 7).
//
// The conversation is already gone by the time this runs: the registry dropped
// it, so a late press finds nothing and is answered as a button this newsroom
// does not remember. Telling the operator is the other half of expiring a flow,
// because a keyboard that quietly stops working reads as a broken bot.
func (c *Chat) sweepFlows(ctx context.Context) {
	for _, f := range c.flows.Prune() {
		c.log("telegram: the keyboard-driven run for chat %s timed out", f.ChatID)
		t := thread{c: c, chatID: f.ChatID, ev: nil}
		if err := t.reply(ctx, FlowTimeout(f)); err != nil {
			c.log("telegram: the timeout notice for chat %s could not be sent: %v", f.ChatID, err)
		}
	}
}

// DefaultPollBackoff is how long the surface waits after a failed poll.
//
// Telegram is reachable again a moment later, so the wait is short; the point is
// only to avoid hammering an API that is answering 502.
const DefaultPollBackoff = 5 * time.Second

// Handle answers one update and records what it was asked.
//
// # Why the record is built before routing and filled in after
//
// The ids and the payload are known from the update alone, and they are the
// fields that matter most: an update the newsroom could not route is exactly
// the one whose chat, user and text have to survive. So the record starts here,
// travels down with the answer it belongs to, and has its outcome written once
// the router or the handler knows it. An update that never reaches a handler is
// still recorded, as unhandled.
func (c *Chat) Handle(ctx context.Context, u notify.Update) error {
	ev := newEvent(u)
	err := c.dispatch(ctx, u, &ev)
	c.remember(ctx, &ev, err)
	return err
}

// dispatch routes one update and writes what the newsroom did into ev.
func (c *Chat) dispatch(ctx context.Context, u notify.Update, ev *audit.Event) error {
	if u.Callback != nil {
		return c.handlePress(ctx, u.Callback, ev)
	}
	msg := u.Message
	if msg == nil {
		// An update that carries neither a message nor a button press names
		// nobody: there is no chat to attribute it to and nothing to record.
		return nil
	}
	// One thread per update: every answer to this message is threaded under it.
	t := thread{c: c, chatID: msg.ChatID, messageID: msg.MessageID, ev: ev}
	binding, ok := c.table.Resolve(msg.ChatID, msg.UserID)
	if !ok {
		// The refusal is the whole point of the table: a chat that is not bound
		// is told what it would need, rather than running under whatever profile
		// the newsroom happens to default to. The record says refused for the
		// same reason the press path does: a chat the newsroom declines is the
		// update an operator asks about afterwards.
		ev.Outcome = audit.OutcomeRefused
		return t.reply(ctx, UnboundChat())
	}
	ev.Profile = binding.Profile
	req, err := Parse(msg.Text)
	if err != nil {
		ev.Outcome = audit.OutcomeRefused
		return t.reply(ctx, fmt.Sprintf("%s\n\n%s", err, Help()))
	}
	if req.Name != "" {
		// Recorded as it was typed, slash and all: an operator grepping the
		// record looks for the command they sent, not for its parsed name.
		ev.Command = "/" + req.Name
	}
	switch req.Kind {
	case KindFreeText:
		// Free text is refused rather than treated as a topic, and the record
		// says so: an operator reading the history should not have to guess
		// whether the newsroom considered the question.
		ev.Outcome = audit.OutcomeRefused
		return t.reply(ctx, FreeTextRefused())
	case KindUnknown:
		// A command that matches no route is the update worth keeping: it is a
		// typo, or a command somebody expected to exist.
		ev.Outcome = audit.OutcomeUnhandled
		return t.reply(ctx, UnknownCommand(req.Name))
	case KindHelp:
		return t.reply(ctx, Help())
	case KindProfiles:
		return t.reply(ctx, c.profiles(binding))
	case KindRecipes:
		return t.reply(ctx, c.recipes(ctx, binding))
	case KindSuggest:
		return t.reply(ctx, c.suggest(ctx, binding, req.Topic))
	case KindNew:
		return c.startRun(ctx, t, binding, req.Topic, "", nil)
	case KindRecipe:
		return c.startRun(ctx, t, binding, "", req.RecipeID, req.RecipeInputs)
	case KindRuns:
		return t.reply(ctx, c.runs(ctx, binding))
	case KindStatus:
		return c.showRun(ctx, t, binding, req.RunID, false)
	case KindFollow:
		return c.showRun(ctx, t, binding, req.RunID, true)
	case KindApprove:
		return c.decide(ctx, t, binding, req.RunID, true)
	case KindReject:
		return c.decide(ctx, t, binding, req.RunID, false)
	case KindRetry:
		return c.retry(ctx, t, binding, req)
	case KindCancel:
		return c.cancel(ctx, t, binding, req.RunID)
	case KindStart, KindRun:
		// /start and /run are the same conversation from two names: one is the
		// command a new operator is told to try, the other is the one somebody
		// who has used the chat types. Both begin the keyboard-driven run.
		return c.beginFlow(ctx, t, binding, msg.UserID)
	default:
		ev.Outcome = audit.OutcomeUnhandled
		return t.reply(ctx, fmt.Sprintf("%s is not a command this newsroom answers.\n\n%s", req.Kind, Help()))
	}
}

// remember writes the record of one update, when a recorder was configured.
//
// An error out of the dispatcher is recorded as refused, whatever the command
// meant to do: the newsroom did not do what it set out to do. The rule lives
// here rather than at every exit that returns an error, so the only refusals a
// route has to say for itself are the ones it answers politely.
//
// A record that cannot be written is reported and never fatal. The update has
// already been answered by the time this runs, so failing here would turn a
// missing history into a broken conversation — and the log line of the durable
// sink's own error is how an operator learns the record has a hole.
func (c *Chat) remember(ctx context.Context, ev *audit.Event, dispatchErr error) {
	if c.recorder == nil {
		return
	}
	if dispatchErr != nil && ev.Outcome != audit.OutcomeUnhandled {
		// An error out of the dispatcher means the newsroom did not do what it
		// set out to do, whatever the command meant to.
		ev.Outcome = audit.OutcomeRefused
		ev.Detail = dispatchErr.Error()
	}
	if err := c.recorder.Record(ctx, *ev); err != nil {
		c.log("telegram: the record of update %d could not be written: %v", ev.UpdateID, err)
	}
}

// newEvent builds the record of an update from the update alone.
//
// Everything known before routing: who asked, from where, and what they asked.
// The payload is stored as it arrived; the recorder redacts it on the way out,
// so one rule governs every place a payload is written.
func newEvent(u notify.Update) audit.Event {
	ev := audit.Event{Time: time.Now(), Source: audit.SourceChat, UpdateID: u.ID}
	switch {
	case u.Callback != nil:
		ev.Kind = audit.KindCallback
		ev.ChatID = u.Callback.ChatID
		ev.UserID = u.Callback.UserID
		ev.Payload = u.Callback.Data
	case u.Message != nil:
		ev.Kind = audit.KindMessage
		ev.ChatID = u.Message.ChatID
		ev.UserID = u.Message.UserID
		ev.Payload = u.Message.Text
	}
	return ev
}

// thread is where the answers to one update go.
//
// It carries the chat and the message being answered together because an answer
// that is not threaded under the question it answers reads as the answer to
// whichever question was asked last. In a group where two people ask in the same
// minute, that is the wrong run's state on somebody's screen.
type thread struct {
	c *Chat
	// chatID is the conversation the update arrived in.
	chatID string
	// messageID is the message being answered (0 when there is nothing to
	// thread under, as for a press whose message Telegram did not name).
	messageID int
	// ev is the record of the update being answered (issue #253). It carries the
	// run the answer is about, and reply writes what was answered into it, so the
	// record says what the newsroom said and not only that it said something.
	ev *audit.Event
}

// reply answers one update, threaded under the message that asked.
func (t thread) reply(ctx context.Context, text string) error {
	text = clampReply(text)
	t.answered(text)
	if t.c.out != nil {
		if _, err := fmt.Fprintln(t.c.out, text); err != nil {
			return err
		}
	}
	_, err := t.c.bot.SendText(ctx, t.chatID, text, t.messageID)
	return err
}

// answered writes the answer into the record of the update being answered.
//
// Only the first line is kept, and only when nothing has set the outcome yet:
// a command that started a run is recorded as started however it was answered,
// and an answer of several paragraphs is a document, not a record.
func (t thread) answered(text string) {
	if t.ev == nil {
		return
	}
	if t.ev.Outcome == "" {
		t.ev.Outcome = audit.OutcomeAnswered
	}
	if line, _, found := strings.Cut(text, "\n"); found {
		t.ev.Detail = line
		return
	}
	t.ev.Detail = text
}

// refuse answers an update by declining it, and records the refusal.
//
// It exists because "answered" and "refused" are different answers to the
// question the history is read for: an operator asking what a chat asked and
// what happened wants "the newsroom would not approve that" to read differently
// from "the newsroom approved it". Setting the outcome before answering is what
// makes the difference stick, because answered only fills an outcome nobody set.
func (t thread) refuse(ctx context.Context, text string) error {
	if t.ev != nil && t.ev.Outcome == "" {
		t.ev.Outcome = audit.OutcomeRefused
	}
	return t.reply(ctx, text)
}

// note writes what the update maps to into its record.
//
// outcome is "" when the call only knows the run: the outcome of a command is
// what the newsroom did with it, and that is decided where the work happens, not
// where the run was named. A thread with no record ignores the call, so a chat
// surface driven without a recorder needs no special casing.
func (t thread) note(outcome audit.Outcome, runID, detailFormat string, detailArgs ...any) {
	if t.ev == nil {
		return
	}
	if runID != "" {
		t.ev.RunID = runID
	}
	if outcome != "" {
		t.ev.Outcome = outcome
	}
	if detailFormat != "" {
		t.ev.Detail = fmt.Sprintf(detailFormat, detailArgs...)
	}
}

// log records an event when a logger was configured.
func (c *Chat) log(format string, args ...any) {
	if c.logf == nil {
		return
	}
	c.logf(format, args...)
}

// sleepCtx waits for d, returning false when the context ended first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
