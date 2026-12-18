package telegram

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
)

// ---------------------------------------------------------------------------
// Fakes
// ---------------------------------------------------------------------------

// sentText is one message the surface answered.
type sentText struct {
	chatID  string
	text    string
	replyTo int
}

// sentMenu is one question the surface asked with buttons under it.
type sentMenu struct {
	chatID  string
	text    string
	buttons []notify.Button
	replyTo int
}

// fakeBot records what the surface said and to whom.
type fakeBot struct {
	mu       sync.Mutex
	sent     []sentText
	menus    []sentMenu
	facts    []notify.RunFacts
	edits    []notify.Edit
	answers  []string
	answered []string
	chatID   string
	hook     notify.Webhook
	hookEr   error
	verifyCB notify.Callback
	verifyEr error
	pollEr   error
	polls    int
	offsets  []int64
	updates  []notify.Update
	// menuEr makes the next SendMenu fail, which is how a test says "the
	// question never arrived" without a Telegram that is down.
	menuEr error
}

func (f *fakeBot) SendText(_ context.Context, chatID, text string, replyTo int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sentText{chatID: chatID, text: text, replyTo: replyTo})
	return "4242", nil
}

func (f *fakeBot) SendMenu(_ context.Context, chatID, text string, buttons []notify.Button, replyTo int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.menuEr != nil {
		err := f.menuEr
		f.menuEr = nil
		return "", err
	}
	f.sent = append(f.sent, sentText{chatID: chatID, text: text, replyTo: replyTo})
	f.menus = append(f.menus, sentMenu{chatID: chatID, text: text, buttons: buttons, replyTo: replyTo})
	return "4242", nil
}

// Buttons returns the signed buttons the notification path would put on a
// finished run.
func (f *fakeBot) Buttons(facts notify.RunFacts) []notify.Button {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.facts = append(f.facts, facts)
	return []notify.Button{
		{Label: "Open the run", Action: notify.ActionOpenRun, RunID: facts.RunID, Token: "tok-" + facts.RunID},
		{Label: "Retry", Action: notify.ActionRetry, RunID: facts.RunID, Stage: "write", Token: "tok-" + facts.RunID},
	}
}

// lastMenu is the menu the surface asked with last, read through the fake.
func (f *fakeBot) lastMenu(t *testing.T) sentMenu {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.menus) == 0 {
		t.Fatal("the surface asked no question with buttons")
	}
	return f.menus[len(f.menus)-1]
}

// editCount is how many messages the surface has replaced in place.
func (f *fakeBot) editCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.edits)
}

// lastEdit is the message the surface replaced last, read through the fake.
func (f *fakeBot) lastEdit(t *testing.T) notify.Edit {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.edits) == 0 {
		t.Fatal("the surface replaced no message")
	}
	return f.edits[len(f.edits)-1]
}

// lastMenus is every question the surface asked with buttons, in order.
func (f *fakeBot) lastMenus(t *testing.T) []sentMenu {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.menus) == 0 {
		t.Fatal("the surface asked no question with buttons")
	}
	out := make([]sentMenu, len(f.menus))
	copy(out, f.menus)
	return out
}

// lastText is the last thing the surface said, with or without buttons.
func (f *fakeBot) lastText(t *testing.T) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) == 0 {
		t.Fatal("the surface answered nothing")
	}
	return f.sent[len(f.sent)-1].text
}

func (f *fakeBot) EditMessage(_ context.Context, e notify.Edit) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits = append(f.edits, e)
	return nil
}

func (f *fakeBot) AnswerCallbackQuery(_ context.Context, queryID, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answered = append(f.answered, queryID)
	f.answers = append(f.answers, text)
	return nil
}

func (f *fakeBot) VerifyCallback(string) (notify.Callback, error) {
	if f.verifyEr != nil {
		return notify.Callback{}, f.verifyEr
	}
	return f.verifyCB, nil
}

func (f *fakeBot) Answer(cb notify.Callback, err error) string {
	if err != nil {
		return "⛔ " + err.Error()
	}
	return "✅ " + string(cb.Action)
}

func (f *fakeBot) WebhookInfo(context.Context) (notify.Webhook, error) {
	return f.hook, f.hookEr
}

func (f *fakeBot) ReceiveUpdates(_ context.Context, offset int64) ([]notify.Update, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polls++
	f.offsets = append(f.offsets, offset)
	if f.pollEr != nil {
		return nil, f.pollEr
	}
	return f.updates, nil
}

func (f *fakeBot) ChatID() string { return f.chatID }

func (f *fakeBot) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

// fakeService is the newsroom the chat drives.
type fakeService struct {
	mu sync.Mutex

	recipes  []app.RecipeOption
	recipeEr error
	// recipeDetail is what Recipe answers: the input schema the keyboard has to
	// check before it promises a run it cannot ask for (#254).
	recipeDetail   app.RecipeDetail
	recipeDetailEr error
	valid          app.RecipeValidation

	started   []app.NewRunIntent
	startID   string
	startEr   error
	runs      []app.RunInfo
	runsEr    error
	details   map[string]app.RunDetail
	detailEr  error
	retried   []string
	retryEr   error
	resumed   []string
	resumeEr  error
	verdicts  map[string]app.ReviewVerdict
	verdictEr error
	artifacts map[string]app.RunArtifact

	inFlight  string
	cancelled int
	done      chan struct{}

	profiles     []app.ProfileOption
	profilesEr   error
	profileCalls int

	approved  []string
	rejected  []string
	approveEr error
	rejectEr  error
	pubNotes  []string
}

func baseService() *fakeService {
	return &fakeService{
		startID:   "run-1",
		details:   map[string]app.RunDetail{},
		verdicts:  map[string]app.ReviewVerdict{},
		artifacts: map[string]app.RunArtifact{},
		recipes:   []app.RecipeOption{{ID: "standard"}, {ID: "week-review", Title: "Week review"}},
		valid:     app.RecipeValidation{Valid: true, Format: "thread"},
	}
}

func (f *fakeService) Profiles() ([]app.ProfileOption, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.profileCalls++
	return f.profiles, f.profilesEr
}

func (f *fakeService) Recipes(string) ([]app.RecipeOption, error) {
	if f.recipeEr != nil {
		return nil, f.recipeEr
	}
	return f.recipes, nil
}

func (f *fakeService) Recipe(string, string) (app.RecipeDetail, error) {
	if f.recipeDetailEr != nil {
		return app.RecipeDetail{}, f.recipeDetailEr
	}
	return f.recipeDetail, nil
}

func (f *fakeService) ValidateRecipeInputs(string, string, map[string]string) (app.RecipeValidation, error) {
	return f.valid, nil
}

func (f *fakeService) StartNewRun(_ context.Context, intent app.NewRunIntent) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startEr != nil {
		return "", f.startEr
	}
	f.started = append(f.started, intent)
	return f.startID, nil
}

func (f *fakeService) ListRuns(context.Context) ([]app.RunInfo, error) {
	if f.runsEr != nil {
		return nil, f.runsEr
	}
	return f.runs, nil
}

func (f *fakeService) RunDetail(_ context.Context, id string) (app.RunDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.detailEr != nil {
		return app.RunDetail{}, f.detailEr
	}
	d, ok := f.details[id]
	if !ok {
		return app.RunDetail{}, errors.New("no such run")
	}
	return d, nil
}

func (f *fakeService) RetryStage(_ context.Context, id, stage string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.retryEr != nil {
		return f.retryEr
	}
	f.retried = append(f.retried, id+" "+stage)
	return nil
}

func (f *fakeService) Cancel() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled++
}

func (f *fakeService) InFlight() string { return f.inFlight }

func (f *fakeService) Done() <-chan struct{} { return f.done }

func (f *fakeService) Review(id string) (app.ReviewVerdict, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.verdictEr != nil {
		return app.ReviewVerdict{}, f.verdictEr
	}
	v, ok := f.verdicts[id]
	if !ok {
		return app.ReviewVerdict{}, errors.New("no review has been built for this run")
	}
	return v, nil
}

func (f *fakeService) RunArtifact(id, kind string) (app.RunArtifact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.artifacts[id+":"+kind]
	if !ok {
		return app.RunArtifact{}, errors.New("no such artifact")
	}
	return a, nil
}

func (f *fakeService) ResumeRun(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resumeEr != nil {
		return f.resumeEr
	}
	f.resumed = append(f.resumed, id)
	return nil
}

func (f *fakeService) ApprovePublication(_ context.Context, runID, note string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.approveEr != nil {
		return f.approveEr
	}
	f.approved = append(f.approved, runID)
	f.pubNotes = append(f.pubNotes, note)
	return nil
}

func (f *fakeService) RejectPublication(_ context.Context, runID, note string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rejectEr != nil {
		return f.rejectEr
	}
	f.rejected = append(f.rejected, runID)
	f.pubNotes = append(f.pubNotes, note)
	return nil
}

var (
	_ Service   = (*fakeService)(nil)
	_ Publisher = (*fakeService)(nil)
	_ Bot       = (*fakeBot)(nil)
)

const boundChat = "100"

// newChat builds a surface over the fakes, bound to one chat.
func newChat(t *testing.T, svc *fakeService, bot *fakeBot, rows ...Binding) *Chat {
	t.Helper()
	if len(rows) == 0 {
		rows = []Binding{{ChatID: boundChat, Profile: "javi"}}
	}
	table, err := NewTable(rows)
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	chat, err := NewChat(Config{Table: table, Service: svc, Publisher: svc, Bot: bot})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	return chat
}

// ask sends one message from the bound chat and returns what was answered.
func ask(t *testing.T, chat *Chat, text string) string {
	t.Helper()
	err := chat.Handle(context.Background(), notify.Update{
		ID:      1,
		Message: &notify.Incoming{ChatID: boundChat, UserID: "7", Text: text},
	})
	if err != nil {
		t.Fatalf("Handle(%q): %v", text, err)
	}
	return chat.lastAnswer(t)
}

// svcOf returns the newsroom the chat drives, read through the chat so the
// assertions are about what the chat actually did to it.
func svcOf(c *Chat) *fakeService { return c.svc.(*fakeService) }

// botOf returns the notification path the chat answers on.
func botOf(c *Chat) *fakeBot { return c.bot.(*fakeBot) }

// lastAnswer is what the surface said last, read through the fake that holds it.
func (c *Chat) lastAnswer(t *testing.T) string {
	t.Helper()
	bot, ok := c.bot.(*fakeBot)
	if !ok {
		t.Fatal("the chat is not answering on the fake")
	}
	bot.mu.Lock()
	defer bot.mu.Unlock()
	if len(bot.sent) == 0 {
		t.Fatal("the surface answered nothing")
	}
	return bot.sent[len(bot.sent)-1].text
}

// ---------------------------------------------------------------------------
// Construction
// ---------------------------------------------------------------------------

func TestNewChat_RefusesWithoutANewsroomOrABot(t *testing.T) {
	table, err := NewTable([]Binding{{ChatID: boundChat, Profile: "javi"}})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	if _, err := NewChat(Config{Table: table, Bot: &fakeBot{}}); err == nil {
		t.Error("expected a surface with no newsroom to be refused")
	}
	if _, err := NewChat(Config{Table: table, Service: baseService()}); err == nil {
		t.Error("expected a surface with no notification path to be refused")
	}
	// A surface with neither is the newsroom that is not configured at all, and
	// refusing it is what keeps "no telegram section" from starting a listener.
	if _, err := NewChat(Config{}); err == nil {
		t.Error("expected an unconfigured surface to be refused")
	}
}

func TestNewChat_LeavesAPublisherOptional(t *testing.T) {
	// A newsroom with no publication surface is a legitimate configuration: the
	// chat still starts runs and reads them, it just cannot approve anything.
	chat, err := NewChat(Config{Table: nil, Service: baseService(), Bot: &fakeBot{}})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	if chat.pub != nil {
		t.Error("expected no publisher")
	}
}

// ---------------------------------------------------------------------------
// The refusal that is the whole point of the table
// ---------------------------------------------------------------------------

func TestHandle_RefusesAChatTheTableDoesNotKnow(t *testing.T) {
	chat := newChat(t, baseService(), &fakeBot{})
	err := chat.Handle(context.Background(), notify.Update{
		ID:      1,
		Message: &notify.Incoming{ChatID: "999", UserID: "7", Text: "/new the trade"},
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	got := chat.lastAnswer(t)
	if !strings.Contains(got, "not bound") {
		t.Errorf("answer = %q, want the refusal", got)
	}
	// The refusal is what an operator reads, and it has to say how to be served
	// rather than just that they are not.
	if !strings.Contains(got, "telegram.bindings") {
		t.Errorf("answer = %q, want it to name what would fix it", got)
	}
	// And it must not have started anything.
	if len(svcOf(chat).started) != 0 {
		t.Error("an unbound chat started a run")
	}
}

func TestHandle_ServesOnlyTheRowsItResolved(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{
		{ID: "run-mine", Profile: "javi", Topic: "mine", Status: "running"},
		{ID: "run-theirs", Profile: "mundodolphins", Topic: "theirs", Status: "running"},
	}
	svc.details["run-mine"] = app.RunDetail{RunInfo: svc.runs[0]}
	chat := newChat(t, svc, &fakeBot{}, Binding{ChatID: boundChat, Profile: "javi"})

	got := ask(t, chat, "/runs")
	if !strings.Contains(got, "run-mine") {
		t.Errorf("answer = %q, want this profile's run", got)
	}
	// Listing another author layer's runs is the question the binding exists to
	// prevent, so it must not be answered even by accident.
	if strings.Contains(got, "run-theirs") {
		t.Errorf("answer = %q, want no other author layer's run", got)
	}
}

func TestHandle_AnUpdateWithNoMessageIsIgnored(t *testing.T) {
	chat := newChat(t, baseService(), &fakeBot{})
	if err := chat.Handle(context.Background(), notify.Update{ID: 5}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if botOf(chat).count() != 0 {
		t.Error("an update with no message was answered")
	}
}

// ---------------------------------------------------------------------------
// Commands that cost nothing
// ---------------------------------------------------------------------------

func TestHandle_FreeTextStartsNothing(t *testing.T) {
	svc := baseService()
	chat := newChat(t, svc, &fakeBot{})
	got := ask(t, chat, "write me an article about the trade")
	if !strings.Contains(got, "I only act on commands") {
		t.Errorf("answer = %q, want the refusal", got)
	}
	if len(svc.started) != 0 {
		t.Error("free text started a run")
	}
}

func TestHandle_UnknownCommandSaysWhatItAnswers(t *testing.T) {
	got := ask(t, newChat(t, baseService(), &fakeBot{}), "/publish now")
	if !strings.Contains(got, "/publish") {
		t.Errorf("answer = %q, want the command it does not know", got)
	}
	if !strings.Contains(got, "/new") {
		t.Errorf("answer = %q, want the list of what it does answer", got)
	}
}

func TestHandle_RefusesACommandWithNoArgumentAndShowsTheUsage(t *testing.T) {
	got := ask(t, newChat(t, baseService(), &fakeBot{}), "/new")
	if !strings.Contains(got, "<topic>") {
		t.Errorf("answer = %q, want the usage", got)
	}
}

func TestHandle_ProfilesListsTheChatsOwnRows(t *testing.T) {
	chat := newChat(t, baseService(), &fakeBot{},
		Binding{ChatID: boundChat, Profile: "mundodolphins"},
		Binding{ChatID: boundChat, UserID: "7", Profile: "javi"})
	got := ask(t, chat, "/profiles")
	if !strings.Contains(got, "javi") || !strings.Contains(got, "mundodolphins") {
		t.Errorf("answer = %q, want both rows", got)
	}
	if !strings.Contains(got, "→ <code>javi</code>") {
		t.Errorf("answer = %q, want the resolved row marked", got)
	}
}

func TestHandle_RecipesReadsTheBoundAuthorLayer(t *testing.T) {
	svc := baseService()
	chat := newChat(t, svc, &fakeBot{}, Binding{ChatID: boundChat, Profile: "javi", DefaultRecipe: "week-review"})
	got := ask(t, chat, "/recipes")
	if !strings.Contains(got, "week-review") {
		t.Errorf("answer = %q, want the recipes", got)
	}
	if !strings.Contains(got, "this chat's default") {
		t.Errorf("answer = %q, want the default marked", got)
	}
}

func TestHandle_RecipesReportsAListItCouldNotRead(t *testing.T) {
	svc := baseService()
	svc.recipeEr = errors.New("the recipes root is missing")
	got := ask(t, newChat(t, svc, &fakeBot{}), "/recipes")
	if !strings.Contains(got, "could not be read") {
		t.Errorf("answer = %q, want the failure", got)
	}
}

// ---------------------------------------------------------------------------
// Starting runs
// ---------------------------------------------------------------------------

func TestHandle_NewStartsARunUnderTheBoundProfile(t *testing.T) {
	svc := baseService()
	svc.startID = "run-9"
	svc.details["run-9"] = app.RunDetail{RunInfo: app.RunInfo{ID: "run-9", Topic: "the trade", Profile: "javi", Status: "running"}}
	chat := newChat(t, svc, &fakeBot{}, Binding{ChatID: boundChat, Profile: "javi", DefaultFormat: "thread"})

	got := ask(t, chat, "/new the trade")
	if len(svc.started) != 1 {
		t.Fatalf("started %d runs, want one", len(svc.started))
	}
	intent := svc.started[0]
	// The bound profile and the bound format, never anything the message said.
	if intent.Profile != "javi" {
		t.Errorf("profile = %q, want the bound one", intent.Profile)
	}
	if intent.Format != "thread" {
		t.Errorf("format = %q, want the bound default", intent.Format)
	}
	if intent.Topic != "the trade" {
		t.Errorf("topic = %q", intent.Topic)
	}
	// The operator is told the run exists and where to read it.
	if !strings.Contains(got, "run-9") {
		t.Errorf("answer = %q, want the run id", got)
	}
}

func TestHandle_NewRefusesWhenARunIsAlreadyInFlight(t *testing.T) {
	svc := baseService()
	svc.startEr = errors.New("a run is already in flight")
	got := ask(t, newChat(t, svc, &fakeBot{}), "/new the trade")
	if !strings.Contains(got, "already in flight") {
		t.Errorf("answer = %q, want the refusal to name the cause", got)
	}
}

func TestHandle_RecipeValidatesBeforeClaimingARun(t *testing.T) {
	svc := baseService()
	svc.valid = app.RecipeValidation{Valid: false, Errors: []app.RecipeFieldError{{Name: "week", Code: "missing", Message: "is required"}}}
	got := ask(t, newChat(t, svc, &fakeBot{}), "/recipe week-review")
	if !strings.Contains(got, "is required") {
		t.Errorf("answer = %q, want the refusal reason", got)
	}
	// A run created and then failed inside the pipeline is a run somebody has to
	// clean up; refusing first means there is nothing to clean up.
	if len(svc.started) != 0 {
		t.Error("a run with refused inputs was started anyway")
	}
}

func TestHandle_RecipeStartsWithTheGivenInputs(t *testing.T) {
	svc := baseService()
	svc.startID = "run-11"
	svc.details["run-11"] = app.RunDetail{RunInfo: app.RunInfo{ID: "run-11", Status: "running"}}
	chat := newChat(t, svc, &fakeBot{})

	ask(t, chat, "/recipe week-review topic=the trade week=37")
	if len(svc.started) != 1 {
		t.Fatalf("started %d runs, want one", len(svc.started))
	}
	intent := svc.started[0]
	if intent.Recipe != "week-review" {
		t.Errorf("recipe = %q", intent.Recipe)
	}
	if intent.RecipeInputs["topic"] != "the trade" || intent.RecipeInputs["week"] != "37" {
		t.Errorf("inputs = %v", intent.RecipeInputs)
	}
	// The recipe presets the format when the binding did not name one.
	if intent.Format != "thread" {
		t.Errorf("format = %q, want the format the recipe presets", intent.Format)
	}
}

func TestHandle_RecipeFallsBackToTheChatsDefault(t *testing.T) {
	svc := baseService()
	svc.details["run-1"] = app.RunDetail{RunInfo: app.RunInfo{ID: "run-1", Status: "running"}}
	chat := newChat(t, svc, &fakeBot{}, Binding{ChatID: boundChat, Profile: "javi", DefaultRecipe: "week-review"})
	ask(t, chat, "/new the trade")
	if svc.started[0].Recipe != "week-review" {
		t.Errorf("recipe = %q, want the chat's default", svc.started[0].Recipe)
	}
}

func TestHandle_SuggestDoesNotStartARun(t *testing.T) {
	svc := baseService()
	svc.valid = app.RecipeValidation{Valid: true, Topic: "the trade", Inputs: []app.ResolvedRecipeInput{{Name: "week", Value: "37"}}}
	chat := newChat(t, svc, &fakeBot{}, Binding{ChatID: boundChat, Profile: "javi", DefaultRecipe: "week-review"})
	got := ask(t, chat, "/suggest the trade")
	if len(svc.started) != 0 {
		t.Error("/suggest started a run")
	}
	for _, want := range []string{"week-review", "week", "37"} {
		if !strings.Contains(got, want) {
			t.Errorf("answer = %q, want it to mention %q", got, want)
		}
	}
}

func TestHandle_SuggestWithNoDefaultRecipeSaysSo(t *testing.T) {
	got := ask(t, newChat(t, baseService(), &fakeBot{}), "/suggest the trade")
	if !strings.Contains(got, "no default recipe") {
		t.Errorf("answer = %q, want the explanation", got)
	}
	if !strings.Contains(got, "/new") {
		t.Errorf("answer = %q, want the path it does offer", got)
	}
}

// ---------------------------------------------------------------------------
// Reading runs
// ---------------------------------------------------------------------------

func TestHandle_StatusWithNoArgumentUsesTheNewestRunOfTheProfile(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{
		{ID: "run-theirs", Profile: "mundodolphins", Status: "running"},
		{ID: "run-mine", Profile: "javi", Status: "running"},
	}
	svc.details["run-mine"] = app.RunDetail{RunInfo: svc.runs[1]}
	got := ask(t, newChat(t, svc, &fakeBot{}), "/status")
	if !strings.Contains(got, "run-mine") {
		t.Errorf("answer = %q, want this profile's newest run", got)
	}
	if strings.Contains(got, "run-theirs") {
		t.Errorf("answer = %q, want no other author layer's run", got)
	}
}

func TestHandle_StatusWithNoRunYetSaysHowToStartOne(t *testing.T) {
	got := ask(t, newChat(t, baseService(), &fakeBot{}), "/status")
	if !strings.Contains(got, "no runs yet") {
		t.Errorf("answer = %q, want the explanation", got)
	}
	if !strings.Contains(got, "/new") {
		t.Errorf("answer = %q, want the path it does offer", got)
	}
}

func TestHandle_StatusRefusesAnotherProfileRunEvenWhenNamed(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-theirs", Profile: "mundodolphins", Status: "running"}}
	got := ask(t, newChat(t, svc, &fakeBot{}), "/status run-theirs")
	if !strings.Contains(got, "another author layer") {
		t.Errorf("answer = %q, want the refusal", got)
	}
}

func TestHandle_StatusRefusesAnAmbiguousShortId(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{
		{ID: "run-aa-mine", Profile: "javi", Status: "running"},
		{ID: "run-ab-mine", Profile: "javi", Status: "running"},
	}
	got := ask(t, newChat(t, svc, &fakeBot{}), "/status run-a")
	if !strings.Contains(got, "matches 2 runs") {
		t.Errorf("answer = %q, want the refusal", got)
	}
}

func TestHandle_StatusResolvesAnUnambiguousShortId(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{
		{ID: "run-aa-mine", Profile: "javi", Status: "running"},
		{ID: "run-bb-theirs", Profile: "mundodolphins", Status: "running"},
	}
	svc.details["run-aa-mine"] = app.RunDetail{RunInfo: svc.runs[0]}
	got := ask(t, newChat(t, svc, &fakeBot{}), "/status run-aa")
	if !strings.Contains(got, "run-aa-mine") {
		t.Errorf("answer = %q, want the resolved run", got)
	}
}

func TestHandle_StatusReportsARefusalItCouldNotRead(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "running"}}
	svc.detailEr = errors.New("the manifest is gone")
	got := ask(t, newChat(t, svc, &fakeBot{}), "/status run-1")
	if !strings.Contains(got, "could not be read") {
		t.Errorf("answer = %q, want the failure", got)
	}
}

func TestHandle_StatusSaysWhenTheReadinessGateCannotBeRead(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "running"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	svc.verdictEr = errors.New("no review has been built")
	got := ask(t, newChat(t, svc, &fakeBot{}), "/status run-1")
	if !strings.Contains(got, "could not be read") {
		t.Errorf("answer = %q, want the gate's failure", got)
	}
}

// ---------------------------------------------------------------------------
// Decisions
// ---------------------------------------------------------------------------

func TestHandle_ApproveRecordsTheApprovalFromTheChat(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "succeeded"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0], Reason: "everything checked"}
	chat := newChat(t, svc, &fakeBot{})

	got := ask(t, chat, "/approve run-1")
	if len(svc.approved) != 1 || svc.approved[0] != "run-1" {
		t.Fatalf("approved = %v, want run-1", svc.approved)
	}
	// The note says where the human was: an approval recorded without that is
	// indistinguishable from one given in a browser.
	if svc.pubNotes[0] != ApprovalNote {
		t.Errorf("note = %q, want %q", svc.pubNotes[0], ApprovalNote)
	}
	// And the confirmation says the newsroom does not publish.
	if !strings.Contains(got, "does not publish") {
		t.Errorf("answer = %q, want the rule stated", got)
	}
}

func TestHandle_RejectWithdrawsTheApproval(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "succeeded"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	got := ask(t, newChat(t, svc, &fakeBot{}), "/reject run-1")
	if len(svc.rejected) != 1 || svc.rejected[0] != "run-1" {
		t.Fatalf("rejected = %v, want run-1", svc.rejected)
	}
	if svc.pubNotes[0] != RejectionNote {
		t.Errorf("note = %q, want %q", svc.pubNotes[0], RejectionNote)
	}
	if !strings.Contains(got, "🚫") {
		t.Errorf("answer = %q, want the rejection marker", got)
	}
}

func TestHandle_ApproveReportsAFailureWithoutAConfirmation(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "succeeded"}}
	svc.approveEr = errors.New("the readiness gate is not satisfied")
	got := ask(t, newChat(t, svc, &fakeBot{}), "/approve run-1")
	if !strings.Contains(got, "readiness gate") {
		t.Errorf("answer = %q, want the reason", got)
	}
	if strings.Contains(got, "✅") {
		t.Errorf("answer = %q, want no confirmation of an approval that failed", got)
	}
}

func TestHandle_DecideWithNoPublisherSaysWhatIsMissing(t *testing.T) {
	table, err := NewTable([]Binding{{ChatID: boundChat, Profile: "javi"}})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	bot := &fakeBot{}
	chat, err := NewChat(Config{Table: table, Service: baseService(), Bot: bot})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	got := ask(t, chat, "/approve run-1")
	if !strings.Contains(got, "no publication surface") {
		t.Errorf("answer = %q, want the explanation", got)
	}
	// The rule the newsroom holds is worth restating at the one place an
	// operator might think approving publishes something.
	if !strings.Contains(got, "does not publish") {
		t.Errorf("answer = %q, want the rule stated", got)
	}
	got = ask(t, chat, "/reject run-1")
	if !strings.Contains(got, "no approval to withdraw") {
		t.Errorf("answer = %q, want the rejection explanation", got)
	}
}

// ---------------------------------------------------------------------------
// Lifecycle
// ---------------------------------------------------------------------------

func TestHandle_RetryReRunsTheStageOfTheNewestRun(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "failed"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	got := ask(t, newChat(t, svc, &fakeBot{}), "/retry write")
	if len(svc.retried) != 1 || svc.retried[0] != "run-1 write" {
		t.Fatalf("retried = %v, want run-1 write", svc.retried)
	}
	if !strings.Contains(got, "run-1") {
		t.Errorf("answer = %q, want the run", got)
	}
}

func TestHandle_RetryReportsARefusal(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "failed"}}
	svc.retryEr = errors.New("the run has not failed")
	got := ask(t, newChat(t, svc, &fakeBot{}), "/retry write run-1")
	if !strings.Contains(got, "has not failed") {
		t.Errorf("answer = %q, want the reason", got)
	}
}

func TestHandle_CancelRefusesWhenNothingIsInFlight(t *testing.T) {
	got := ask(t, newChat(t, baseService(), &fakeBot{}), "/cancel")
	if !strings.Contains(got, "nothing to cancel") {
		t.Errorf("answer = %q, want the refusal", got)
	}
}

func TestHandle_CancelRefusesARunThatIsNotInFlight(t *testing.T) {
	svc := baseService()
	svc.inFlight = "run-inflight"
	svc.runs = []app.RunInfo{
		{ID: "run-inflight", Profile: "javi", Status: "running"},
		{ID: "run-other", Profile: "javi", Status: "succeeded"},
	}
	got := ask(t, newChat(t, svc, &fakeBot{}), "/cancel run-other")
	if !strings.Contains(got, "not the one in flight") {
		t.Errorf("answer = %q, want the refusal", got)
	}
	if svc.cancelled != 0 {
		t.Error("a run that was not in flight was cancelled")
	}
}

func TestHandle_CancelStopsTheRunInFlight(t *testing.T) {
	svc := baseService()
	svc.inFlight = "run-inflight"
	svc.runs = []app.RunInfo{{ID: "run-inflight", Profile: "javi", Status: "running"}}
	got := ask(t, newChat(t, svc, &fakeBot{}), "/cancel")
	if svc.cancelled != 1 {
		t.Fatalf("cancelled %d times, want once", svc.cancelled)
	}
	// A cancelled run stays resumable, and saying so is what stops an operator
	// from thinking the work is lost.
	if !strings.Contains(got, "resumable") {
		t.Errorf("answer = %q, want the state stated", got)
	}
}

// ---------------------------------------------------------------------------
// Following a run
// ---------------------------------------------------------------------------

func TestHandle_FollowEditsOneMessageWhenTheRunHasNotFinished(t *testing.T) {
	svc := baseService()
	svc.done = make(chan struct{})
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "running"}}
	// The run moves once, then finishes.
	svc.details["run-1"] = app.RunDetail{
		RunInfo: app.RunInfo{ID: "run-1", Status: "running", Topic: "the trade"},
		Stages:  []app.StageInfo{{Name: "discovery", Status: "running"}},
	}
	chat := newChat(t, svc, &fakeBot{})
	chat.followEvery = time.Millisecond

	go func() {
		time.Sleep(5 * time.Millisecond)
		svc.mu.Lock()
		svc.details["run-1"] = app.RunDetail{
			RunInfo: app.RunInfo{ID: "run-1", Status: "running", Topic: "the trade"},
			Stages:  []app.StageInfo{{Name: "discovery", Status: "succeeded"}, {Name: "write", Status: "running"}},
		}
		svc.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		svc.mu.Lock()
		svc.details["run-1"] = app.RunDetail{
			RunInfo: app.RunInfo{ID: "run-1", Status: "succeeded", Topic: "the trade"},
			Stages: []app.StageInfo{
				{Name: "discovery", Status: "succeeded"},
				{Name: "write", Status: "succeeded"},
			},
		}
		svc.mu.Unlock()
		close(svc.done)
	}()

	if err := chat.Handle(context.Background(), notify.Update{
		ID:      1,
		Message: &notify.Incoming{ChatID: boundChat, UserID: "7", Text: "/follow run-1"},
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}

	// One message was sent and the rest were edits of it: a message per stage is
	// a notification storm that buries the run that actually finished.
	if botOf(chat).count() != 1 {
		t.Errorf("%d messages were sent, want one", botOf(chat).count())
	}
	if len(botOf(chat).edits) == 0 {
		t.Fatal("the run's progress was never edited into the message")
	}
	for _, e := range botOf(chat).edits {
		if e.MessageID != 4242 {
			t.Errorf("edit message id = %d, want the one that was sent", e.MessageID)
		}
	}
	// The last thing the operator is left with is the finished run.
	lastEdit := botOf(chat).edits[len(botOf(chat).edits)-1]
	if !strings.Contains(lastEdit.Body.Text, "succeeded") {
		t.Errorf("last edit = %q, want the finished run", lastEdit.Body.Text)
	}
}

func TestHandle_FollowSendsTheFinishedRunWithoutEditing(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "succeeded"}}
	svc.details["run-1"] = app.RunDetail{
		RunInfo: app.RunInfo{ID: "run-1", Status: "succeeded", Topic: "the trade"},
		Stages:  []app.StageInfo{{Name: "write", Status: "succeeded"}},
	}
	chat := newChat(t, svc, &fakeBot{})
	if err := chat.Handle(context.Background(), notify.Update{
		ID:      1,
		Message: &notify.Incoming{ChatID: boundChat, UserID: "7", Text: "/follow run-1"},
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if botOf(chat).count() != 1 {
		t.Errorf("%d messages were sent, want one", botOf(chat).count())
	}
	// Nothing to follow means nothing to edit; an edit of a message that was
	// never sent would fail on the Bot API and lose the answer.
	if len(botOf(chat).edits) != 0 {
		t.Errorf("%d edits were made, want none", len(botOf(chat).edits))
	}
}

func TestHandle_FollowDoesNotEditTwiceForOneState(t *testing.T) {
	svc := baseService()
	svc.done = make(chan struct{})
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "running"}}
	state := app.RunDetail{
		RunInfo: app.RunInfo{ID: "run-1", Status: "running", Topic: "the trade"},
		Stages:  []app.StageInfo{{Name: "discovery", Status: "running"}},
	}
	svc.details["run-1"] = state
	chat := newChat(t, svc, &fakeBot{})
	chat.followEvery = time.Millisecond

	go func() {
		time.Sleep(10 * time.Millisecond)
		close(svc.done)
	}()
	if err := chat.Handle(context.Background(), notify.Update{
		ID:      1,
		Message: &notify.Incoming{ChatID: boundChat, UserID: "7", Text: "/follow run-1"},
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	// The state never changed, so the message the operator is left with is the
	// one that was sent. The rate limit is the reason a run on a slow machine is
	// not a stream of edits.
	if len(botOf(chat).edits) != 0 {
		t.Errorf("%d edits were made for an unchanged state, want none", len(botOf(chat).edits))
	}
}

// ---------------------------------------------------------------------------
// Button presses
// ---------------------------------------------------------------------------

func press(cb notify.Callback) notify.Update {
	return notify.Update{ID: 9, Callback: &notify.CallbackQuery{QueryID: "qi-1", ChatID: boundChat, Data: "token"}}
}

func TestHandle_APressIsAnsweredSoTheButtonStopsSpinning(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "running"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	bot := &fakeBot{verifyCB: notify.Callback{RunID: "run-1", Action: notify.ActionOpenRun}}
	chat := newChat(t, svc, bot)

	if err := chat.Handle(context.Background(), press(notify.Callback{RunID: "run-1", Action: notify.ActionOpenRun})); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	bot.mu.Lock()
	defer bot.mu.Unlock()
	if len(bot.answered) != 1 || bot.answered[0] != "qi-1" {
		t.Errorf("answered = %v, want the press identified once", bot.answered)
	}
	// An unanswered button spins forever on the operator's phone.
	if len(bot.answers) != 1 || bot.answers[0] == "" {
		t.Errorf("answers = %v, want a toast", bot.answers)
	}
}

func TestHandle_APressFromAnUnboundChatIsRefusedButStillAnswered(t *testing.T) {
	bot := &fakeBot{verifyCB: notify.Callback{RunID: "run-1", Action: notify.ActionOpenRun}}
	chat := newChat(t, baseService(), bot)
	err := chat.Handle(context.Background(), notify.Update{
		ID:       9,
		Callback: &notify.CallbackQuery{QueryID: "qi-1", ChatID: "999", Data: "token"},
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !strings.Contains(chat.lastAnswer(t), "not bound") {
		t.Error("an unbound chat was not told why it was refused")
	}
	if len(bot.answered) != 1 {
		t.Errorf("answered = %v, want the press answered", bot.answered)
	}
}

func TestHandle_APRESSWithNoTokenIsRefusedAndAnswered(t *testing.T) {
	bot := &fakeBot{verifyEr: errors.New("the token is not signed by this newsroom")}
	chat := newChat(t, baseService(), bot)
	err := chat.Handle(context.Background(), press(notify.Callback{}))
	if err == nil {
		t.Fatal("expected a forged press to be refused")
	}
	if len(bot.answered) != 1 {
		t.Error("a forged press was not answered")
	}
}

func TestHandle_APressThatNamesNoRunItCanReadIsRefused(t *testing.T) {
	bot := &fakeBot{verifyCB: notify.Callback{RunID: "run-gone", Action: notify.ActionReview}}
	chat := newChat(t, baseService(), bot)
	// The refusal is returned so the poll loop can log it, and it is answered on
	// the toast so the operator sees the same thing on their own phone.
	if err := chat.Handle(context.Background(), press(notify.Callback{})); err == nil {
		t.Fatal("expected a press on a run that cannot be read to be refused")
	}
	if len(bot.answers) != 1 || !strings.Contains(bot.answers[0], "⛔") {
		t.Errorf("answers = %v, want the refusal said back", bot.answers)
	}
}

func TestHandle_APressNeverStartsARun(t *testing.T) {
	// The action set is closed and contains no way to start a run: a button that
	// could would be a path into the pipeline that nobody typed a command for.
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "succeeded"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	svc.verdicts["run-1"] = app.ReviewVerdict{Ready: false, Reason: "nothing to approve"}
	bot := &fakeBot{verifyCB: notify.Callback{RunID: "run-1", Action: notify.ActionReview}}
	chat := newChat(t, svc, bot)

	if err := chat.Handle(context.Background(), press(notify.Callback{})); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(svc.started) != 0 || len(svc.approved) != 0 {
		t.Errorf("a press started %d runs and approved %d", len(svc.started), len(svc.approved))
	}
}

func TestHandle_APressConfirmsTheArticleWithoutQuotingIt(t *testing.T) {
	svc := baseService()
	svc.artifacts["run-1:article"] = app.RunArtifact{Kind: "article", Path: "run-1/article.md", Size: 4096}
	bot := &fakeBot{verifyCB: notify.Callback{RunID: "run-1", Action: notify.ActionArtifact}}
	chat := newChat(t, svc, bot)

	if err := chat.Handle(context.Background(), press(notify.Callback{})); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	// Pasting a whole article into a conversation is not reviewable, so the press
	// is confirmed and the article is quoted nowhere.
	for _, sent := range botOf(chat).sent {
		if strings.Contains(sent.text, "4096") {
			t.Errorf("the press answer quoted the article: %q", sent.text)
		}
	}
	for _, answer := range botOf(chat).answers {
		if strings.Contains(answer, "4096") {
			t.Errorf("the press toast quoted the article: %q", answer)
		}
	}
}

func TestHandle_APressCancelsTheRunInFlight(t *testing.T) {
	svc := baseService()
	svc.inFlight = "run-1"
	bot := &fakeBot{verifyCB: notify.Callback{RunID: "run-1", Action: notify.ActionCancel}}
	chat := newChat(t, svc, bot)
	if err := chat.Handle(context.Background(), press(notify.Callback{})); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if svc.cancelled != 1 {
		t.Errorf("cancelled %d times, want once", svc.cancelled)
	}
}

func TestHandle_APressRetriesTheStageItCarries(t *testing.T) {
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "failed"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	bot := &fakeBot{verifyCB: notify.Callback{RunID: "run-1", Action: notify.ActionRetry, Stage: "write"}}
	chat := newChat(t, svc, bot)
	if err := chat.Handle(context.Background(), press(notify.Callback{})); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(svc.retried) != 1 || svc.retried[0] != "run-1 write" {
		t.Errorf("retried = %v, want run-1 write", svc.retried)
	}
}

func TestHandle_APRESSForAnActionTheSurfaceDoesNotKnow(t *testing.T) {
	// The action set is closed: a token this newsroom did not mint cannot add an
	// action, and one that names an action the surface does not perform is
	// refused rather than guessed at.
	bot := &fakeBot{verifyCB: notify.Callback{RunID: "run-1", Action: "publish"}}
	chat := newChat(t, baseService(), bot)
	if err := chat.Handle(context.Background(), press(notify.Callback{})); err == nil {
		t.Fatal("expected an action the surface does not know to be refused")
	}
	if len(bot.answers) != 1 || !strings.Contains(bot.answers[0], "⛔") {
		t.Errorf("answers = %v, want the refusal said back", bot.answers)
	}
}

func TestHandle_APRESSInAChatTheNotificationPathOwns(t *testing.T) {
	// The buttons on a finished run's message are #250's, and an operator who
	// points notify.chat_id at a group has told the newsroom that group is
	// theirs to act in.
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Status: "running"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	bot := &fakeBot{chatID: "555", verifyCB: notify.Callback{RunID: "run-1", Action: notify.ActionOpenRun}}
	chat := newChat(t, svc, bot)
	if err := chat.Handle(context.Background(), notify.Update{
		ID:       9,
		Callback: &notify.CallbackQuery{QueryID: "qi-1", ChatID: "555", Data: "token"},
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(bot.answered) != 1 {
		t.Errorf("answered = %v, want the press acted on", bot.answered)
	}
}

// ---------------------------------------------------------------------------
// The poll loop
// ---------------------------------------------------------------------------

func TestRun_RefusesWhenNoChatIsBound(t *testing.T) {
	// An empty table is a newsroom that did not configure the surface. Listening
	// anyway would answer nothing and look healthy.
	table, err := NewTable(nil)
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	chat, err := NewChat(Config{Table: table, Service: baseService(), Bot: &fakeBot{}})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	if err := chat.Run(context.Background()); err == nil {
		t.Fatal("expected a surface with no bound chat to refuse to start")
	}
}

func TestRun_RefusesWhenABotDeliversToAWebhook(t *testing.T) {
	// Telegram delivers each update to exactly one place. A newsroom that polls
	// while a webhook is registered answers nothing and looks healthy.
	table, err := NewTable([]Binding{{ChatID: boundChat, Profile: "javi"}})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	chat, err := NewChat(Config{Table: table, Service: baseService(), Bot: &fakeBot{hook: notify.Webhook{URL: "https://example.test/hook"}}})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	err = chat.Run(context.Background())
	if err == nil {
		t.Fatal("expected a registered webhook to be refused")
	}
	if !strings.Contains(err.Error(), "https://example.test/hook") {
		t.Errorf("err = %v, want it to name the webhook", err)
	}
}

func TestRun_AnswersWhatItReceivesAndMovesPastIt(t *testing.T) {
	svc := baseService()
	bot := &fakeBot{updates: []notify.Update{
		{ID: 11, Message: &notify.Incoming{ChatID: boundChat, UserID: "7", Text: "/help"}},
		{ID: 12, Message: &notify.Incoming{ChatID: boundChat, UserID: "7", Text: "/help"}},
	}}
	chat := newChat(t, svc, bot)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- chat.Run(ctx) }()

	// The loop answers and then polls again; the second poll must ask from past
	// the updates it already has, or every update is answered twice.
	deadline := time.After(2 * time.Second)
	for {
		bot.mu.Lock()
		polls := bot.polls
		bot.mu.Unlock()
		if polls >= 2 {
			break
		}
		select {
		case <-deadline:
			cancel()
			t.Fatal("the poll loop stopped answering")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: %v", err)
	}
	if botOf(chat).count() < 2 {
		t.Errorf("%d answers, want one per update", botOf(chat).count())
	}
	bot.mu.Lock()
	defer bot.mu.Unlock()
	if len(bot.offsets) < 2 {
		t.Fatalf("offsets = %v, want the loop to poll again", bot.offsets)
	}
	if got := bot.offsets[1]; got != 13 {
		t.Errorf("second poll offset = %d, want 13 (past both updates)", got)
	}
}

func TestRun_AFailedPollDoesNotStopTheLoop(t *testing.T) {
	// Telegram is reachable again, and a newsroom that exited on the first 502
	// would be down until somebody noticed.
	bot := &fakeBot{pollEr: errors.New("502 bad gateway")}
	table, err := NewTable([]Binding{{ChatID: boundChat, Profile: "javi"}})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	var logged []string
	chat, err := NewChat(Config{
		Table:   table,
		Service: baseService(),
		Bot:     bot,
		Logf:    func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) },
	})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	chat.pollBackoff = time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- chat.Run(ctx) }()

	deadline := time.After(2 * time.Second)
	for {
		bot.mu.Lock()
		polls := bot.polls
		bot.mu.Unlock()
		if polls >= 2 {
			break
		}
		select {
		case <-deadline:
			cancel()
			t.Fatal("the loop gave up after a failed poll")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: %v", err)
	}
	// The failure is recorded: a loop that retries silently is a newsroom that
	// looks healthy while answering nothing.
	found := false
	for _, line := range logged {
		if strings.Contains(line, "poll failed") {
			found = true
		}
	}
	if !found {
		t.Errorf("logged = %v, want the failed poll recorded", logged)
	}
}

func TestRun_RefusesWhenTheDeliveryCannotBeRead(t *testing.T) {
	// The delivery check is what turns a silent newsroom into a refusal, and it
	// only works if a check that could not be completed is itself a refusal.
	// Polling anyway would leave the operator with a banner and no answers.
	table, err := NewTable([]Binding{{ChatID: boundChat, Profile: "javi"}})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	chat, err := NewChat(Config{
		Table:   table,
		Service: baseService(),
		Bot:     &fakeBot{hookEr: errors.New("404 Not Found")},
	})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	err = chat.Run(context.Background())
	if err == nil {
		t.Fatal("expected a delivery check that could not be read to be a refusal")
	}
	if !strings.Contains(err.Error(), "404 Not Found") {
		t.Errorf("err = %v, want it to carry what the bot api said", err)
	}
}

func TestHandle_ClipsAReplyTooLongForTelegram(t *testing.T) {
	// Telegram rejects a message over its length limit rather than truncating
	// it, so a run whose topic is a paste would cost the operator the whole
	// answer. The clip happens on the way out, not in each renderer.
	svc := baseService()
	topic := strings.Repeat("a", maxReplyRunes+400)
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Topic: topic, Status: "succeeded"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	chat := newChat(t, svc, &fakeBot{})

	got := ask(t, chat, "/status run-1")
	if n := len([]rune(got)); n > maxReplyRunes+len("\n… (truncated)") {
		t.Errorf("the reply was %d characters, want it clipped to %d", n, maxReplyRunes)
	}
	if !strings.HasSuffix(got, "… (truncated)") {
		t.Error("the clipped reply does not say it was clipped")
	}
}

func TestHandle_ARunFromAChatCarriesThatChatSProfileAndLanguage(t *testing.T) {
	// The binding is the whole isolation contract: the run a chat starts uses
	// that chat's profile, its defaults and its language, and nothing else.
	svc := baseService()
	svc.details["run-1"] = app.RunDetail{RunInfo: app.RunInfo{ID: "run-1", Profile: "sports"}}
	chat := newChat(t, svc, &fakeBot{}, Binding{ChatID: boundChat, Profile: "sports", DefaultFormat: "thread", Language: "es"})

	ask(t, chat, "/new the trade in Spanish")
	if len(svcOf(chat).started) != 1 {
		t.Fatalf("started = %v, want one run", svcOf(chat).started)
	}
	got := svcOf(chat).started[0]
	if got.Profile != "sports" {
		t.Errorf("Profile = %q, want the bound profile", got.Profile)
	}
	if got.Format != "thread" {
		t.Errorf("Format = %q, want the bound default format", got.Format)
	}
	if got.Language != "es" {
		t.Errorf("Language = %q, want the bound language", got.Language)
	}
	if got.Topic != "the trade in Spanish" {
		t.Errorf("Topic = %q, want the topic as typed", got.Topic)
	}
}

func TestHandle_AnApprovalSaysWhereItCameFrom(t *testing.T) {
	// The note is the audit record. An approval that reads like it happened in
	// the web UI is a record that points at the wrong place when somebody asks
	// who approved the run.
	svc := baseService()
	svc.runs = []app.RunInfo{{ID: "run-1", Profile: "javi", Topic: "the trade", Status: "succeeded"}}
	svc.details["run-1"] = app.RunDetail{RunInfo: svc.runs[0]}
	chat := newChat(t, svc, &fakeBot{})

	ask(t, chat, "/approve run-1")
	if len(svcOf(chat).approved) != 1 {
		t.Fatalf("approved = %v, want the run approved", svcOf(chat).approved)
	}
	note := svcOf(chat).pubNotes[0]
	if !strings.Contains(note, "Telegram") {
		t.Errorf("note = %q, want it to name the surface the approval came from", note)
	}
}

func TestPollBackoff_DefaultsToSomethingShort(t *testing.T) {
	// The wait after a failure has to be shorter than the wait inside a poll, or
	// a newsroom that cannot reach Telegram is down for most of every minute.
	if DefaultPollBackoff >= 30*time.Second {
		t.Errorf("DefaultPollBackoff = %v, want it short", DefaultPollBackoff)
	}
	table, err := NewTable([]Binding{{ChatID: boundChat, Profile: "javi"}})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	chat, err := NewChat(Config{Table: table, Service: baseService(), Bot: &fakeBot{}})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	if chat.pollBackoff != DefaultPollBackoff {
		t.Errorf("pollBackoff = %v, want the default", chat.pollBackoff)
	}
}

func TestSleepCtx_StopsWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if sleepCtx(ctx, time.Hour) {
		t.Error("sleepCtx waited out an hour with a cancelled context")
	}
}

func TestReply_LetsAnOperatorSeeWhatAChatWouldBeTold(t *testing.T) {
	table, err := NewTable([]Binding{{ChatID: boundChat, Profile: "javi"}})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	var out strings.Builder
	chat, err := NewChat(Config{Table: table, Service: baseService(), Bot: &fakeBot{}, Out: &out})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	if err := chat.Handle(context.Background(), notify.Update{
		ID:      1,
		Message: &notify.Incoming{ChatID: boundChat, UserID: "7", Text: "/help"},
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !strings.Contains(out.String(), "/new") {
		t.Errorf("out = %q, want the answer", out.String())
	}
}
