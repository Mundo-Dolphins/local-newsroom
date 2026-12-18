// Package notify is the remote review surface (issue #250): one message per
// finished run, and the buttons that let an operator decide from a phone.
//
// # What this surface is for
//
// The web UI works on a LAN, but the newsroom runs on a machine at home and
// the operator is often away from it. Reviewing a run from elsewhere has to
// mean reading a summary and pressing a button, not opening a terminal.
//
// # What this surface is not
//
// **It does not publish.** The newsroom has no publication credential and must
// not gain one: approving a run here marks the run approved, and another
// service publishes it. The handoff is a pull — the publisher reads the
// approved artifact from the newsroom's own API and publishes it with its own
// checks — so a leaked chat credential cannot put words on the internet.
//
// The same rule shapes the buttons. They map to the endpoints that already
// exist (read a run, retry a stage, cancel a run, read the review verdict) and
// to nothing else. There is no approve-from-Telegram path, because a surface
// reachable from a phone number is not a place to hold a publication
// credential.
//
// # Why the buttons are typed
//
// A callback that arrives as free text has to be parsed, and a parser that
// guesses is a way to press a button and run something other than the button
// you pressed. Every button here carries an [Action], and the mapping from
// action to endpoint is a table in this package rather than a string a client
// supplies.
package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Config is how the notifier reaches Telegram.
type Config struct {
	// BaseURL is the Bot API root. It is configurable so the tests (and an
	// operator behind a proxy) can point it somewhere else; the default is
	// Telegram's own endpoint.
	BaseURL string

	// BotToken authenticates the notifier to Telegram. It is a secret: it is
	// resolved from an environment reference and must never be written into a
	// config file, a log or a run record.
	BotToken string

	// ChatID is the chat the messages go to when a message does not name one.
	// It identifies a conversation, not a person, but it is still
	// operator-private and is treated as a secret for the same reason: it is
	// resolved from an environment reference.
	//
	// It is empty for a notifier that only listens. The chat surface answers
	// whoever asked, so it has no destination of its own; the factory that
	// builds a sending notifier still requires one, because a notification with
	// nowhere to go is a notification nobody reads.
	ChatID string

	// PollTimeout is how long a long poll waits for an update. Zero means
	// [DefaultPollTimeout].
	//
	// It is separate from Timeout because the two calls have opposite shapes:
	// a send is over in a second, while a poll is one request that is *meant*
	// to stay open. Sharing one bound would make the poll time out on exactly
	// the requests that are working.
	PollTimeout time.Duration

	// Timeout bounds one Bot API call. Zero means [DefaultTimeout].
	Timeout time.Duration

	// CallbackTTL is how long a button stays pressable. After it a callback is
	// refused as stale. Zero means [DefaultCallbackTTL].
	CallbackTTL time.Duration

	// Clock is the time source, injectable so the staleness rule can be tested
	// without waiting. Defaults to time.Now.
	Clock func() time.Time

	// HTTP is the client used for Bot API calls. Nil means a client built from
	// [Config.Timeout].
	HTTP *http.Client
}

const (
	// DefaultBaseURL is Telegram's Bot API root.
	DefaultBaseURL = "https://api.telegram.org"

	// DefaultTimeout bounds one Bot API call. A message send is one request to
	// one host; thirty seconds is already generous and shorter is kinder to a
	// run that is waiting to report itself.
	DefaultTimeout = 30 * time.Second

	// DefaultPollTimeout is how long a long poll waits for an update before
	// returning empty.
	//
	// Long enough that an idle newsroom spends one request per half minute,
	// short enough that a proxy or a mobile connection which drops an idle
	// connection is noticed within the time a human waits for a reply.
	DefaultPollTimeout = 25 * time.Second

	// DefaultCallbackTTL is how long a button stays pressable.
	//
	// A day rather than a minute, because the point of the surface is that the
	// operator is away and may come back hours later. A minute would mean the
	// buttons had expired by the time anyone read the message, which is the
	// same as having no buttons.
	DefaultCallbackTTL = 24 * time.Hour
)

// Errors reported by this package.
var (
	// ErrNoToken is a notifier with no Bot API credential.
	ErrNoToken = errors.New("notify: no bot token configured")

	// ErrNoChat is a notifier with no chat to send to.
	ErrNoChat = errors.New("notify: no chat id configured")

	// ErrBadBaseURL is a Bot API root that is not an absolute http(s) URL.
	ErrBadBaseURL = errors.New("notify: bot api base url must be an absolute http(s) URL")

	// ErrRejected is a callback the notifier refused.
	ErrRejected = errors.New("notify: callback refused")

	// ErrAlreadySent is a callback whose action has already been taken.
	ErrAlreadySent = errors.New("notify: callback already used")
)

// Notifier sends run messages and answers their buttons.
type Notifier struct {
	cfg    Config
	client *http.Client
	// pollClient is the client long polls use. It is a second client rather
	// than a longer context on the first because http.Client.Timeout bounds the
	// whole call, and one client cannot be sized for both a send and a poll.
	pollClient *http.Client
	// used records the callback tokens already taken, so a second press of the
	// same button is refused rather than running the action twice.
	used *callbackLog
}

// New builds a notifier. It refuses a configuration that cannot reach
// Telegram at all: a notifier that discovers it has no credential when the
// first run finishes would lose the message, and the operator would learn about
// it from the absence of a message.
//
// It does not refuse a missing chat. A notifier is either a sender or a
// listener, and the two need different halves of the configuration: the review
// surface sends to one configured chat, while the chat surface answers whichever
// chat asked and has no destination of its own. Each side checks what it needs —
// [Configured] and the notify factory for a sender, [Notifier.ReceiveUpdates]
// for a listener — so the requirement sits with the thing that has it.
func New(cfg Config) (*Notifier, error) {
	if strings.TrimSpace(cfg.BotToken) == "" {
		return nil, ErrNoToken
	}
	// Both credentials are stored trimmed. A chat id typed with a trailing
	// space still works, and a token compared against a signature later is
	// compared as the same bytes every time.
	cfg.ChatID = strings.TrimSpace(cfg.ChatID)
	cfg.BotToken = strings.TrimSpace(cfg.BotToken)

	base := strings.TrimSpace(cfg.BaseURL)
	if base == "" {
		base = DefaultBaseURL
	}
	u, err := parseBaseURL(base)
	if err != nil {
		return nil, err
	}
	cfg.BaseURL = u
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.PollTimeout <= 0 {
		cfg.PollTimeout = DefaultPollTimeout
	}
	if cfg.CallbackTTL <= 0 {
		cfg.CallbackTTL = DefaultCallbackTTL
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	client := cfg.HTTP
	if client == nil {
		client = &http.Client{Timeout: cfg.Timeout}
	}
	pollClient := cfg.HTTP
	if pollClient == nil {
		// The slack is what keeps an idle poll from reporting a failure on a
		// request that is working: Telegram answers when the wait expires, so a
		// client that times out at the wait races the answer.
		pollClient = &http.Client{Timeout: cfg.PollTimeout + pollSlack}
	}
	return &Notifier{cfg: cfg, client: client, pollClient: pollClient, used: newCallbackLog()}, nil
}

// Configured reports whether a notifier could send. It is the question the
// run-completion path asks before it decides whether to notify at all: a
// newsroom that never configured Telegram should not pay for the attempt.
func Configured(cfg Config) bool {
	return strings.TrimSpace(cfg.BotToken) != "" && strings.TrimSpace(cfg.ChatID) != ""
}

// SendRun sends the message for one finished run and returns its ID.
func (n *Notifier) SendRun(ctx context.Context, facts RunFacts) (string, error) {
	msg, err := Render(facts, n.issueButtons(facts))
	if err != nil {
		return "", err
	}
	return n.send(ctx, msg)
}

// SendTest sends one message that is about the wiring and nothing else.
//
// `newsroom notify test` exists so an operator can find out whether the
// credential, the chat and the network work before a run finishes and the
// message matters. The message says so plainly, because an operator who cannot
// tell a test from a run will act on it.
func (n *Notifier) SendTest(ctx context.Context) (string, error) {
	msg := Message{
		ChatID:    n.cfg.ChatID,
		Text:      "<b>Newsroom notify test</b>\n\nThis message checks the wiring: the bot token resolves, the chat exists and the Bot API is reachable. No run produced it.\n\nThe newsroom does not publish. Approving a run here marks it approved; another service publishes it.",
		ParseMode: ParseModeHTML,
	}
	return n.send(ctx, msg)
}

// send posts one message and returns its ID.
func (n *Notifier) send(ctx context.Context, msg Message) (string, error) {
	// The configured chat is the default. A rendered message does not name a
	// chat — rendering is about the run, not about where the run is delivered
	// — so the choice is made here, once, rather than in every caller.
	msg.ChatID = strings.TrimSpace(msg.ChatID)
	if msg.ChatID == "" {
		msg.ChatID = n.cfg.ChatID
	}
	if msg.ChatID == "" {
		// A message with nowhere to go. Refused here rather than by Telegram:
		// the newsroom would otherwise spend a request to be told, and the
		// operator would read the refusal as a Telegram problem.
		return "", ErrNoChat
	}
	body, err := marshalSendMessage(msg)
	if err != nil {
		return "", err
	}
	raw, err := n.call(ctx, n.client, "sendMessage", json.RawMessage(body))
	if err != nil {
		return "", err
	}
	var sent struct {
		MessageID int `json:"message_id"`
	}
	if err := json.Unmarshal(raw, &sent); err != nil {
		return "", fmt.Errorf("notify: reading the sent message: %w", err)
	}
	return strconv.Itoa(sent.MessageID), nil
}

// issueButtons signs the buttons for one run.
//
// Nothing is recorded at issue time. A token's proof that this newsroom wrote
// it is its signature, and an issuance record would add a second thing to
// forget: a newsroom that restarts would then refuse buttons it had genuinely
// issued. What is recorded is the *use* of a button, at the moment it is
// pressed, and that is what stops a replay.
func (n *Notifier) issueButtons(f RunFacts) []Button {
	buttons := ButtonsFor(f)
	now := n.cfg.Clock()
	for i := range buttons {
		buttons[i].Token = SignToken(n.cfg.BotToken, f.RunID, buttons[i].Action, buttons[i].Stage, now)
		buttons[i].IssuedAt = now
	}
	return buttons
}

// Buttons reports the signed buttons a finished run's message would carry,
// without sending anything. It is the seam the tests use to check the mapping
// and the signatures without a network.
func (n *Notifier) Buttons(f RunFacts) []Button { return n.issueButtons(f) }

// TTL is how long the buttons this notifier mints stay pressable.
func (n *Notifier) TTL() time.Duration { return n.cfg.CallbackTTL }

// ChatID is the chat the messages go to. It is not a credential, but it is
// operator-private and is never logged.
func (n *Notifier) ChatID() string { return n.cfg.ChatID }
