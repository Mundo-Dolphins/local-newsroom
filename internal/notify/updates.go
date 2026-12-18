package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// This file is the receiving half of the Bot API.
//
// # Why receiving lives beside sending
//
// The review surface of issue #250 only ever talked: one message to one chat.
// The chat surface of issue #251 has to listen as well, and listening means
// the same three things sending needs — the credential in the URL, a bound on
// how much a peer may make the newsroom read, and the rule that a failure is
// reported without the URL because the URL is where the token lives. Writing a
// second client for the receiving half would mean a second copy of all three,
// and the copy that forgot the redaction is the one that leaks.
//
// # Why polling and not a webhook
//
// A webhook needs a public HTTPS address that reaches this newsroom. The
// newsroom runs at home, behind the router, on a machine that gets a different
// address when it reboots. Long polling is the opposite: the newsroom opens a
// connection outward, so no port is opened, no certificate is renewed and no
// address is published. The cost is one idle request per poll, which is why
// the poll is held open rather than repeated every second.

// maxUpdateBatch bounds how many updates one poll may carry.
//
// A batch is bounded because it is read into memory and because the newsroom
// processes them in order: a backlog of ten thousand updates would turn one
// reply into an hour of work. The remainder stays on Telegram's side until the
// next poll, so nothing is lost by taking a bounded batch.
const maxUpdateBatch = 100

// pollSlack is the extra time a long poll's HTTP client allows over the
// configured wait.
//
// Telegram holds the connection for the requested wait and then answers, so a
// client that times out at exactly the wait races the answer and reports a
// failure on a poll that worked. The slack is what makes an idle newsroom
// report nothing instead of reporting a phantom error.
const pollSlack = 10 * time.Second

// Update is one thing Telegram reported.
//
// An update carries at most one of a message or a callback query in practice,
// and both fields are present so a caller does not have to guess which one a
// poll returned: the dispatcher switches on what it finds.
type Update struct {
	// ID is Telegram's sequence number. Passing the highest ID plus one back as
	// the next offset is how the newsroom tells Telegram it has read them; an
	// update is not repeated, but it is also not lost if the newsroom dies
	// before acknowledging it.
	ID int64
	// Message is a chat message, when the update carried one.
	Message *Incoming
	// Callback is a button press, when the update carried one.
	Callback *CallbackQuery
}

// Incoming is a message a chat sent.
type Incoming struct {
	// ChatID is the conversation the message arrived in.
	ChatID string
	// UserID is the person who sent it ("" when Telegram did not say).
	UserID string
	// MessageID is Telegram's ID for the message. An answer is threaded under it,
	// so a busy chat stays readable.
	MessageID int
	// Text is the message text.
	Text string
}

// CallbackQuery is a button press.
type CallbackQuery struct {
	// QueryID identifies the press. Telegram expects it answered, and a press
	// left unanswered spins on the operator's phone.
	QueryID string
	// ChatID is the conversation the button was under.
	ChatID string
	// UserID is who pressed it.
	UserID string
	// MessageID is the message the button is under; an edit replaces it.
	MessageID int
	// Data is the signed token the button carried. It is opaque here: only the
	// signature check decodes it, so nothing that reads an update can act on a
	// token this newsroom did not write.
	Data string
}

// PollTimeout is how long the newsroom waits for an update before asking again.
func (n *Notifier) PollTimeout() time.Duration { return n.cfg.PollTimeout }

// ReceiveUpdates asks Telegram for the updates waiting for this bot.
//
// The call is a long poll: with nothing waiting, Telegram holds the connection
// open for the configured wait instead of answering immediately, so an idle
// newsroom spends one request per wait rather than one per second.
//
// offset is the ID of the last update already handled; the newsroom passes the
// highest ID it has seen plus one. Passing zero asks for everything Telegram is
// still holding, which on a first start means the messages that arrived while
// the newsroom was down.
func (n *Notifier) ReceiveUpdates(ctx context.Context, offset int64) ([]Update, error) {
	body := getUpdatesBody{
		Offset: offset,
		Limit:  maxUpdateBatch,
		// timeout is Telegram's own long-poll wait, in seconds.
		Timeout: int64(n.cfg.PollTimeout / time.Second),
		// allowed_updates narrows what comes back. The newsroom acts on messages
		// and button presses and nothing else, and every other update type
		// would be a payload it reads and drops.
		AllowedUpdates: []string{"message", "callback_query"},
	}
	raw, err := n.call(ctx, n.pollClient, "getUpdates", body)
	if err != nil {
		return nil, err
	}
	// The envelope is already unwrapped by call: what is left is the result,
	// which for this method is the batch.
	var batch []rawUpdate
	if err := json.Unmarshal(raw, &batch); err != nil {
		return nil, fmt.Errorf("notify: the bot api answered something that is not JSON")
	}
	updates := make([]Update, 0, len(batch))
	for _, u := range batch {
		in := Update{ID: u.UpdateID}
		if u.Message != nil {
			in.Message = &Incoming{
				ChatID:    strconv.FormatInt(u.Message.Chat.ID, 10),
				UserID:    userIDOf(u.Message.From),
				MessageID: u.Message.MessageID,
				Text:      u.Message.Text,
			}
		}
		if u.Callback != nil {
			chatID := int64(0)
			if u.Callback.Message != nil {
				chatID = u.Callback.Message.Chat.ID
			}
			in.Callback = &CallbackQuery{
				QueryID:   u.Callback.ID,
				ChatID:    strconv.FormatInt(chatID, 10),
				UserID:    userIDOf(u.Callback.From),
				MessageID: messageIDOf(u.Callback.Message),
				Data:      u.Callback.Data,
			}
		}
		updates = append(updates, in)
	}
	return updates, nil
}

func userIDOf(u rawUser) string {
	if u.ID == 0 {
		return ""
	}
	return strconv.FormatInt(u.ID, 10)
}

func messageIDOf(m *rawMessage) int {
	if m == nil {
		return 0
	}
	return m.MessageID
}

// Webhook is where Telegram is delivering this bot's updates.
type Webhook struct {
	// URL is the webhook Telegram posts updates to ("" when none is set).
	URL string
	// PendingUpdateCount is how many updates Telegram is holding.
	PendingUpdateCount int
	// HasCustomCertificate reports whether Telegram uses a self-signed
	// certificate for the webhook's host.
	HasCustomCertificate bool
}

// WebhookInfo asks Telegram where this bot's updates go.
//
// The chat surface asks before it starts polling, because Telegram delivers
// each update to exactly one place: with a webhook registered, a long poll
// receives nothing and the newsroom looks healthy while answering nobody. One
// call at startup turns that silence into a refusal that names the webhook.
func (n *Notifier) WebhookInfo(ctx context.Context) (Webhook, error) {
	raw, err := n.call(ctx, n.client, "getWebhookInfo", struct{}{})
	if err != nil {
		return Webhook{}, err
	}
	var info struct {
		URL                  string `json:"url"`
		PendingUpdateCount   int    `json:"pending_update_count"`
		HasCustomCertificate bool   `json:"has_custom_certificate"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return Webhook{}, fmt.Errorf("notify: reading the webhook info: %w", err)
	}
	return Webhook{
		URL:                  info.URL,
		PendingUpdateCount:   info.PendingUpdateCount,
		HasCustomCertificate: info.HasCustomCertificate,
	}, nil
}

// SendText sends one HTML message to a named chat and returns its message ID.
//
// The chat surface uses it: a chat asks, and the answer belongs in the chat
// that asked rather than in the newsroom's configured chat. The text is the
// caller's — escaping it is the caller's job, because a rendered message from a
// run and a reply to a question are not the same thing to escape.
// SendText sends one message to one chat and returns its ID.
//
// replyTo threads the message under the one it answers, or is 0 when there is
// nothing to answer. A pushed message about a finished run has nothing to
// thread under; an answer to a question in a busy chat does.
func (n *Notifier) SendText(ctx context.Context, chatID, text string, replyTo int) (string, error) {
	return n.send(ctx, Message{ChatID: chatID, Text: text, ParseMode: ParseModeHTML, ReplyTo: replyTo})
}

// SendMenu sends one message carrying inline buttons and returns its ID.
//
// SendText sends a message with no keyboard, which is right for every reply the
// chat surface gives to a typed command. A keyboard-driven conversation needs
// the other shape: the question and the buttons that answer it, in one message,
// so the operator never has to go looking for a second message with the
// buttons under it.
//
// The buttons are the caller's. This package signs the tokens of its own run
// buttons and does not mint tokens for anybody else; a button whose token is
// already callback data is sent as it stands, and a button with no token is
// dropped on the way out exactly as everywhere else.
func (n *Notifier) SendMenu(ctx context.Context, chatID, text string, buttons []Button, replyTo int) (string, error) {
	return n.send(ctx, Message{
		ChatID:    chatID,
		Text:      text,
		ParseMode: ParseModeHTML,
		Buttons:   buttons,
		ReplyTo:   replyTo,
	})
}

// Edit is a replacement for a message the newsroom already sent.
type Edit struct {
	// ChatID is the conversation the message is in.
	ChatID string
	// MessageID is the message to replace.
	MessageID int
	// Body is the new content.
	Body Message
}

// EditMessage replaces a message the newsroom sent earlier.
//
// It is how a run's progress is reported without a new message per stage: a
// run on a small machine takes minutes, and ten messages for one run is a
// notification storm that buries the run that actually finished. Editing keeps
// the conversation to one message that grows.
func (n *Notifier) EditMessage(ctx context.Context, e Edit) error {
	body := editMessageBody{
		ChatID:    e.ChatID,
		MessageID: e.MessageID,
		Text:      e.Body.Text,
		ParseMode: e.Body.ParseMode,
	}
	if len(e.Body.Buttons) > 0 {
		markup, err := marshalKeyboard(e.Body.Buttons)
		if err != nil {
			return err
		}
		body.ReplyMarkup = markup
	}
	_, err := n.call(ctx, n.client, "editMessageText", body)
	return err
}

// AnswerCallbackQuery tells Telegram the press was received.
//
// Without it the button spins on the operator's phone until it times out,
// which reads as a broken button even when the newsroom did the thing. The
// text is the toast; it is short because the toast is short.
func (n *Notifier) AnswerCallbackQuery(ctx context.Context, queryID, text string) error {
	body := answerCallbackBody{CallbackQueryID: queryID, Text: text}
	_, err := n.call(ctx, n.client, "answerCallbackQuery", body)
	return err
}

// call posts one Bot API method and returns its result.
//
// Every method goes through here so that the three rules that must not differ
// between them are written once: the credential is in the URL and never in an
// error, a response is read with a bound, and a retryable failure is reported
// as retryable rather than as a configuration problem.
func (n *Notifier) call(ctx context.Context, client *http.Client, method string, body any) ([]byte, error) {
	url := fmt.Sprintf("%s/bot%s/%s", n.cfg.BaseURL, n.cfg.BotToken, method)
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("notify: building the %s request: %w", method, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(string(payload)))
	if err != nil {
		return nil, fmt.Errorf("notify: building the %s request: %w", method, redactURL(err))
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("notify: calling %s: %w", method, redactURL(err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		// A retryable failure says so in the only words that matter: it is not
		// a configuration problem, so no hint about the token or the chat is
		// offered.
		return nil, fmt.Errorf("notify: the bot api answered %s to %s", resp.Status, method)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("notify: reading the bot api response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("notify: the bot api answered %s to %s: %s",
			resp.Status, method, strings.TrimSpace(truncate(string(raw), maxErrorBodyBytes)))
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("notify: the bot api answered something that is not JSON")
	}
	if !env.OK {
		// The description is Telegram's own words about the credential or the
		// chat. It is reported, but never with the request URL: the URL is the
		// only place the bot token appears.
		desc := strings.TrimSpace(env.Description)
		if desc == "" {
			desc = fmt.Sprintf("the bot api refused %s", method)
		}
		return nil, fmt.Errorf("notify: the bot api refused %s: %s", method, desc)
	}
	return env.Raw(), nil
}

// EditTarget reports where a message the newsroom sent can be edited.
type EditTarget struct {
	ChatID    string
	MessageID int
}

// getUpdatesBody is the wire shape of one poll.
type getUpdatesBody struct {
	Offset         int64    `json:"offset,omitempty"`
	Limit          int      `json:"limit,omitempty"`
	Timeout        int64    `json:"timeout,omitempty"`
	AllowedUpdates []string `json:"allowed_updates,omitempty"`
}

// editMessageBody is the wire shape of one edit.
type editMessageBody struct {
	ChatID      string          `json:"chat_id"`
	MessageID   int             `json:"message_id"`
	Text        string          `json:"text"`
	ParseMode   string          `json:"parse_mode,omitempty"`
	ReplyMarkup *inlineKeyboard `json:"reply_markup,omitempty"`
}

// answerCallbackBody is the wire shape of one acknowledgement.
type answerCallbackBody struct {
	CallbackQueryID string `json:"callback_query_id"`
	Text            string `json:"text,omitempty"`
}

// envelope is the Bot API's response shape, with the result kept undecoded so
// each method can decode only what it asked for.
type envelope struct {
	OK          bool            `json:"ok"`
	Description string          `json:"description"`
	RawResult   json.RawMessage `json:"result"`
}

// Raw returns the undecoded result.
func (e envelope) Raw() json.RawMessage { return e.RawResult }

// rawUpdate is one entry of a poll, in Telegram's wire shape.
type rawUpdate struct {
	UpdateID int64        `json:"update_id"`
	Message  *rawMessage  `json:"message"`
	Callback *rawCallback `json:"callback_query"`
}

// rawMessage is a chat message in Telegram's wire shape.
type rawMessage struct {
	MessageID int     `json:"message_id"`
	From      rawUser `json:"from"`
	Chat      rawChat `json:"chat"`
	Text      string  `json:"text"`
}

// rawCallback is a button press in Telegram's wire shape.
type rawCallback struct {
	ID      string      `json:"id"`
	From    rawUser     `json:"from"`
	Message *rawMessage `json:"message"`
	Data    string      `json:"data"`
}

// rawUser is the sender of a message or a press.
type rawUser struct {
	ID int64 `json:"id"`
}

// rawChat is the conversation a message belongs to.
type rawChat struct {
	ID int64 `json:"id"`
}
