package telegram

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/audit"
	"github.com/Mundo-Dolphins/local-newsroom/internal/flow"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
)

// fakeMaterial is the imported archive the day menu reads.
type fakeMaterial struct {
	mu    sync.Mutex
	days  []app.ImportedDay
	err   error
	calls int
	// limits records what the menu asked for, so a test can say the menu bounded
	// the calendar rather than asking for the whole corpus.
	limits []int
}

func (f *fakeMaterial) ImportedDays(_ context.Context, limit int) ([]app.ImportedDay, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.limits = append(f.limits, limit)
	if f.err != nil {
		return nil, f.err
	}
	return f.days, nil
}

// newFlowChat builds a surface with an imported archive and a recorder.
func newFlowChat(t *testing.T, svc *fakeService, bot *fakeBot, mat *fakeMaterial, rec *fakeRecorder) *Chat {
	t.Helper()
	table, err := NewTable([]Binding{{ChatID: boundChat, UserID: "7", Profile: "javi", DefaultFormat: "article"}})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	cfg := Config{Table: table, Service: svc, Publisher: svc, Bot: bot, FlowTimeout: time.Hour}
	// A nil *fakeMaterial in the interface field is a non-nil interface holding a
	// nil pointer, which the source menu would read as an archive that exists.
	if mat != nil {
		cfg.Material = mat
	}
	if rec != nil {
		cfg.Recorder = rec
	}
	chat, err := NewChat(cfg)
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	return chat
}

// flowService is a newsroom with one profile and the run the conversation ends in.
func flowService() *fakeService {
	svc := baseService()
	svc.profiles = []app.ProfileOption{{Spec: "javi", Detail: "Mundo Dolphins"}}
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "succeeded"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	svc.done = make(chan struct{})
	close(svc.done)
	return svc
}

// pressFlow presses one button of the conversation and returns what was said.
func pressFlow(t *testing.T, chat *Chat, data string) error {
	t.Helper()
	return chat.Handle(context.Background(), notify.Update{
		ID: 2,
		Callback: &notify.CallbackQuery{QueryID: "qi-2", ChatID: boundChat, UserID: "7",
			MessageID: 4242, Data: data},
	})
}

// start asks for the keyboard-driven run and returns the menu's buttons.
func start(t *testing.T, chat *Chat) []notify.Button {
	t.Helper()
	if err := chat.Handle(context.Background(), messageUpdate(1, boundChat, "/start")); err != nil {
		t.Fatalf("Handle(/start): %v", err)
	}
	bot := botOf(chat)
	return bot.lastMenu(t).buttons
}

// codeOfButton finds the button whose payload carries a code.
func codeOfButton(t *testing.T, buttons []notify.Button, code string) string {
	t.Helper()
	for _, b := range buttons {
		if strings.HasSuffix(b.Token, ":"+code) {
			return b.Token
		}
	}
	t.Fatalf("no button carries the code %q; the buttons are %v", code, buttons)
	return ""
}

// ---------------------------------------------------------------------------
// Requirement 1: the button-driven entry point
// ---------------------------------------------------------------------------

func TestStartAsksOneQuestionWithButtons(t *testing.T) {
	svc := flowService()
	chat := newFlowChat(t, svc, &fakeBot{}, nil, nil)

	buttons := start(t, chat)
	if len(buttons) == 0 {
		t.Fatal("/start asked a question with no buttons")
	}
	// One question at a time: the first is the profile, and the menu says so.
	menu := askedNow(t, chat)
	if !strings.Contains(menu.text, escapeHTML(flow.StepProfile.Question())) {
		t.Errorf("the first question is %q, want %q", menu.text, flow.StepProfile.Question())
	}
	if !strings.Contains(menu.text, "Mundo Dolphins") {
		t.Errorf("the menu does not name the profile: %q", menu.text)
	}
	for _, b := range buttons {
		if len(b.Token) > flow.MaxCallbackBytes {
			t.Errorf("button %q carries %d bytes of callback data, over the Bot API's %d",
				b.Token, len(b.Token), flow.MaxCallbackBytes)
		}
		if b.Token == "" {
			t.Error("a button with no payload was sent")
		}
	}
}

func TestRunIsTheSameConversationAsStart(t *testing.T) {
	svc := flowService()
	chat := newFlowChat(t, svc, &fakeBot{}, nil, nil)
	before := botOf(chat).count()

	if err := chat.Handle(context.Background(), messageUpdate(1, boundChat, "/run")); err != nil {
		t.Fatalf("Handle(/run): %v", err)
	}
	if botOf(chat).count() != before+1 {
		t.Errorf("/run answered %d messages, want one", botOf(chat).count()-before)
	}
	// The keyboard has to come from /run itself. Asking with /start afterwards
	// would prove only that /start works.
	menu := botOf(chat).lastMenu(t)
	if len(menu.buttons) == 0 {
		t.Fatalf("/run answered with %q and no buttons, want the first question", menu.text)
	}
	if !strings.Contains(menu.text, escapeHTML(flow.StepProfile.Question())) {
		t.Errorf("/run asked %q, want the first question", menu.text)
	}
}

func TestStartIsRefusedWhenTheNewsroomHasNoProfile(t *testing.T) {
	svc := flowService()
	svc.profiles = nil
	chat := newFlowChat(t, svc, &fakeBot{}, nil, nil)

	if err := chat.Handle(context.Background(), messageUpdate(1, boundChat, "/start")); err != nil {
		t.Fatalf("Handle(/start): %v", err)
	}
	answer := ask(t, chat, "/start")
	if !strings.Contains(answer, "cannot start") {
		t.Errorf("the refusal is %q", answer)
	}
	// And nothing was left half-asked: the registry holds no conversation.
	if chat.flows.Len() != 0 {
		t.Errorf("the registry holds %d conversations after a refusal", chat.flows.Len())
	}
}

// ---------------------------------------------------------------------------
// Requirements 2 and 3: the menus, and one message edited in place
// ---------------------------------------------------------------------------

func TestTheWholeConversationIsOneMessage(t *testing.T) {
	svc := flowService()
	mat := &fakeMaterial{days: []app.ImportedDay{
		{Date: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), Count: 3},
	}}
	bot := &fakeBot{}
	chat := newFlowChat(t, svc, bot, mat, nil)
	start(t, chat)
	sentAfterStart := bot.count()

	// Press through every question. Four reach the confirm: the day question is
	// stepped over when the run searches live, because there is no day to read.
	for _, code := range []string{"o0", "o0", "o0", "o0"} {
		menu := askedNow(t, chat)
		data := codeOfButton(t, menu.buttons, code)
		if err := pressFlow(t, chat, data); err != nil {
			t.Fatalf("pressing %q: %v", code, err)
		}
	}
	if got := bot.count(); got != sentAfterStart {
		t.Errorf("five presses sent %d messages, want %d: the question is edited in place",
			got, sentAfterStart)
	}
	if botOf(chat).editCount() == 0 {
		t.Error("the question was never edited in place")
	}
}

func TestTheConversationWalksEveryMenuInOrder(t *testing.T) {
	svc := flowService()
	mat := &fakeMaterial{days: []app.ImportedDay{
		{Date: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), Count: 3},
		{Date: time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC), Count: 1},
	}}
	chat := newFlowChat(t, svc, &fakeBot{}, mat, nil)
	start(t, chat)

	// The answer to each question, in order. The source question takes the second
	// button so that the day question is asked at all: a live run reads no day.
	codes := []string{"o0", "o0", "o0", "o1", "o1"}
	want := []string{
		flow.StepProfile.Question(),
		flow.StepRecipe.Question(),
		flow.StepFormat.Question(),
		flow.StepSource.Question(),
		flow.StepDay.Question(),
	}
	for i, question := range want {
		menu := askedNow(t, chat)
		// The question is sent as HTML, so the apostrophe in the day question is
		// escaped on the way out; the comparison is against what the operator
		// actually receives.
		if !strings.Contains(menu.text, escapeHTML(question)) {
			t.Fatalf("the menu asks %q, want %q", menu.text, question)
		}
		if err := pressFlow(t, chat, codeOfButton(t, menu.buttons, codes[i])); err != nil {
			t.Fatalf("answering %q: %v", question, err)
		}
	}
	if menu := askedNow(t, chat); !strings.Contains(menu.text, escapeHTML(flow.StepConfirm.Question())) {
		t.Fatalf("after every answer the menu asks %q, want the confirm", menu.text)
	}
}

func TestTheDayMenuOffersTheDaysTheArchiveHolds(t *testing.T) {
	svc := flowService()
	today := time.Now().UTC().Truncate(24 * time.Hour)
	mat := &fakeMaterial{days: []app.ImportedDay{
		{Date: today, Count: 4},
		{Date: today.AddDate(0, 0, -1), Count: 2},
	}}
	chat := newFlowChat(t, svc, &fakeBot{}, mat, nil)
	start(t, chat)

	// Profile, recipe, format, then the corpus.
	for _, code := range []string{"o0", "o0", "o0"} {
		menu := askedNow(t, chat)
		if err := pressFlow(t, chat, codeOfButton(t, menu.buttons, code)); err != nil {
			t.Fatalf("pressing %q: %v", code, err)
		}
	}
	menu := askedNow(t, chat)
	if !strings.Contains(menu.text, escapeHTML(flow.StepSource.Question())) {
		t.Fatalf("the fourth question is %q", menu.text)
	}
	if !strings.Contains(menu.text, "Imported corpus") {
		t.Errorf("the source menu does not offer the imported corpus: %q", menu.text)
	}
	if err := pressFlow(t, chat, codeOfButton(t, menu.buttons, "o1")); err != nil {
		t.Fatalf("choosing the corpus: %v", err)
	}
	menu = askedNow(t, chat)
	if !strings.Contains(menu.text, escapeHTML(flow.StepDay.Question())) {
		t.Fatalf("the fifth question is %q", menu.text)
	}
	for _, want := range []string{"Today", "(4)", "(2)"} {
		if !strings.Contains(menu.text, want) {
			t.Errorf("the day menu does not show %q: %q", want, menu.text)
		}
	}
	if mat.calls == 0 {
		t.Error("the day menu never read the archive")
	}
	for _, limit := range mat.limits {
		if limit <= 0 || limit > app.MaxImportedDays {
			t.Errorf("the menu asked the archive for %d days, outside the bounds", limit)
		}
	}
}

func TestTheDayQuestionIsSkippedWhenTheRunSearchesLive(t *testing.T) {
	svc := flowService()
	chat := newFlowChat(t, svc, &fakeBot{}, &fakeMaterial{}, nil)
	start(t, chat)
	for _, code := range []string{"o0", "o0", "o0", "o0"} {
		menu := askedNow(t, chat)
		if err := pressFlow(t, chat, codeOfButton(t, menu.buttons, code)); err != nil {
			t.Fatalf("pressing %q: %v", code, err)
		}
	}
	// Four presses: profile, recipe, format, source. The fifth question is the
	// confirm, because a live run reads no day.
	menu := askedNow(t, chat)
	if !strings.Contains(menu.text, escapeHTML(flow.StepConfirm.Question())) {
		t.Fatalf("after live search the menu asks %q, want the confirm", menu.text)
	}
	if strings.Contains(menu.text, escapeHTML(flow.StepDay.Question())) {
		t.Error("the day question was asked of a run that reads no day")
	}
}

func TestTheCorpusSourceIsNotOfferedWithoutAnArchive(t *testing.T) {
	svc := flowService()
	chat := newFlowChat(t, svc, &fakeBot{}, nil, nil)
	start(t, chat)
	for _, code := range []string{"o0", "o0", "o0"} {
		menu := askedNow(t, chat)
		if err := pressFlow(t, chat, codeOfButton(t, menu.buttons, code)); err != nil {
			t.Fatalf("pressing %q: %v", code, err)
		}
	}
	menu := askedNow(t, chat)
	if strings.Contains(menu.text, "Imported corpus") {
		t.Errorf("the source menu offers a corpus this newsroom has: %q", menu.text)
	}
	if got := len(optionCodes(t, menu)); got != 1 {
		t.Errorf("the source menu offered %d choices, want the one this newsroom can do", got)
	}
}

// ---------------------------------------------------------------------------
// Requirement 3: the run is watched in place and ends with buttons
// ---------------------------------------------------------------------------

func TestConfirmingStartsTheRunAndWatchesItInPlace(t *testing.T) {
	svc := flowService()
	mat := &fakeMaterial{days: []app.ImportedDay{
		{Date: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), Count: 3},
	}}
	svc.artifacts["run-1:thread"] = app.RunArtifact{Kind: "thread", Data: []byte("first post\n\nsecond post")}
	bot := &fakeBot{}
	chat := newFlowChat(t, svc, bot, mat, nil)
	start(t, chat)

	for _, code := range []string{"o0", "o0", "o0", "o1", "o1"} {
		menu := askedNow(t, chat)
		if err := pressFlow(t, chat, codeOfButton(t, menu.buttons, code)); err != nil {
			t.Fatalf("pressing %q: %v", code, err)
		}
	}
	menu := askedNow(t, chat)
	if err := pressFlow(t, chat, codeOfButton(t, menu.buttons, flow.CodeStart)); err != nil {
		t.Fatalf("confirming: %v", err)
	}

	if len(svc.started) != 1 {
		t.Fatalf("the newsroom was asked for %d runs, want one", len(svc.started))
	}
	intent := svc.started[0]
	if intent.Profile != "javi" {
		t.Errorf("profile = %q, want the one the menu offered", intent.Profile)
	}
	if intent.Format != "article" {
		t.Errorf("format = %q, want article", intent.Format)
	}
	if !strings.Contains(intent.MaterialRef, "2026-12-17") {
		t.Errorf("material ref = %q, want the day the menu chose", intent.MaterialRef)
	}
	if !strings.Contains(intent.MaterialRef, "origin") && !strings.Contains(intent.MaterialRef, "from") {
		t.Errorf("material ref = %q, want a selection the archive can read", intent.MaterialRef)
	}
	// The run is watched in the message the keyboard was already on.
	last := botOf(chat).lastEdit(t)
	if last.MessageID != 4242 {
		t.Errorf("the run was edited into message %d, want the one the keyboard was on", last.MessageID)
	}
	if !strings.Contains(last.Body.Text, "run-1") {
		t.Errorf("the watched message does not name the run: %q", last.Body.Text)
	}
	if len(last.Body.Buttons) == 0 {
		t.Error("the finished run's message carries no buttons")
	}
}

func TestAConfirmedRunRefusesRatherThanLeavingAKeyboard(t *testing.T) {
	svc := flowService()
	svc.startEr = errors.New("a run is already in flight")
	chat := newFlowChat(t, svc, &fakeBot{}, nil, nil)
	start(t, chat)
	for _, code := range []string{"o0", "o0", "o0", "o0"} {
		menu := askedNow(t, chat)
		if err := pressFlow(t, chat, codeOfButton(t, menu.buttons, code)); err != nil {
			t.Fatalf("pressing %q: %v", code, err)
		}
	}
	menu := askedNow(t, chat)
	if err := pressFlow(t, chat, codeOfButton(t, menu.buttons, flow.CodeStart)); err != nil {
		t.Fatalf("confirming: %v", err)
	}
	last := botOf(chat).lastEdit(t)
	if !strings.Contains(last.Body.Text, "was not started") {
		t.Errorf("the operator was told %q", last.Body.Text)
	}
	if len(last.Body.Buttons) != 0 {
		t.Error("a keyboard was left under a run that was not started")
	}
	if chat.flows.Len() != 0 {
		t.Errorf("the registry still holds %d conversations", chat.flows.Len())
	}
}

func TestACancelPressStopsTheConversation(t *testing.T) {
	svc := flowService()
	chat := newFlowChat(t, svc, &fakeBot{}, &fakeMaterial{}, nil)
	start(t, chat)
	menu := askedNow(t, chat)

	if err := pressFlow(t, chat, codeOfButton(t, menu.buttons, flow.CodeCancel)); err != nil {
		t.Fatalf("cancelling: %v", err)
	}
	last := botOf(chat).lastEdit(t)
	if !strings.Contains(last.Body.Text, "Cancelled") {
		t.Errorf("the operator was told %q", last.Body.Text)
	}
	if chat.flows.Len() != 0 {
		t.Error("the cancelled conversation is still registered")
	}
	if len(svc.started) != 0 {
		t.Error("a cancelled conversation started a run")
	}
}

func TestAFollowUpRunIsWatchedWithoutAKeyboardMessage(t *testing.T) {
	// The watch starts on the message the confirm button was on. When the surface
	// has no message to edit — a run followed from /status — it sends one with
	// buttons rather than editing the operator's own message.
	svc := flowService()
	bot := &fakeBot{}
	chat := newFlowChat(t, svc, bot, nil, nil)
	start(t, chat)
	for _, code := range []string{"o0", "o0", "o0", "o0"} {
		menu := askedNow(t, chat)
		if err := pressFlow(t, chat, codeOfButton(t, menu.buttons, code)); err != nil {
			t.Fatalf("pressing %q: %v", code, err)
		}
	}
	menu := askedNow(t, chat)
	update := notify.Update{
		ID: 3,
		Callback: &notify.CallbackQuery{QueryID: "qi-3", ChatID: boundChat, UserID: "7",
			MessageID: 0, Data: codeOfButton(t, menu.buttons, flow.CodeStart)},
	}
	if err := chat.Handle(context.Background(), update); err != nil {
		t.Fatalf("confirming with no message to edit: %v", err)
	}
	if len(svc.started) != 1 {
		t.Fatalf("the run was not started")
	}
	if len(botOf(chat).lastMenus(t)) == 0 {
		t.Error("the watched run's message carries no keyboard")
	}
}

// ---------------------------------------------------------------------------
// Requirements 7, 8 and 9: timeouts, malformed presses, the allowlist
// ---------------------------------------------------------------------------

func TestAMalformedCallbackIsAnsweredAndRecorded(t *testing.T) {
	tests := []struct {
		name string
		data func(id string) string
		// wantsMessage says whether the operator is told in the chat and not
		// only in a toast. A press on another surface's buttons is refused by the
		// notifier, which answers the button and records the refusal; it sends no
		// message of its own.
		wantsMessage bool
	}{
		{name: "another surface's prefix", data: func(string) string { return "un:12:p" }},
		{name: "no fields at all", data: func(string) string { return "nonsense" }},
		{name: "an id the registry does not hold", data: func(string) string { return "nr:000000:o0" }, wantsMessage: true},
		{name: "a payload with no id in it", data: func(string) string { return "nr::o0" }, wantsMessage: true},
		{name: "a code no button of the question sends", data: func(id string) string { return "nr:" + id + ":zz" }, wantsMessage: true},
		{name: "a payload with a field too many", data: func(id string) string { return "nr:" + id + ":o0:extra" }, wantsMessage: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := flowService()
			bot := &fakeBot{}
			rec := &fakeRecorder{}
			chat := newFlowChat(t, svc, bot, &fakeMaterial{}, rec)
			buttons := start(t, chat)
			id := flowIDOf(t, buttons[0].Token)
			data := tt.data(id)

			// The press is answered whatever the newsroom decided, so the surface
			// may return the refusal as an error; what must not happen is the
			// button going silent.
			_ = pressFlow(t, chat, data)
			if len(botOf(chat).answers) == 0 {
				t.Error("the press was swallowed: the button was never answered")
			}
			ev := lastEvent(t, rec)
			if ev.Outcome != audit.OutcomeRefused {
				t.Errorf("outcome = %q, want %q", ev.Outcome, audit.OutcomeRefused)
			}
			if tt.wantsMessage {
				if !strings.Contains(botOf(chat).lastText(t), "button") {
					t.Errorf("the operator was told %q", botOf(chat).lastText(t))
				}
			}
			if len(svc.started) != 0 {
				t.Error("a malformed press started a run")
			}
		})
	}
}

func TestAStalePressOnAnExpiredConversationSaysSo(t *testing.T) {
	svc := flowService()
	bot := &fakeBot{}
	chat := newFlowChat(t, svc, bot, &fakeMaterial{}, nil)
	buttons := start(t, chat)
	id := flowIDOf(t, buttons[0].Token)
	chat.flows.Drop(id)

	if err := pressFlow(t, chat, "nr:"+id+":o0"); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !strings.Contains(botOf(chat).lastText(t), "no longer open") {
		t.Errorf("the operator was told %q", botOf(chat).lastText(t))
	}
}

func TestAPressFromSomebodyElseIsRefused(t *testing.T) {
	svc := flowService()
	bot := &fakeBot{}
	chat := newFlowChat(t, svc, bot, &fakeMaterial{}, nil)
	buttons := start(t, chat)

	update := notify.Update{
		ID: 2,
		Callback: &notify.CallbackQuery{QueryID: "qi-2", ChatID: boundChat, UserID: "someone-else",
			MessageID: 4242, Data: buttons[0].Token},
	}
	if err := chat.Handle(context.Background(), update); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !strings.Contains(botOf(chat).lastText(t), "somebody else") {
		t.Errorf("the operator was told %q", botOf(chat).lastText(t))
	}
}

func TestButtonsDoNotWorkFromAChatThatIsNotBound(t *testing.T) {
	svc := flowService()
	bot := &fakeBot{}
	chat := newFlowChat(t, svc, bot, &fakeMaterial{}, nil)
	buttons := start(t, chat)

	update := notify.Update{
		ID: 2,
		Callback: &notify.CallbackQuery{QueryID: "qi-2", ChatID: "999", UserID: "7",
			MessageID: 4242, Data: buttons[0].Token},
	}
	if err := chat.Handle(context.Background(), update); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	answer := botOf(chat).lastText(t)
	if !strings.Contains(answer, "not bound") && !strings.Contains(answer, UnboundChat()) {
		t.Errorf("an unbound chat's press was answered with %q", answer)
	}
	if chat.flows.Len() != 1 {
		t.Errorf("the conversation was dropped by a chat that may not serve it")
	}
}

func TestATimedOutConversationIsCancelledAndSaid(t *testing.T) {
	svc := flowService()
	bot := &fakeBot{}
	chat := newFlowChat(t, svc, bot, &fakeMaterial{}, nil)
	chat.sweepEvery = time.Millisecond
	chat.flows.WithTimeout(time.Millisecond)
	start(t, chat)
	// The conversation is begun under a timeout that has already run out, so no
	// test sleeps and none is flaky.
	time.Sleep(5 * time.Millisecond)

	chat.sweepFlows(context.Background())
	if chat.flows.Len() != 0 {
		t.Error("the timed-out conversation is still registered")
	}
	if !strings.Contains(botOf(chat).lastText(t), "cancelled") {
		t.Errorf("the operator was told %q", botOf(chat).lastText(t))
	}
	if len(svc.started) != 0 {
		t.Error("a timed-out conversation started a run")
	}
}

func TestFlowTimeoutNamesWhatWasLost(t *testing.T) {
	f := &flow.Flow{Profile: "javi", Recipe: "week-review"}
	f.Created = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	f.Expires = f.Created.Add(15 * time.Minute)
	got := FlowTimeout(f)
	for _, want := range []string{"cancelled", "15 minutes", "javi", "week-review", "Nothing was started", "/start"} {
		if !strings.Contains(got, want) {
			t.Errorf("the notice does not say %q: %q", want, got)
		}
	}
	bare := FlowTimeout(&flow.Flow{})
	if !strings.Contains(bare, "No run was started") {
		t.Errorf("an unfinished conversation is described as %q", bare)
	}
}

// ---------------------------------------------------------------------------
// The rendering rules
// ---------------------------------------------------------------------------

func TestRenderMenuDropsAButtonItCannotBuild(t *testing.T) {
	// A payload over the Bot API's ceiling is not truncated: cut at 64 bytes it
	// parses as a shorter, different code. The button is dropped instead.
	menu := flow.Menu{
		Step:     flow.StepProfile,
		Question: "Which profile?",
		Choices: []flow.Choice{
			{Label: "too long", Code: strings.Repeat("o", flow.MaxCallbackBytes)},
			{Label: "fits", Code: "o0"},
		},
	}
	text, buttons := renderMenu("zzzzzz", menu)
	if len(buttons) != 1 {
		t.Fatalf("the menu built %d buttons, want the one that fits", len(buttons))
	}
	if buttons[0].Label != "fits" {
		t.Errorf("the button kept is %q, want the one that fits", buttons[0].Label)
	}
	if !strings.Contains(text, "Which profile?") {
		t.Errorf("the message is %q", text)
	}
}

func TestToastIsBoundedToWhatTheBotAPIAccepts(t *testing.T) {
	long := strings.Repeat("x", flow.MaxToastRunes+50)
	got := toast(long)
	if len([]rune(got)) > flow.MaxToastRunes {
		t.Errorf("the toast is %d runes, over the Bot API's %d", len([]rune(got)), flow.MaxToastRunes)
	}
	short := "Starting the run"
	if toast(short) != short {
		t.Errorf("a toast that fits was altered: %q", toast(short))
	}
}

// askedNow is the message the conversation's keyboard is on right now: the last
// edit once the first question has been answered, and the question itself before
// that. The conversation is one message, so reading it means reading whichever of
// the two the surface wrote last.
func askedNow(t *testing.T, chat *Chat) sentMenu {
	t.Helper()
	bot := botOf(chat)
	bot.mu.Lock()
	defer bot.mu.Unlock()
	if len(bot.edits) > 0 {
		last := bot.edits[len(bot.edits)-1]
		return sentMenu{chatID: last.ChatID, text: last.Body.Text, buttons: last.Body.Buttons}
	}
	if len(bot.menus) == 0 {
		t.Fatal("the surface asked no question with buttons")
	}
	return bot.menus[len(bot.menus)-1]
}

// optionCodes reads the codes of the buttons that choose something, dropping the
// cancel button every question carries.
func optionCodes(t *testing.T, menu sentMenu) []string {
	t.Helper()
	out := make([]string, 0, len(menu.buttons))
	for _, b := range menu.buttons {
		if strings.Contains(b.Token, ":"+flow.CodeCancel) {
			continue
		}
		out = append(out, strings.TrimSuffix(b.Token, ":x"))
	}
	return out
}

// flowIDOf reads the conversation id out of a button's payload.
func flowIDOf(t *testing.T, token string) string {
	t.Helper()
	press, err := flow.Parse(token)
	if err != nil {
		t.Fatalf("the button %q is not a code this newsroom wrote: %v", token, err)
	}
	return press.ID
}

// lastEvent is the record of the update last handled.
//
// rec.last insists on exactly one event, which is right for a test that asked one
// thing and wrong for one that walked a conversation: a keyboard-driven run is
// one update per question, so its record has one event per press.
func lastEvent(t *testing.T, rec *fakeRecorder) audit.Event {
	t.Helper()
	all := rec.all()
	if len(all) == 0 {
		t.Fatal("the surface recorded nothing")
	}
	return all[len(all)-1]
}

// ---------------------------------------------------------------------------
// The codes on the wire, and the refusals a conversation can earn
// ---------------------------------------------------------------------------

// TestTheCodesOnTheWireAreTheDocumentedOnes pins the payloads a keyboard
// carries.
//
// The codes are renamed consistently in one commit, so no behavioural test can
// catch a rename: the newsroom mints the code and resolves it. What would break
// is an operator reading the record of the conversation (#253) or another
// surface learning to write these buttons, so the literals are the contract.
func TestTheCodesOnTheWireAreTheDocumentedOnes(t *testing.T) {
	for _, want := range []struct{ code, token string }{
		{flow.ChoosePrefix + "0", "nr:abc123:o0"},
		{flow.ChoosePrefix + "1", "nr:abc123:o1"},
		{flow.CodeCancel, "nr:abc123:x"},
		{flow.CodeStart, "nr:abc123:y"},
	} {
		got, err := flow.Data("abc123", want.code)
		if err != nil {
			t.Fatalf("Data(%q): %v", want.code, err)
		}
		if got != want.token {
			t.Errorf("code %q is sent as %q, want %q", want.code, got, want.token)
		}
	}

	// The confirm question is the one that carries the start code, and every
	// question carries cancel.
	svc := flowService()
	mat := &fakeMaterial{days: []app.ImportedDay{{Date: time.Now().UTC().Truncate(24 * time.Hour), Count: 3}}}
	chat := newFlowChat(t, svc, &fakeBot{}, mat, nil)
	buttons := start(t, chat)
	if codeOfButton(t, buttons, flow.CodeCancel) == "" {
		t.Error("the first question carried no cancel button")
	}
	for _, code := range []string{flow.CodeStart} {
		for _, b := range buttons {
			if strings.HasSuffix(b.Token, ":"+code) {
				t.Errorf("the first question carried the start button %q", b.Token)
			}
		}
	}

	// Walk to the confirm question and read the buttons it offers there.
	id := flowIDOf(t, buttons[0].Token)
	// Profile, recipe, format, then live search: the day question is skipped for a
	// live run, so the confirm question is the fifth menu.
	for i := 0; i < 4; i++ {
		if err := pressFlow(t, chat, "nr:"+id+":"+flow.ChoosePrefix+"0"); err != nil {
			t.Fatalf("press %d: %v", i, err)
		}
	}
	menu := askedNow(t, chat)
	if !strings.Contains(menu.text, escapeHTML(flow.StepConfirm.Question())) {
		t.Fatalf("the conversation ended on %q, want the confirm question", menu.text)
	}
	if got := codeOfButton(t, menu.buttons, flow.CodeStart); got != "nr:"+id+":"+flow.CodeStart {
		t.Errorf("the confirm button is %q, want %q", got, "nr:"+id+":"+flow.CodeStart)
	}
}

func TestTheSourceValuesAreTheOnesTheRecipeReads(t *testing.T) {
	// The source is chosen by value, and the value is what a recipe input of type
	// material would carry, so it is part of the surface's contract rather than an
	// internal label.
	values := []string{}
	for _, opt := range flow.SourceOptions() {
		values = append(values, opt.Value)
	}
	if len(values) != 2 || values[0] != "live" || values[1] != "corpus" {
		t.Errorf("the sources offered are %v, want live and corpus", values)
	}
	for _, value := range values {
		if _, ok := flow.ParseSource(value); !ok {
			t.Errorf("the source %q the surface offers cannot be read back", value)
		}
	}
	// And the corpus source is the one that reads the archive: reading it back as
	// the other source would spend a live search on an imported day.
	src, ok := flow.ParseSource("corpus")
	if !ok || src != flow.SourceCorpus {
		t.Errorf("ParseSource(%q) = %v, %v", "corpus", src, ok)
	}
}

func TestAQuestionThatCouldNotBeSentLeavesNoConversation(t *testing.T) {
	// A message with buttons under it that the newsroom cannot answer is worse
	// than no message, so the conversation is dropped when the question does not
	// arrive rather than left in the registry to fill up.
	svc := flowService()
	bot := &fakeBot{menuEr: errors.New("telegram said no")}
	chat := newFlowChat(t, svc, bot, nil, nil)

	if err := chat.Handle(context.Background(), messageUpdate(1, boundChat, "/start")); err == nil {
		t.Fatal("/start succeeded although the question could not be sent")
	}
	if chat.flows.Len() != 0 {
		t.Errorf("a conversation whose question never arrived is still in the registry")
	}
}

func TestTheDayQuestionIsRefusedWhenTheArchiveHoldsNothingDated(t *testing.T) {
	// An archive that exists but holds no dated material is a real state: the
	// import ran and every record is undated. Offering a day menu over it would be
	// a menu with one button that reads nothing.
	svc := flowService()
	mat := &fakeMaterial{}
	chat := newFlowChat(t, svc, &fakeBot{}, mat, nil)

	id := flowIDOf(t, start(t, chat)[0].Token)
	// profile, recipe, format, then the source.
	for _, code := range []string{"o0", "o0", "o0", "o1"} {
		if err := pressFlow(t, chat, "nr:"+id+":"+code); err != nil {
			t.Fatalf("press %s: %v", code, err)
		}
	}
	if got := askedNow(t, chat).text; !strings.Contains(got, "newsroom import") {
		t.Errorf("an empty archive was answered with %q, want it to say what to run", got)
	}
	if mat.calls == 0 {
		t.Error("the day menu never read the archive")
	}
	// A refusal is an answer to one question, not the end of the conversation:
	// the operator can press Cancel and be told what happened.
	if _, open := chat.flows.Get(id); !open {
		t.Error("a refused press dropped the conversation")
	}
}

func TestAFailedRunCarriesNoReviewButtons(t *testing.T) {
	// The review buttons are a decision about finished work. A failed run has
	// nothing to approve, and the buttons the notification path signs for a
	// failure are the retry.
	svc := flowService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: notify.StatusFailed}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0], Reason: "the writer ran out of context"}
	bot := &fakeBot{}
	chat := newFlowChat(t, svc, bot, nil, nil)

	buttons := chat.runButtons(svc.details["run-1"])
	for _, b := range buttons {
		if isReviewPress(b.Token) {
			t.Errorf("a failed run carried the review button %q", b.Token)
		}
	}
	if len(buttons) == 0 {
		t.Error("a failed run carried no buttons at all")
	}
}

// TestARecipeThatNeedsProseIsRefusedAtTheQuestionThatChoseIt is the rule the
// end-to-end walk found the hard way.
//
// A keyboard supplies no input values, so a recipe that requires one of them
// cannot be run from a keyboard. Learning that at the confirm question makes the
// operator answer four questions to be told the one thing that was wrong all
// along; the refusal belongs where the choice was made, and it has to name the
// command that can run the recipe.
func TestARecipeThatNeedsProseIsRefusedAtTheQuestionThatChoseIt(t *testing.T) {
	svc := flowService()
	svc.recipeDetail = app.RecipeDetail{ID: "standard", Inputs: []app.RecipeInputOption{
		{Name: "topic", Type: "string", Required: true},
	}}
	chat := newFlowChat(t, svc, &fakeBot{}, nil, nil)
	id := flowIDOf(t, start(t, chat)[0].Token)

	// Profile, then the recipe: the recipe is answered, and the question after it
	// is the one that cannot be asked.
	if err := pressFlow(t, chat, "nr:"+id+":o0"); err != nil {
		t.Fatalf("press: %v", err)
	}
	if err := pressFlow(t, chat, "nr:"+id+":o0"); err != nil {
		t.Fatalf("press the recipe: %v", err)
	}
	got := botOf(chat).lastText(t)
	if !strings.Contains(got, "could not ask the next question") {
		t.Errorf("a recipe that needs prose was answered with %q", got)
	}
	if !strings.Contains(got, "/recipe standard topic=") {
		t.Errorf("the refusal does not name the command that can run the recipe: %q", got)
	}
	if strings.Contains(got, UnknownButton) {
		t.Error("a press the newsroom understood was blamed on the operator")
	}

	// The conversation is rolled back rather than parked on the format step, so
	// Cancel is still a button this question answers.
	if err := pressFlow(t, chat, "nr:"+id+":x"); err != nil {
		t.Fatalf("cancel after the refusal: %v", err)
	}
	if got := askedNow(t, chat).text; !strings.Contains(got, "Nothing was started") {
		t.Errorf("the refusal left the operator with %q rather than a way out", got)
	}
	if _, open := chat.flows.Get(id); open {
		t.Error("a cancelled conversation is still in the registry")
	}
}

// TestAMaterialInputIsTheOneAKeyboardCanAnswer keeps the corpus recipes reachable.
//
// Counting a material input as a demand for prose would refuse exactly the
// recipes the imported-corpus path exists for: the day and source questions are
// what fill it.
func TestAMaterialInputIsTheOneAKeyboardCanAnswer(t *testing.T) {
	for name, detail := range map[string]app.RecipeDetail{
		"a required material input": {ID: "digest", Inputs: []app.RecipeInputOption{
			{Name: "material", Type: "material", Required: true},
		}},
		"a required input with a default": {ID: "digest", Inputs: []app.RecipeInputOption{
			{Name: "origin", Type: "string", Required: true, Default: "phins-news-bot"},
		}},
		"a recipe with no inputs at all": {ID: "standard"},
	} {
		t.Run(name, func(t *testing.T) {
			svc := flowService()
			svc.recipeDetail = detail
			chat := newFlowChat(t, svc, &fakeBot{}, nil, nil)
			id := flowIDOf(t, start(t, chat)[0].Token)
			for i := 0; i < 2; i++ {
				if err := pressFlow(t, chat, "nr:"+id+":o0"); err != nil {
					t.Fatalf("press %d: %v", i, err)
				}
			}
			got := askedNow(t, chat).text
			if !strings.Contains(got, escapeHTML(flow.StepFormat.Question())) {
				t.Errorf("%s stopped the conversation at %q", name, got)
			}
		})
	}
}

// TestARecipeThatCannotBeReadStopsTheConversationOnce keeps a broken recipe
// directory from being blamed on the operator's press.
func TestARecipeThatCannotBeReadStopsTheConversationOnce(t *testing.T) {
	svc := flowService()
	svc.recipeDetailEr = errors.New("the recipes root moved")
	chat := newFlowChat(t, svc, &fakeBot{}, nil, nil)
	id := flowIDOf(t, start(t, chat)[0].Token)

	if err := pressFlow(t, chat, "nr:"+id+":o0"); err != nil {
		t.Fatalf("press: %v", err)
	}
	if err := pressFlow(t, chat, "nr:"+id+":o0"); err != nil {
		t.Fatalf("press the recipe: %v", err)
	}
	if got := botOf(chat).lastText(t); !strings.Contains(got, "the recipes root moved") {
		t.Errorf("an unreadable recipe was answered with %q", got)
	}
}
