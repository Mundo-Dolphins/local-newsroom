package telegram

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/audit"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
)

// fakeRecorder keeps the events a chat surface recorded, so the test reads the
// record rather than the behaviour that produced it.
type fakeRecorder struct {
	mu     sync.Mutex
	events []audit.Event
	err    error
	calls  int
}

func (f *fakeRecorder) Record(_ context.Context, e audit.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return f.err
	}
	f.events = append(f.events, e)
	return nil
}

func (f *fakeRecorder) all() []audit.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]audit.Event, len(f.events))
	copy(out, f.events)
	return out
}

func (f *fakeRecorder) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

// last returns the only event, and fails the test when there is not exactly one.
// "Exactly one record per update" is the requirement, so a surface that recorded
// an update twice has to fail here.
func (f *fakeRecorder) last(t *testing.T) audit.Event {
	t.Helper()
	got := f.all()
	if len(got) != 1 {
		t.Fatalf("the surface recorded %d event(s), want exactly one per update: %+v", len(got), got)
	}
	return got[0]
}

// newRecordingChat builds a chat over the same fakes with a recorder attached.
func newRecordingChat(t *testing.T, svc *fakeService, bot *fakeBot, rec *fakeRecorder, rows ...Binding) *Chat {
	t.Helper()
	if len(rows) == 0 {
		rows = []Binding{{ChatID: boundChat, Profile: "javi"}}
	}
	table, err := NewTable(rows)
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	chat, err := NewChat(Config{Table: table, Service: svc, Publisher: svc, Bot: bot, Recorder: rec})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	return chat
}

func messageUpdate(id int64, chatID, text string) notify.Update {
	return notify.Update{
		ID:      id,
		Message: &notify.Incoming{ChatID: chatID, UserID: "7", MessageID: int(id), Text: text},
	}
}

func callbackUpdate(id int64, chatID string) notify.Update {
	return notify.Update{
		ID: id,
		Callback: &notify.CallbackQuery{QueryID: "qi-1", ChatID: chatID, UserID: "7",
			MessageID: int(id), Data: "token"},
	}
}

// ---------------------------------------------------------------------------
// Messages
// ---------------------------------------------------------------------------

func TestHandle_RecordsAStartedRunWhoAskedForItAndWhichRunItWas(t *testing.T) {
	svc := baseService()
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, svc, &fakeBot{}, rec)

	ask(t, chat, "/new a dolphin runs a marathon")

	ev := rec.last(t)
	if ev.Source != audit.SourceChat {
		t.Errorf("source = %q, want %q", ev.Source, audit.SourceChat)
	}
	if ev.Kind != audit.KindMessage {
		t.Errorf("kind = %q, want %q", ev.Kind, audit.KindMessage)
	}
	if ev.ChatID != boundChat || ev.UserID != "7" {
		t.Errorf("chat = %q, user = %q, want the chat and the person who asked", ev.ChatID, ev.UserID)
	}
	if ev.Profile != "javi" {
		t.Errorf("profile = %q, want the profile the chat is bound to", ev.Profile)
	}
	if ev.Command != "/new" {
		t.Errorf("command = %q, want the command as it was typed", ev.Command)
	}
	if ev.Payload != "/new a dolphin runs a marathon" {
		t.Errorf("payload = %q, want the message that was sent: the text is the question", ev.Payload)
	}
	if ev.Outcome != audit.OutcomeStarted {
		t.Errorf("outcome = %q, want %q: this is the outcome that costs model time", ev.Outcome, audit.OutcomeStarted)
	}
	if ev.RunID != svc.startID {
		t.Errorf("run = %q, want %q", ev.RunID, svc.startID)
	}
	if ev.Detail == "" {
		t.Error("the record says nothing about what was answered")
	}
	if ev.Time.IsZero() {
		t.Error("the record cannot be placed in a window: it has no time")
	}
	if err := ev.Validate(); err != nil {
		t.Errorf("the recorded event is not one the audit package would keep: %v", err)
	}
}

func TestHandle_RecordsTheFourOutcomesDifferently(t *testing.T) {
	cases := []struct {
		name  string
		text  string
		want  audit.Outcome
		cmd   string
		build func(*testing.T) (*fakeService, *fakeBot)
	}{
		{
			name: "a run that was started", text: "/new dolphins", want: audit.OutcomeStarted, cmd: "/new",
			build: func(*testing.T) (*fakeService, *fakeBot) { return baseService(), &fakeBot{} },
		},
		{
			name: "a question the surface declines", text: "hello there", want: audit.OutcomeRefused, cmd: "",
			build: func(*testing.T) (*fakeService, *fakeBot) { return baseService(), &fakeBot{} },
		},
		{
			name: "a command that matches no route", text: "/frobnicate", want: audit.OutcomeUnhandled, cmd: "/frobnicate",
			build: func(*testing.T) (*fakeService, *fakeBot) { return baseService(), &fakeBot{} },
		},
		{
			name: "an answer that was given", text: "/help", want: audit.OutcomeAnswered, cmd: "/help",
			build: func(*testing.T) (*fakeService, *fakeBot) { return baseService(), &fakeBot{} },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, bot := tc.build(t)
			rec := &fakeRecorder{}
			chat := newRecordingChat(t, svc, bot, rec)
			ask(t, chat, tc.text)

			ev := rec.last(t)
			if ev.Outcome != tc.want {
				t.Errorf("outcome = %q, want %q", ev.Outcome, tc.want)
			}
			if ev.Command != tc.cmd {
				t.Errorf("command = %q, want %q", ev.Command, tc.cmd)
			}
		})
	}
}

func TestHandle_RecordsADeclinedRunAsRefusedAndNotAsAnswered(t *testing.T) {
	svc := baseService()
	svc.startEr = errors.New("a run is already in flight")
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, svc, &fakeBot{}, rec)

	ask(t, chat, "/new dolphins")

	ev := rec.last(t)
	if ev.Outcome != audit.OutcomeRefused {
		t.Errorf("outcome = %q, want %q: the newsroom answered, but it declined", ev.Outcome, audit.OutcomeRefused)
	}
	if ev.RunID != "" {
		t.Errorf("run = %q, want none: no run was started", ev.RunID)
	}
}

func TestHandle_RecordsAChatTheTableDoesNotKnowAsRefused(t *testing.T) {
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, baseService(), &fakeBot{}, rec)

	// The unrouted update is the one whose chat and text have to survive: it is
	// the update an operator asks about afterwards.
	err := chat.Handle(context.Background(), messageUpdate(4, "999", "/help"))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	ev := rec.last(t)
	if ev.Outcome != audit.OutcomeRefused {
		t.Errorf("outcome = %q, want %q", ev.Outcome, audit.OutcomeRefused)
	}
	if ev.ChatID != "999" {
		t.Errorf("recorded chat %q, want the chat that was refused", ev.ChatID)
	}
	if ev.Payload != "/help" {
		t.Errorf("payload = %q, want the message that was refused", ev.Payload)
	}
	if ev.Command != "" {
		t.Errorf("command = %q, want none: a chat the newsroom does not serve is not parsed", ev.Command)
	}
	if ev.Profile != "" {
		t.Errorf("profile = %q, want none: the chat is bound to nothing", ev.Profile)
	}
}

func TestHandle_HandsTheWholeQuestionToTheRecorder(t *testing.T) {
	// Redaction is the sink's job — audit.Recorder is what keeps a token out of
	// the log line and out of the file — so what the surface owes the sink is the
	// question whole. A surface that trimmed the text before recording it would
	// leave a redactor nothing to redact and an operator nothing to read.
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, baseService(), &fakeBot{}, rec)

	ask(t, chat, "here is the token=sk-abcdefghij0123456789 for you")

	if got := rec.last(t).Payload; got != "here is the token=sk-abcdefghij0123456789 for you" {
		t.Errorf("payload = %q, want the message exactly as it was sent", got)
	}
}

func TestHandle_WithoutARecorderNothingIsRecordedAndNothingBreaks(t *testing.T) {
	// A chat surface built without a recorder is what a test wants and what an
	// operator who never configured one gets. It must not panic and it must not
	// fail an update.
	chat := newChat(t, baseService(), &fakeBot{})
	if err := chat.Handle(context.Background(), messageUpdate(1, boundChat, "/new dolphins")); err != nil {
		t.Fatalf("Handle without a recorder: %v", err)
	}
	if svcOf(chat).started == nil {
		t.Error("the update was not served without a recorder")
	}
}

func TestHandle_ARecorderThatFailsIsReportedAndNotFatal(t *testing.T) {
	rec := &fakeRecorder{err: errors.New("the disk is full")}
	var logged []string
	svc := baseService()
	bot := &fakeBot{}
	chat := newRecordingChat(t, svc, bot, rec)
	chat.logf = func(format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	}

	if err := chat.Handle(context.Background(), messageUpdate(1, boundChat, "/new dolphins")); err != nil {
		t.Fatalf("a record that cannot be written turned an update into a failure: %v", err)
	}
	// The conversation is the thing that must survive: the update was served and
	// answered however the record fared.
	if len(svc.started) != 1 {
		t.Errorf("the run was not started: %+v", svc.started)
	}
	if chat.lastAnswer(t) == "" {
		t.Error("the update was not answered")
	}
	if len(logged) == 0 {
		t.Error("a record that could not be written was not reported")
	}
}

// ---------------------------------------------------------------------------
// Button presses
// ---------------------------------------------------------------------------

func TestHandle_RecordsEachButtonPressWithTheRunItNamed(t *testing.T) {
	cases := []struct {
		name   string
		action notify.Action
		want   audit.Outcome
	}{
		{"open", notify.ActionOpenRun, audit.OutcomeAnswered},
		{"review", notify.ActionReview, audit.OutcomeAnswered},
		{"retry", notify.ActionRetry, audit.OutcomeStarted},
		{"cancel", notify.ActionCancel, audit.OutcomeAnswered},
		{"artifact", notify.ActionArtifact, audit.OutcomeAnswered},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := baseService()
			svc.inFlight = "run-1"
			svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "running"}}
			svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
			svc.verdicts["run-1"] = app.ReviewVerdict{Ready: true}
			svc.artifacts["run-1:article"] = app.RunArtifact{Kind: "article", Path: "run-1/article.md", Size: 128}
			cb := notify.Callback{RunID: "run-1", Action: tc.action}
			bot := &fakeBot{verifyCB: cb}
			rec := &fakeRecorder{}
			chat := newRecordingChat(t, svc, bot, rec)

			if err := chat.Handle(context.Background(), callbackUpdate(9, boundChat)); err != nil {
				t.Fatalf("Handle: %v", err)
			}
			ev := rec.last(t)
			if ev.Kind != audit.KindCallback {
				t.Errorf("kind = %q, want %q", ev.Kind, audit.KindCallback)
			}
			if ev.ChatID != boundChat || ev.UserID != "7" {
				t.Errorf("chat = %q, user = %q, want the chat and the person who pressed", ev.ChatID, ev.UserID)
			}
			if ev.RunID != "run-1" {
				t.Errorf("run = %q, want the run the button named", ev.RunID)
			}
			if ev.Outcome != tc.want {
				t.Errorf("outcome = %q, want %q", ev.Outcome, tc.want)
			}
			// The callback token is an HMAC over the run id: recording it says
			// which button was pressed and nothing about the key.
			if ev.Payload == "" {
				t.Error("the record does not say what was pressed")
			}
		})
	}
}

func TestHandle_RecordsAForgedPressAsRefusedAndWithoutARun(t *testing.T) {
	bot := &fakeBot{verifyEr: errors.New("the token is not signed by this newsroom")}
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, baseService(), bot, rec)

	// The press still fails the update so the poll loop can log it, but the
	// record must exist: a forged press is the most interesting thing to read
	// afterwards, and it is the one press with no run id.
	if err := chat.Handle(context.Background(), callbackUpdate(9, boundChat)); err == nil {
		t.Fatal("expected a forged press to be refused")
	}
	ev := rec.last(t)
	if ev.Outcome != audit.OutcomeRefused {
		t.Errorf("outcome = %q, want %q", ev.Outcome, audit.OutcomeRefused)
	}
	if ev.RunID != "" {
		t.Errorf("run = %q, want none: the press could not be verified", ev.RunID)
	}
	if ev.ChatID != boundChat {
		t.Errorf("chat = %q, want the chat the press came from", ev.ChatID)
	}
}

func TestHandle_RecordsAPressFromAnUnboundChatAsRefused(t *testing.T) {
	bot := &fakeBot{verifyCB: notify.Callback{RunID: "run-1", Action: notify.ActionOpenRun}}
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, baseService(), bot, rec)

	if err := chat.Handle(context.Background(), callbackUpdate(9, "999")); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	ev := rec.last(t)
	if ev.Outcome != audit.OutcomeRefused {
		t.Errorf("outcome = %q, want %q", ev.Outcome, audit.OutcomeRefused)
	}
	if ev.ChatID != "999" {
		t.Errorf("chat = %q, want the chat that was refused", ev.ChatID)
	}
}

func TestHandle_RecordsAnApprovalWithTheRunItApproved(t *testing.T) {
	// Approval is a command, not a button: the press path reads the verdict and
	// approves nothing, so the record of an approval is written on the /approve
	// command and names the run it approved.
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "pending_review"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, svc, &fakeBot{}, rec)

	ask(t, chat, "/approve run-1")

	if len(svc.approved) != 1 {
		t.Fatalf("nothing was approved: %+v", svc.approved)
	}
	ev := rec.last(t)
	if ev.Outcome != audit.OutcomeAnswered {
		t.Errorf("outcome = %q, want %q", ev.Outcome, audit.OutcomeAnswered)
	}
	if ev.RunID != "run-1" {
		t.Errorf("run = %q, want the run that was approved", ev.RunID)
	}
	if ev.Command != "/approve" {
		t.Errorf("command = %q, want /approve", ev.Command)
	}
}

func TestHandle_RecordsAnApprovalTheNewsroomDeclinedWithTheRunItNamed(t *testing.T) {
	// The run is recorded before the decision is attempted, because an approval
	// that then fails is the record an operator most needs and the one that would
	// otherwise name no run at all.
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "pending_review"}}
	svc.approveEr = errors.New("the readiness gate is not satisfied")
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, svc, &fakeBot{}, rec)

	ask(t, chat, "/approve run-1")

	if len(svc.approved) != 0 {
		t.Errorf("nothing should have been approved: %+v", svc.approved)
	}
	ev := rec.last(t)
	if ev.Outcome != audit.OutcomeRefused {
		t.Errorf("outcome = %q, want %q: the newsroom declined the approval", ev.Outcome, audit.OutcomeRefused)
	}
	if ev.RunID != "run-1" {
		t.Errorf("run = %q, want the run the decision was about", ev.RunID)
	}
}

func TestHandle_RecordsAnApprovalWithNoPublisherToAsk(t *testing.T) {
	// A newsroom with no publisher wired refuses before resolving the run, so the
	// record says refused and names no run: there is nothing to approve.
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "pending_review"}}
	table, err := NewTable([]Binding{{ChatID: boundChat, Profile: "javi"}})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	rec := &fakeRecorder{}
	chat, err := NewChat(Config{Table: table, Service: svc, Bot: &fakeBot{}, Recorder: rec})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}

	ask(t, chat, "/approve run-1")

	ev := rec.last(t)
	if ev.Outcome != audit.OutcomeRefused {
		t.Errorf("outcome = %q, want %q", ev.Outcome, audit.OutcomeRefused)
	}
	if ev.RunID != "" {
		t.Errorf("run = %q, want none: the decision never reached a run", ev.RunID)
	}
}

func TestHandle_RecordsARetryWithTheRunItReRan(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "failed"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, svc, &fakeBot{}, rec)

	ask(t, chat, "/retry research run-1")

	if len(svcOf(chat).retried) != 1 {
		t.Fatalf("nothing was re-run: %+v", svcOf(chat).retried)
	}
	ev := rec.last(t)
	if ev.RunID != "run-1" {
		t.Errorf("run = %q, want the run that was re-run", ev.RunID)
	}
	if ev.Outcome != audit.OutcomeStarted {
		t.Errorf("outcome = %q, want %q: a retry starts work again", ev.Outcome, audit.OutcomeStarted)
	}
}

func TestHandle_RecordsARetryTheNewsroomDeclined(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "failed"}}
	svc.retryEr = errors.New("that stage cannot be re-run")
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, svc, &fakeBot{}, rec)

	ask(t, chat, "/retry research run-1")

	ev := rec.last(t)
	if ev.Outcome != audit.OutcomeRefused {
		t.Errorf("outcome = %q, want %q: nothing was re-run", ev.Outcome, audit.OutcomeRefused)
	}
	// The run is recorded even though the retry failed, for the same reason an
	// approval that fails is recorded with its run.
	if ev.RunID != "run-1" {
		t.Errorf("run = %q, want the run the retry was about", ev.RunID)
	}
}

func TestHandle_RecordsACancelWithTheRunItCancelled(t *testing.T) {
	svc := baseService()
	svc.inFlight = "run-1"
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "running"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, svc, &fakeBot{}, rec)

	ask(t, chat, "/cancel")

	if svcOf(chat).cancelled == 0 {
		t.Error("nothing was cancelled")
	}
	ev := rec.last(t)
	// The run cancelled is the one in flight, whether or not the command named it.
	if ev.RunID != "run-1" {
		t.Errorf("run = %q, want the run that was in flight", ev.RunID)
	}
}

func TestHandle_RecordsAStatusOfARunItCannotResolve(t *testing.T) {
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, baseService(), &fakeBot{}, rec)

	ask(t, chat, "/status nosuchrun")

	ev := rec.last(t)
	if ev.Outcome != audit.OutcomeRefused {
		t.Errorf("outcome = %q, want %q: no run was read", ev.Outcome, audit.OutcomeRefused)
	}
	if ev.RunID != "" {
		t.Errorf("run = %q, want none: no run was resolved", ev.RunID)
	}
	if ev.Command != "/status" {
		t.Errorf("command = %q, want /status: the command is recorded as it was typed", ev.Command)
	}
}

func TestHandle_RecordsAMessageTheSurfaceCouldNotParse(t *testing.T) {
	// A message that is not a message at all is refused before routing, so the
	// record carries the chat and the text and no command.
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, baseService(), &fakeBot{}, rec)

	if err := chat.Handle(context.Background(), messageUpdate(2, boundChat, "   ")); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	ev := rec.last(t)
	if ev.Outcome != audit.OutcomeRefused {
		t.Errorf("outcome = %q, want %q", ev.Outcome, audit.OutcomeRefused)
	}
	if ev.Command != "" {
		t.Errorf("command = %q, want none: the message was never parsed into one", ev.Command)
	}
	if ev.Payload != "   " {
		t.Errorf("payload = %q, want the message that was refused", ev.Payload)
	}
}

func TestHandle_RecordsAnApprovalItCouldNotMakeAsRefused(t *testing.T) {
	svc := baseService()
	svc.approveEr = errors.New("the run is not waiting for a decision")
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, svc, &fakeBot{}, rec)

	ask(t, chat, "/approve run-1")

	ev := rec.last(t)
	if ev.Outcome != audit.OutcomeRefused {
		t.Errorf("outcome = %q, want %q: the newsroom declined the approval", ev.Outcome, audit.OutcomeRefused)
	}
}

func TestHandle_RecordsACancelWithNothingInFlightAsRefused(t *testing.T) {
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, baseService(), &fakeBot{}, rec)

	ask(t, chat, "/cancel")

	ev := rec.last(t)
	if ev.Outcome != audit.OutcomeRefused {
		t.Errorf("outcome = %q, want %q: nothing was cancelled", ev.Outcome, audit.OutcomeRefused)
	}
	if svcOf(chat).cancelled != 0 {
		t.Error("a cancel with nothing in flight cancelled something")
	}
}

func TestHandle_RecordsOneUpdateAsOneRecord(t *testing.T) {
	svc := baseService()
	svc.inFlight = "run-1"
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "running"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	bot := &fakeBot{verifyCB: notify.Callback{RunID: "run-1", Action: notify.ActionOpenRun}}
	rec := &fakeRecorder{}
	chat := newRecordingChat(t, svc, bot, rec)

	for i := int64(1); i <= 5; i++ {
		if err := chat.Handle(context.Background(), messageUpdate(i, boundChat, "/help")); err != nil {
			t.Fatalf("Handle: %v", err)
		}
	}
	for i := int64(6); i <= 8; i++ {
		if err := chat.Handle(context.Background(), callbackUpdate(i, boundChat)); err != nil {
			t.Fatalf("Handle: %v", err)
		}
	}
	if rec.count() != 8 {
		t.Fatalf("the surface recorded %d event(s) for 8 updates, want exactly one each", rec.count())
	}
	seen := map[int64]int{}
	for _, ev := range rec.all() {
		seen[ev.UpdateID]++
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("update %d was recorded %d times", id, n)
		}
	}
}
