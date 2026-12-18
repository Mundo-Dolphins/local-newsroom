package flow

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

// fakeOptions answers every question with a fixed list, so a test can drive the
// machine without a newsroom, an archive or a network.
type fakeOptions struct {
	// answers is what each step is asked with. A step with no entry answers
	// with one option, which is enough to keep the machine moving.
	answers map[Step]Answers
	// err fails the next question, for the tests that care about a newsroom
	// that cannot answer.
	err error
	// asked records the steps the machine asked for, in order.
	asked []Step
}

func (o *fakeOptions) For(step Step, _ *Flow) (Answers, error) {
	o.asked = append(o.asked, step)
	if o.err != nil {
		return Answers{}, o.err
	}
	if a, ok := o.answers[step]; ok {
		return a, nil
	}
	return Answers{Options: []Option{{Label: "only", Value: step.String()}}}, nil
}

// walkOptions is the newsroom a test drives the machine with: every question
// gets a list long enough that an off-the-end index is a real possibility.
func walkOptions() *fakeOptions {
	return &fakeOptions{answers: map[Step]Answers{
		StepProfile: {Options: []Option{
			{Label: "mundodolphins", Value: "mundodolphins"},
			{Label: "other", Value: "other/author"},
		}},
		StepRecipe: {Options: []Option{
			{Label: "(no recipe)", Value: ""},
			{Label: "week-review", Value: "week-review"},
			{Label: "a-recipe-id-long-enough-to-matter", Value: "a-recipe-id-long-enough-to-matter"},
		}},
		StepFormat: {Options: []Option{
			{Label: "article", Value: "article"},
			{Label: "thread", Value: "thread"},
			{Label: "hybrid", Value: "hybrid"},
		}},
		StepDay: {Note: "today, and the four days the archive holds", Options: []Option{
			{Label: "today", Value: ""},
			{Label: "2026-12-17", Value: "2026-12-17"},
			{Label: "2026-12-16", Value: "2026-12-16"},
			{Label: "2026-12-15", Value: "2026-12-15"},
			{Label: "2026-12-14", Value: "2026-12-14"},
		}},
		StepSource:  {Options: SourceOptions()},
		StepConfirm: {Note: "mundodolphins · week-review · article · 2026-12-16 · imported corpus"},
	}}
}

// newFlow returns a flow parked on one step with that step's menu open, having
// walked there by pressing the first button at every question before it. The
// walk is what makes the fixture honest: a flow built by hand would have fields
// filled in a way no conversation could produce.
func newFlow(t *testing.T, step Step) *Flow {
	t.Helper()
	options := walkOptions()
	f := &Flow{ID: "abcdef012345", ChatID: "100", step: StepProfile}
	answers, err := options.For(StepProfile, f)
	if err != nil {
		t.Fatalf("answering %s: %v", StepProfile, err)
	}
	if err := f.Offer(answers); err != nil {
		t.Fatalf("offering %s: %v", StepProfile, err)
	}
	for f.step != step {
		if _, _, err := f.Answer(Press{ID: f.ID, Code: "o0"}, options); err != nil {
			t.Fatalf("parking on %s at %s: %v", step, f.step, err)
		}
	}
	return f
}

func TestParse(t *testing.T) {
	tests := []struct {
		name     string
		data     string
		wantID   string
		wantCode string
		wantErr  error
	}{
		{name: "a button this flow minted", data: "nr:abcdef012345:o2", wantID: "abcdef012345", wantCode: "o2"},
		{name: "a cancel", data: "nr:abcdef012345:x", wantID: "abcdef012345", wantCode: "x"},
		{name: "a start", data: "nr:abcdef012345:y", wantID: "abcdef012345", wantCode: "y"},
		{name: "surrounding space is not part of the payload", data: " nr:abcdef012345:o0 ", wantID: "abcdef012345", wantCode: "o0"},
		{
			name: "the notification path's signed token is not a flow press",
			data: "1766000000:aabbcc|100|55|deadbeef",
			// The notification path's token is pipe-separated, so it never
			// reaches the prefix check: it is refused for its shape.
			wantErr: ErrBadShape,
		},
		{
			name:    "another surface's prefix",
			data:    "un:42:p",
			wantErr: ErrWrongPrefix,
		},
		{
			name:    "two fields",
			data:    "nr:abcdef012345",
			wantErr: ErrBadShape,
		},
		{
			name:    "four fields",
			data:    "nr:abcdef012345:o2:extra",
			wantErr: ErrBadShape,
		},
		{name: "no id at all", data: "nr::o2", wantErr: ErrBadID},
		{
			name:    "an id that is not one this package mints",
			data:    "nr:ABC-123:o2",
			wantErr: ErrBadID,
		},
		{name: "an empty code", data: "nr:abcdef012345:", wantErr: ErrBadShape},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse(tt.data)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Parse(%q) error = %v, want %v", tt.data, err, tt.wantErr)
				}
				if got != (Press{}) {
					t.Errorf("Parse(%q) = %+v, want the zero press on a refusal", tt.data, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse(%q): %v", tt.data, err)
			}
			if got.ID != tt.wantID || got.Code != tt.wantCode {
				t.Errorf("Parse(%q) = %+v, want {%s %s}", tt.data, got, tt.wantID, tt.wantCode)
			}
		})
	}
}

// TestWorstCaseCallbackPayload asserts the acceptance criterion about the
// ceiling: every button this machine can put on a screen carries callback data
// inside the limit the Bot API documents.
//
// The limit is the one read from the official button-type page when this was
// written (see MaxCallbackBytes): 64 bytes. The walk covers every question and
// every button of every question, because the button that overflows is never the
// one that was thought about — it is the one with a long label's index or the
// cancel button appended to the longest list.
func TestWorstCaseCallbackPayload(t *testing.T) {
	options := walkOptions()
	f, menu, err := NewRegistry().Begin("100", "7", options)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if len(f.ID) != idBytes*2 {
		t.Errorf("flow id %q is %d characters, want %d", f.ID, len(f.ID), idBytes*2)
	}

	widest := 0
	for step := StepProfile; ; step++ {
		for _, choice := range menu.Choices {
			data, err := Data(f.ID, choice.Code)
			if err != nil {
				t.Fatalf("%s: button %q: %v", step, choice.Code, err)
			}
			if len(data) > MaxCallbackBytes {
				t.Errorf("%s: button %q carries %d bytes, over the documented %d: %s",
					step, choice.Code, len(data), MaxCallbackBytes, data)
			}
			if len(data) > widest {
				widest = len(data)
			}
			if _, err := Parse(data); err != nil {
				t.Errorf("%s: the payload this builder emits does not parse: %q: %v", step, data, err)
			}
		}
		if step == StepConfirm {
			break
		}
		menu, _, err = f.Answer(Press{ID: f.ID, Code: menu.Choices[0].Code}, options)
		if err != nil {
			t.Fatalf("answering %s: %v", step, err)
		}
	}
	// The widest payload is recorded rather than asserted against, because the
	// point is the ceiling, not today's length. It is here so a change that
	// makes payloads suddenly three times longer is visible in a failure.
	if widest > MaxCallbackBytes {
		t.Fatalf("the widest button is %d bytes", widest)
	}
}

// TestDataRefusesRatherThanTruncates pins the reason Data checks the length at
// all: a payload cut to fit parses as a shorter, different code.
func TestDataRefusesRatherThanTruncates(t *testing.T) {
	long := strings.Repeat("a", MaxCallbackBytes)
	data, err := Data(long, "o0")
	if err == nil {
		t.Fatalf("Data accepted %d bytes of id", len(long)+len(Prefix)+3)
	}
	if data != "" {
		t.Errorf("Data returned %q alongside the error", data)
	}
	if !strings.Contains(err.Error(), strconv.Itoa(MaxCallbackBytes)) {
		t.Errorf("Data said %q, which does not name the ceiling", err)
	}
}

// TestFlowAnswersEveryButton drives the table the implementation prompt asks
// for: (state, callback) → (next state, result, message to send).
func TestFlowAnswersEveryButton(t *testing.T) {
	tests := []struct {
		name       string
		step       Step
		code       string
		wantStep   Step
		wantResult Result
		wantErr    error
	}{
		{name: "the profile question takes the first profile", step: StepProfile, code: "o0", wantStep: StepRecipe, wantResult: ResultAsked},
		{name: "the recipe question takes the second recipe", step: StepRecipe, code: "o1", wantStep: StepFormat, wantResult: ResultAsked},
		{name: "the format question takes thread", step: StepFormat, code: "o1", wantStep: StepSource, wantResult: ResultAsked},
		{name: "the source question takes the corpus", step: StepSource, code: "o1", wantStep: StepDay, wantResult: ResultAsked},
		{name: "the day question takes yesterday", step: StepDay, code: "o1", wantStep: StepConfirm, wantResult: ResultAsked},
		{name: "confirming starts the run", step: StepConfirm, code: CodeStart, wantStep: StepConfirm, wantResult: ResultStarted},
		{name: "cancelling from the first question", step: StepProfile, code: CodeCancel, wantStep: StepProfile, wantResult: ResultCancelled},
		{name: "cancelling from the last question", step: StepConfirm, code: CodeCancel, wantStep: StepConfirm, wantResult: ResultCancelled},

		// The refusals: a code no button of this question sends.
		{name: "confirming too early", step: StepProfile, code: CodeStart, wantStep: StepProfile, wantResult: ResultRefused, wantErr: ErrUnknownCode},
		{name: "an index past the end of the list", step: StepProfile, code: "o9", wantStep: StepProfile, wantResult: ResultRefused, wantErr: ErrUnknownCode},
		{name: "an index that is not a number", step: StepProfile, code: "oz", wantStep: StepProfile, wantResult: ResultRefused, wantErr: ErrUnknownCode},
		{name: "a bare number is not a code", step: StepProfile, code: "0", wantStep: StepProfile, wantResult: ResultRefused, wantErr: ErrUnknownCode},
		{name: "an index past the end on the last question", step: StepConfirm, code: "o0", wantStep: StepConfirm, wantResult: ResultRefused, wantErr: ErrUnknownCode},
		{name: "an empty code", step: StepProfile, code: "", wantStep: StepProfile, wantResult: ResultRefused, wantErr: ErrUnknownCode},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			options := walkOptions()
			f := newFlow(t, tt.step)
			menu, result, err := f.Answer(Press{ID: f.ID, Code: tt.code}, options)
			switch {
			case tt.wantErr != nil:
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Answer(%q) error = %v, want %v", tt.code, err, tt.wantErr)
				}
			case err != nil:
				t.Fatalf("Answer(%q): %v", tt.code, err)
			}
			if result != tt.wantResult {
				t.Errorf("Answer(%q) result = %v, want %v", tt.code, result, tt.wantResult)
			}
			if f.Step() != tt.wantStep {
				t.Errorf("Answer(%q) left the flow on %s, want %s", tt.code, f.Step(), tt.wantStep)
			}
			if tt.wantResult == ResultAsked && len(menu.Choices) == 0 {
				t.Errorf("Answer(%q) returned a menu with no buttons", tt.code)
			}
			if tt.wantErr != nil && (menu.Question != "" || len(menu.Choices) != 0) {
				t.Errorf("Answer(%q) returned a menu alongside the refusal: %+v", tt.code, menu)
			}
		})
	}
}

// TestFlowWalksTheWholeConversation is the acceptance criterion that a run can
// be started with nothing but presses, end to end.
func TestFlowWalksTheWholeConversation(t *testing.T) {
	options := walkOptions()
	f, menu, err := NewRegistry().Begin("100", "7", options)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if f.Step() != StepProfile {
		t.Fatalf("a new flow asks %s, want %s", f.Step(), StepProfile)
	}

	// Profile, recipe, format, day, source.
	presses := []string{"o0", "o1", "o0", "o1", "o1"}
	for i, code := range presses {
		menu, _, err = f.Answer(Press{ID: f.ID, Code: code}, options)
		if err != nil {
			t.Fatalf("press %d (%s): %v", i+1, code, err)
		}
	}

	want := Intent{Profile: "mundodolphins", Recipe: "week-review", Format: "article", Day: "2026-12-17", Source: SourceCorpus}
	if got := f.Intent(); got != want {
		t.Errorf("Intent() = %+v, want %+v", got, want)
	}
	if menu.Step != StepConfirm {
		t.Fatalf("the flow is on %s, want %s", menu.Step, StepConfirm)
	}
	if menu.Note == "" {
		t.Error("the confirm question carries no summary")
	}
	var codes []string
	for _, c := range menu.Choices {
		codes = append(codes, c.Code)
	}
	if strings.Join(codes, ",") != CodeStart+","+CodeCancel {
		t.Errorf("the confirm question offers %v, want [%s %s]", codes, CodeStart, CodeCancel)
	}

	menu, result, err := f.Answer(Press{ID: f.ID, Code: CodeStart}, options)
	if err != nil || result != ResultStarted {
		t.Fatalf("Answer(%s) = %v, %v, want %v", CodeStart, menu, result, ResultStarted)
	}
}

// TestFlowStaleIndexResolvesToWhatWasOnScreen is why the offered list is stored
// with the flow: a menu the newsroom would answer differently today must not
// change what an older press means.
func TestFlowStaleIndexResolvesToWhatWasOnScreen(t *testing.T) {
	options := walkOptions()
	f, _, err := NewRegistry().Begin("100", "7", options)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	// The newsroom changes under the operator: the second profile is gone
	// before they press anything.
	options.answers[StepProfile] = Answers{Options: []Option{{Label: "only one left", Value: "only-one"}}}
	if _, _, err := f.Answer(Press{ID: f.ID, Code: "o1"}, options); err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if f.Profile != "other/author" {
		t.Errorf("Profile = %q, want the button that was on screen", f.Profile)
	}
}

func TestFlowOfferRefusesAQuestionWithNoButtons(t *testing.T) {
	f := &Flow{ID: "abcdef012345", step: StepProfile}
	if err := f.Offer(Answers{}); !errors.Is(err, ErrNoOptions) {
		t.Fatalf("Offer with no options: %v, want %v", err, ErrNoOptions)
	}
	// The last question is the exception: it asks yes or no, and the machine
	// mints those two buttons itself.
	f.step = StepConfirm
	if err := f.Offer(Answers{Note: "everything"}); err != nil {
		t.Fatalf("Offer on the confirm question: %v", err)
	}
	menu := f.Menu()
	if len(menu.Choices) != 2 {
		t.Errorf("the confirm question offers %d buttons, want 2", len(menu.Choices))
	}
	if menu.Note != "everything" {
		t.Errorf("note = %q, want %q", menu.Note, "everything")
	}
}

func TestFlowOptionsFailureLeavesTheFlowWhereItWas(t *testing.T) {
	options := walkOptions()
	f := &Flow{ID: "abcdef012345", step: StepProfile}
	if err := f.Offer(Answers{Options: []Option{{Label: "a", Value: "a"}}}); err != nil {
		t.Fatalf("Offer: %v", err)
	}
	options.err = errors.New("no profiles are configured")
	if _, _, err := f.Answer(Press{ID: f.ID, Code: "o0"}, options); err == nil {
		t.Fatal("Answer accepted a newsroom that could not answer the next question")
	}
	// The flow is left exactly where it was: a press whose next question the
	// newsroom cannot answer is a press that did not happen.
	if f.Profile != "" {
		t.Errorf("Profile = %q, want the choice rolled back", f.Profile)
	}
	if f.Step() != StepProfile {
		t.Errorf("step = %s, want %s", f.Step(), StepProfile)
	}
	// Two buttons: the one option it was asking with, and Cancel, which every
	// question offers.
	if menu := f.Menu(); len(menu.Choices) != 2 {
		t.Errorf("the menu has %d buttons, want the option plus Cancel", len(menu.Choices))
	}
}

func TestStepNamesEveryQuestion(t *testing.T) {
	seen := map[string]bool{}
	for step := StepProfile; step < steps; step++ {
		name := step.String()
		if seen[name] {
			t.Errorf("step %d is named %q twice", step, name)
		}
		seen[name] = true
		if step.Question() != name {
			t.Errorf("Question() = %q, want %q", step.Question(), name)
		}
	}
	if got := Step(99).String(); got != "?" {
		t.Errorf("Step(99) = %q, want ?", got)
	}
	if !StepProfile.first() {
		t.Error("the first question claims to have a question before it")
	}
}

func TestSourceNames(t *testing.T) {
	for _, src := range []Source{SourceSearch, SourceCorpus} {
		got, ok := ParseSource(src.String())
		if !ok || got != src {
			t.Errorf("ParseSource(%q) = %v, %v; want %v", src, got, ok, src)
		}
	}
	for _, bad := range []string{"", "Live", "corpi", "search", "live and corpus"} {
		if _, ok := ParseSource(bad); ok {
			t.Errorf("ParseSource(%q) accepted a value that is not a source", bad)
		}
	}
	opts := SourceOptions()
	if len(opts) != 2 {
		t.Fatalf("SourceOptions returned %d options, want 2", len(opts))
	}
	for _, opt := range opts {
		if _, ok := ParseSource(opt.Value); !ok {
			t.Errorf("the button %q offers %q, which is not a source", opt.Label, opt.Value)
		}
	}
}

func TestRecordRefusesAValueThatIsNotAStepsChoice(t *testing.T) {
	// A source value the machine did not mint cannot be reached through the
	// menu, because the menu's values come from SourceOptions. It is reachable
	// by a flow built by hand, and the machine says so rather than guessing.
	f := &Flow{ID: "abcdef012345", step: StepSource}
	if err := f.Offer(Answers{Options: []Option{{Label: "x", Value: "not-a-source"}}}); err != nil {
		t.Fatalf("Offer: %v", err)
	}
	if _, err := f.record("not-a-source"); err == nil {
		t.Error("record accepted a value that is not a source")
	}
	// And the confirm question is the end of the machine.
	f.step = StepConfirm
	if _, err := f.record("anything"); err == nil {
		t.Error("record accepted a choice after the last question")
	}
}

// TestFlowRefusalsLeaveNothingHalfDone covers the two refusals that happen
// after the choice was read: a newsroom that answers the next question with no
// buttons, and an offered value that is not one the machine understands.
func TestFlowRefusalsLeaveNothingHalfDone(t *testing.T) {
	t.Run("a question with no buttons", func(t *testing.T) {
		options := walkOptions()
		f := &Flow{ID: "abcdef012345", step: StepProfile}
		if err := f.Offer(Answers{Options: []Option{{Label: "a", Value: "a"}}}); err != nil {
			t.Fatalf("Offer: %v", err)
		}
		// The recipe question answers with nothing, which is a newsroom whose
		// author layer disappeared mid-conversation.
		options.answers[StepRecipe] = Answers{}
		_, result, err := f.Answer(Press{ID: f.ID, Code: "o0"}, options)
		if !errors.Is(err, ErrNoOptions) {
			t.Fatalf("Answer error = %v, want %v", err, ErrNoOptions)
		}
		if result != ResultRefused {
			t.Errorf("result = %v, want %v", result, ResultRefused)
		}
		if f.Profile != "" || f.Step() != StepProfile {
			t.Errorf("the flow moved to %q on %s", f.Profile, f.Step())
		}
	})

	t.Run("an offered value the machine cannot read", func(t *testing.T) {
		options := walkOptions()
		f := newFlow(t, StepSource)
		// A source value that is not one SourceOptions mints can only come from
		// a flow built by hand, and the machine says so rather than guessing.
		if err := f.Offer(Answers{Options: []Option{{Label: "x", Value: "not-a-source"}}}); err != nil {
			t.Fatalf("Offer: %v", err)
		}
		if _, result, err := f.Answer(Press{ID: f.ID, Code: "o0"}, options); err == nil {
			t.Fatal("Answer accepted a value that is not a source")
		} else if result != ResultRefused {
			t.Errorf("result = %v, want %v", result, ResultRefused)
		}
		if f.Source != SourceSearch || f.Step() != StepSource {
			t.Errorf("the flow moved to %s with source %v", f.Step(), f.Source)
		}
	})
}

func TestChooseIndexReadsOnlyOptionCodes(t *testing.T) {
	tests := []struct {
		code string
		want int
		ok   bool
	}{
		{code: "o0", want: 0, ok: true},
		{code: "o12", want: 12, ok: true},
		{code: "o", ok: false},
		{code: "ox", ok: false},
		{code: "o-1", ok: false},
		{code: "-1", ok: false},
		{code: "", ok: false},
		{code: "x", ok: false},
		{code: "y", ok: false},
	}
	for _, tt := range tests {
		got, ok := chooseIndex(tt.code)
		if ok != tt.ok || (ok && got != tt.want) {
			t.Errorf("chooseIndex(%q) = %d, %v; want %d, %v", tt.code, got, ok, tt.want, tt.ok)
		}
	}
}

// TestFlowStepsOverAQuestionTheNewsroomCannotAsk covers the day question when
// the operator chose live search: there is no imported material to read a day
// of, and the newsroom says so by skipping rather than by refusing.
func TestFlowStepsOverAQuestionTheNewsroomCannotAsk(t *testing.T) {
	options := walkOptions()
	options.answers[StepDay] = Answers{Skip: true, Note: "live search reads no day"}
	f := newFlow(t, StepSource)
	if f.Source != SourceSearch {
		t.Fatalf("the fixture parked on %s with source %v", f.Step(), f.Source)
	}

	menu, result, err := f.Answer(Press{ID: f.ID, Code: "o0"}, options)
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if result != ResultAsked {
		t.Errorf("result = %v, want %v", result, ResultAsked)
	}
	if f.Step() != StepConfirm {
		t.Fatalf("the flow landed on %s, want %s", f.Step(), StepConfirm)
	}
	if menu.Step != StepConfirm {
		t.Errorf("the menu asks %q, want %q", menu.Question, StepConfirm.Question())
	}
	// The skipped question left no value behind: a day the run never asked for
	// must not reach the material reference.
	if f.Day != "" {
		t.Errorf("Day = %q after the day question was skipped", f.Day)
	}
	// And the skipped question is on the record of what was asked, in order.
	if !sawStep(options.asked, StepDay) || !sawStep(options.asked, StepConfirm) {
		t.Errorf("asked %v, want the day question and then the confirm question", options.asked)
	}
}

// TestFlowAsksTheNextQuestionAfterSkipping covers the second turn of the loop:
// stepping over the day question lands on the confirm question, which is asked
// normally rather than skipped as well.
func TestFlowAsksTheNextQuestionAfterSkipping(t *testing.T) {
	options := walkOptions()
	options.answers[StepDay] = Answers{Skip: true}
	f := newFlow(t, StepSource)
	if _, _, err := f.Answer(Press{ID: f.ID, Code: "o0"}, options); err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if !sawStep(options.asked, StepConfirm) {
		t.Fatalf("the machine asked %v and never asked the confirm question", options.asked)
	}
	if f.note == "live search reads no day" {
		t.Error("the skipped question's note was carried into the next one")
	}
}

// TestFlowRefusesToSkipAQuestionThatHasSomethingToSay keeps the skip honest: it
// is one question's escape hatch, not a way to walk past any question.
func TestFlowRefusesToSkipAQuestionThatHasSomethingToSay(t *testing.T) {
	f := newFlow(t, StepProfile)
	options := walkOptions()
	options.answers[StepRecipe] = Answers{Skip: true}
	if _, _, err := f.Answer(Press{ID: f.ID, Code: "o0"}, options); err == nil {
		t.Fatal("Answer let the recipe question be skipped")
	}
	if f.Step() != StepProfile {
		t.Errorf("the flow moved to %s", f.Step())
	}
}

// sawStep reports whether a step was asked for.
func sawStep(steps []Step, want Step) bool {
	for _, s := range steps {
		if s == want {
			return true
		}
	}
	return false
}
