package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBot is a stand-in Bot API that records the method and the raw body of
// every call.
//
// It records raw bodies rather than decoded ones because the point of several of
// these tests is what the newsroom *sends* — the offset, the wait, the batch
// bound — and a decoded body would hide a field the newsroom forgot to set.
type fakeBot struct {
	mu       sync.Mutex
	methods  []string
	bodies   []string
	tokens   []string
	status   int
	response string
	server   *httptest.Server
}

func startBot(t *testing.T, response string) *fakeBot {
	t.Helper()
	f := &fakeBot{response: response}
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	f.server = srv
	return f
}

func (f *fakeBot) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw := make([]byte, 0, 256)
		buf := make([]byte, 512)
		for {
			n, err := r.Body.Read(buf)
			raw = append(raw, buf[:n]...)
			if err != nil {
				break
			}
		}
		// The path is /bot<token>/<method>.
		rest := strings.TrimPrefix(r.URL.Path, "/bot")
		token, method, _ := strings.Cut(rest, "/")

		f.mu.Lock()
		f.methods = append(f.methods, method)
		f.bodies = append(f.bodies, string(raw))
		f.tokens = append(f.tokens, token)
		status, response := f.status, f.response
		f.mu.Unlock()

		if status == 0 {
			status = http.StatusOK
		}
		if response == "" {
			response = `{"ok":true,"result":[]}`
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(response))
	}
}

func (f *fakeBot) last(t *testing.T) (method, body string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.methods) == 0 {
		t.Fatal("the bot api was never called")
	}
	return f.methods[len(f.methods)-1], f.bodies[len(f.methods)-1]
}

// listenNotifier builds a notifier with no chat of its own: the chat surface
// answers whoever asked, so it has no destination to default to.
func listenNotifier(t *testing.T, api *fakeBot, poll time.Duration) *Notifier {
	t.Helper()
	n, err := New(Config{BaseURL: api.server.URL, BotToken: "1234:secret-token", PollTimeout: poll})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return n
}

// ---------------------------------------------------------------------------
// Receiving
// ---------------------------------------------------------------------------

func TestReceiveUpdates_DecodesMessagesAndPresses(t *testing.T) {
	api := startBot(t, `{"ok":true,"result":[
	  {"update_id":71,"message":{"message_id":11,"from":{"id":42},"chat":{"id":191239431,"type":"private"},"text":"/new dolphins"}},
	  {"update_id":72,"callback_query":{"id":"q9","from":{"id":42},"message":{"message_id":12,"chat":{"id":-100999}},"data":"abc.def"}}
	]}`)
	n := listenNotifier(t, api, 0)

	got, err := n.ReceiveUpdates(context.Background(), 70)
	if err != nil {
		t.Fatalf("ReceiveUpdates: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2: %+v", len(got), got)
	}

	msg := got[0]
	if msg.ID != 71 {
		t.Errorf("update id = %d, want 71", msg.ID)
	}
	if msg.Callback != nil {
		t.Error("the first update is a message, not a press")
	}
	if msg.Message == nil {
		t.Fatal("the first update carries no message")
	}
	if msg.Message.ChatID != "191239431" || msg.Message.UserID != "42" {
		t.Errorf("message = %+v, want chat 191239431 user 42", *msg.Message)
	}
	if msg.Message.MessageID != 11 || msg.Message.Text != "/new dolphins" {
		t.Errorf("message = %+v, want id 11 and the typed text", *msg.Message)
	}

	cb := got[1]
	if cb.ID != 72 || cb.Callback == nil {
		t.Fatalf("second update = %+v, want a press with id 72", cb)
	}
	if cb.Callback.QueryID != "q9" || cb.Callback.Data != "abc.def" {
		t.Errorf("press = %+v, want query q9 and the signed data", *cb.Callback)
	}
	// A negative chat id is a group. Formatting it as a number rather than
	// losing its sign is what keeps the reply in the group.
	if cb.Callback.ChatID != "-100999" || cb.Callback.MessageID != 12 {
		t.Errorf("press = %+v, want chat -100999 message 12", *cb.Callback)
	}
	if cb.Callback.UserID != "42" {
		t.Errorf("press user = %q, want 42", cb.Callback.UserID)
	}
}

func TestReceiveUpdates_AsksWithTheOffsetTheWaitAndTheTypesItWants(t *testing.T) {
	api := startBot(t, "")
	n := listenNotifier(t, api, 20*time.Second)

	if _, err := n.ReceiveUpdates(context.Background(), 71); err != nil {
		t.Fatalf("ReceiveUpdates: %v", err)
	}
	method, body := api.last(t)
	if method != "getUpdates" {
		t.Errorf("method = %q, want getUpdates", method)
	}

	var sent getUpdatesBody
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
	if sent.Offset != 71 {
		t.Errorf("offset = %d, want 71: an update is not read twice", sent.Offset)
	}
	if sent.Limit != maxUpdateBatch {
		t.Errorf("limit = %d, want the bound %d", sent.Limit, maxUpdateBatch)
	}
	if sent.Timeout != 20 {
		t.Errorf("timeout = %d, want the configured 20s wait", sent.Timeout)
	}
	// allowed_updates matters: every other update type is a payload the
	// newsroom reads and drops.
	want := map[string]bool{"message": true, "callback_query": true}
	if len(sent.AllowedUpdates) != len(want) {
		t.Fatalf("allowed_updates = %v, want %v", sent.AllowedUpdates, want)
	}
	for _, u := range sent.AllowedUpdates {
		if !want[u] {
			t.Errorf("allowed_updates = %v, want only %v", sent.AllowedUpdates, want)
		}
	}
}

func TestReceiveUpdates_WaitsAsLongAsTheConfiguredPoll(t *testing.T) {
	// The wait in the body is what stops an idle newsroom from spending a
	// request per second. A zero wait would make the poll a busy loop.
	api := startBot(t, "")
	n := listenNotifier(t, api, 45*time.Second)

	if _, err := n.ReceiveUpdates(context.Background(), 0); err != nil {
		t.Fatalf("ReceiveUpdates: %v", err)
	}
	_, body := api.last(t)
	if !strings.Contains(body, `"timeout":45`) {
		t.Errorf("body = %s, want a 45s wait", body)
	}
}

func TestReceiveUpdates_DefaultsThePollToHalfAMinute(t *testing.T) {
	n, err := New(Config{BotToken: "1234:x"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if n.PollTimeout() != DefaultPollTimeout {
		t.Errorf("poll timeout = %s, want %s", n.PollTimeout(), DefaultPollTimeout)
	}
}

func TestPollClient_AllowsForTheWaitItIsMeantToSurvive(t *testing.T) {
	// A client that times out at exactly the requested wait races Telegram's
	// answer and reports a failure on a poll that worked.
	n, err := New(Config{BotToken: "1234:x", PollTimeout: 25 * time.Second})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if want := 25*time.Second + pollSlack; n.pollClient.Timeout != want {
		t.Errorf("poll client timeout = %s, want %s", n.pollClient.Timeout, want)
	}
	if n.client.Timeout == n.pollClient.Timeout {
		t.Error("the send client and the poll client share a bound: one of them is wrong")
	}
}

func TestReceiveUpdates_EmptyBatchIsNotAnError(t *testing.T) {
	// Nothing waiting is the normal state of an idle newsroom.
	api := startBot(t, `{"ok":true,"result":[]}`)
	n := listenNotifier(t, api, 0)

	got, err := n.ReceiveUpdates(context.Background(), 5)
	if err != nil {
		t.Fatalf("ReceiveUpdates: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("= %+v, want nothing", got)
	}
}

func TestReceiveUpdates_RefusesAnAnswerThatIsNotAnEnvelope(t *testing.T) {
	api := startBot(t, `not json`)
	n := listenNotifier(t, api, 0)

	if _, err := n.ReceiveUpdates(context.Background(), 0); err == nil {
		t.Fatal("expected a non-JSON answer to be refused")
	}
}

func TestReceiveUpdates_RefusesABatchThatIsNotAList(t *testing.T) {
	// The envelope decode and the batch decode are different failures, and the
	// second one is the one that means the bot api answered something the
	// newsroom cannot read. Treating it as an empty batch would look exactly
	// like an idle newsroom.
	api := startBot(t, `{"ok":true,"result":{"not":"a list"}}`)
	n := listenNotifier(t, api, 0)

	updates, err := n.ReceiveUpdates(context.Background(), 0)
	if err == nil {
		t.Fatal("expected a result that is not a batch to be refused")
	}
	if len(updates) != 0 {
		t.Errorf("updates = %v, want none", updates)
	}
}

func TestReceiveUpdates_ReportsARetryableFailureAsRetryable(t *testing.T) {
	// A 502 is not a configuration problem, so the operator must not be told to
	// check the token.
	api := startBot(t, `{"ok":false,"description":"bad gateway"}`)
	api.status = http.StatusBadGateway
	n := listenNotifier(t, api, 0)

	_, err := n.ReceiveUpdates(context.Background(), 0)
	if err == nil {
		t.Fatal("expected a 502 to be reported")
	}
	if !strings.Contains(err.Error(), "502") {
		t.Errorf("error = %v, want it to carry the status", err)
	}
	if strings.Contains(strings.ToLower(err.Error()), "token") {
		t.Errorf("error = %v, want no hint about the credential", err)
	}
}

func TestReceiveUpdates_ReportsTheBotAPIsOwnRefusal(t *testing.T) {
	api := startBot(t, `{"ok":false,"description":"Unauthorized"}`)
	n := listenNotifier(t, api, 0)

	_, err := n.ReceiveUpdates(context.Background(), 0)
	if err == nil || !strings.Contains(err.Error(), "Unauthorized") {
		t.Fatalf("err = %v, want Telegram's own words", err)
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Errorf("error = %v, want no credential in it", err)
	}
}

func TestReceiveUpdates_NeverReportsTheCredential(t *testing.T) {
	// The transport error wraps the request URL, and the URL is /bot<token>/…
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Close() // nothing is listening, so the call fails at the transport

	n, err := New(Config{BaseURL: srv.URL, BotToken: "1234:secret-token"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = n.ReceiveUpdates(context.Background(), 0)
	if err == nil {
		t.Fatal("expected the call to fail")
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Errorf("error = %v, want the credential scrubbed", err)
	}
	if !strings.Contains(err.Error(), "<redacted>") {
		t.Errorf("error = %v, want the scrubbed marker", err)
	}
	// The cause survives the scrubbing: a caller asking "was it cancelled?"
	// has to be able to ask.
	if !errors.Is(err, context.DeadlineExceeded) && errors.Unwrap(err) == nil {
		t.Errorf("error = %v, want it to keep a cause", err)
	}
}

// ---------------------------------------------------------------------------
// Editing and answering
// ---------------------------------------------------------------------------

func TestEditMessage_ReplacesTheMessageInPlace(t *testing.T) {
	api := startBot(t, `{"ok":true,"result":{"message_id":12}}`)
	n := listenNotifier(t, api, 0)

	err := n.EditMessage(context.Background(), Edit{
		ChatID:    "-100999",
		MessageID: 12,
		Body:      Message{Text: "<b>write</b> · running", ParseMode: ParseModeHTML},
	})
	if err != nil {
		t.Fatalf("EditMessage: %v", err)
	}
	method, body := api.last(t)
	if method != "editMessageText" {
		t.Errorf("method = %q, want editMessageText", method)
	}

	var sent editMessageBody
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
	if sent.ChatID != "-100999" || sent.MessageID != 12 {
		t.Errorf("sent = %+v, want chat -100999 message 12", sent)
	}
	if sent.Text != "<b>write</b> · running" || sent.ParseMode != ParseModeHTML {
		t.Errorf("sent = %+v, want the new text and the markup", sent)
	}
}

func TestEditMessage_CarriesTheButtonsTheStageEarned(t *testing.T) {
	// A run that finishes replaces its progress message with one that carries
	// the review buttons. Without the markup the operator has nothing to press.
	api := startBot(t, `{"ok":true,"result":{"message_id":12}}`)
	n, err := New(Config{BaseURL: api.server.URL, BotToken: "1234:secret-token", ChatID: "-100123", Clock: func() time.Time { return testNow }})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	buttons := n.Buttons(sampleFacts())

	err = n.EditMessage(context.Background(), Edit{
		ChatID:    "-100123",
		MessageID: 12,
		Body:      Message{Text: "done", ParseMode: ParseModeHTML, Buttons: buttons},
	})
	if err != nil {
		t.Fatalf("EditMessage: %v", err)
	}
	_, body := api.last(t)
	var sent editMessageBody
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
	if sent.ReplyMarkup == nil || len(sent.ReplyMarkup.InlineKeyboard) == 0 {
		t.Fatalf("sent = %+v, want buttons", sent)
	}
	for _, row := range sent.ReplyMarkup.InlineKeyboard {
		if strings.Contains(row[0].CallbackData, "secret-token") {
			t.Errorf("callback data carries the credential: %q", row[0].CallbackData)
		}
	}
}

func TestEditMessage_DropsAButtonWithNoToken(t *testing.T) {
	// An unsigned button would be refused when pressed, so it is not shown.
	api := startBot(t, `{"ok":true,"result":{"message_id":12}}`)
	n := listenNotifier(t, api, 0)

	err := n.EditMessage(context.Background(), Edit{
		ChatID:    "1",
		MessageID: 12,
		Body:      Message{Text: "x", Buttons: []Button{{Label: "Open run", Action: ActionOpenRun, RunID: "r1"}}},
	})
	if err != nil {
		t.Fatalf("EditMessage: %v", err)
	}
	_, body := api.last(t)
	var sent editMessageBody
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
	if sent.ReplyMarkup != nil {
		t.Errorf("sent = %+v, want no markup for an unsigned button", sent)
	}
}

func TestAnswerCallbackQuery_IdentifiesThePress(t *testing.T) {
	api := startBot(t, `{"ok":true,"result":true}`)
	n := listenNotifier(t, api, 0)

	if err := n.AnswerCallbackQuery(context.Background(), "q9", "👀 Opening run-1."); err != nil {
		t.Fatalf("AnswerCallbackQuery: %v", err)
	}
	method, body := api.last(t)
	if method != "answerCallbackQuery" {
		t.Errorf("method = %q, want answerCallbackQuery", method)
	}
	var sent answerCallbackBody
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
	if sent.CallbackQueryID != "q9" {
		t.Errorf("sent = %+v, want the press it is answering", sent)
	}
	if sent.Text != "👀 Opening run-1." {
		t.Errorf("toast = %q", sent.Text)
	}
}

func TestEveryCall_CarriesTheCredentialInThePathAndNowhereElse(t *testing.T) {
	// Every method the newsroom calls must put the token in the path. A method
	// that put it in the body would leak it to whatever logs a request body.
	cases := map[string]func(context.Context, *Notifier) error{
		"getUpdates": func(ctx context.Context, n *Notifier) error {
			_, err := n.ReceiveUpdates(ctx, 0)
			return err
		},
		"editMessageText": func(ctx context.Context, n *Notifier) error {
			return n.EditMessage(ctx, Edit{ChatID: "1", MessageID: 2, Body: Message{Text: "x"}})
		},
		"answerCallbackQuery": func(ctx context.Context, n *Notifier) error {
			return n.AnswerCallbackQuery(ctx, "q", "ok")
		},
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			api := startBot(t, "")
			n := listenNotifier(t, api, 0)
			if err := call(context.Background(), n); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			api.mu.Lock()
			defer api.mu.Unlock()
			if api.tokens[0] != "1234:secret-token" {
				t.Errorf("token = %q", api.tokens[0])
			}
			if strings.Contains(api.bodies[0], "secret-token") {
				t.Errorf("the credential is in the body: %s", api.bodies[0])
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Redaction across methods
// ---------------------------------------------------------------------------

func TestRedactURL_ScrubsTheTokenOfAnyMethod(t *testing.T) {
	// Scrubbing by method name would leave the token in place for every method
	// except the one the scrubber names.
	for _, raw := range []string{
		`Post "https://api.telegram.org/bot1234:secret-token/getUpdates": EOF`,
		`Post "https://api.telegram.org/bot1234:secret-token/editMessageText": EOF`,
		`Post "https://api.telegram.org/bot1234:secret-token/answerCallbackQuery": EOF`,
	} {
		got := redactURL(errors.New(raw)).Error()
		if strings.Contains(got, "secret-token") {
			t.Errorf("redactURL(%q) = %q, want the token scrubbed", raw, got)
		}
		if !strings.Contains(got, "/bot<redacted>/") {
			t.Errorf("redactURL(%q) = %q, want the scrubbed path", raw, got)
		}
		// The method survives: it is how an operator tells a failed poll from a
		// failed send.
		if !strings.HasSuffix(got, `": EOF`) {
			t.Errorf("redactURL(%q) = %q, want the tail kept", raw, got)
		}
	}
}

func TestRedactURL_LeavesAnErrorThatCarriesNoURL(t *testing.T) {
	got := redactURL(errors.New("the network is down")).Error()
	if got != "the network is down" {
		t.Errorf("= %q, want it untouched", got)
	}
}
