package main

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/spf13/cobra"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/audit"
	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// ---------------------------------------------------------------------------
// newsroom telegram history (issue #253)
// ---------------------------------------------------------------------------

// historyEnv is a workspace with a record in it and the settings that bound it.
type historyEnv struct {
	root string
	buf  *bytes.Buffer
}

// newHistoryEnv writes a record into a fresh workspace and returns the command's
// output buffer.
//
// The record is written through a real audit.Recorder over a real store rather
// than by hand, so the test reads the document the chat surface actually writes
// — including the sanitizing store the reader is built with.
func newHistoryEnv(t *testing.T, policy audit.Policy, events ...audit.Event) *historyEnv {
	t.Helper()
	root := t.TempDir()
	store, err := workspace.NewStore(root)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rec, err := audit.NewRecorder(store, audit.SourceChat, nil, policy)
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	rec.WithSecrets("SEKRET-TOKEN-VALUE")
	now := time.Now()
	for i, e := range events {
		e.Time = now.Add(-time.Duration(i) * time.Hour)
		if e.Source == "" {
			e.Source = audit.SourceChat
		}
		if e.ChatID == "" {
			e.ChatID = "191239431"
		}
		if e.Kind == "" {
			e.Kind = audit.KindMessage
		}
		if e.Outcome == "" {
			e.Outcome = audit.OutcomeAnswered
		}
		if err := rec.Record(context.Background(), e); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
	swapAppConfig(t, config.New(&config.File{Telegram: config.TelegramSection{
		AuditRetainDays: inumPtr(policy.RetainDays),
		AuditMaxRecords: inumPtr(policy.MaxRecords),
	}}, "test"))
	return &historyEnv{root: root, buf: &bytes.Buffer{}}
}

func inumPtr(v int) *int { return &v }

// run reads the record with the command's flags set directly and returns what
// was printed.
//
// The flags are set on the struct rather than parsed from arguments: the command
// is a subcommand of telegram, and driving it through rootCmd would run the
// global pre-run, which reloads the configuration this test installed.
func (h *historyEnv) run(t *testing.T, set ...func(*telegramHistoryFlags)) (string, error) {
	t.Helper()
	old := historyFlags
	f := telegramHistoryFlags{workspace: "default", root: h.root, days: defaultHistoryDays}
	for _, fn := range set {
		fn(&f)
	}
	historyFlags = f
	t.Cleanup(func() { historyFlags = old })

	// A fresh buffer per run: the table below runs the same workspace twice, and
	// an accumulating buffer would make every run look like it still showed the
	// previous one's records.
	h.buf = &bytes.Buffer{}
	cmd := &cobra.Command{}
	cmd.SetOut(h.buf)
	cmd.SetErr(h.buf)
	cmd.SetContext(context.Background())
	err := doTelegramHistory(cmd, nil)
	return h.buf.String(), err
}

// flag returns a setter for one flag, so a test names the flag it is changing
// rather than rebuilding the whole struct.
func flag(name string, value any) func(*telegramHistoryFlags) {
	return func(f *telegramHistoryFlags) {
		switch name {
		case "days":
			f.days = value.(int)
		case "chat":
			f.chat = value.(string)
		case "user":
			f.user = value.(string)
		case "outcome":
			f.outcome = value.(string)
		case "limit":
			f.limit = value.(int)
		case "root":
			f.root = value.(string)
		default:
			panic("unknown flag " + name)
		}
	}
}

func TestTelegramHistory_ReadsWhatTheChatsAsked(t *testing.T) {
	h := newHistoryEnv(t, audit.Policy{RetainDays: 30},
		audit.Event{Command: "/new", Payload: "/new dolphins", UserID: "42",
			RunID: "run-9", Outcome: audit.OutcomeStarted, Detail: "run run-9 started"},
		audit.Event{Payload: "hello", UserID: "42", Outcome: audit.OutcomeRefused, Detail: "I only act on commands"},
	)

	out, err := h.run(t)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	for _, want := range []string{
		"/new", "chat 191239431", "user 42", "started run run-9", "run run-9 started",
		"hello", "refused", "2 record(s) in the last 7 day(s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("history does not mention %q:\n%s", want, out)
		}
	}
	// Newest first: the question behind the command is usually about the last
	// thing somebody asked.
	if strings.Index(out, "/new") > strings.Index(out, "hello") {
		t.Errorf("the history is not newest first:\n%s", out)
	}
}

func TestTelegramHistory_FiltersByChatPersonOutcomeAndDays(t *testing.T) {
	h := newHistoryEnv(t, audit.Policy{},
		audit.Event{ChatID: "1", UserID: "10", Outcome: audit.OutcomeStarted, Payload: "started here"},
		audit.Event{ChatID: "2", UserID: "20", Outcome: audit.OutcomeRefused, Payload: "refused there"},
	)

	cases := []struct {
		name string
		set  []func(*telegramHistoryFlags)
		want []string
		away []string
	}{
		{"one chat", []func(*telegramHistoryFlags){flag("chat", "1")}, []string{"started here"}, []string{"refused there"}},
		{"one person", []func(*telegramHistoryFlags){flag("user", "20")}, []string{"refused there"}, []string{"started here"}},
		{"one outcome", []func(*telegramHistoryFlags){flag("outcome", "started")}, []string{"started here"}, []string{"refused there"}},
		{"a window that keeps nothing", []func(*telegramHistoryFlags){flag("days", 0)}, nil, []string{"started here", "refused there"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := h.run(t, tc.set...)
			if err != nil {
				t.Fatalf("history %v: %v", tc.name, err)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("history does not mention %q:\n%s", want, out)
				}
			}
			for _, away := range tc.away {
				if strings.Contains(out, away) {
					t.Errorf("history still shows %q:\n%s", away, out)
				}
			}
		})
	}
}

func TestTelegramHistory_SaysSoWhenNothingWasAsked(t *testing.T) {
	// Said as a fact rather than as an empty table: "nothing was asked" and "the
	// record could not be read" look the same on a terminal otherwise.
	h := newHistoryEnv(t, audit.Policy{})
	out, err := h.run(t)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if !strings.Contains(out, "nothing recorded in the last 7 day(s)") {
		t.Errorf("history = %q, want it to say nothing was recorded", out)
	}
}

func TestTelegramHistory_SaysSoForAWorkspaceWithNoRecordAtAll(t *testing.T) {
	h := newHistoryEnv(t, audit.Policy{})
	out, err := h.run(t, flag("root", filepath.Join(t.TempDir(), "empty")))
	if err != nil {
		t.Fatalf("history on a workspace with no record: %v", err)
	}
	if !strings.Contains(out, "nothing recorded") {
		t.Errorf("history = %q, want it to say nothing was recorded", out)
	}
}

func TestTelegramHistory_ReportsWhatTheWindowDropped(t *testing.T) {
	// A gap in the list has to read as "pruned" and not as "never written", which
	// is why the count the policy dropped is part of the record.
	h := newHistoryEnv(t, audit.Policy{RetainDays: 1, MaxRecords: 1},
		audit.Event{Payload: "newest", Outcome: audit.OutcomeAnswered},
		audit.Event{Payload: "older", Outcome: audit.OutcomeAnswered},
		audit.Event{Payload: "oldest", Outcome: audit.OutcomeAnswered},
	)
	out, err := h.run(t, flag("days", 30))
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if !strings.Contains(out, "not shown") {
		t.Errorf("history does not say records were left out:\n%s", out)
	}
	if !strings.Contains(out, "the record keeps") {
		t.Errorf("history does not say what the record keeps:\n%s", out)
	}
	if strings.Contains(out, "oldest") {
		t.Errorf("a record past the bound was printed:\n%s", out)
	}
}

func TestTelegramHistory_RefusesAWindowAndAnOutcomeItCannotRead(t *testing.T) {
	h := newHistoryEnv(t, audit.Policy{})
	if _, err := h.run(t, flag("days", -1)); err == nil {
		t.Error("a negative window was accepted")
	}
	_, err := h.run(t, flag("outcome", "something"))
	if err == nil {
		t.Fatal("an outcome the record never holds was accepted")
	}
	// The refusal lists what is accepted, because the outcome set is closed and
	// an operator has to be told what it is.
	for _, want := range []string{"started", "answered", "refused", "unhandled"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to list %q", err, want)
		}
	}
}

func TestTelegramHistory_ClipsAQuestionItCannotShowWhole(t *testing.T) {
	long := strings.Repeat("¿", 200)
	h := newHistoryEnv(t, audit.Policy{}, audit.Event{Payload: long, Outcome: audit.OutcomeRefused})
	out, err := h.run(t)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	// The list is readable: a 200-rune question is clipped, and the clip is
	// marked rather than left looking like the whole question.
	if !strings.Contains(out, "…") {
		t.Errorf("a long question was not clipped:\n%s", out)
	}
	if strings.Contains(out, long) {
		t.Errorf("the whole question was printed:\n%s", out)
	}
}

func TestTelegramHistory_ShowsAPersonTheRecordDoesNotName(t *testing.T) {
	// A callback from a chat Telegram did not attribute to a person is still a
	// record worth printing, and a blank where the user id belongs reads as a
	// rendering bug rather than as "nobody".
	h := newHistoryEnv(t, audit.Policy{}, audit.Event{Kind: audit.KindCallback, Payload: "token", Outcome: audit.OutcomeAnswered})
	h2 := newHistoryEnv(t, audit.Policy{}, audit.Event{Payload: "", Outcome: audit.OutcomeAnswered})

	out, err := h.run(t)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if !strings.Contains(out, "user -") {
		t.Errorf("history = %q, want a dash where the person is unnamed", out)
	}
	out2, err := h2.run(t)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if !strings.Contains(out2, "(empty)") {
		t.Errorf("history = %q, want it to say the record holds nothing", out2)
	}
}

func TestHistory_RedactsARecordThisNewsroomDidNotWrite(t *testing.T) {
	// The newsroom redacted the question where it was written, and a record on
	// disk is a file an operator can also edit. Printing one is the last place a
	// credential could reach a terminal, so it is redacted again here — with the
	// policy the writer used, and while the chat, which names who asked, is
	// printed as it is.
	env := newHistoryEnv(t, audit.Policy{RetainDays: 7})
	// The value the record holds is a configured secret the way a bot token is:
	// named by an environment variable, so the reader resolves it the same way the
	// writer did.
	t.Setenv("NEWSROOM_TELEGRAM_BOT_TOKEN", "SEKRET-TOKEN-VALUE")
	swapAppConfig(t, config.New(&config.File{
		Telegram: config.TelegramSection{
			AuditRetainDays: inumPtr(7),
			AuditMaxRecords: inumPtr(0),
		},
		Notify: config.NotifySection{BotToken: &config.APIKey{Env: "NEWSROOM_TELEGRAM_BOT_TOKEN"}},
	}, "test"))
	writeHandMadeRecord(t, env.root, audit.Event{
		Time:    time.Now(),
		Source:  audit.SourceChat,
		Kind:    audit.KindMessage,
		Payload: "hola token=abcd1234Efggh5678 y SEKRET-TOKEN-VALUE",
		ChatID:  "191239431",
		Outcome: audit.OutcomeAnswered,
		Detail:  "I only act on commands.",
	})

	out, err := env.run(t)
	if err != nil {
		t.Fatalf("doTelegramHistory: %v", err)
	}
	if strings.Contains(out, "SEKRET-TOKEN-VALUE") {
		t.Errorf("a configured secret was printed: %s", out)
	}
	if strings.Contains(out, "abcd1234Efggh5678") {
		t.Errorf("a credential-shaped value was printed: %s", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Errorf("the record was printed without redaction: %s", out)
	}
	if !strings.Contains(out, "chat 191239431") {
		t.Errorf("the record lost who asked: %s", out)
	}
	if !strings.Contains(out, "I only act on commands.") {
		t.Errorf("the record lost what the newsroom said: %s", out)
	}
}

// writeHandMadeRecord writes a record document directly, the way a file this
// newsroom did not write would look: a value the patterns do not recognise and
// a value they do, both still in the payload.
func writeHandMadeRecord(t *testing.T, root string, e audit.Event) {
	t.Helper()
	doc := map[string]any{
		"version": 1,
		"source":  audit.SourceChat,
		"events":  []audit.Event{e},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshalling the record: %v", err)
	}
	store, err := workspace.NewStore(root)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if _, err := store.SaveState(audit.RecordFileName, raw); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
}

func TestNumberOr_FallsBackForASettingThatSaysNothing(t *testing.T) {
	cases := []struct {
		raw      string
		fallback int
		want     int
	}{
		{"", 7, 7},
		{"   ", 7, 7},
		{"0", 7, 7},
		{"-3", 7, 7},
		{"soon", 7, 7},
		{"30", 7, 30},
		{" 45 ", 7, 45},
	}
	for _, tc := range cases {
		if got := numberOr(tc.raw, tc.fallback, "telegram.audit_retain_days"); got != tc.want {
			t.Errorf("numberOr(%q, %d) = %d, want %d", tc.raw, tc.fallback, got, tc.want)
		}
	}
}

func TestAskedAndHappened_NameWhatTheRecordSays(t *testing.T) {
	cases := []struct {
		name string
		e    audit.Event
		want string
		happ string
	}{
		{"a command", audit.Event{Command: "/new", Outcome: audit.OutcomeStarted}, "/new", "started"},
		{"a question", audit.Event{Payload: "hello", Outcome: audit.OutcomeRefused}, "hello", "refused"},
		{"nothing at all", audit.Event{}, "(empty)", ""},
		{"a run and a detail", audit.Event{Command: "/status", RunID: "run-1", Outcome: audit.OutcomeAnswered, Detail: "running"},
			"/status", "answered run run-1 — running"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := asked(tc.e); got != tc.want {
				t.Errorf("asked(%+v) = %q, want %q", tc.e, got, tc.want)
			}
			if got := happened(tc.e); got != tc.happ {
				t.Errorf("happened(%+v) = %q, want %q", tc.e, got, tc.happ)
			}
		})
	}
}
