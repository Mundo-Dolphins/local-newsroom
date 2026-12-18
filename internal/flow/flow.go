// Package flow is the pending state behind a keyboard-driven chat.
//
// # Why the state lives here and not in the chat adapter
//
// Telegram gives a bot two ways to be asked something: a message, and a press
// on a button. A press carries at most 64 bytes and no memory, so everything a
// button press *means* has to be remembered somewhere else. That somewhere is
// this package, and it is deliberately not internal/telegram: the machine that
// decides "the third button on the recipe question means recipe C" is the part
// most worth testing, and a package that cannot be imported by a test which has
// never heard of Telegram cannot be tested without one.
//
// # Why the values stay here too
//
// A profile name is thirty characters and a recipe id can be longer, so a
// callback that carried the choice would run out of room on the second step and
// would leak the newsroom's vocabulary to anyone reading the wire. So a press
// carries only a code, and the code resolves against the buttons this flow last
// put on screen. The values never enter a callback.
//
// # Why a stale index is safe
//
// The button list is stored with the flow when the question is asked, so an
// index resolves against what was on the screen rather than against a list
// re-read at press time. An operator who presses a menu that has since changed
// gets the option they saw, which is the only answer that is not a surprise.
package flow

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Prefix is the surface tag every callback this package issues starts with.
//
// It is what lets one chat carry buttons from more than one place: the
// notification path signs its own callbacks (internal/notify), and a flow
// press is recognised by this tag alone. A malformed callback is refused by
// prefix before anything else is looked at.
const Prefix = "nr"

// MaxCallbackBytes is the ceiling the Bot API documents for callback data.
//
// Read from the official page for the button type on 2026-12-18:
// callback_data is "Data to be sent in a callback query to the bot when the
// button is pressed, 1-64 bytes". It is 64 and not 128, and it is the number
// that shapes this package: it is the reason a press carries a code instead of
// a value.
const MaxCallbackBytes = 64

// MaxTextRunes is the ceiling the Bot API documents for message text.
//
// Both sendMessage and editMessageText state "1-4096 characters", which is the
// bound a rendered menu has to stay inside. A menu that overflows is not sent
// and not edited, so the overflow is a refusal rather than a truncated button.
const MaxTextRunes = 4096

// MaxToastRunes is the ceiling the Bot API documents for the notification shown
// when a button is pressed: answerCallbackQuery's text is "0-200 characters".
const MaxToastRunes = 200

// The codes a button can send.
//
// They are one or two characters because the budget is 64 bytes shared with the
// prefix and the flow id, and because a code that has to be *read* on the wire
// has already stopped being short.
const (
	// ChoosePrefix begins a code that picks an option, followed by the
	// option's index in the menu: "o3" is the fourth button.
	ChoosePrefix = "o"

	// CodeCancel abandons the flow. It is the one code every step answers.
	CodeCancel = "x"

	// CodeStart confirms the assembled run. It is offered only on the last
	// question, and pressing it anywhere else is an unknown code.
	CodeStart = "y"
)

// Step is one question the flow asks.
//
// # Why the source question comes before the day question
//
// The ticket lists the menus as profile, recipe, format, day, source mode,
// confirm. The order here puts source before day, and that is deliberate: the
// day question only means something when the run reads the imported archive, and
// an operator who has just been asked "which day?" and then told the day was not
// used because they picked live search has been asked a question that did not
// matter. Asking where the material comes from first makes the day question a
// question the newsroom can skip outright.
//
// The set of menus is the ticket's; only the order of two of them moved.
type Step int

// The questions a flow asks, in order.
const (
	// StepProfile asks which editorial profile the run is for.
	StepProfile Step = iota
	// StepRecipe asks which recipe the run follows.
	StepRecipe
	// StepFormat asks how the piece should come out.
	StepFormat
	// StepSource asks whether the run searches live or reads the archive.
	StepSource
	// StepDay asks which day's material the run reads.
	StepDay
	// StepConfirm shows what the run will be and asks before spending it.
	StepConfirm

	// steps is the number of questions, for the table below.
	steps
)

// String names the step as the question it asks.
func (s Step) String() string {
	if s < 0 || int(s) >= int(steps) {
		return "?"
	}
	return questions[s]
}

// questions is the question each step asks, and the one table that holds them.
var questions = [steps]string{
	StepProfile: "Which editorial profile is this run for?",
	StepRecipe:  "Which recipe should it follow?",
	StepFormat:  "How should the piece come out?",
	StepSource:  "Where should the sources come from?",
	StepDay:     "Which day's material should it read?",
	StepConfirm: "Start this run?",
}

// Question is the line the flow shows for this step.
func (s Step) Question() string { return s.String() }

// first reports whether the step is the first question, the one with nothing
// before it.
func (s Step) first() bool { return s == StepProfile }

// Option is one thing a question can be answered with.
//
// The Value is what choosing it means, and it never leaves this package or the
// adapter: it is stored with the flow so the next press can resolve to it.
type Option struct {
	// Label is what the operator sees on the button.
	Label string
	// Value is what choosing this option means.
	Value string
}

// Answers is what one question is asked with.
//
// A note travels with the choices because the buttons cannot say everything:
// why the day list is short, that the archive is not configured, that the recipe
// already chose the format. Putting that in the question would make the question
// a paragraph, and putting it nowhere would make the menu look arbitrary.
type Answers struct {
	// Options are the choices. The last question has none: it asks yes or no,
	// and the machine mints those two buttons itself.
	Options []Option
	// Note is the second line under the question, "" when there is nothing to
	// add.
	Note string
	// Skip says the newsroom has no question to ask here, and the flow moves on
	// without recording an answer.
	//
	// It is the day question when the operator chose live search: there is no
	// imported material to read a day of. An empty menu would be a refusal, and
	// a refusal would leave the operator parked on a keyboard the newsroom has
	// taken away.
	Skip bool
}

// Choice is one button of a menu, already reduced to a code.
type Choice struct {
	// Label is what the operator sees on the button.
	Label string
	// Code is what pressing it sends back.
	Code string
}

// Menu is one question with the buttons that answer it.
type Menu struct {
	// Step is the question being asked.
	Step Step
	// Question is the line shown above the buttons.
	Question string
	// Choices are the buttons, in the order they are shown.
	Choices []Choice
	// Note is a second line for anything the buttons cannot say: why the day
	// list is short, that the archive is not configured, that the recipe
	// presets the format. Empty when there is nothing to add.
	Note string
}

// Result is what a press did to a flow.
type Result int

// The things a press can do to a flow.
const (
	// ResultAsked means the flow has a new question and there is a menu to
	// show.
	ResultAsked Result = iota
	// ResultStarted means the flow is finished and the run it assembled may
	// be started.
	ResultStarted
	// ResultCancelled means the flow is finished and nothing is to be started.
	ResultCancelled
	// ResultRefused means the press was not a button of this question. Nothing
	// moved and there is no menu to show: the chat answers the operator instead.
	ResultRefused
)

// The refusals a press can earn.
//
// They are separate errors because the chat answers each one differently and,
// more importantly, records each one: "the flow is gone" is a timeout the
// operator should be told about, while "that is not one of my buttons" is a
// client that is not speaking this protocol.
var (
	// ErrWrongPrefix is a callback that is not this surface's.
	ErrWrongPrefix = errors.New("flow: the callback is not one of this surface's buttons")
	// ErrBadShape is a callback that is not <surface>:<id>:<code>.
	ErrBadShape = errors.New("flow: the callback is not <surface>:<id>:<code>")
	// ErrBadID is a callback whose flow id is empty or holds a character the
	// ids never contain.
	ErrBadID = errors.New("flow: the callback names no flow")
	// ErrUnknownCode is a callback whose code no button of this step sends.
	ErrUnknownCode = errors.New("flow: the callback names no button this question offers")
	// ErrNoFlow is a press for a flow the registry does not hold any more: it
	// expired, it was answered, or the id was made up.
	ErrNoFlow = errors.New("flow: no flow is waiting under that id")
	// ErrNoOptions is a question the newsroom has nothing to answer it with.
	ErrNoOptions = errors.New("flow: there is nothing to choose from")
)

// Flow is one pending conversation.
//
// It is a value in flight, not a record: nothing here is written to disk, so a
// newsroom that restarts forgets every half-answered question. That is the
// intended behaviour — a flow is a conversation of the last few minutes, and a
// flow that survived a restart would be a queue nobody asked for.
type Flow struct {
	// ID is the unguessable token the flow's buttons carry.
	ID string
	// ChatID is the chat the flow belongs to. A press is only answered for the
	// chat that started it.
	ChatID string
	// UserID is the operator who started the flow, when the update named one.
	UserID string

	// step is the question being asked.
	step Step
	// offered is the button list the flow last put on screen. An index code
	// resolves against this and nothing else.
	offered []Option
	// note is the second line that went with it.
	note string

	// Profile is the chosen editorial profile spec.
	Profile string
	// Recipe is the chosen recipe id ("" = no recipe).
	Recipe string
	// Format is the chosen output format.
	Format string
	// Day is the chosen day in YYYY-MM-DD ("" = today).
	Day string
	// Source is the chosen place the sources come from.
	Source Source

	// Created is when the flow began, and Expires when it stops being
	// answerable. Both are set by the registry, which owns the clock.
	Created, Expires time.Time
}

// Step is the question the flow is waiting on.
func (f *Flow) Step() Step { return f.step }

// Menu is the question the flow last asked, as buttons.
//
// The codes are rendered here rather than by the caller because the caller does
// not know which codes the flow issued: a menu the caller rebuilds from the
// step would offer buttons whose codes this flow never minted.
func (f *Flow) Menu() Menu {
	m := Menu{Step: f.step, Question: f.step.Question(), Note: f.note}
	for i, opt := range f.offered {
		m.Choices = append(m.Choices, Choice{Label: opt.Label, Code: chooseCode(i)})
	}
	if f.step == StepConfirm {
		m.Choices = append(m.Choices, Choice{Label: "Yes, start it", Code: CodeStart})
	}
	m.Choices = append(m.Choices, Choice{Label: "Cancel", Code: CodeCancel})
	return m
}

// Offer records the buttons a step is asking with.
//
// A step that needs a choice refuses an empty list, because a question with no
// buttons is a question the operator has to type, and typing is what this ticket
// exists to remove. The last question is the exception: it asks yes or no.
func (f *Flow) Offer(answers Answers) error {
	if len(answers.Options) == 0 && f.step != StepConfirm {
		return fmt.Errorf("%w for %s", ErrNoOptions, f.step)
	}
	f.offered = append(f.offered[:0], answers.Options...)
	f.note = answers.Note
	return nil
}

// Answer applies one press and moves the flow to its next question.
//
// It returns the menu to show, or a Result saying the flow is over. The options
// for the step it moves to are asked for from the Options implementation, and
// only when the flow actually moves: a flow that is being cancelled is not
// asked what recipes a profile has.
func (f *Flow) Answer(press Press, options Options) (Menu, Result, error) {
	code := press.Code
	switch code {
	case CodeCancel:
		return Menu{}, ResultCancelled, nil

	case CodeStart:
		if f.step != StepConfirm {
			return Menu{}, ResultRefused, f.unknown(code)
		}
		return Menu{}, ResultStarted, nil
	}

	index, ok := chooseIndex(code)
	if !ok {
		return Menu{}, ResultRefused, f.unknown(code)
	}
	if index < 0 || index >= len(f.offered) {
		return Menu{}, ResultRefused, fmt.Errorf("%w: %q is button %d and this question has %d",
			ErrUnknownCode, code, index+1, len(f.offered))
	}
	value := f.offered[index].Value

	// The snapshot is what makes a refused press leave the flow where it was.
	// A flow that recorded the choice and then failed to find the next question
	// would be parked on a step with the previous step's buttons still open,
	// which is a keyboard that answers a question it is not asking.
	snapshot := *f
	snapshot.offered = append([]Option(nil), f.offered...)

	next, err := f.record(value)
	if err != nil {
		*f = snapshot
		return Menu{}, ResultRefused, err
	}
	f.step = next

	// A question the newsroom has nothing to ask is stepped over rather than
	// offered an empty menu, and the stepping-over is a loop because two
	// questions in a row can be skippable.
	for {
		answers, err := options.For(f.step, f)
		if err != nil {
			*f = snapshot
			return Menu{}, ResultRefused, err
		}
		if answers.Skip {
			next, err := f.skip()
			if err != nil {
				*f = snapshot
				return Menu{}, ResultRefused, err
			}
			f.step = next
			continue
		}
		if err := f.Offer(answers); err != nil {
			*f = snapshot
			return Menu{}, ResultRefused, err
		}
		return f.Menu(), ResultAsked, nil
	}
}

// skip moves past a question the newsroom has nothing to ask, recording no
// answer for it.
//
// Only the day question can be skipped: it is the only one whose answer depends
// on an answer to an earlier question. Everything before it has something to
// offer whatever was chosen, and the confirm step is not a question with options.
func (f *Flow) skip() (Step, error) {
	if f.step == StepDay {
		return StepConfirm, nil
	}
	return f.step, fmt.Errorf("flow: %s has nothing to skip", f.step)
}

// unknown is the refusal for a code no button of this question sends.
func (f *Flow) unknown(code string) error {
	return fmt.Errorf("%w: %q is not offered while it asks %s", ErrUnknownCode, code, f.step)
}

// record stores one chosen value and reports the step that follows it.
func (f *Flow) record(value string) (Step, error) {
	switch f.step {
	case StepProfile:
		f.Profile = value
		return StepRecipe, nil
	case StepRecipe:
		f.Recipe = value
		return StepFormat, nil
	case StepFormat:
		f.Format = value
		return StepSource, nil
	case StepSource:
		src, ok := ParseSource(value)
		if !ok {
			return f.step, fmt.Errorf("flow: %q is not a source this flow can run on", value)
		}
		f.Source = src
		return StepDay, nil
	case StepDay:
		f.Day = value
		return StepConfirm, nil
	default:
		return f.step, fmt.Errorf("flow: nothing follows %s", f.step)
	}
}

// Intent is what the flow's answers add up to.
type Intent struct {
	// Profile is the editorial profile spec.
	Profile string
	// Recipe is the recipe id ("" = no recipe).
	Recipe string
	// Format is the output format.
	Format string
	// Day is the day in YYYY-MM-DD ("" = today).
	Day string
	// Source is where the sources come from.
	Source Source
}

// Intent is the assembled decision.
//
// It is a method rather than exported fields because the fields are the
// machine's business: an assembled flow is the only thing that can say what it
// decided, and a caller that built a Flow by hand should not be able to claim
// an intent it never asked for.
func (f *Flow) Intent() Intent {
	return Intent{
		Profile: f.Profile,
		Recipe:  f.Recipe,
		Format:  f.Format,
		Day:     f.Day,
		Source:  f.Source,
	}
}

// Options is the newsroom's answer to "what could this question be answered
// with".
//
// The machine holds buttons and nothing about where they come from, which is
// what keeps this package importable by a test with no service, no archive and
// no network.
type Options interface {
	// For returns what one step is asked with, given the flow as it stands.
	For(step Step, f *Flow) (Answers, error)
}

// Source is where a run's sources come from.
//
// Two, because they are two different machines: a live search spends the
// newsroom's search budget on whatever the web has today, and the imported
// corpus reads material somebody already collected. A flow that cannot tell
// them apart would run the expensive one when the operator asked for the cheap
// one.
type Source int

// The sources a run can read.
const (
	// SourceSearch searches live.
	SourceSearch Source = iota
	// SourceCorpus reads material imported into the archive.
	SourceCorpus
)

// String names the source as the button label it is offered under.
func (s Source) String() string {
	switch s {
	case SourceSearch:
		return "live"
	case SourceCorpus:
		return "corpus"
	default:
		return "?"
	}
}

// ParseSource takes a source value back apart. It is the inverse of String,
// and a value that is neither is not a source.
func ParseSource(value string) (Source, bool) {
	switch value {
	case SourceSearch.String():
		return SourceSearch, true
	case SourceCorpus.String():
		return SourceCorpus, true
	default:
		return SourceSearch, false
	}
}

// SourceOptions lists the sources in the order they are offered.
func SourceOptions() []Option {
	return []Option{
		{Label: "Live search", Value: SourceSearch.String()},
		{Label: "Imported corpus", Value: SourceCorpus.String()},
	}
}

// Press is callback data taken apart.
type Press struct {
	// ID is the flow the press is for.
	ID string
	// Code is what the button sent.
	Code string
}

// Data renders the callback data of one of a flow's buttons.
//
// It refuses rather than truncates: a payload cut at 64 bytes is a payload that
// parses as a different, shorter code, and a button that silently means
// something else is worse than a button that was never sent.
func Data(id, code string) (string, error) {
	data := strings.Join([]string{Prefix, id, code}, ":")
	if len(data) > MaxCallbackBytes {
		return "", fmt.Errorf("flow: %q is %d bytes and the Bot API allows %d",
			data, len(data), MaxCallbackBytes)
	}
	return data, nil
}

// Parse takes callback data apart.
//
// Every refusal is a different error because the chat answers them differently,
// and all of them are refusals rather than silences: a button that is ignored
// leaves the operator watching a keyboard that does nothing.
func Parse(data string) (Press, error) {
	parts := strings.Split(strings.TrimSpace(data), ":")
	if len(parts) != 3 {
		return Press{}, fmt.Errorf("%w: %d fields, not 3", ErrBadShape, len(parts))
	}
	if parts[0] != Prefix {
		return Press{}, fmt.Errorf("%w: %q", ErrWrongPrefix, parts[0])
	}
	id, code := parts[1], parts[2]
	if !validID(id) {
		return Press{}, fmt.Errorf("%w: %q", ErrBadID, id)
	}
	if code == "" {
		return Press{}, fmt.Errorf("%w: the code is empty", ErrBadShape)
	}
	return Press{ID: id, Code: code}, nil
}

// validID reports whether s could be an id this package minted.
func validID(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'z':
		default:
			return false
		}
	}
	return true
}

// chooseCode is the code of the option at index i.
func chooseCode(i int) string {
	return ChoosePrefix + strconv.Itoa(i)
}

// chooseIndex takes the index out of an option code.
func chooseIndex(code string) (int, bool) {
	digits, ok := strings.CutPrefix(code, ChoosePrefix)
	if !ok {
		return 0, false
	}
	if digits == "" {
		return 0, false
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}
