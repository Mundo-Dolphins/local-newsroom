package notify

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Action is what a button does.
//
// The set is closed. A button can only ask for something this package already
// knows how to do, so a callback that arrives carrying an action nobody
// implemented is refused rather than guessed at.
type Action string

// The actions the review surface offers. Each maps to an endpoint that already
// exists; none of them publishes.
const (
	// ActionOpenRun reads the run's own state.
	ActionOpenRun Action = "open_run"
	// ActionReview reads the review verdict — the readiness rule and the
	// numbers behind it.
	ActionReview Action = "review"
	// ActionRetry re-runs one stage of the run.
	ActionRetry Action = "retry"
	// ActionCancel stops the in-flight run.
	ActionCancel Action = "cancel"
	// ActionArtifact reads the rendered artifact. It is a read, and it is the
	// handoff the publisher uses too: the artifact is pulled, never pushed.
	ActionArtifact Action = "artifact"
)

// Button is one inline button and the endpoint it drives.
type Button struct {
	// Label is what the operator sees.
	Label string
	// Action is what pressing it does.
	Action Action
	// RunID is the run the button is about.
	RunID string
	// Stage is the stage to retry; only [ActionRetry] carries one.
	Stage string
	// Token is the callback data the button sends when it is pressed.
	//
	// For this package's own run buttons it is a signature over the action and
	// the run, checked before the action runs. Another surface may put its own
	// pending-state token here instead -- internal/flow mints
	// "nr:<id>:<code>" and the registry that minted the id is the proof -- and
	// it is sent as it stands. A button with no token is dropped rather than
	// sent as a button that will be refused.
	Token string
	// IssuedAt is when the button was minted; a callback older than the
	// notifier's TTL is stale and refused.
	IssuedAt time.Time
}

// RetryableStages are the stages a retry button is offered for.
//
// It is a fixed list rather than "whatever stages the run has", because a
// button pressed six hours ago has to mean the same thing then as when it was
// minted, and a run's stage list changes under it. The stages here are the ones
// a failed run is retried from in practice.
var RetryableStages = []string{"discovery", "research", "write", "verify"}

// ButtonsFor is the button *shape* of a finished run: the labels and the
// actions, with no tokens.
//
// The set depends on the outcome: a finished run gets the artifact and the
// review, a failed one gets the retry, and a run that is still in flight gets
// cancel. A cancel button on a run that already finished would be a button that
// does nothing, which is worse than no button.
//
// The tokens are minted by the notifier, because signing needs the bot token
// and this function does not hold one. A button that reaches the wire without
// a token is dropped rather than sent as a button that will be refused.
func ButtonsFor(f RunFacts) []Button {
	out := []Button{
		{Label: "Open run", Action: ActionOpenRun, RunID: f.RunID},
		{Label: "Review", Action: ActionReview, RunID: f.RunID},
	}
	switch f.Status {
	case StatusFailed:
		for _, stage := range RetryableStages {
			out = append(out, Button{Label: "Retry " + stage, Action: ActionRetry, RunID: f.RunID, Stage: stage})
		}
	case StatusSucceeded:
		out = append(out, Button{Label: "Read article", Action: ActionArtifact, RunID: f.RunID})
	}
	if f.Status != StatusSucceeded && f.Status != StatusFailed && f.Status != StatusCancelled {
		// A status this surface does not recognise is a run that has not
		// finished as far as it can tell, and the only honest action on an
		// unfinished run is to stop it.
		out = append(out, Button{Label: "Cancel run", Action: ActionCancel, RunID: f.RunID})
	}
	return out
}

// Endpoint is the API call a button drives.
type Endpoint struct {
	// Method is the HTTP verb.
	Method string
	// Path is the run-relative API path, without the /api/v1 prefix.
	Path string
}

// String renders the endpoint as "METHOD /api/v1/path".
func (e Endpoint) String() string {
	return e.Method + " " + APIPrefix + "/" + strings.TrimPrefix(e.Path, "/")
}

// APIPrefix is the version prefix every mapped endpoint lives under. It is the
// same prefix the REST routes are mounted under, so an endpoint named here is
// a route that exists rather than a path this package invented.
const APIPrefix = "/api/v1"

// Endpoint maps a button to the endpoint it drives.
//
// The mapping is a table in this package and nothing else. A callback supplies
// an action name and a run ID; it never supplies a path, and a path built from
// callback text is how a button becomes a request the operator did not press.
func (b Button) Endpoint() (Endpoint, bool) {
	if strings.TrimSpace(b.RunID) == "" {
		return Endpoint{}, false
	}
	run := "runs/" + b.RunID
	switch b.Action {
	case ActionOpenRun:
		return Endpoint{Method: "GET", Path: run}, true
	case ActionReview:
		return Endpoint{Method: "GET", Path: run + "/review"}, true
	case ActionArtifact:
		return Endpoint{Method: "GET", Path: run + "/artifacts/article"}, true
	case ActionCancel:
		return Endpoint{Method: "POST", Path: run + "/cancel"}, true
	case ActionRetry:
		if strings.TrimSpace(b.Stage) == "" {
			return Endpoint{}, false
		}
		return Endpoint{Method: "POST", Path: fmt.Sprintf("%s/stages/%s/retry", run, b.Stage)}, true
	default:
		return Endpoint{}, false
	}
}

// KnownAction reports whether an action name is one this surface implements.
func KnownAction(a Action) bool {
	_, ok := map[Action]bool{
		ActionOpenRun:  true,
		ActionReview:   true,
		ActionRetry:    true,
		ActionCancel:   true,
		ActionArtifact: true,
	}[a]
	return ok
}

// ---------------------------------------------------------------------------
// Callback tokens
// ---------------------------------------------------------------------------

// SignToken mints the token that proves a button was issued for this run and
// action.
//
// The token is an HMAC over the payload it travels with, keyed with the bot
// token. The bot token is the only secret this surface already holds, and
// deriving a second one would be a second thing to configure, store and leak.
// Signing rather than recording means the buttons survive a restart of the
// newsroom: an operator away from home presses a button the next morning and
// gets an answer rather than "this has expired".
func SignToken(botToken, runID string, a Action, stage string, issuedAt time.Time) string {
	payload := callbackPayload(runID, a, stage, issuedAt)
	mac := hmac.New(sha256.New, []byte(botToken))
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." +
		hex.EncodeToString(mac.Sum(nil))
}

// callbackPayload is the signed, carried part of a token.
func callbackPayload(runID string, a Action, stage string, issuedAt time.Time) string {
	return strings.Join([]string{
		runID,
		string(a),
		stage,
		fmt.Sprintf("%d", issuedAt.Unix()),
	}, "|")
}

// ParseToken splits a carried token back into its parts and checks the
// signature. An unsigned or forged token fails here, before any state is read.
func ParseToken(botToken, token string) (runID string, a Action, stage string, issuedAt time.Time, ok bool) {
	body, sig, found := strings.Cut(token, ".")
	if !found {
		return "", "", "", time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return "", "", "", time.Time{}, false
	}
	mac := hmac.New(sha256.New, []byte(botToken))
	mac.Write(payload)
	if !hmac.Equal(mac.Sum(nil), mustHex(sig)) {
		return "", "", "", time.Time{}, false
	}
	parts := strings.Split(string(payload), "|")
	if len(parts) != 4 {
		return "", "", "", time.Time{}, false
	}
	secs, err := parseInt(parts[3])
	if err != nil {
		return "", "", "", time.Time{}, false
	}
	return parts[0], Action(parts[1]), parts[2], time.Unix(secs, 0).UTC(), true
}

// mustHex decodes a hex signature, returning nil for anything malformed. A
// malformed signature is a refusal, not a panic.
func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		return nil
	}
	return b
}

// parseInt parses a base-10 integer. It is a local helper so the token parser
// does not depend on the strconv error text leaking into a refusal.
func parseInt(s string) (int64, error) {
	var n int64
	if strings.TrimSpace(s) == "" {
		return 0, fmt.Errorf("notify: empty integer")
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("notify: %q is not an integer", s)
		}
		n = n*10 + int64(r-'0')
	}
	return n, nil
}

// constantTimeEqual compares two strings without leaking their length.
func constantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// ---------------------------------------------------------------------------
// The replay log
// ---------------------------------------------------------------------------

// callbackLog records which buttons have already been pressed.
//
// Signing proves a button was issued; the log proves it has not already been
// used. Both are needed: a signature cannot expire, and without the log a
// captured callback could be replayed forever.
type callbackLog struct {
	mu    sync.Mutex
	used  map[string]time.Time
	order []string
	// bound is how many entries are kept. A newsroom sends a handful of
	// messages a day; the bound exists so a client that replays unique
	// callbacks cannot grow the map without limit.
	bound int
}

// maxCallbackLog is how many used callback tokens are remembered.
const maxCallbackLog = 4096

func newCallbackLog() *callbackLog {
	return &callbackLog{used: map[string]time.Time{}, bound: maxCallbackLog}
}

// record marks a token as used.
func (l *callbackLog) record(token string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, seen := l.used[token]; seen {
		return
	}
	l.used[token] = at
	l.order = append(l.order, token)
	for len(l.order) > l.bound {
		drop := l.order[0]
		l.order = l.order[1:]
		delete(l.used, drop)
	}
}

// markUsed reports whether the token was already used, and records it if not.
func (l *callbackLog) markUsed(token string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, seen := l.used[token]; seen {
		return true
	}
	l.used[token] = time.Now()
	l.order = append(l.order, token)
	for len(l.order) > l.bound {
		drop := l.order[0]
		l.order = l.order[1:]
		delete(l.used, drop)
	}
	return false
}

// Len is how many tokens are recorded.
func (l *callbackLog) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.used)
}

// randomToken mints an unguessable token. It is used for the test message and
// anything else that needs a value nobody can guess.
func randomToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// escapeHTML escapes the characters that would end an HTML entity.
//
// The message is sent with parse_mode=HTML, so unescaped article text could
// introduce markup — a "<b>" in an article would bold half the message, and an
// unescaped "&" could merge two entities into one the sender never wrote.
func escapeHTML(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
