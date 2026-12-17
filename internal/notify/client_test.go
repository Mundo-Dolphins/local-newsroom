package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestSendRun_PostsTheMessageAndReturnsTheID(t *testing.T) {
	api := startFake(t)
	n := testNotifier(t, api, testNow)

	id, err := n.SendRun(context.Background(), sampleFacts())
	if err != nil {
		t.Fatalf("SendRun: %v", err)
	}
	if id != "42" {
		t.Errorf("message id = %q, want 42", id)
	}
	got := api.last(t)
	if got.ChatID != "-100123" {
		t.Errorf("chat = %q", got.ChatID)
	}
	if got.ParseMode != ParseModeHTML {
		t.Errorf("parse mode = %q", got.ParseMode)
	}
	if !strings.Contains(got.Text, "Run finished") {
		t.Errorf("text:\n%s", got.Text)
	}
	if got.ReplyMarkup == nil || len(got.ReplyMarkup.InlineKeyboard) == 0 {
		t.Error("a finished run's message must carry buttons")
	}
}

func TestSendRun_CarriesTheBotTokenInThePathAndNowhereElse(t *testing.T) {
	api := startFake(t)
	n := testNotifier(t, api, testNow)

	if _, err := n.SendRun(context.Background(), sampleFacts()); err != nil {
		t.Fatalf("SendRun: %v", err)
	}
	if got := api.tokenAt(t, 0); got != "1234:secret-token" {
		t.Errorf("the token did not reach the bot api as %q", got)
	}
	// The body is the only thing that could leak the credential into a payload
	// a proxy or a log records.
	body, err := json.Marshal(api.last(t))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(body), "secret-token") {
		t.Errorf("the bot token is in the request body: %s", body)
	}
}

func TestSendRun_AttachesEveryButtonAsItsOwnRow(t *testing.T) {
	api := startFake(t)
	n := testNotifier(t, api, testNow)

	if _, err := n.SendRun(context.Background(), sampleFacts()); err != nil {
		t.Fatalf("SendRun: %v", err)
	}
	msg := api.last(t)
	rows := msg.ReplyMarkup.InlineKeyboard
	if len(rows) == 0 {
		t.Fatal("the message carries no buttons")
	}
	want := ButtonsFor(sampleFacts())
	if len(rows) != len(want) {
		t.Fatalf("got %d rows, want %d buttons", len(rows), len(want))
	}
	for i, row := range rows {
		if len(row) != 1 {
			t.Errorf("row %d has %d buttons; a row is one button", i, len(row))
		}
		if row[0].Text != want[i].Label {
			t.Errorf("row %d says %q, the button says %q", i, row[0].Text, want[i].Label)
		}
		// The callback data must be the signed token, never the action name:
		// a client that could edit the action would be driving the newsroom.
		if row[0].CallbackData == "" {
			t.Errorf("row %d carries no callback data", i)
		}
		if row[0].CallbackData == string(want[i].Action) {
			t.Errorf("row %d sends the bare action name", i)
		}
	}
}

func TestMarshalSendMessage_DropsAButtonThatCannotBeVerified(t *testing.T) {
	out, err := marshalSendMessage(Message{
		ChatID: "1",
		Text:   "x",
		Buttons: []Button{
			{Label: "unsigned", Action: ActionCancel, RunID: "r1"},
			{Label: "signed", Action: ActionCancel, RunID: "r1", Token: "abc.def"},
		},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(out, "unsigned") {
		t.Errorf("an unverifiable button was sent: %s", out)
	}
	if !strings.Contains(out, "signed") {
		t.Errorf("the verifiable button was dropped: %s", out)
	}
}

func TestMarshalSendMessage_SendsNoKeyboardWhenEveryButtonIsUnsigned(t *testing.T) {
	out, err := marshalSendMessage(Message{ChatID: "1", Text: "x", Buttons: []Button{{Label: "a"}}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(out, "reply_markup") {
		t.Errorf("an empty keyboard was sent: %s", out)
	}
}

func TestSend_DefaultsToTheConfiguredChat(t *testing.T) {
	api := startFake(t)
	n := testNotifier(t, api, testNow)

	if _, err := n.send(context.Background(), Message{Text: "x"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := api.last(t); got.ChatID != "-100123" {
		t.Errorf("chat = %q, want the configured one", got.ChatID)
	}
}

func TestSend_LetsACallerNameAnotherChat(t *testing.T) {
	api := startFake(t)
	n := testNotifier(t, api, testNow)

	if _, err := n.send(context.Background(), Message{ChatID: "-999", Text: "x"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := api.last(t); got.ChatID != "-999" {
		t.Errorf("chat = %q, want the one the caller named", got.ChatID)
	}
}

func TestSend_ReportsAFailedBotAPIWithoutTheCredential(t *testing.T) {
	api := startFake(t)
	api.status = http.StatusUnauthorized
	api.response = `{"ok":false,"error_code":401,"description":"Unauthorized"}`
	n := testNotifier(t, api, testNow)

	_, err := n.SendRun(context.Background(), sampleFacts())
	if err == nil {
		t.Fatal("a refused message must be reported")
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Errorf("the error carries the bot token: %v", err)
	}
	if !strings.Contains(err.Error(), "Unauthorized") {
		t.Errorf("the bot api's own words are missing: %v", err)
	}
}

func TestSend_ReportsAOutOfServiceBotAPIAsSuch(t *testing.T) {
	api := startFake(t)
	api.status = http.StatusBadGateway
	api.response = `<html>gateway</html>`
	n := testNotifier(t, api, testNow)

	_, err := n.SendRun(context.Background(), sampleFacts())
	if err == nil {
		t.Fatal("a 502 must be reported")
	}
	if !strings.Contains(err.Error(), "502") {
		t.Errorf("error = %v", err)
	}
	if strings.Contains(err.Error(), "<html>") {
		t.Errorf("an HTML error page was quoted back: %v", err)
	}
}

func TestSend_ReportsARefusalThatIsNotJSON(t *testing.T) {
	api := startFake(t)
	api.response = "not json at all"
	n := testNotifier(t, api, testNow)

	if _, err := n.SendRun(context.Background(), sampleFacts()); err == nil {
		t.Fatal("a body that is not the envelope must be reported")
	}
}

func TestSend_ReportsAnEnvelopeThatSaysNo(t *testing.T) {
	api := startFake(t)
	api.response = `{"ok":false,"description":"chat not found"}`
	n := testNotifier(t, api, testNow)

	_, err := n.SendRun(context.Background(), sampleFacts())
	if err == nil || !strings.Contains(err.Error(), "chat not found") {
		t.Fatalf("err = %v", err)
	}
}

func TestSend_CutsAHugeErrorBody(t *testing.T) {
	api := startFake(t)
	api.status = http.StatusBadRequest
	api.response = strings.Repeat("x", maxErrorBodyBytes*3)
	n := testNotifier(t, api, testNow)

	_, err := n.SendRun(context.Background(), sampleFacts())
	if err == nil {
		t.Fatal("a 400 must be reported")
	}
	if len(err.Error()) > maxErrorBodyBytes+200 {
		t.Errorf("the error is %d bytes; the body bound did not hold", len(err.Error()))
	}
}

func TestSendTest_SaysItIsATest(t *testing.T) {
	api := startFake(t)
	n := testNotifier(t, api, testNow)

	id, err := n.SendTest(context.Background())
	if err != nil {
		t.Fatalf("SendTest: %v", err)
	}
	if id != "42" {
		t.Errorf("message id = %q", id)
	}
	msg := api.last(t)
	if !strings.Contains(msg.Text, "Newsroom notify test") {
		t.Errorf("text:\n%s", msg.Text)
	}
	if !strings.Contains(msg.Text, "No run produced it") {
		t.Errorf("a test message must say no run produced it:\n%s", msg.Text)
	}
	if msg.ReplyMarkup != nil {
		t.Error("a test message must carry no buttons")
	}
}

func TestRedactURL_StripsTheCredential(t *testing.T) {
	err := redactURL(errString("Post \"https://api.telegram.org/bot1234:abcd/sendMessage\": dial tcp"))
	if strings.Contains(err.Error(), "1234:abcd") {
		t.Errorf("the credential survived: %v", err)
	}
	if !strings.Contains(err.Error(), "redacted") {
		t.Errorf("error = %v", err)
	}
}

func TestRedactURL_LeavesACleanErrorAlone(t *testing.T) {
	err := redactURL(context.DeadlineExceeded)
	if err.Error() != context.DeadlineExceeded.Error() {
		t.Errorf("error = %v", err)
	}
	if redactURL(nil) != nil {
		t.Error("redactURL(nil) must be nil")
	}
}

func TestRedactURL_ScrubsTheMessageAndKeepsTheCause(t *testing.T) {
	// Redaction and error inspection must not be a trade. The message is the
	// part that carries the credential; the chain is the part that tells the
	// caller what to advise the operator to do about it.
	cause := fmt.Errorf("dial tcp: lookup api.telegram.org: %w", context.DeadlineExceeded)
	wrapped := fmt.Errorf("Post %q: %w", "http://127.0.0.1:1/bot1234:secret/sendMessage", cause)

	got := redactURL(wrapped)
	if strings.Contains(got.Error(), "1234:secret") {
		t.Errorf("the scrubbed message still carries the token: %q", got.Error())
	}
	if !strings.Contains(got.Error(), "<redacted>") {
		t.Errorf("the scrubbed message does not say it was scrubbed: %q", got.Error())
	}
	if !errors.Is(got, context.DeadlineExceeded) {
		t.Error("the cause must survive redaction")
	}
	if redactURL(nil) != nil {
		t.Error("nil must stay nil")
	}
	// An error with nothing to scrub comes back scrubbed-looking but intact.
	plain := errors.New("nothing to see here")
	if redactURL(plain).Error() != plain.Error() {
		t.Errorf("an error with no URL was altered: %q", redactURL(plain).Error())
	}
	if !errors.Is(redactURL(plain), plain) {
		t.Error("an error with no URL must still unwrap to itself")
	}
}

// errString is an error carrying a message, so a test can build one that looks
// like an http client failure.
type errString string

func (e errString) Error() string { return string(e) }

func TestTruncate_CutsOnACharacterBoundary(t *testing.T) {
	// The cut has to land *before* a character that is already underway. At n=3
	// the byte at the cut is a lead byte and there is nothing to walk back off;
	// at n=2 it is the second half of "é", which is the case that splits a
	// character if the walk-back is missing.
	for _, n := range []int{1, 2, 3, 4} {
		got := truncate("aéíöu", n)
		if !utf8Valid(got) {
			t.Errorf("truncate(%d) produced invalid UTF-8: %q", n, got)
		}
		if len(got) > n {
			t.Errorf("truncate(%d) returned %d bytes", n, len(got))
		}
	}
	if got := truncate("aéíöu", 2); got != "a" {
		t.Errorf("truncate(\"aéíöu\", 2) = %q, want %q", got, "a")
	}
	if got := truncate("aéíöu", 4); got != "aé" {
		t.Errorf("truncate(\"aéíöu\", 4) = %q, want %q", got, "aé")
	}
	if truncate("abc", 10) != "abc" {
		t.Error("a short string must come back whole")
	}
}

func TestParseBaseURL_TrimsTheTrailingSlash(t *testing.T) {
	got, err := parseBaseURL("https://api.telegram.org/")
	if err != nil {
		t.Fatalf("parseBaseURL: %v", err)
	}
	if got != "https://api.telegram.org" {
		t.Errorf("got %q", got)
	}
}

func TestSend_UsesTheConfiguredBaseURL(t *testing.T) {
	api := startFake(t)
	n, err := New(Config{BaseURL: api.server.URL + "/", BotToken: "tok", ChatID: "1"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := n.SendTest(context.Background()); err != nil {
		t.Fatalf("SendTest: %v", err)
	}
	if api.tokenAt(t, 0) != "tok" {
		t.Errorf("the trailing slash produced a malformed path: %q", api.tokenAt(t, 0))
	}
}

func TestSend_ReportsACancelledContext(t *testing.T) {
	api := startFake(t)
	n := testNotifier(t, api, testNow)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := n.SendRun(ctx, sampleFacts())
	if err == nil {
		t.Fatal("a cancelled send must be reported")
	}
	// A transport failure arrives wrapped in a *url.Error, which names the URL
	// it failed on — and this package's URL is /bot<token>/sendMessage.
	// Reporting the error unwrapped is reporting the credential.
	if strings.Contains(err.Error(), "secret-token") {
		t.Errorf("the transport error carries the bot token: %v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("the cause must survive redaction: %v", err)
	}
}

func TestSend_ReportsAnUnreachableBotAPIWithoutTheCredential(t *testing.T) {
	// A server that is not there produces a different error shape from one that
	// answers badly: a dial failure, with the request URL inside it. This is the
	// shape the redaction exists for, and it is the shape a newsroom on a home
	// network sees when the network is down.
	api := startFake(t)
	api.server.Close()
	n := testNotifier(t, api, testNow)

	_, err := n.SendRun(context.Background(), sampleFacts())
	if err == nil {
		t.Fatal("an unreachable bot api must be reported")
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Errorf("the dial error carries the bot token: %v", err)
	}
}

func TestNew_TrimsTheCredentialsItStores(t *testing.T) {
	n, err := New(Config{BotToken: " 1234:x ", ChatID: " -100123 "})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if n.cfg.BotToken != "1234:x" || n.cfg.ChatID != "-100123" {
		t.Errorf("stored (%q, %q)", n.cfg.BotToken, n.cfg.ChatID)
	}
	// The signature is keyed with the token, so an untrimmed token would make a
	// button signed with one spelling fail to verify against the other.
	if _, _, _, _, ok := ParseToken(n.cfg.BotToken, SignToken(n.cfg.BotToken, "r", ActionReview, "", testNow)); !ok {
		t.Error("a trimmed token does not verify")
	}
}
