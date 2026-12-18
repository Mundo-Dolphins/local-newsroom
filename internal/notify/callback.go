package notify

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Callback is a button press the operator made.
type Callback struct {
	// RunID is the run the button was about.
	RunID string
	// Action is what the button did.
	Action Action
	// Stage is the stage a retry button named ("" otherwise).
	Stage string
	// IssuedAt is when the button was minted.
	IssuedAt time.Time
}

// CallbackError is a refusal, with the reason a caller can show.
type CallbackError struct {
	// Reason is a short machine-readable code: unknown, stale, replayed,
	// malformed.
	Reason string
	// Message explains the refusal in the operator's language.
	Message string
}

func (e *CallbackError) Error() string { return "notify: " + e.Message }

// Is reports whether the refusal is one of this package's.
//
// A replay also matches ErrRejected: it is a refusal first, and the caller that
// only wants to know "should I act on this" should not have to know that a
// replay is a kind of refusal. A caller that cares about the difference — one
// that wants to tell the operator "you already pressed this" from "this is not
// your button" — can ask for ErrAlreadySent.
func (e *CallbackError) Is(target error) bool {
	switch target {
	case ErrRejected:
		return true
	case ErrAlreadySent:
		return e.Reason == ReasonReplayed
	default:
		return false
	}
}

// The refusal reasons. They are exported because the callback route turns one
// into an error code the API returns, and a code invented in two packages is
// two codes.
const (
	// ReasonMalformed is a token this newsroom did not sign, or one that names
	// something the surface cannot act on.
	ReasonMalformed = "malformed"
	// ReasonUnknown is an action the surface does not implement.
	ReasonUnknown = "unknown"
	// ReasonStale is a button older than the notifier's TTL.
	ReasonStale = "stale"
	// ReasonReplayed is a button whose action has already been taken.
	ReasonReplayed = "replayed"
)

// Refused reports whether err is a callback refusal, and returns its reason.
func Refused(err error) (string, bool) {
	var ce *CallbackError
	if errors.As(err, &ce) {
		return ce.Reason, true
	}
	return "", false
}

// VerifyCallback checks a button press and returns what it asked for.
//
// Three things are checked, in this order, and each has a different failure:
//
//   - **malformed / forged.** The token does not carry a signature this
//     notifier would have written. Nothing about the run is read.
//   - **stale.** The button is older than the notifier's TTL. A button pressed
//     a week ago is a button the operator has forgotten pressing, and running
//     it now would be the newsroom acting on its own.
//   - **replayed.** The button has already been taken. Signing cannot expire,
//     so without this a captured callback would work forever.
//
// The bearer token of the API is checked by the transport before this runs; a
// valid signature alone is not enough to reach here.
func (n *Notifier) VerifyCallback(token string) (Callback, error) {
	runID, action, stage, issuedAt, ok := ParseToken(n.cfg.BotToken, token)
	if !ok {
		return Callback{}, &CallbackError{
			Reason:  ReasonMalformed,
			Message: "the callback carries no signature this newsroom wrote; it is not a button this newsroom issued",
		}
	}
	if !KnownAction(action) {
		return Callback{}, &CallbackError{
			Reason:  ReasonUnknown,
			Message: fmt.Sprintf("%q is not an action this surface implements", action),
		}
	}
	if strings.TrimSpace(runID) == "" {
		return Callback{}, &CallbackError{
			Reason:  ReasonMalformed,
			Message: "the callback names no run",
		}
	}
	if action == ActionRetry && strings.TrimSpace(stage) == "" {
		return Callback{}, &CallbackError{
			Reason:  ReasonMalformed,
			Message: "a retry callback names no stage",
		}
	}

	now := n.cfg.Clock()
	if age := now.Sub(issuedAt); age > n.cfg.CallbackTTL {
		return Callback{}, &CallbackError{
			Reason: ReasonStale,
			Message: fmt.Sprintf("the button was issued %s ago and this newsroom only honours buttons for %s",
				age.Round(time.Second), n.cfg.CallbackTTL.String()),
		}
	}
	if issuedAt.After(now.Add(time.Hour)) {
		// A button minted in the future is a clock that has moved or a token
		// that was built by hand. Either way it is not a button.
		return Callback{}, &CallbackError{
			Reason:  ReasonMalformed,
			Message: "the button was issued in the future",
		}
	}
	if n.used.markUsed(token) {
		return Callback{}, &CallbackError{
			Reason:  ReasonReplayed,
			Message: "this button has already been pressed; the action is not taken twice",
		}
	}
	return Callback{RunID: runID, Action: action, Stage: stage, IssuedAt: issuedAt}, nil
}

// Answer renders what the newsroom says back to the operator after a button.
//
// It is the operator's only feedback on a phone: a pressed button that goes
// silent reads as a broken button. The answer never carries a credential and
// never claims the newsroom published anything.
func (n *Notifier) Answer(cb Callback, err error) string {
	if err != nil {
		reason, refused := Refused(err)
		if !refused {
			return "⚠️ " + escapeHTML(err.Error())
		}
		switch reason {
		case ReasonReplayed:
			return "ℹ️ This button was already pressed. The run's state is unchanged."
		case ReasonStale:
			return "⌛ This button has expired. Open the run to see its current state."
		default:
			// # Why the reason comes before the button here
			//
			// A press the newsroom could not read carries no action at all: the
			// caller has nothing to hand over but the refusal. Naming the button
			// would leave "refused:" with nothing after it, which tells the
			// operator that something happened and not what. CallbackError.Message
			// is written for exactly this — the refusal in the operator's own
			// language — so it is what gets said.
			var ce *CallbackError
			if errors.As(err, &ce) && strings.TrimSpace(ce.Message) != "" {
				return "⚠️ " + escapeHTML(ce.Message)
			}
			// A press that verified and was then refused does carry an action, and
			// naming it is more use than repeating the reason.
			return "⚠️ This button was refused: " + escapeHTML(cb.ActionLabel())
		}
	}
	switch cb.Action {
	case ActionCancel:
		return "🛑 Cancelling run " + escapeHTML(cb.RunID) + ". It stays resumable."
	case ActionRetry:
		return "🔁 Retrying " + escapeHTML(cb.Stage) + " for run " + escapeHTML(cb.RunID) + "."
	default:
		// A read-only button changes nothing, so the honest answer is that the
		// newsroom has no answer to give beyond "look".
		return "👀 Open the run in the web UI to read it: " + escapeHTML(cb.RunID)
	}
}

// ActionLabel names the action for an operator-facing message.
func (c Callback) ActionLabel() string {
	if c.Action == ActionRetry && c.Stage != "" {
		return "retry " + c.Stage
	}
	return string(c.Action)
}
