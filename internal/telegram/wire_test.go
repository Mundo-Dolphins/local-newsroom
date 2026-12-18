package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
)

// This file drives the real notifier against a fake Bot API.
//
// Everything else in this package answers the surface at the Bot seam, which is
// the right place for behaviour: which chat got the answer, whether a followed
// run edited one message or ten, whether a press was answered at all. What none
// of those can catch is the seam itself being wrong — a method name, a path, a
// field the wire does not carry — and that is exactly what a real client and a
// fake Telegram in front of it prove.

// wireBot is a fake Telegram API in front of the real notifier.
type wireBot struct {
	mu      sync.Mutex
	methods []string
	bodies  []map[string]any
	server  *httptest.Server
	// updates is what the next poll returns; later polls return nothing.
	updates []any
	// answers records the text of every answerCallbackQuery.
	answers []string
}

func startWireBot(t *testing.T, updates []any) *wireBot {
	t.Helper()
	w := &wireBot{updates: updates}
	w.server = httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Errorf("decoding the request body: %v", err)
		}
		method := strings.TrimPrefix(req.URL.Path, "/bot")
		if i := strings.Index(method, "/"); i >= 0 {
			method = method[i+1:]
		}
		w.mu.Lock()
		w.methods = append(w.methods, method)
		w.bodies = append(w.bodies, body)
		w.mu.Unlock()

		res.Header().Set("Content-Type", "application/json")
		switch method {
		case "getWebhookInfo":
			_, _ = res.Write([]byte(`{"ok":true,"result":{"url":""}}`))
		case "getUpdates":
			w.mu.Lock()
			batch := w.updates
			w.updates = nil
			w.mu.Unlock()
			raw, err := json.Marshal(batch)
			if err != nil {
				t.Errorf("marshalling the batch: %v", err)
			}
			_, _ = res.Write([]byte(`{"ok":true,"result":` + string(raw) + `}`))
		case "sendMessage":
			_, _ = res.Write([]byte(`{"ok":true,"result":{"message_id":77}}`))
		case "editMessageText":
			_, _ = res.Write([]byte(`{"ok":true,"result":true}`))
		case "answerCallbackQuery":
			var b map[string]any
			if err := json.Unmarshal(w.bodyOf(len(w.methods)-1), &b); err == nil {
				if text, ok := b["text"].(string); ok {
					w.mu.Lock()
					w.answers = append(w.answers, text)
					w.mu.Unlock()
				}
			}
			_, _ = res.Write([]byte(`{"ok":true,"result":true}`))
		default:
			_, _ = res.Write([]byte(`{"ok":false,"error_code":400,"description":"unexpected method"` + "}" + method + `"`))
		}
	}))
	t.Cleanup(w.server.Close)
	return w
}

func (w *wireBot) bodyOf(i int) []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	raw, err := json.Marshal(w.bodies[i])
	if err != nil {
		return nil
	}
	return raw
}

func (w *wireBot) saw(method string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, m := range w.methods {
		if m == method {
			n++
		}
	}
	return n
}

func (w *wireBot) lastAnswers(t *testing.T) []string {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.answers...)
}

// rawMessage builds one message update in Telegram's wire shape.
func rawMessage(updateID int64, chatID int64, userID int64, messageID int64, text string) map[string]any {
	return map[string]any{
		"update_id": updateID,
		"message": map[string]any{
			"message_id": messageID,
			"from":       map[string]any{"id": userID},
			"chat":       map[string]any{"id": chatID},
			"text":       text,
		},
	}
}

// newWireChat builds the chat surface over a real notifier pointed at the fake.
func newWireChat(t *testing.T, w *wireBot, rows ...Binding) (*Chat, *notify.Notifier, *fakeService) {
	t.Helper()
	n, err := notify.New(notify.Config{
		BaseURL:     w.server.URL,
		BotToken:    "wire-token",
		ChatID:      "555",
		PollTimeout: time.Second,
	})
	if err != nil {
		t.Fatalf("notify.New: %v", err)
	}
	table, err := NewTable(rows)
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	svc := baseService()
	chat, err := NewChat(Config{Table: table, Service: svc, Publisher: svc, Bot: n, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	return chat, n, svc
}

func TestOverTheWire_ThePollAsksForWhatTheNewsroomCanActOn(t *testing.T) {
	w := startWireBot(t, []any{})
	chat, _, _ := newWireChat(t, w, Binding{ChatID: "100", Profile: "javi"})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- chat.Run(ctx) }()

	waitFor(t, 2*time.Second, func() bool { return w.saw("getUpdates") >= 1 })
	cancel()
	<-done

	if w.saw("getWebhookInfo") != 1 {
		t.Errorf("getWebhookInfo called %d times, want the delivery check exactly once", w.saw("getWebhookInfo"))
	}
	// The poll asks for a bounded batch, because a backlog of ten thousand
	// updates would turn one reply into an hour of work.
	w.mu.Lock()
	defer w.mu.Unlock()
	var poll map[string]any
	for _, b := range w.bodies {
		if _, ok := b["limit"]; ok {
			poll = b
		}
	}
	if poll == nil {
		t.Fatal("no poll was sent")
	}
	if limit, ok := poll["limit"].(float64); !ok || limit > 100 {
		t.Errorf("limit = %v, want a bounded batch", poll["limit"])
	}
	allowed, ok := poll["allowed_updates"].([]any)
	if !ok || len(allowed) != 2 {
		t.Errorf("allowed_updates = %v, want the two kinds the newsroom acts on", poll["allowed_updates"])
	}
}

func TestOverTheWire_ACommandFromABoundChatReachesTheChat(t *testing.T) {
	w := startWireBot(t, []any{rawMessage(11, 100, 42, 9, "/profiles")})
	chat, bot, _ := newWireChat(t, w, Binding{ChatID: "100", Profile: "javi"})

	// The batch is read straight off the wire and handled the way a poll would.
	updates, err := bot.ReceiveUpdates(context.Background(), 0)
	if err != nil {
		t.Fatalf("ReceiveUpdates: %v", err)
	}
	if len(updates) != 1 {
		t.Fatalf("updates = %+v, want one", updates)
	}
	if err := chat.Handle(context.Background(), updates[0]); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if w.saw("sendMessage") != 1 {
		t.Fatalf("sendMessage called %d times, want the answer", w.saw("sendMessage"))
	}
	// The reply is threaded under the message that asked, so in a group where two
	// people ask in the same minute the answer is visibly the answer to one of
	// them.
	w.mu.Lock()
	defer w.mu.Unlock()
	var found bool
	for _, b := range w.bodies {
		reply, ok := b["reply_parameters"].(map[string]any)
		if !ok {
			continue
		}
		if id, ok := reply["message_id"].(float64); ok && id == 9 {
			found = true
		}
	}
	if !found {
		t.Errorf("bodies = %v, want the reply threaded under message 9", w.bodies)
	}
}

func TestOverTheWire_APushedMessageCarriesNothingToThreadUnder(t *testing.T) {
	// A message about a finished run answers no question, so it carries no reply
	// parameters: an empty one would be a Telegram error.
	w := startWireBot(t, []any{})
	_, bot, _ := newWireChat(t, w, Binding{ChatID: "100", Profile: "javi"})

	if _, err := bot.SendText(context.Background(), "100", "hello", 0); err != nil {
		t.Fatalf("SendText: %v", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, b := range w.bodies {
		if _, ok := b["reply_parameters"]; ok {
			t.Errorf("body = %v, want no reply parameters", b)
		}
	}
}

func TestOverTheWire_AChatWithNoRowIsRefusedOverTheWire(t *testing.T) {
	w := startWireBot(t, []any{rawMessage(12, 999, 42, 10, "/profiles")})
	chat, bot, _ := newWireChat(t, w, Binding{ChatID: "100", Profile: "javi"})

	updates, err := bot.ReceiveUpdates(context.Background(), 0)
	if err != nil {
		t.Fatalf("ReceiveUpdates: %v", err)
	}
	if err := chat.Handle(context.Background(), updates[0]); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if w.saw("sendMessage") != 1 {
		t.Fatalf("sendMessage called %d times, want the refusal", w.saw("sendMessage"))
	}
	if svcOf(chat).profileCalls != 0 {
		t.Error("an unbound chat reached the newsroom's own profiles")
	}
}

func TestOverTheWire_APressIsVerifiedAndAnsweredOverTheWire(t *testing.T) {
	token := notify.SignToken("wire-token", "run-1", notify.ActionCancel, "", time.Now())
	w := startWireBot(t, []any{map[string]any{
		"update_id": 13,
		"callback_query": map[string]any{
			"id":      "q-1",
			"from":    map[string]any{"id": 42},
			"message": map[string]any{"message_id": 20, "chat": map[string]any{"id": 100}},
			"data":    token,
		},
	}})
	chat, bot, _ := newWireChat(t, w, Binding{ChatID: "100", Profile: "javi"})

	updates, err := bot.ReceiveUpdates(context.Background(), 0)
	if err != nil {
		t.Fatalf("ReceiveUpdates: %v", err)
	}
	if err := chat.Handle(context.Background(), updates[0]); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if w.saw("answerCallbackQuery") != 1 {
		t.Fatalf("answerCallbackQuery called %d times, want the press answered", w.saw("answerCallbackQuery"))
	}
	if svcOf(chat).cancelled != 1 {
		t.Errorf("cancelled = %d, want the press to cancel the run in flight", svcOf(chat).cancelled)
	}
	// The toast is the only confirmation an operator gets on a phone, and it is
	// the one thing a fake at the Bot seam cannot check was spelled right.
	if got := w.lastAnswers(t); len(got) != 1 || !strings.Contains(got[0], "run-1") {
		t.Errorf("answers = %v, want the toast to say what was cancelled", got)
	}
}

func TestOverTheWire_APressSignedWithAnotherTokenIsRefusedOverTheWire(t *testing.T) {
	// The token is keyed with the bot credential, so a press minted by another
	// newsroom — or a token rewritten by hand — does not verify.
	token := notify.SignToken("somebody-elses-token", "run-1", notify.ActionCancel, "", time.Now())
	w := startWireBot(t, []any{map[string]any{
		"update_id": 14,
		"callback_query": map[string]any{
			"id":      "q-2",
			"from":    map[string]any{"id": 42},
			"message": map[string]any{"message_id": 21, "chat": map[string]any{"id": 100}},
			"data":    token,
		},
	}})
	chat, bot, _ := newWireChat(t, w, Binding{ChatID: "100", Profile: "javi"})

	updates, err := bot.ReceiveUpdates(context.Background(), 0)
	if err != nil {
		t.Fatalf("ReceiveUpdates: %v", err)
	}
	err = chat.Handle(context.Background(), updates[0])
	if err == nil {
		t.Fatal("expected a press signed with another credential to be refused")
	}
	if w.saw("answerCallbackQuery") != 1 {
		t.Errorf("answerCallbackQuery called %d times, want the press answered either way", w.saw("answerCallbackQuery"))
	}
	if svcOf(chat).cancelled != 0 {
		t.Error("a press the newsroom could not verify cancelled a run")
	}
	// A button left showing nothing at all tells the operator the newsroom is
	// broken rather than that the press was refused, and a toast that says
	// "refused:" and stops there tells them the same thing by a different route.
	got := w.lastAnswers(t)
	if len(got) != 1 || !strings.HasPrefix(got[0], "⚠️") {
		t.Fatalf("answers = %v, want the refusal told to the operator", got)
	}
	if len([]rune(strings.TrimPrefix(got[0], "⚠️ "))) < 20 {
		t.Errorf("answer = %q, want it to say why the press was refused", got[0])
	}
}

func TestOverTheWire_AFollowerEditsOneMessageAndNotTen(t *testing.T) {
	w := startWireBot(t, []any{})
	chat, _, svc := newWireChat(t, w, Binding{ChatID: "100", Profile: "javi"})
	chat.followEvery = time.Millisecond
	svc.done = make(chan struct{})
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "running"}}
	svc.details["run-1"] = app.RunDetail{
		RunInfo: svc.runs[0],
		Stages:  []app.StageInfo{{Name: "discovery", Status: "running"}},
	}
	// The run moves while it is being followed: the message goes out first and
	// only then does the state change, so the edit is guaranteed to have
	// something new to say.
	go func() {
		waitFor(t, 2*time.Second, func() bool { return w.saw("sendMessage") >= 1 })
		svc.mu.Lock()
		svc.details["run-1"] = app.RunDetail{
			RunInfo: app.RunInfo{ID: "run-1", Profile: "javi", Status: "succeeded"},
			Stages:  []app.StageInfo{{Name: "discovery", Status: "succeeded"}},
		}
		svc.mu.Unlock()
		close(svc.done)
	}()

	update := notify.Update{ID: 20, Message: &notify.Incoming{ChatID: "100", UserID: "42", MessageID: 30, Text: "/follow run-1"}}
	if err := chat.Handle(context.Background(), update); err != nil {
		t.Fatalf("Handle: %v", err)
	}

	// One message is sent for the follow and then edited in place: a run on a
	// Raspberry Pi takes minutes, and one message per stage change would bury the
	// conversation.
	if got := w.saw("sendMessage"); got != 1 {
		t.Errorf("sendMessage called %d times, want the follow message once", got)
	}
	// And it edits that one message rather than sending a message per stage.
	if got := w.saw("editMessageText"); got != 1 {
		t.Errorf("editMessageText called %d times, want the one message edited once", got)
	}
	if got := w.saw("sendMessage"); got != 1 {
		t.Errorf("sendMessage called %d times, want no message per stage change", got)
	}
}

// waitFor polls a condition until it holds or the deadline passes.
func waitFor(t *testing.T, deadline time.Duration, cond func() bool) {
	t.Helper()
	end := time.After(deadline)
	for {
		if cond() {
			return
		}
		select {
		case <-end:
			t.Fatal("the condition never held")
		case <-time.After(5 * time.Millisecond):
		}
	}
}
