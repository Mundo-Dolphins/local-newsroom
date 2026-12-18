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

// fakeTelegram is a stand-in Bot API. It records what it was asked to send and
// answers whatever the test told it to answer.
type fakeTelegram struct {
	mu       sync.Mutex
	sent     []sendMessageBody
	paths    []string
	tokens   []string
	status   int
	response string
	// server is the fake's own address, so a notifier can be pointed at it.
	server *httptest.Server
}

// startFake boots a fake Bot API and closes it with the test.
func startFake(t *testing.T) *fakeTelegram {
	t.Helper()
	f := &fakeTelegram{}
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	f.server = srv
	return f
}

func (f *fakeTelegram) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		// The path is /bot<token>/sendMessage; the token is recovered here so
		// the test can assert the credential arrived and nowhere else.
		f.mu.Lock()
		f.tokens = append(f.tokens, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/bot"), "/sendMessage"))
		f.mu.Unlock()

		var body sendMessageBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.sent = append(f.sent, body)
		status, response := f.status, f.response
		f.mu.Unlock()

		if status == 0 {
			status = http.StatusOK
		}
		if response == "" {
			response = `{"ok":true,"result":{"message_id":42}}`
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(response))
	}
}

func (f *fakeTelegram) last(t *testing.T) sendMessageBody {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) == 0 {
		t.Fatal("the bot api was never called")
	}
	return f.sent[len(f.sent)-1]
}

func (f *fakeTelegram) tokenAt(t *testing.T, i int) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.tokens) {
		t.Fatalf("the bot api was called %d times, wanted index %d", len(f.tokens), i)
	}
	return f.tokens[i]
}

// testNotifier builds a notifier pointed at a fake Bot API with a fixed clock.
func testNotifier(t *testing.T, api *fakeTelegram, now time.Time) *Notifier {
	t.Helper()
	n, err := New(Config{
		BaseURL:  api.server.URL,
		BotToken: "1234:secret-token",
		ChatID:   "-100123",
		Clock:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return n
}

var testNow = time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)

func sampleFacts() RunFacts {
	return RunFacts{
		RunID:      "run-2026-12-17",
		Topic:      "Dolphins & <b>HTML</b>",
		Recipe:     "daily-dolphins",
		Status:     StatusSucceeded,
		Ready:      true,
		Reason:     "ready: 12 sources, no findings",
		FinishedAt: testNow,
		Artifact:   "Two dolphins were seen off Palma.\n\nThe count came from the 2026 survey.",
		Findings: []Finding{
			{Check: "numbers", Field: "post", Post: 1, Message: "the figure 42 does not appear in any source"},
		},
		Warnings: []string{"one source could not be fetched"},
	}
}

// ---------------------------------------------------------------------------
// Configuration
// ---------------------------------------------------------------------------

func TestNew_RefusesANotifierThatCannotSend(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want error
	}{
		{"no token", Config{ChatID: "1"}, ErrNoToken},
		{"neither", Config{}, ErrNoToken},
		{"blank token", Config{BotToken: "   ", ChatID: "1"}, ErrNoToken},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.cfg); !errors.Is(err, tc.want) {
				t.Fatalf("New() err = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestSend_RefusesAChatWithNoDestination checks the requirement moved with the
// thing that has it.
//
// A notifier that only listens has no chat of its own, so New cannot refuse one
// without making the chat surface impossible to build. The refusal therefore
// sits on the send: a message with nowhere to go is refused here rather than by
// Telegram, and before a request is spent on being told.
func TestSend_RefusesAChatWithNoDestination(t *testing.T) {
	n, err := New(Config{BotToken: "1234:x"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := n.SendTest(context.Background()); !errors.Is(err, ErrNoChat) {
		t.Fatalf("SendTest() err = %v, want %v", err, ErrNoChat)
	}
}

func TestNew_RefusesABaseURLThatIsNotAnEndpoint(t *testing.T) {
	cases := []string{
		"not a url",
		"ftp://api.telegram.org",
		"/relative",
		"https://api.telegram.org/?token=x",
		"https://user:pass@api.telegram.org",
		"https://api.telegram.org/#frag",
	}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			_, err := New(Config{BaseURL: raw, BotToken: "1234:x", ChatID: "1"})
			if !errors.Is(err, ErrBadBaseURL) {
				t.Fatalf("New(%q) err = %v, want %v", raw, err, ErrBadBaseURL)
			}
		})
	}
}

func TestNew_DefaultsTheEndpointTimeoutAndTTL(t *testing.T) {
	n, err := New(Config{BotToken: "1234:x", ChatID: "1"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if n.cfg.BaseURL != DefaultBaseURL {
		t.Errorf("BaseURL = %q, want %q", n.cfg.BaseURL, DefaultBaseURL)
	}
	if n.cfg.Timeout != DefaultTimeout {
		t.Errorf("Timeout = %v, want %v", n.cfg.Timeout, DefaultTimeout)
	}
	if n.TTL() != DefaultCallbackTTL {
		t.Errorf("TTL = %v, want %v", n.TTL(), DefaultCallbackTTL)
	}
}

func TestConfigured_IsTheQuestionTheRunPathAsks(t *testing.T) {
	cases := []struct {
		cfg  Config
		want bool
	}{
		{Config{}, false},
		{Config{BotToken: "1234:x"}, false},
		{Config{ChatID: "1"}, false},
		{Config{BotToken: "  ", ChatID: "1"}, false},
		{Config{BotToken: "1234:x", ChatID: "1"}, true},
	}
	for _, tc := range cases {
		if got := Configured(tc.cfg); got != tc.want {
			t.Errorf("Configured(%+v) = %v, want %v", tc.cfg, got, tc.want)
		}
	}
}

// ---------------------------------------------------------------------------
// Message rendering
// ---------------------------------------------------------------------------

func TestRender_FinishedRunCarriesEverythingAReaderActsOn(t *testing.T) {
	facts := sampleFacts()
	msg, err := Render(facts, nil)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, want := range []string{
		"Run finished",
		"Dolphins &amp; &lt;b&gt;HTML&lt;/b&gt;", // escaped, not markup
		"daily-dolphins",
		"✅ ready: 12 sources, no findings",
		"<b>Fact check</b>",
		"post 2 · post: the figure 42 does not appear in any source",
		"<b>Article</b>",
		"Two dolphins were seen off Palma.",
		"test2026-12-17T09:30:00Z"[4:], // the finish time is rendered
	} {
		if !strings.Contains(msg.Text, want) {
			t.Errorf("message is missing %q:\n%s", want, msg.Text)
		}
	}
	if msg.ParseMode != ParseModeHTML {
		t.Errorf("ParseMode = %q, want %q", msg.ParseMode, ParseModeHTML)
	}
}

func TestRender_FailedRunSaysItFailedAndShowsWhy(t *testing.T) {
	facts := sampleFacts()
	facts.Status = StatusFailed
	facts.Ready = false
	facts.Reason = ""
	facts.Artifact = ""
	facts.Errors = []string{"llm: the endpoint answered 500"}
	msg, err := Render(facts, nil)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(msg.Text, "Run failed") {
		t.Errorf("a failed run must say so:\n%s", msg.Text)
	}
	if !strings.Contains(msg.Text, "⚠️ Not ready") {
		t.Errorf("a failed run is not ready:\n%s", msg.Text)
	}
	if !strings.Contains(msg.Text, "llm: the endpoint answered 500") {
		t.Errorf("the failure reason is missing:\n%s", msg.Text)
	}
	if strings.Contains(msg.Text, "<b>Article</b>") {
		t.Errorf("a run with no article must not invent one:\n%s", msg.Text)
	}
}

func TestRender_CancelledRunSaysSo(t *testing.T) {
	facts := sampleFacts()
	facts.Status = StatusCancelled
	msg, err := Render(facts, nil)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(msg.Text, "Run cancelled") {
		t.Errorf("message:\n%s", msg.Text)
	}
}

func TestRender_RefusesARunWithNoID(t *testing.T) {
	facts := sampleFacts()
	facts.RunID = "  "
	if _, err := Render(facts, nil); err == nil {
		t.Fatal("a message with no run id cannot be acted on; Render should refuse")
	}
}

func TestRender_EscapesEverythingArticleTextCouldInject(t *testing.T) {
	facts := sampleFacts()
	facts.Artifact = `<script>alert("x")</script> & <b>bold</b>`
	msg, err := Render(facts, nil)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if strings.Contains(msg.Text, "<script>") || strings.Contains(msg.Text, "<b>bold</b>") {
		t.Errorf("article text became markup:\n%s", msg.Text)
	}
	for _, want := range []string{"&lt;script&gt;", "&amp;", "&lt;b&gt;bold&lt;/b&gt;"} {
		if !strings.Contains(msg.Text, want) {
			t.Errorf("missing %q:\n%s", want, msg.Text)
		}
	}
}

func TestRender_CutsTheArticleOnACharacterBoundary(t *testing.T) {
	facts := sampleFacts()
	// A long article of multi-byte characters: cutting mid-character would
	// produce a message that looks broken rather than cut.
	facts.Artifact = strings.Repeat(" Dolphin — ", 400)
	msg, err := Render(facts, nil)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !utf8Valid(msg.Text) {
		t.Error("the cut message is not valid UTF-8: a half character leaked through")
	}
	if !strings.Contains(msg.Text, "cut for length") {
		t.Errorf("a cut message must say it was cut:\n%s", msg.Text)
	}
}

func TestRender_ShortArticleIsNotMarkedCut(t *testing.T) {
	msg, err := Render(sampleFacts(), nil)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if strings.Contains(msg.Text, "cut for length") {
		t.Errorf("a short article must not be marked cut:\n%s", msg.Text)
	}
}

func TestRender_ListsOnlyAFewFindingsAndSaysHowManyItLeft(t *testing.T) {
	facts := sampleFacts()
	facts.Findings = nil
	for i := 0; i < 12; i++ {
		facts.Findings = append(facts.Findings, Finding{Check: "numbers", Field: "post", Post: i, Message: "finding"})
	}
	msg, err := Render(facts, nil)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	// maxListItems findings, the "and N more" line, and the one warning the
	// sample facts carry.
	wantBullets := maxListItems + 2
	if got := strings.Count(msg.Text, "• "); got != wantBullets {
		t.Errorf("expected %d bullets, got %d:\n%s", wantBullets, got, msg.Text)
	}
	if !strings.Contains(msg.Text, "and 7 more") {
		t.Errorf("the count of what was left out is missing:\n%s", msg.Text)
	}
}

func TestFindingLocateNamesWhereItWas(t *testing.T) {
	cases := []struct {
		f    Finding
		want string
	}{
		{Finding{Post: 2, Field: "post"}, "post 3 · post"},
		// Post 0 is the first post, not "no post": the sentinel is -1, which
		// is what the fact-check report writes for a finding outside a post.
		{Finding{Post: 0}, "post 1"},
		{Finding{Post: -1, Field: "title"}, "title"},
		{Finding{Post: -1}, "artifact"},
	}
	for _, tc := range cases {
		if got := tc.f.Locate(); got != tc.want {
			t.Errorf("Locate() = %q, want %q", got, tc.want)
		}
	}
}

func TestRender_EscapesTheVerdictReason(t *testing.T) {
	// The reason comes from the review package, and a review reason is built
	// from run text. Unescaped, a "<b>" in a run would bold half the message
	// and a bare "&" could merge into an entity the sender never wrote.
	f := sampleFacts()
	f.Reason = "blocked by <b>markup</b> & <i>entities</i>"
	msg, err := Render(f, nil)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if strings.Contains(msg.Text, "<b>markup</b>") {
		t.Errorf("the reason was not escaped: %s", msg.Text)
	}
	for _, want := range []string{"&lt;b&gt;", "&amp;", "&lt;i&gt;"} {
		if !strings.Contains(msg.Text, want) {
			t.Errorf("missing %q in %s", want, msg.Text)
		}
	}
}

func TestRender_EscapesAFindingMessage(t *testing.T) {
	// A finding quotes the article, and the article is the operator's own text.
	// Markup in a finding is markup in the message.
	f := sampleFacts()
	f.Findings = []Finding{{
		Check:   "quote",
		Post:    2,
		Message: "claim \u201c<b>bold</b> & \u201cfake\u201d\u201d is not in a source",
	}}
	msg, err := Render(f, nil)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if strings.Contains(msg.Text, "<b>bold</b>") {
		t.Errorf("the finding message was not escaped: %s", msg.Text)
	}
	if !strings.Contains(msg.Text, "&lt;b&gt;bold&lt;/b&gt;") {
		t.Errorf("the escaped finding message is missing: %s", msg.Text)
	}
}

func utf8Valid(s string) bool {
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c&0x80 == 0:
			i++
		case c&0xE0 == 0xC0:
			if i+1 >= len(s) || s[i+1]&0xC0 != 0x80 {
				return false
			}
			i += 2
		case c&0xF0 == 0xE0:
			if i+2 >= len(s) || s[i+1]&0xC0 != 0x80 || s[i+2]&0xC0 != 0x80 {
				return false
			}
			i += 3
		default:
			return false
		}
	}
	return true
}
