package notify

import (
	"encoding/json"
	"fmt"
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
	ReplyTo     *replyTo        `json:"reply_parameters,omitempty"`
}

// replyTo threads a message under the one it answers.
//
// In a chat where several people ask questions, an answer that is not threaded
// reads as an answer to whichever question was asked last. Threading is how the
// conversation stays readable; it is optional, so a pushed message with nothing
// to answer carries no such field.
type replyTo struct {
	MessageID int `json:"message_id"`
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
	if m.ReplyTo > 0 {
		body.ReplyTo = &replyTo{MessageID: m.ReplyTo}
	}
	markup, err := marshalKeyboard(m.Buttons)
	if err != nil {
		return "", err
	}
	body.ReplyMarkup = markup
	data, err := json.Marshal(body)
	if err != nil {
		return "", fmt.Errorf("notify: rendering the message: %w", err)
	}
	return string(data), nil
}

// marshalKeyboard renders the buttons under a message, or nil when there are
// none worth sending.
//
// A button with no token cannot be verified when pressed, so it is dropped
// rather than sent as a button that will be refused. When every button is
// dropped the message goes out without markup: a message with an empty keyboard
// is a message with a blank strip under it, which reads as a rendering fault.
func marshalKeyboard(buttons []Button) (*inlineKeyboard, error) {
	if len(buttons) == 0 {
		return nil, nil
	}
	rows := make([][]inlineButton, 0, len(buttons))
	for _, b := range buttons {
		if strings.TrimSpace(b.Token) == "" {
			continue
		}
		rows = append(rows, []inlineButton{{Text: b.Label, CallbackData: b.Token}})
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return &inlineKeyboard{InlineKeyboard: rows}, nil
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
// /bot<token>/<method>. Reporting the error unwrapped would put the credential
// in a log line, which is the one thing this package must never do.
//
// The token is the path segment between /bot and the next slash, so the
// redaction does not need to know which method failed: scrubbing by method name
// would leave a token in place for every method except the one it names.
func redactURL(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if i := strings.Index(msg, "/bot"); i >= 0 {
		if j := strings.Index(msg[i+len("/bot"):], "/"); j >= 0 {
			end := i + len("/bot") + j
			msg = msg[:i] + "/bot<redacted>" + msg[end:]
		} else {
			msg = msg[:i] + "/bot<redacted>"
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
