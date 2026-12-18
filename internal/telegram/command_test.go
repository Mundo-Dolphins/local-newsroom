package telegram

import (
	"strings"
	"testing"
)

func TestParse_FreeTextIsNeverATopic(t *testing.T) {
	// The rule the ticket sets: a run starts only from an explicit command. A
	// message that arrives minutes into a run — "wait", a stray word from a
	// pocket — must cost nothing.
	for _, text := range []string{
		"dolphins win on sunday",
		"can you write something about the trade?",
		"/",
	} {
		req, err := Parse(text)
		if err != nil {
			t.Fatalf("Parse(%q): %v", text, err)
		}
		if req.Kind == KindNew || req.Kind == KindRecipe {
			t.Errorf("Parse(%q) = %v, want free text to start no run", text, req.Kind)
		}
		if req.Topic != "" {
			t.Errorf("Parse(%q) carried the topic %q", text, req.Topic)
		}
	}
}

func TestParse_KnowsEveryCommandInTheTable(t *testing.T) {
	// The list an operator reads and the switch the dispatcher runs are two
	// things written in two places. A command in one and not the other answers
	// "I do not know that command" to somebody who typed it correctly.
	for _, c := range Commands {
		name := strings.TrimPrefix(c.Name, "/")
		kind, known := commandKinds[name]
		if !known {
			t.Errorf("%s is in the command list but not in the switch", c.Name)
			continue
		}
		req, err := Parse(c.Name + sampleArgument(c.Name))
		if err != nil {
			t.Errorf("Parse(%q): %v", c.Name, err)
			continue
		}
		if req.Kind != kind {
			t.Errorf("Parse(%q) = %v, want %v", c.Name, req.Kind, kind)
		}
	}
	for name := range commandKinds {
		if Usage(name) == "" {
			t.Errorf("/%s is in the switch but not in the command list", name)
		}
	}
}

// sampleArgument supplies the argument a command needs to be parsed at all,
// so the agreement check exercises the command rather than its refusal.
func sampleArgument(name string) string {
	switch name {
	case "/new", "/suggest":
		return " the trade"
	case "/recipe":
		return " week-review"
	case "/retry":
		return " write"
	default:
		return ""
	}
}

func TestParse_RefusesAnEmptyMessage(t *testing.T) {
	// An empty message is not free text the newsroom waved away; it is a message
	// with nothing in it, and saying so is more use than silence.
	if _, err := Parse("   "); err == nil {
		t.Fatal("expected an empty message to be refused")
	}
}

func TestParse_ReadsTheCommands(t *testing.T) {
	cases := []struct {
		text  string
		kind  Kind
		check func(t *testing.T, req Request)
	}{
		{"/help", KindHelp, func(t *testing.T, r Request) {
			if r.RunID != "" || r.Topic != "" {
				t.Errorf("req = %+v, want nothing carried", r)
			}
		}},
		{"/new dolphins win the division", KindNew, func(t *testing.T, r Request) {
			if r.Topic != "dolphins win the division" {
				t.Errorf("topic = %q, want the whole rest of the message", r.Topic)
			}
		}},
		{"/suggest the trade", KindSuggest, func(t *testing.T, r Request) {
			if r.Topic != "the trade" {
				t.Errorf("topic = %q", r.Topic)
			}
		}},
		{"/recipe week-review topic=week 37", KindRecipe, func(t *testing.T, r Request) {
			if r.RecipeID != "week-review" {
				t.Errorf("recipe = %q", r.RecipeID)
			}
			// The value runs to the next key, so a title with a space in it is
			// one value and not two tokens.
			if r.RecipeInputs["topic"] != "week 37" {
				t.Errorf("inputs = %v, want a value that contains a space", r.RecipeInputs)
			}
		}},
		{"/recipe week-review topic=the trade note=hi", KindRecipe, func(t *testing.T, r Request) {
			if r.RecipeInputs["topic"] != "the trade" || r.RecipeInputs["note"] != "hi" {
				t.Errorf("inputs = %v, want two pairs", r.RecipeInputs)
			}
		}},
		{"/recipe week-review note=a=b", KindRecipe, func(t *testing.T, r Request) {
			if r.RecipeInputs["note"] != "a=b" {
				t.Errorf("inputs = %v, want a value that contains an equals sign", r.RecipeInputs)
			}
		}},
		{"/runs", KindRuns, func(t *testing.T, r Request) {}},
		{"/status", KindStatus, func(t *testing.T, r Request) {
			if r.RunID != "" {
				t.Errorf("run = %q, want empty so the newest run of the profile is used", r.RunID)
			}
		}},
		{"/status run-42", KindStatus, func(t *testing.T, r Request) {
			if r.RunID != "run-42" {
				t.Errorf("run = %q", r.RunID)
			}
		}},
		{"/follow run-42", KindFollow, func(t *testing.T, r Request) {
			if r.RunID != "run-42" {
				t.Errorf("run = %q", r.RunID)
			}
		}},
		{"/approve", KindApprove, func(t *testing.T, r Request) {}},
		{"/reject run-42", KindReject, func(t *testing.T, r Request) {
			if r.RunID != "run-42" {
				t.Errorf("run = %q", r.RunID)
			}
		}},
		{"/retry write", KindRetry, func(t *testing.T, r Request) {
			if r.Stage != "write" || r.RunID != "" {
				t.Errorf("req = %+v, want the stage and no run", r)
			}
		}},
		{"/retry write run-42", KindRetry, func(t *testing.T, r Request) {
			if r.Stage != "write" || r.RunID != "run-42" {
				t.Errorf("req = %+v", r)
			}
		}},
		{"/cancel", KindCancel, func(t *testing.T, r Request) {}},
		{"/profiles", KindProfiles, func(t *testing.T, r Request) {}},
		{"/recipes", KindRecipes, func(t *testing.T, r Request) {}},
	}
	for _, tc := range cases {
		t.Run(tc.text, func(t *testing.T) {
			req, err := Parse(tc.text)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if req.Kind != tc.kind {
				t.Fatalf("kind = %v, want %v", req.Kind, tc.kind)
			}
			tc.check(t, req)
		})
	}
}

func TestParse_TakesTheCommandAGroupAppends(t *testing.T) {
	// In a group Telegram appends the bot's name, so a correct command arrives
	// as /new@phins_news_bot. The suffix is addressed to the bot.
	req, err := Parse("/new@phins_news_bot the trade")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if req.Kind != KindNew {
		t.Errorf("kind = %v, want /new", req.Kind)
	}
	if req.Topic != "the trade" {
		t.Errorf("topic = %q", req.Topic)
	}
}

func TestParse_DoesNotCareAboutTheCapitalisation(t *testing.T) {
	// A phone's keyboard capitalises the first letter of a message, so /New is
	// what a correct command often looks like.
	req, err := Parse("/New The Trade")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if req.Kind != KindNew || req.Topic != "The Trade" {
		t.Errorf("req = %+v, want /new with the topic as typed", req)
	}
}

func TestParse_RefusesACommandWithNoArgument(t *testing.T) {
	cases := map[string]string{
		"/new":     "topic",
		"/suggest": "topic",
		"/recipe":  "recipe",
		"/retry":   "stage",
	}
	for text, want := range cases {
		t.Run(text, func(t *testing.T) {
			_, err := Parse(text)
			if err == nil {
				t.Fatalf("Parse(%q) was accepted", text)
			}
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to name what is missing (%q)", err, want)
			}
			// The refusal carries the usage, because an operator who was told
			// what is missing still has to be told what to type.
			if !strings.Contains(err.Error(), "/") {
				t.Errorf("err = %v, want the usage", err)
			}
		})
	}
}

func TestParse_RefusesACommandThatTakesNoArgument(t *testing.T) {
	for _, text := range []string{"/help now", "/runs 5", "/profiles javi", "/recipes all"} {
		if _, err := Parse(text); err == nil {
			t.Errorf("Parse(%q) was accepted", text)
		}
	}
}

func TestParse_RefusesARecipePairWithNoKey(t *testing.T) {
	// A token that is not key=value would be dropped without a word, and an
	// operator who typed a value and saw the default used would never know.
	_, err := Parse("/recipe week-review week 37")
	if err == nil {
		t.Fatal("expected the pair to be refused")
	}
	if !strings.Contains(err.Error(), "week") {
		t.Errorf("err = %v, want it to quote what it refused", err)
	}
	// A key with no name at all is the same mistake.
	if _, err := Parse("/recipe week-review =37"); err == nil {
		t.Error("expected a value with no key to be refused")
	}
}

func TestParse_RefusesAStageTheNewsroomCannotReRun(t *testing.T) {
	_, err := Parse("/retry publish")
	if err == nil {
		t.Fatal("expected an unrunnable stage to be refused")
	}
	// The refusal names the stages that can be re-run, so the operator is not
	// left guessing which of the pipeline's stages are retryable.
	if !strings.Contains(err.Error(), "discovery") {
		t.Errorf("err = %v, want it to list the retryable stages", err)
	}
}

func TestParse_RefusesAnUnknownCommand(t *testing.T) {
	req, err := Parse("/publish now")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if req.Kind != KindUnknown {
		t.Errorf("kind = %v, want unknown", req.Kind)
	}
	if req.Name != "publish" {
		t.Errorf("name = %q, want the command as typed", req.Name)
	}
}

func TestParse_KeepsTheTextItWasGiven(t *testing.T) {
	req, err := Parse("  /new   the trade  ")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if req.Text != "/new   the trade" {
		t.Errorf("text = %q, want it trimmed but otherwise untouched", req.Text)
	}
}

func TestUsage_FindsACommandWithOrWithoutItsSlash(t *testing.T) {
	want := "/new <topic>"
	if got := Usage("new"); got != want {
		t.Errorf("Usage(new) = %q, want %q", got, want)
	}
	if got := Usage("/new"); got != want {
		t.Errorf("Usage(/new) = %q, want %q", got, want)
	}
	if got := Usage("nonsense"); got != "" {
		t.Errorf("Usage(nonsense) = %q, want empty", got)
	}
}

func TestKind_StringNamesTheCommand(t *testing.T) {
	if got := KindNew.String(); got != "/new" {
		t.Errorf("String = %q", got)
	}
	if got := KindFreeText.String(); got != "" {
		t.Errorf("free text should have no command name, got %q", got)
	}
}
