package notify

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// maxResponseBytes bounds what a Bot API response may carry. The response is
// a short JSON envelope; an unbounded read is a way for a peer to make the
// newsroom allocate without limit.
const maxResponseBytes = 1 << 20

// maxErrorBodyBytes bounds the body read off a failed response, so a peer that
// answers 500 with a gigabyte cannot fill the newsroom's memory before the
// error is even reported.
const maxErrorBodyBytes = 4 << 10

// sendMessageBody is the wire shape of one message.
type sendMessageBody struct {
	ChatID      string          `json:"chat_id"`
	Text        string          `json:"text"`
	ParseMode   string          `json:"parse_mode,omitempty"`
	ReplyMarkup *inlineKeyboard `json:"reply_markup,omitempty"`
}

// inlineKeyboard is the button layout under a message.
type inlineKeyboard struct {
	InlineKeyboard [][]inlineButton `json:"inline_keyboard"`
}

// inlineButton is one button.
//
// The callback data is the signed token and nothing else: the action, the run
// and the stage are inside the signature, so a client editing the callback
// data cannot change what the button does without breaking the signature.
type inlineButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

// marshalSendMessage renders one message for the wire.
func marshalSendMessage(m Message) (string, error) {
	body := sendMessageBody{ChatID: m.ChatID, Text: m.Text, ParseMode: m.ParseMode}
	if len(m.Buttons) > 0 {
		rows := make([][]inlineButton, 0, len(m.Buttons))
		for _, b := range m.Buttons {
			if strings.TrimSpace(b.Token) == "" {
				// A button with no token cannot be verified when pressed. It is
				// dropped rather than sent as a button that will be refused.
				continue
			}
			rows = append(rows, []inlineButton{{Text: b.Label, CallbackData: b.Token}})
		}
		if len(rows) > 0 {
			body.ReplyMarkup = &inlineKeyboard{InlineKeyboard: rows}
		}
	}
	data, err := json.Marshal(body)
	if err != nil {
		return "", fmt.Errorf("notify: rendering the message: %w", err)
	}
	return string(data), nil
}

// sendResult is the Bot API envelope.
type sendResult struct {
	OK          bool   `json:"ok"`
	Description string `json:"description"`
	Result      struct {
		MessageID int `json:"message_id"`
	} `json:"result"`
}

// sendOutcome is what the caller needs from a send.
type sendOutcome struct {
	// MessageID is Telegram's ID for the message.
	MessageID string
}

// decodeSendResponse reads one Bot API reply.
func decodeSendResponse(resp *http.Response) (sendOutcome, error) {
	var out sendOutcome
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		// A retryable failure says so in the only words that matter: it is not
		// a configuration problem, so no hint about the token or the chat is
		// offered.
		return out, fmt.Errorf("notify: the bot api answered %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return out, fmt.Errorf("notify: reading the bot api response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return out, fmt.Errorf("notify: the bot api answered %s: %s",
			resp.Status, strings.TrimSpace(truncate(string(body), maxErrorBodyBytes)))
	}
	var env sendResult
	if err := json.Unmarshal(body, &env); err != nil {
		return out, fmt.Errorf("notify: the bot api answered something that is not JSON")
	}
	if !env.OK {
		// The description is Telegram's own words about the credential or the
		// chat. It is reported, but never with the request URL: the URL is the
		// only place the bot token appears.
		desc := strings.TrimSpace(env.Description)
		if desc == "" {
			desc = "the bot api refused the message"
		}
		return out, fmt.Errorf("notify: the bot api refused the message: %s", desc)
	}
	out.MessageID = fmt.Sprintf("%d", env.Result.MessageID)
	return out, nil
}

// parseBaseURL validates the Bot API root.
func parseBaseURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%w: %q", ErrBadBaseURL, raw)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("%w: %q", ErrBadBaseURL, raw)
	}
	if u.Host == "" {
		return "", fmt.Errorf("%w: %q", ErrBadBaseURL, raw)
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		// Credentials and query parameters in the base URL would end up in
		// every request URL, and a request URL is the one place this package
		// must not put a secret.
		return "", fmt.Errorf("%w: %q may not carry credentials, a query or a fragment", ErrBadBaseURL, raw)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// redactURL strips the bot token out of an error that may carry a request URL.
//
// A net/http error wraps the URL it failed on, and this package's URL is
// /bot<token>/sendMessage. Reporting the error unwrapped would put the
// credential in a log line, which is the one thing this package must never do.
func redactURL(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	for _, marker := range []string{"/bot", "sendMessage"} {
		if i := strings.Index(msg, marker); i >= 0 {
			msg = msg[:i] + "/bot<redacted>/sendMessage"
			break
		}
	}
	// The message is rewritten, the cause is kept. A caller that asks whether a
	// send was cancelled has to be able to ask: a redaction that also threw
	// away the chain would turn every failure into an anonymous one, and the
	// operator's advice differs between "the network is down" and "you stopped
	// it".
	return &redactedError{msg: msg, err: err}
}

// redactedError is an error whose message has been scrubbed and whose cause has
// not. It exists so redaction and error inspection are not a trade.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }

// Unwrap keeps the chain intact, so errors.Is and errors.As still see through
// the scrubbed message to the failure underneath.
func (e *redactedError) Unwrap() error { return e.err }

// truncate cuts s to at most n bytes without splitting a character.
//
// The boundary is the byte *at* the cut, not the byte before it: s[:cut] ends
// just before s[cut], so a cut is clean when s[cut] starts a character. Walking
// back off the byte before the cut instead leaves the first half of a character
// behind, which is the half that makes a message look corrupted.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}
