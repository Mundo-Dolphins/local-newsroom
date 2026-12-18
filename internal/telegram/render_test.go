package telegram

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
)

func TestClampReply_LeavesAReplyThatFits(t *testing.T) {
	if got := clampReply("short"); got != "short" {
		t.Errorf("clampReply = %q", got)
	}
}

func TestClampReply_CutsOnARuneBoundary(t *testing.T) {
	// A cut inside a multi-byte character would send a message Telegram has to
	// reject, and the operator would see nothing at all. The characters are
	// three bytes wide and the bound is not a multiple of three, so a cut
	// counted in bytes lands inside one of them.
	long := strings.Repeat("日", maxReplyRunes+50)
	got := clampReply(long)
	if len(got) <= maxReplyRunes {
		t.Errorf("clampReply left %d bytes, want the bound respected", len(got))
	}
	if !utf8.ValidString(got) {
		t.Error("clampReply cut a character in half")
	}
	// A cut inside a character leaves the replacement rune, and Telegram
	// rejects a message with one where the operator would see a gap.
	if strings.Contains(got, "\ufffd") {
		t.Error("clampReply replaced half a character with the replacement rune")
	}
	if !strings.HasSuffix(got, "… (truncated)") {
		t.Errorf("clampReply = %q, want it to say it was cut", got[maxReplyRunes:])
	}
}

func TestEscapeHTML_QuotesWhatAChatTyped(t *testing.T) {
	got := escapeHTML(`<b>dolphins & "winners"</b>`)
	if strings.Contains(got, "<b>") {
		t.Errorf("escapeHTML = %q, want the markup escaped", got)
	}
	for _, want := range []string{"&lt;", "&gt;", "&amp;", "&#34;"} {
		if !strings.Contains(got, want) {
			t.Errorf("escapeHTML = %q, want it to contain %q", got, want)
		}
	}
}

func TestHelp_ListsEveryCommandTheSurfaceAnswers(t *testing.T) {
	got := Help()
	for _, c := range Commands {
		if !strings.Contains(got, c.Name) {
			t.Errorf("Help does not list %s", c.Name)
		}
		// The description is escaped like everything else the surface prints, so
		// the check is on the escaped form.
		if !strings.Contains(got, escapeHTML(c.About)) {
			t.Errorf("Help does not describe %s", c.Name)
		}
	}
	// The rule the ticket sets has to be visible where an operator looks.
	if !strings.Contains(got, "Free text is not a topic") {
		t.Error("Help does not say free text is not a topic")
	}
}

func TestUnboundChat_SaysWhatWouldFixIt(t *testing.T) {
	got := UnboundChat()
	if !strings.Contains(got, "telegram.bindings") {
		t.Error("the refusal does not name the setting")
	}
	// The refusal is what an operator who was not told about the table reads,
	// so it has to explain the refusal rather than just deliver it.
	if !strings.Contains(got, "profile") {
		t.Error("the refusal does not say what the row needs")
	}
}

func TestProfiles_ListsOnlyTheChatsOwnRows(t *testing.T) {
	rows := []Binding{
		{ChatID: "100", Profile: "mundodolphins"},
		{ChatID: "100", UserID: "42", Profile: "javi"},
	}
	got := Profiles(rows, Binding{ChatID: "100", UserID: "42", Profile: "javi"})
	if !strings.Contains(got, "→") {
		t.Error("Profiles does not mark the row a run would use")
	}
	if !strings.Contains(got, "mundodolphins") || !strings.Contains(got, "javi") {
		t.Errorf("Profiles = %q, want both rows", got)
	}
	// The row a run would use is the one for this person, not the chat's default.
	// The footer also uses the mark, so only marks before a profile count.
	marks := strings.Count(got, "→ <code>")
	if marks != 1 {
		t.Errorf("Profiles marked %d rows, want exactly one", marks)
	}
	if !strings.Contains(got, "→ <code>javi</code>") {
		t.Errorf("Profiles = %q, want the row for this person marked", got)
	}
}

func TestProfiles_AnUnboundChatIsTold(t *testing.T) {
	if got := Profiles(nil, Binding{}); !strings.Contains(got, "not bound") {
		t.Errorf("Profiles = %q", got)
	}
}

func TestRecipes_MarksTheChatsDefault(t *testing.T) {
	got := Recipes([]app.RecipeOption{
		{ID: "standard", Title: "Standard run"},
		{ID: "week-review", Title: "Week review"},
	}, "week-review")
	if !strings.Contains(got, "→ <code>week-review</code>") {
		t.Errorf("Recipes = %q, want the default marked", got)
	}
	if !strings.Contains(got, "this chat's default") {
		t.Error("Recipes does not say the row is the default")
	}
	if !strings.Contains(got, "Week review") {
		t.Error("Recipes dropped the title")
	}
}

func TestRecipes_CutsAListALongEnoughToScroll(t *testing.T) {
	opts := make([]app.RecipeOption, maxListItems+5)
	for i := range opts {
		opts[i] = app.RecipeOption{ID: "recipe-" + string(rune('a'+i))}
	}
	got := Recipes(opts, "")
	if !strings.Contains(got, "and 5 more") {
		t.Errorf("Recipes = %q, want it to say how much it left out", got)
	}
	if strings.Count(got, "<code>") > 2*(maxListItems+1) {
		t.Errorf("Recipes listed everything, want it bounded to %d", maxListItems)
	}
}

func TestRecipes_AnAuthorLayerWithNoRecipes(t *testing.T) {
	got := Recipes(nil, "")
	if !strings.Contains(got, "no recipes") {
		t.Errorf("Recipes = %q", got)
	}
	// The refusal still says how to start a run, because "no recipes" alone
	// leaves an operator with the standard path they did not know about.
	if !strings.Contains(got, "/new") {
		t.Error("the empty list does not point at /new")
	}
}

func TestSuggestion_SaysWhatTheRecipeWouldAsk(t *testing.T) {
	got := Suggestion("week-review", app.RecipeValidation{
		Valid:  true,
		Topic:  "the week",
		Format: "thread",
		Inputs: []app.ResolvedRecipeInput{{Name: "week", Value: "37", Provided: true}, {Name: "note", Value: "none"}},
	})
	for _, want := range []string{"week-review", "the week", "thread", "given", "default"} {
		if !strings.Contains(got, want) {
			t.Errorf("Suggestion = %q, want it to mention %q", got, want)
		}
	}
	if !strings.Contains(got, "No run was started") {
		t.Error("Suggestion does not say it started nothing")
	}
}

func TestSuggestion_ListsWhatWouldBeRefused(t *testing.T) {
	got := Suggestion("week-review", app.RecipeValidation{
		Valid:  false,
		Errors: []app.RecipeFieldError{{Name: "week", Code: "missing", Message: "is required"}},
	})
	if !strings.Contains(got, "is required") {
		t.Errorf("Suggestion = %q, want the refusal reason", got)
	}
	// A suggestion that ends by telling the operator to start the run would be
	// advice to run something the newsroom would refuse.
	if strings.Contains(got, "No run was started") {
		t.Error("Suggestion told the operator to run an invalid recipe")
	}
}

func TestRunList_FallsBackToSomethingANamelessRunStillHas(t *testing.T) {
	got := RunList([]app.RunInfo{{ID: "run-1", Status: "succeeded"}, {ID: "run-2", Topic: "the trade", Status: "running"}})
	if !strings.Contains(got, "(no topic)") {
		t.Errorf("RunList = %q, want a stand-in for a run with no topic", got)
	}
	if !strings.Contains(got, "the trade") {
		t.Errorf("RunList = %q", got)
	}
}

func TestRunList_AProfileWithNoRuns(t *testing.T) {
	if got := RunList(nil); !strings.Contains(got, "No runs") {
		t.Errorf("RunList = %q", got)
	}
}

func TestRunList_ShortensTheIdsItShows(t *testing.T) {
	long := "20261217T093000Z-abcdef123456"
	got := RunList([]app.RunInfo{{ID: long, Topic: "t", Status: "running"}})
	if strings.Contains(got, long) {
		t.Errorf("RunList = %q, want the id shortened", got)
	}
}

func TestRunStatus_ShowsTheStagesAndTheGate(t *testing.T) {
	got := RunStatus(RunState{
		Detail: app.RunDetail{RunInfo: app.RunInfo{
			ID:      "run-1",
			Status:  "running",
			Topic:   "the trade",
			Profile: "javi",
			Recipe:  "week-review",
		}, Stages: []app.StageInfo{
			{Name: "discovery", Status: "succeeded"},
			{Name: "research", Status: "running"},
			{Name: "write", Status: "pending"},
		}},
		Verdict: &app.ReviewVerdict{Ready: false, Reason: "two claims are uncited"},
	})
	for _, want := range []string{"run-1", "the trade", "javi", "week-review", "discovery", "research", "write", "⛔", "two claims are uncited"} {
		if !strings.Contains(got, want) {
			t.Errorf("RunStatus = %q, want it to mention %q", got, want)
		}
	}
	// The commands a run's operator needs next are part of the answer.
	for _, want := range []string{"/approve", "/reject", "/retry", "/cancel"} {
		if !strings.Contains(got, want) {
			t.Errorf("RunStatus = %q, want the next step %q", got, want)
		}
	}
}

func TestRunStatus_ReportsAGateItCouldNotRead(t *testing.T) {
	got := RunStatus(RunState{
		Detail:       app.RunDetail{RunInfo: app.RunInfo{ID: "run-1", Status: "running"}},
		VerdictError: "no review has been built",
	})
	if !strings.Contains(got, "could not be read") {
		t.Errorf("RunStatus = %q, want it to say the gate was unreadable", got)
	}
	// Silence where the gate would be would read as "nothing is wrong".
	if strings.Contains(got, "Ready to review") {
		t.Error("RunStatus claimed a run was ready it could not read")
	}
}

func TestRunStatus_EscapesWhatItQuotes(t *testing.T) {
	got := RunStatus(RunState{Detail: app.RunDetail{RunInfo: app.RunInfo{ID: "run-1", Topic: "<script>"}}})
	if strings.Contains(got, "<script>") {
		t.Errorf("RunStatus = %q, want the topic escaped", got)
	}
}

func TestStageMark_GivesEveryStatusAMark(t *testing.T) {
	for status, want := range map[string]string{
		"succeeded": "✅",
		"running":   "⏳",
		"failed":    "❌",
		"cancelled": "🛑",
		"skipped":   "➖",
		"pending":   "⬜",
	} {
		if got := stageMark(status); got != want {
			t.Errorf("stageMark(%q) = %q, want %q", status, got, want)
		}
	}
}

func TestProgress_CountsTheStagesThatAreDone(t *testing.T) {
	got := Progress(app.RunDetail{
		RunInfo: app.RunInfo{ID: "run-1", Status: "running", Topic: "the trade"},
		Stages: []app.StageInfo{
			{Name: "discovery", Status: "succeeded"},
			{Name: "research", Status: "skipped"},
			{Name: "write", Status: "running"},
			{Name: "verify", Status: "pending"},
		},
	})
	// A skipped stage is done, not outstanding: counting it as outstanding would
	// tell an operator the run still owes work it will never do.
	if !strings.Contains(got, "2/4 stages") {
		t.Errorf("Progress = %q, want 2 of 4", got)
	}
	if !strings.Contains(got, "the trade") {
		t.Errorf("Progress = %q", got)
	}
}

func TestProgress_ShowsWhyTheRunStopped(t *testing.T) {
	got := Progress(app.RunDetail{RunInfo: app.RunInfo{ID: "run-1", Status: "failed"}, Reason: "no sources survived"})
	if !strings.Contains(got, "no sources survived") {
		t.Errorf("Progress = %q, want the reason", got)
	}
}

func TestTerminalStatus_StopsFollowingWhenTheRunHas(t *testing.T) {
	for status, want := range map[string]bool{
		"succeeded": true,
		"failed":    true,
		"cancelled": true,
		"running":   false,
		"pending":   false,
		"":          false,
	} {
		if got := terminalStatus(status); got != want {
			t.Errorf("terminalStatus(%q) = %v, want %v", status, got, want)
		}
	}
}

func TestShortRun_KeepsAnIdThatAlreadyFits(t *testing.T) {
	if got := shortRun("run-42"); got != "run-42" {
		t.Errorf("shortRun = %q", got)
	}
	if got := shortRun("20261217T093000Z-abcdef"); got != "20261217T093" {
		t.Errorf("shortRun = %q", got)
	}
}

func TestTruncate_CutsOnARuneBoundary(t *testing.T) {
	if got := truncate("short", 10); got != "short" {
		t.Errorf("truncate = %q", got)
	}
	got := truncate(strings.Repeat("á", 10), 3)
	if got != "ááá…" {
		t.Errorf("truncate = %q, want three whole characters and an ellipsis", got)
	}
}

func TestDryRun_SaysWhatIsBoundAndStartsNothing(t *testing.T) {
	// The dry run is how an operator checks the wiring, so it has to show the
	// row the newsroom read: a row that binds the wrong profile is the mistake
	// worth catching before a run is started from it.
	got := DryRun(Binding{
		ChatID:        "100",
		UserID:        "42",
		Profile:       "mundodolphins",
		DefaultRecipe: "week-review",
		DefaultFormat: "thread",
		Language:      "es",
	})
	for _, want := range []string{"mundodolphins", "week-review", "thread", "es", "/new", "No run was started"} {
		if !strings.Contains(got, want) {
			t.Errorf("DryRun() = %q, want it to contain %q", got, want)
		}
	}
	// A row with no defaults says nothing about them rather than printing an
	// empty value the operator would read as a setting.
	bare := DryRun(Binding{ChatID: "100", Profile: "javi"})
	for _, unwanted := range []string{"Default recipe", "Default format", "Language"} {
		if strings.Contains(bare, unwanted) {
			t.Errorf("DryRun() = %q, want no line for %q", bare, unwanted)
		}
	}
}

func TestRunList_ShortensAProfileWithMoreRunsThanItShows(t *testing.T) {
	// A profile on a busy newsroom has hundreds of runs and a phone screen has
	// a fraction of one message. Showing all of them would push the newest run
	// off the screen the operator opened to find it — and Telegram would reject
	// the message for being too long before that happened.
	runs := make([]app.RunInfo, 0, maxListItems+6)
	for i := range maxListItems + 6 {
		runs = append(runs, app.RunInfo{
			ID:     fmt.Sprintf("2026121%dT0930%02dZ-abcdef123456", i/10, i%10),
			Topic:  fmt.Sprintf("the trade %d", i),
			Status: "succeeded",
		})
	}
	got := RunList(runs)
	if n := strings.Count(got, "\n<code>"); n != maxListItems {
		t.Errorf("RunList showed %d runs, want %d", n, maxListItems)
	}
	if !strings.Contains(got, fmt.Sprintf("…and %d more.", len(runs)-maxListItems)) {
		t.Errorf("RunList = %q, want it to say how many it left out", got)
	}
}
