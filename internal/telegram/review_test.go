package telegram

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/audit"
	"github.com/Mundo-Dolphins/local-newsroom/internal/flow"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
)

// reviewService is a newsroom with one finished run, its thread and its verdict.
func reviewService() *fakeService {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-abc123def456", Profile: "javi", Status: "succeeded"}}
	svc.details["run-abc123def456"] = app.RunDetail{RunInfo: svc.runs[0]}
	svc.artifacts["run-abc123def456:thread"] = app.RunArtifact{
		Kind: "thread", Path: "run-abc123def456/output/thread.txt",
		Data: []byte("first post\n\nsecond post\n\nthird post")}
	svc.artifacts["run-abc123def456:sources"] = app.RunArtifact{
		Kind: "sources", Path: "run-abc123def456/sources.json",
		Data: []byte("elpais.com\nmundodolphins.example\n")}
	svc.verdicts["run-abc123def456"] = app.ReviewVerdict{
		RunID: "run-abc123def456", Topic: "a dolphin runs a marathon",
		Status: "ready", Ready: true, FinalCheck: "pass", Findings: 3, Quality: ptr(0.87),
		BuildNotes: []string{"thread rendered"}, Errors: []string{"no cover image"},
	}
	return svc
}

func ptr(f float64) *float64 { return &f }

// reviewChat is a chat with a bound run and a recorder.
func reviewChat(t *testing.T, svc *fakeService, bot *fakeBot, rec *fakeRecorder) *Chat {
	t.Helper()
	table, err := NewTable([]Binding{{ChatID: boundChat, UserID: "7", Profile: "javi"}})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	cfg := Config{Table: table, Service: svc, Publisher: svc, Bot: bot, FlowTimeout: time.Hour}
	if rec != nil {
		cfg.Recorder = rec
	}
	chat, err := NewChat(cfg)
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	return chat
}

// pressReview presses one review button of a finished run.
func pressReview(t *testing.T, chat *Chat, code string) error {
	t.Helper()
	return chat.Handle(context.Background(), notify.Update{
		ID: 2,
		Callback: &notify.CallbackQuery{QueryID: "qi-2", ChatID: boundChat, UserID: "7",
			MessageID: 77, Data: reviewData("run-abc123def456", code)},
	})
}

// ---------------------------------------------------------------------------
// The decisions
// ---------------------------------------------------------------------------

func TestReviewApproveRecordsTheDecisionAndPublishesNothing(t *testing.T) {
	svc := reviewService()
	chat := reviewChat(t, svc, &fakeBot{}, nil)

	if err := pressReview(t, chat, ReviewApprove); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(svc.approved) != 1 || svc.approved[0] != "run-abc123def456" {
		t.Errorf("approved = %v, want the run the button named", svc.approved)
	}
	if !strings.Contains(botOf(chat).lastText(t), "Nothing was published") {
		t.Errorf("the operator was told %q", botOf(chat).lastText(t))
	}
	if len(svc.rejected) != 0 {
		t.Error("an approval also rejected")
	}
}

func TestReviewRejectWithdrawsTheApprovals(t *testing.T) {
	svc := reviewService()
	chat := reviewChat(t, svc, &fakeBot{}, nil)

	if err := pressReview(t, chat, ReviewReject); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(svc.rejected) != 1 || svc.rejected[0] != "run-abc123def456" {
		t.Errorf("rejected = %v, want the run the button named", svc.rejected)
	}
	if !strings.Contains(botOf(chat).lastText(t), "withdrawn") {
		t.Errorf("the operator was told %q", botOf(chat).lastText(t))
	}
}

func TestReviewRequestChangesSendsTheRunRoundAgain(t *testing.T) {
	svc := reviewService()
	chat := reviewChat(t, svc, &fakeBot{}, nil)

	if err := pressReview(t, chat, ReviewChanges); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(svc.resumed) != 1 || svc.resumed[0] != "run-abc123def456" {
		t.Errorf("resumed = %v, want the run the button named", svc.resumed)
	}
	if len(svc.approved) != 0 || len(svc.rejected) != 0 {
		t.Error("requesting changes decided the run")
	}
	if !strings.Contains(botOf(chat).lastText(t), "round again") {
		t.Errorf("the operator was told %q", botOf(chat).lastText(t))
	}
}

func TestARefusedDecisionSaysWhatWasNotDone(t *testing.T) {
	svc := reviewService()
	svc.approveEr = errors.New("the run is not awaiting review")
	chat := reviewChat(t, svc, &fakeBot{}, nil)

	if err := pressReview(t, chat, ReviewApprove); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	answer := botOf(chat).lastText(t)
	if !strings.Contains(answer, "was not approved") || !strings.Contains(answer, "the run is not awaiting review") {
		t.Errorf("the operator was told %q", answer)
	}
}

func TestRequestingChangesThatTheNewsroomRefusesSaysSo(t *testing.T) {
	svc := reviewService()
	svc.resumeEr = errors.New("the run is not resumable")
	chat := reviewChat(t, svc, &fakeBot{}, nil)

	if err := pressReview(t, chat, ReviewChanges); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !strings.Contains(botOf(chat).lastText(t), "was not sent back") {
		t.Errorf("the operator was told %q", botOf(chat).lastText(t))
	}
}

// ---------------------------------------------------------------------------
// The reads
// ---------------------------------------------------------------------------

func TestReviewShowSourcesReadsTheSelection(t *testing.T) {
	svc := reviewService()
	chat := reviewChat(t, svc, &fakeBot{}, nil)

	if err := pressReview(t, chat, ReviewSources); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	answer := botOf(chat).lastText(t)
	if !strings.Contains(answer, SourcesHeading) {
		t.Errorf("the message does not name what it shows: %q", answer)
	}
	if !strings.Contains(answer, "elpais.com") {
		t.Errorf("the sources are not in the message: %q", answer)
	}
	if len(svc.approved) != 0 {
		t.Error("a read decided the run")
	}
}

func TestReviewShowChecksReadsTheVerdict(t *testing.T) {
	svc := reviewService()
	chat := reviewChat(t, svc, &fakeBot{}, nil)

	if err := pressReview(t, chat, ReviewChecks); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	answer := botOf(chat).lastText(t)
	for _, want := range []string{"Final check", "pass", "Findings", "no cover image"} {
		if !strings.Contains(answer, want) {
			t.Errorf("the checks message does not say %q: %q", want, answer)
		}
	}
}

func TestAReadOfSomethingMissingIsRefused(t *testing.T) {
	svc := reviewService()
	delete(svc.artifacts, "run-abc123def456:sources")
	chat := reviewChat(t, svc, &fakeBot{}, nil)

	if err := pressReview(t, chat, ReviewSources); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !strings.Contains(botOf(chat).lastText(t), "could not be read") {
		t.Errorf("the operator was told %q", botOf(chat).lastText(t))
	}
}

// ---------------------------------------------------------------------------
// Paging
// ---------------------------------------------------------------------------

func TestReviewPagesTheThreadAndKeepsTheButtons(t *testing.T) {
	svc := reviewService()
	bot := &fakeBot{}
	chat := reviewChat(t, svc, bot, nil)

	if err := pressReview(t, chat, reviewPageCode(2)); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	edit := bot.lastEdit(t)
	if edit.MessageID != 77 {
		t.Errorf("the page was edited into message %d, want the one the buttons are on", edit.MessageID)
	}
	if !strings.Contains(edit.Body.Text, "Post 2 of 3") {
		t.Errorf("the page says %q", edit.Body.Text)
	}
	if !strings.Contains(edit.Body.Text, "second post") {
		t.Errorf("the page is not the second post: %q", edit.Body.Text)
	}
	if len(edit.Body.Buttons) == 0 {
		t.Error("the page left the message without buttons")
	}
	if len(bot.answers) == 0 {
		t.Error("the page press was not answered")
	}
}

func TestPageWindowSplitsPostsAndBoundsThePage(t *testing.T) {
	thread := "first\n\nsecond\n\nthird"
	text, shown, pages := pageWindow(thread, 2)
	if pages != 3 {
		t.Errorf("pages = %d, want 3", pages)
	}
	if shown != 2 {
		t.Errorf("shown = %d, want 2", shown)
	}
	if text != "second" {
		t.Errorf("page = %q, want the second post", text)
	}
	// A page outside the thread is read as the first page rather than as an
	// empty message: the buttons under the message always offer a real page.
	if _, shown, _ := pageWindow(thread, 99); shown != 1 {
		t.Errorf("page 99 of a 3-post thread showed page %d", shown)
	}
	if _, shown, _ := pageWindow(thread, 0); shown != 1 {
		t.Errorf("page 0 showed page %d", shown)
	}
	for _, blank := range []string{"", "   ", "\n\n"} {
		if _, _, pages := pageWindow(blank, 1); pages != 0 {
			t.Errorf("a thread of %q has %d pages, want none", blank, pages)
		}
	}
}

func TestReviewButtonsOfferFivePagesAtWice(t *testing.T) {
	// A thread with a hundred posts is paged five pages at a time around the page
	// being read: a hundred buttons is a keyboard nobody can read.
	buttons := reviewButtons("run-x", 12, 3)
	codes := make([]string, 0, len(buttons))
	for _, b := range buttons {
		press, err := parseReviewPress(b.Token)
		if err == nil && strings.HasPrefix(press.Code, ReviewPagePrefix) {
			codes = append(codes, strings.TrimPrefix(press.Code, ReviewPagePrefix))
		}
	}
	if len(codes) != maxReviewPages {
		t.Fatalf("the keyboard offers %d page buttons, want %d: %v", len(codes), maxReviewPages, codes)
	}
	if strings.Join(codes, ",") != "1,2,3,4,5" {
		t.Errorf("pages offered = %v, want the first five", codes)
	}
	last := reviewButtons("run-x", 12, 11)
	lastCodes := ""
	for _, b := range last {
		if press, err := parseReviewPress(b.Token); err == nil && strings.HasPrefix(press.Code, ReviewPagePrefix) {
			lastCodes += strings.TrimPrefix(press.Code, ReviewPagePrefix) + ","
		}
	}
	if lastCodes != "8,9,10,11,12," {
		t.Errorf("pages offered at the end = %q, want the last five", lastCodes)
	}
}

func TestReviewButtonsCarryNoTokenShorterThanTheCeiling(t *testing.T) {
	// The id is the run's own, so the payload is a run id long. It still has to
	// fit inside the Bot API's callback budget or Telegram refuses the keyboard.
	for _, b := range reviewButtons("run-20261218T101010Z-abcdef012345", 12, 1) {
		if len(b.Token) > flow.MaxCallbackBytes {
			t.Errorf("button %q carries %d bytes of callback data, over the Bot API's %d",
				b.Token, len(b.Token), flow.MaxCallbackBytes)
		}
		if b.Token == "" {
			t.Error("a button with no payload was built")
		}
	}
}

// ---------------------------------------------------------------------------
// Requirements 8 and 9: malformed presses, the allowlist
// ---------------------------------------------------------------------------

func TestReviewRefusesAMalformedPayload(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{name: "no fields at all", data: "rv:", want: UnknownButton},
		{name: "a field too many", data: "rv:run-x:ap:extra", want: UnknownButton},
		{name: "an id too few", data: "rv::ap", want: UnknownButton},
		{name: "a code no button sends", data: "rv:run-x:zz", want: UnknownButton},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := reviewService()
			bot := &fakeBot{}
			rec := &fakeRecorder{}
			chat := reviewChat(t, svc, bot, rec)

			_ = chat.Handle(context.Background(), notify.Update{
				ID: 2,
				Callback: &notify.CallbackQuery{QueryID: "qi-2", ChatID: boundChat, UserID: "7",
					MessageID: 77, Data: tt.data},
			})
			if len(bot.answers) == 0 {
				t.Error("the press was swallowed: the button was never answered")
			}
			if !strings.Contains(bot.lastText(t), "button") {
				t.Errorf("the operator was told %q", bot.lastText(t))
			}
			if got := lastEvent(t, rec); got.Outcome != audit.OutcomeRefused {
				t.Errorf("outcome = %q, want %q", got.Outcome, audit.OutcomeRefused)
			}
			if len(svc.approved) != 0 || len(svc.rejected) != 0 {
				t.Error("a malformed press decided a run")
			}
		})
	}
}

func TestReviewRefusesARunThisChatDoesNotServe(t *testing.T) {
	svc := reviewService()
	svc.runs = []app.RunInfo{{ID: "run-abc123def456", Profile: "someone-else", Status: "succeeded"}}
	svc.details["run-abc123def456"] = app.RunDetail{RunInfo: svc.runs[0]}
	bot := &fakeBot{}
	rec := &fakeRecorder{}
	chat := reviewChat(t, svc, bot, rec)

	err := chat.Handle(context.Background(), notify.Update{
		ID: 2,
		Callback: &notify.CallbackQuery{QueryID: "qi-2", ChatID: boundChat, UserID: "7",
			MessageID: 77, Data: reviewData("run-abc123def456", ReviewApprove)},
	})
	// A refusal is an answer the operator can read, not a transport failure, so
	// the proof is the message and the record rather than the error.
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !strings.Contains(bot.lastText(t), "review button could not be used") {
		t.Errorf("the operator was told %q", bot.lastText(t))
	}
	if len(svc.approved) != 0 {
		t.Error("another author's run was approved")
	}
	if got := lastEvent(t, rec); got.Outcome != audit.OutcomeRefused {
		t.Errorf("outcome = %q, want %q", got.Outcome, audit.OutcomeRefused)
	}
}

func TestReviewButtonsDoNotWorkFromAChatThatIsNotBound(t *testing.T) {
	svc := reviewService()
	bot := &fakeBot{}
	chat := reviewChat(t, svc, bot, nil)

	err := chat.Handle(context.Background(), notify.Update{
		ID: 2,
		Callback: &notify.CallbackQuery{QueryID: "qi-2", ChatID: "999", UserID: "7",
			MessageID: 77, Data: reviewData("run-abc123def456", ReviewApprove)},
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(svc.approved) != 0 {
		t.Error("an unbound chat approved a run")
	}
	if len(bot.answers) == 0 {
		t.Error("the unbound chat's button was never answered")
	}
}

// ---------------------------------------------------------------------------
// The rendering rules
// ---------------------------------------------------------------------------

func TestTruncateBytesCutsOnARuneBoundary(t *testing.T) {
	// The cut lands inside the last rune of the budget in the naive case, so the
	// text sent would carry a broken rune Telegram rejects.
	data := strings.Repeat("á", 100) // 200 bytes, every rune two bytes wide
	got := truncateBytes([]byte(data), 51)
	if len(got) != 50 {
		t.Errorf("the cut kept %d bytes, want a whole number of 2-byte runes", len(got))
	}
	long := strings.Repeat("é", 4000)
	if len(truncateBytes([]byte(long), maxArtifactBytes)) > maxArtifactBytes {
		t.Error("the artifact was not bounded")
	}
	short := "elpais.com"
	if truncateBytes([]byte(short), maxArtifactBytes) != short {
		t.Error("an artifact that fits was altered")
	}
	ascii := strings.Repeat("a", 10)
	if truncateBytes([]byte(ascii), 3) != "aaa" {
		t.Errorf("the cut of an ASCII artifact is %q", truncateBytes([]byte(ascii), 3))
	}
}

func TestChecksNamesEveryVerdictFieldTheOperatorNeeds(t *testing.T) {
	got := Checks(app.ReviewVerdict{
		RunID: "run-x", Topic: "a dolphin runs a marathon", Status: "not_ready",
		Reason: "the cover image is missing", FinalCheck: "warn", Findings: 2,
		Warnings: []string{"one warning"}, Errors: []string{"one error"}, BuildNotes: []string{"built"},
	})
	for _, want := range []string{"a dolphin runs a marathon", "the cover image is missing",
		"warn", "one warning", "one error", "built", "❌"} {
		if !strings.Contains(got, want) {
			t.Errorf("the verdict does not say %q: %q", want, got)
		}
	}
	ready := Checks(app.ReviewVerdict{RunID: "run-x", Ready: true, Quality: ptr(0.9)})
	if !strings.Contains(ready, "✅") {
		t.Errorf("a ready verdict is marked %q", ready)
	}
	if len([]rune(Checks(app.ReviewVerdict{RunID: strings.Repeat("x", 9000)}))) > flow.MaxTextRunes {
		t.Error("a verdict too long for a message was not bounded")
	}
}

func TestReviewPressNeedsAllThreeFields(t *testing.T) {
	tests := []struct {
		data string
		err  error
	}{
		{data: "nr:run-x:ap", err: ErrReviewPrefix},
		{data: "rv:run-x:ap:extra", err: ErrReviewPrefix},
		{data: "rv::ap", err: ErrReviewID},
		{data: "rv:run-x:", err: ErrReviewCode},
	}
	for _, tt := range tests {
		if _, err := parseReviewPress(tt.data); !errors.Is(err, tt.err) {
			t.Errorf("parseReviewPress(%q) = %v, want %v", tt.data, err, tt.err)
		}
	}
	press, err := parseReviewPress("rv:run-x:pg3")
	if err != nil {
		t.Fatalf("parseReviewPress: %v", err)
	}
	if press.RunID != "run-x" || press.Code != "pg3" || press.Page != 3 {
		t.Errorf("press = %+v, want run-x / pg3 / 3", press)
	}
	// A page number with a leading zero is not a page number: two buttons could
	// carry the same page under two payloads.
	if _, err := parseReviewPress("rv:run-x:pg03"); err == nil {
		t.Error("a zero-padded page number was accepted")
	}
	if _, err := parseReviewPress("rv:run-x:pg-1"); err == nil {
		t.Error("a negative page number was accepted")
	}
	if !isReviewPress("rv:run-x:ap") || isReviewPress("nr:run-x:o0") || isReviewPress("nope") {
		t.Error("isReviewPress claims a payload that is not this surface's")
	}
}

// ---------------------------------------------------------------------------
// Requirement 6: the Bot API ceilings, checked rather than assumed
// ---------------------------------------------------------------------------

func TestReviewPayloadsStayInsideTheDocumentedCeiling(t *testing.T) {
	// The ceiling is the Bot API's own: InlineKeyboardButton.callback_data is
	// documented as 1-64 bytes. Read at the time of writing from
	// https://core.telegram.org/bots/api/types/inlinekeyboardbutton.
	const ceiling = 64

	// The worst case the builders can emit: a run id at the longest length a
	// review button will name, and the longest code (a page number).
	for _, id := range []string{
		"r",
		"run-20261218T101010Z-abcdef012345", // what the manifest derives today
		strings.Repeat("x", reviewIDBudget), // the longest id a button will name
	} {
		for _, buttons := range [][]notify.Button{
			reviewButtons(id, 1, 1),
			reviewButtons(id, 400, 200),
		} {
			for _, b := range buttons {
				if len(b.Token) < 1 || len(b.Token) > ceiling {
					t.Errorf("button %q carries %d bytes of callback data, want 1..%d",
						b.Token, len(b.Token), ceiling)
				}
			}
		}
	}

	// The manifest bounds a run id body at 128 characters, so "run-" plus that
	// body is longer than any review button can carry. It gets no buttons rather
	// than a keyboard Telegram refuses to deliver.
	long := run.RunIDPrefix + strings.Repeat("z", 128)
	if reviewFits(long) {
		t.Fatal("a run id past the manifest's ceiling was treated as nameable on a button")
	}
	if got := reviewButtons(long, 3, 1); len(got) != 0 {
		t.Errorf("a run id too long for a button built %d buttons", len(got))
	}
	if !reviewFits(strings.Repeat("z", reviewIDBudget)) {
		t.Error("the longest nameable id was refused")
	}
	// And the budget leaves room for the longest code the builders emit.
	if len(reviewData(strings.Repeat("z", reviewIDBudget), reviewPageCode(9999))) > ceiling {
		t.Errorf("the longest payload is %d bytes, over %d",
			len(reviewData(strings.Repeat("z", reviewIDBudget), reviewPageCode(9999))), ceiling)
	}
}

func TestFinishedRunTooLongToNameCarriesNoReviewButtons(t *testing.T) {
	// The id is too long, the run is real, and the message must not look like a
	// message with no buttons on it.
	svc := reviewService()
	long := run.RunIDPrefix + strings.Repeat("z", 128)
	svc.runs = []app.RunInfo{{ID: long, Profile: "javi", Status: notify.StatusSucceeded}}
	svc.details[long] = app.RunDetail{RunInfo: svc.runs[0]}
	svc.artifacts[long+":thread"] = app.RunArtifact{Kind: "thread", Data: []byte("post")}
	bot := &fakeBot{}
	var logged []string
	chat := reviewChat(t, svc, bot, nil)
	chat.logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }

	buttons := chat.runButtons(svc.details[long])
	for _, b := range buttons {
		// The notification path still offers its own buttons: they name the run
		// by a signed token, not by its id, so they are unaffected.
		if isReviewPress(b.Token) {
			t.Errorf("a run too long to name carried the review button %q", b.Token)
		}
	}
	if len(logged) == 0 || !strings.Contains(logged[0], "too long") {
		t.Errorf("the surface logged %v, want it to say why there are no buttons", logged)
	}
}

// TestTheReviewPayloadsAreTheDocumentedOnes pins the literals a review button
// carries.
//
// The codes are renamed consistently in one commit, so no behavioural test can
// catch a rename: this surface mints the code and resolves it. What a rename
// would break is the record of the conversation (#253), which an operator reads
// to see which button was pressed, and any other surface learning to write these
// buttons.
func TestTheReviewPayloadsAreTheDocumentedOnes(t *testing.T) {
	const id = "run-abc123def456"
	for _, want := range []struct{ code, token string }{
		{ReviewApprove, "rv:run-abc123def456:ap"},
		{ReviewChanges, "rv:run-abc123def456:ch"},
		{ReviewReject, "rv:run-abc123def456:rj"},
		{ReviewSources, "rv:run-abc123def456:sr"},
		{ReviewChecks, "rv:run-abc123def456:ck"},
		{reviewPageCode(1), "rv:run-abc123def456:pg1"},
	} {
		if got := reviewData(id, want.code); got != want.token {
			t.Errorf("code %q is sent as %q, want %q", want.code, got, want.token)
		}
	}
	// And the button set offers exactly those payloads, so the table above is not
	// a table of codes nothing is built with.
	seen := map[string]bool{}
	for _, b := range reviewButtons(id, 3, 1) {
		seen[b.Token] = true
	}
	for _, want := range []string{
		"rv:run-abc123def456:ap", "rv:run-abc123def456:ch", "rv:run-abc123def456:rj",
		"rv:run-abc123def456:sr", "rv:run-abc123def456:ck",
	} {
		if !seen[want] {
			t.Errorf("the review buttons do not carry %q", want)
		}
	}
}

func TestAOnePageThreadIsNotOfferedAPagingButton(t *testing.T) {
	// A paging button on a one-page thread says the same thing twice, and worse:
	// pressing it answers with the page the operator was already reading.
	svc := reviewService()
	svc.artifacts["run-abc123def456:thread"] = app.RunArtifact{
		Kind: "thread", Data: []byte("one post and no more")}
	chat := reviewChat(t, svc, &fakeBot{}, nil)

	buttons := chat.threadReviewButtons("run-abc123def456")
	for _, b := range buttons {
		if strings.Contains(b.Token, ":"+ReviewPagePrefix) {
			t.Errorf("a one-page thread carried the paging button %q", b.Token)
		}
	}
	if len(buttons) != 5 {
		t.Errorf("a one-page thread carried %d buttons, want the five decisions", len(buttons))
	}

	// Two pages, and the window offers both of them.
	svc.artifacts["run-abc123def456:thread"] = app.RunArtifact{
		Kind: "thread", Data: []byte("first post\n\nsecond post")}
	buttons = chat.threadReviewButtons("run-abc123def456")
	paging := 0
	for _, b := range buttons {
		if strings.Contains(b.Token, ":"+ReviewPagePrefix) {
			paging++
		}
	}
	if paging != 2 {
		t.Errorf("a two-page thread carried %d paging buttons, want two", paging)
	}
}

func TestASourceListLongerThanOneMessageIsCut(t *testing.T) {
	// One artifact inside one message is bounded by the Bot API's message ceiling
	// (4096 characters) and by the surface's own bound on what one button's answer
	// should carry. The cut is on a rune boundary, so a multibyte source name is
	// never cut in half.
	svc := reviewService()
	svc.artifacts["run-abc123def456:sources"] = app.RunArtifact{
		Kind: "sources", Data: []byte(strings.Repeat("elpais.com/análisis\n", 400))}
	chat := reviewChat(t, svc, &fakeBot{}, nil)

	if err := pressReview(t, chat, ReviewSources); err != nil {
		t.Fatalf("press sources: %v", err)
	}
	got := botOf(chat).lastText(t)
	if n := len([]rune(got)); n > 3500 {
		t.Errorf("the sources answer is %d runes, over the message bound of 3500", n)
	}
	if !strings.Contains(got, "elpais.com") {
		t.Errorf("the cut answer does not begin with the sources: %q", got[:min(80, len(got))])
	}
	// The markup survives the cut, which is the point of bounding the artifact
	// rather than the message: the answer is cut inside the artifact and still
	// closes its own block, where a clamp over the whole string would cut the
	// markup off and leave an unterminated <pre> on the operator's screen.
	if !strings.HasSuffix(strings.TrimSpace(got), "</pre>") {
		t.Errorf("the cut answer does not close its markup: %q", got[max(0, len(got)-40):])
	}
}
