package telegram

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
)

// Kind is what a chat message asked for.
//
// It is a closed set, and the dispatcher switches on it exhaustively: a command
// that exists in the table but is missing from the switch is a command that
// answers "I do not know that command" to someone who typed it correctly, which
// is the kind of bug an operator reports as the newsroom being broken.
type Kind int

// The commands the chat surface answers.
const (
	// KindFreeText is a message that is not a command. It is refused, not
	// guessed at: see Parse.
	KindFreeText Kind = iota
	// KindUnknown is a slash command the surface does not implement.
	KindUnknown
	// KindHelp lists the commands.
	KindHelp
	// KindProfiles lists the profiles this chat may run under.
	KindProfiles
	// KindRecipes lists the recipes of this chat's author layer.
	KindRecipes
	// KindNew starts a run on a topic.
	KindNew
	// KindRecipe starts a run on a recipe, with its inputs.
	KindRecipe
	// KindSuggest shows what a recipe would ask for.
	KindSuggest
	// KindRuns lists this chat's recent runs.
	KindRuns
	// KindStatus reads one run's state.
	KindStatus
	// KindFollow watches one run and edits one message as it moves.
	KindFollow
	// KindApprove marks one run approved.
	KindApprove
	// KindReject withdraws every approval a run holds.
	KindReject
	// KindRetry re-runs one stage.
	KindRetry
	// KindCancel stops the in-flight run.
	KindCancel
	// KindStart begins a keyboard-driven run. It is /run under the name a new
	// operator is told to try; the two are the same conversation.
	KindStart
	// KindRun begins a keyboard-driven run.
	KindRun
)

// String names the kind as the command an operator types.
func (k Kind) String() string {
	switch k {
	case KindFreeText:
		return ""
	case KindUnknown:
		return "?"
	case KindHelp:
		return "/help"
	case KindProfiles:
		return "/profiles"
	case KindRecipes:
		return "/recipes"
	case KindNew:
		return "/new"
	case KindRecipe:
		return "/recipe"
	case KindSuggest:
		return "/suggest"
	case KindRuns:
		return "/runs"
	case KindStatus:
		return "/status"
	case KindFollow:
		return "/follow"
	case KindApprove:
		return "/approve"
	case KindReject:
		return "/reject"
	case KindRetry:
		return "/retry"
	case KindCancel:
		return "/cancel"
	case KindStart:
		return "/start"
	case KindRun:
		return "/run"
	default:
		return "?"
	}
}

// Request is one parsed message.
type Request struct {
	// Kind is what was asked for.
	Kind Kind
	// Topic is the editorial topic, for /new and /suggest.
	Topic string
	// RecipeID is the recipe, for /recipe.
	RecipeID string
	// RecipeInputs are the key=value pairs, for /recipe.
	RecipeInputs map[string]string
	// Stage is the stage to re-run, for /retry.
	Stage string
	// RunID names the run the command is about. Empty means "the most recent
	// run of this chat's profile", which is what an operator on a phone means
	// by /status without an argument.
	RunID string
	// Name is the command as typed, for an unknown command's refusal.
	Name string
	// Text is the message as it arrived, so a refusal can quote what was
	// refused without the caller carrying it separately.
	Text string
}

// Commands lists every command the chat answers, with its usage.
//
// It is one table because three places need the same list: /help, the refusal
// of a message that is not a command, and the documentation. A list written
// twice drifts, and the version an operator reads is the one that lies.
var Commands = []struct {
	Name  string
	Usage string
	About string
}{
	{"/new", "/new <topic>", "start a run on a topic"},
	{"/recipe", "/recipe <id> key=value …", "start a run on a recipe"},
	{"/suggest", "/suggest <topic>", "show what a topic would need before spending a run"},
	{"/runs", "/runs", "the recent runs of this profile"},
	{"/status", "/status [run]", "read one run"},
	{"/follow", "/follow [run]", "watch one run and edit one message as it moves"},
	{"/approve", "/approve [run]", "mark one run approved for publication"},
	{"/reject", "/reject [run]", "withdraw every approval a run holds"},
	{"/retry", "/retry <stage> [run]", "re-run one stage of a run"},
	{"/cancel", "/cancel [run]", "stop the run in flight"},
	{"/start", "/start", "drive a run with buttons: profile, recipe, format, day, sources"},
	{"/run", "/run", "the same keyboard-driven run as /start"},
	{"/profiles", "/profiles", "the profiles this chat may run under"},
	{"/recipes", "/recipes", "the recipes of this chat's author layer"},
	{"/help", "/help", "this list"},
}

// Usage returns the one-line usage of a command, or "" when it is not one of
// them. The name may be given with or without its slash.
func Usage(name string) string {
	want := strings.TrimPrefix(strings.TrimSpace(name), "/")
	for _, c := range Commands {
		if strings.TrimPrefix(c.Name, "/") == want {
			return c.Usage
		}
	}
	return ""
}

// Parse reads one message.
//
// # Why free text is never a topic
//
// A newsroom that turns every message into a run spends model time on
// whatever the operator typed while thinking. A message that arrives minutes
// into a run — "wait", "no, the other one", a stray word from a pocket — must
// cost nothing. So a run starts only from an explicit command, and anything
// else is answered with what would have worked.
//
// # Why the command name is lowercased
//
// A phone's keyboard capitalises the first letter of a message, so /New is what
// a correct command often looks like. Refusing it would be a rule about typing
// rather than about intent.
func Parse(text string) (Request, error) {
	raw := strings.TrimSpace(text)
	req := Request{Kind: KindFreeText, Text: raw}
	if raw == "" {
		return req, fmt.Errorf("the message is empty")
	}
	if !strings.HasPrefix(raw, "/") {
		return req, nil
	}

	// The command and its arguments, split on the first space only: a topic
	// may contain spaces, and re-splitting it would lose them.
	name, rest, _ := strings.Cut(raw, " ")
	rest = strings.TrimSpace(rest)

	// In a group Telegram appends the bot's name to the command, so /new is
	// delivered as /new@phins_news_bot. The suffix is addressed to the bot and
	// means nothing to the newsroom.
	if at := strings.Index(name, "@"); at >= 0 {
		name = name[:at]
	}
	canonical := strings.ToLower(strings.TrimPrefix(name, "/"))
	req.Name = canonical

	kind, known := commandKinds[canonical]
	if !known {
		req.Kind = KindUnknown
		return req, nil
	}
	req.Kind = kind

	switch kind {
	case KindNew, KindSuggest:
		if rest == "" {
			return req, fmt.Errorf("%s needs a topic: %s", kind, Usage(kind.String()))
		}
		req.Topic = rest

	case KindRecipe:
		id, pairs, extra := cutRecipeArgs(rest)
		if id == "" {
			return req, fmt.Errorf("%s needs a recipe id: %s", kind, Usage(kind.String()))
		}
		if extra != "" {
			return req, fmt.Errorf("%s: %q is not a key=value pair; a value with no key would be dropped without a word", kind, extra)
		}
		req.RecipeID = id
		if len(pairs) > 0 {
			req.RecipeInputs = pairs
		}

	case KindRetry:
		if rest == "" {
			return req, fmt.Errorf("%s needs a stage: %s", kind, Usage(kind.String()))
		}
		stage, runID := cutStage(rest)
		if !knownStage(stage) {
			return req, fmt.Errorf("%s: %q is not a stage this newsroom can re-run; the stages are %s",
				kind, stage, strings.Join(notify.RetryableStages, ", "))
		}
		req.Stage = stage
		req.RunID = runID

	case KindStatus, KindFollow, KindApprove, KindReject, KindCancel:
		if rest != "" {
			req.RunID = rest
		}

	case KindRuns, KindProfiles, KindRecipes, KindHelp, KindStart, KindRun:
		if rest != "" {
			return req, fmt.Errorf("%s takes no argument: %s", kind, Usage(kind.String()))
		}
	}
	return req, nil
}

// commandKinds maps the command name to the kind it produces. It is the other
// half of Commands: the list an operator reads and the switch the dispatcher
// runs.
var commandKinds = map[string]Kind{
	"start":    KindStart,
	"run":      KindRun,
	"new":      KindNew,
	"recipe":   KindRecipe,
	"suggest":  KindSuggest,
	"runs":     KindRuns,
	"status":   KindStatus,
	"follow":   KindFollow,
	"approve":  KindApprove,
	"reject":   KindReject,
	"retry":    KindRetry,
	"cancel":   KindCancel,
	"profiles": KindProfiles,
	"recipes":  KindRecipes,
	"help":     KindHelp,
}

// splitArgs splits a command's arguments on whitespace, keeping quoted-looking
// runs together only in the sense that it does not invent boundaries: a topic
// is whatever follows the command, so this is only used where arguments really
// are separate tokens.
func splitArgs(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return strings.Fields(s)
}

// recipeKeyRe matches one " key=" boundary: the whitespace before a key, the
// key itself and the equals sign.
//
// It exists so a value may contain spaces. Splitting the arguments on whitespace
// would cut "/recipe week-review topic=the week 37" in half and quietly run with
// the default, and Go's regexp has no lookahead to express "everything up to the
// next key" in one pattern. So the boundaries are found and the values are cut
// between them.
var recipeKeyRe = regexp.MustCompile(`(?:^|\s)([^\s=]+)=`)

// cutRecipeArgs takes the recipe id and the key=value pairs, and reports the
// first thing that is neither.
func cutRecipeArgs(rest string) (id string, pairs map[string]string, extra string) {
	trimmed := strings.TrimSpace(rest)
	fields := splitArgs(trimmed)
	if len(fields) == 0 {
		return "", nil, ""
	}
	id = fields[0]
	// The tail is taken from the original string rather than re-split, so the
	// spaces inside a value survive.
	tail := strings.TrimSpace(trimmed[len(id):])
	if tail == "" {
		return id, nil, ""
	}
	bounds := recipeKeyRe.FindAllStringSubmatchIndex(tail, -1)
	if len(bounds) == 0 {
		return id, nil, strings.Fields(tail)[0]
	}
	// Whatever comes before the first key is not a pair, and dropping it
	// without a word would leave an operator wondering why a default was used.
	if lead := strings.TrimSpace(tail[:bounds[0][0]]); lead != "" {
		return id, nil, strings.Fields(lead)[0]
	}
	pairs = make(map[string]string, len(bounds))
	for i, m := range bounds {
		end := len(tail)
		if i+1 < len(bounds) {
			// The whitespace before the next key belongs to that key's boundary.
			end = bounds[i+1][0]
		}
		pairs[tail[m[2]:m[3]]] = strings.TrimSpace(tail[m[3]+1 : end])
	}
	return id, pairs, ""
}

// cutStage takes the stage and, when a second token is given, the run.
func cutStage(rest string) (stage, runID string) {
	fields := splitArgs(rest)
	if len(fields) == 0 {
		return "", ""
	}
	stage = fields[0]
	if len(fields) > 1 {
		runID = strings.Join(fields[1:], " ")
	}
	return stage, runID
}

// knownStage reports whether s is a stage the newsroom can re-run.
func knownStage(s string) bool {
	for _, st := range notify.RetryableStages {
		if st == s {
			return true
		}
	}
	return false
}
