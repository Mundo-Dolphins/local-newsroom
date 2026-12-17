// The review surface's callback route (issue #250).
//
// A button on a run message carries a signed token and nothing else. Pressing
// it delivers that token here; this route proves the newsroom issued it, proves
// it has not been used, maps the action it names to the endpoint that already
// exists, performs it, and says what happened.
//
// # Why the token and not the action
//
// The callback data is a token, not "cancel run 42". A callback that named the
// action would be a request the client wrote, and the newsroom would be
// executing whatever arrived. Here the action, the run and the stage are inside
// a signature the newsroom wrote with the bot token, so a client editing the
// callback data breaks the signature rather than changing its meaning.
//
// # Why publication is not here
//
// The route performs the actions the buttons name, and the buttons are reads
// and lifecycle calls. Approving a publication is not among them: this surface
// is reachable from a phone number, and a surface reachable from a phone
// number is not a place to hold a publication credential. The publication
// routes keep their own shape and their own guards, and they are the only way
// to approve anything.
package webapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
)

// CallbackResponder is the slice of the review surface the callback route needs.
type CallbackResponder interface {
	// VerifyCallback checks a button press and returns what it asked for,
	// refusing an unknown, replayed or stale callback.
	VerifyCallback(token string) (notify.Callback, error)
	// Answer renders what the newsroom says back after the action.
	Answer(cb notify.Callback, err error) string
}

// callbackCodePrefix is the prefix of a refusal's error code. The reason that
// follows it belongs to the review surface, so an operator reading an API log
// and an operator reading a chat see the same word.
const callbackCodePrefix = "callback_"

// notifyCallbackRequest is the body of a button press.
type notifyCallbackRequest struct {
	// Token is the signed callback data from the pressed button. It is the
	// only thing the client supplies that matters: the action, the run and the
	// stage are inside the signature.
	Token string `json:"token"`
}

// NotifyCallbackResponse is POST /api/v1/notify/callback: what the button
// asked for, which endpoint it mapped to, and what happened.
type NotifyCallbackResponse struct {
	// Action is what the button did.
	Action string `json:"action"`
	// RunID is the run it was about.
	RunID string `json:"run_id"`
	// Stage is the stage a retry named ("" otherwise).
	Stage string `json:"stage,omitempty"`
	// Endpoint is the API call the button maps to, spelled as it is routed
	// ("POST /api/v1/runs/abc/cancel"). It is reported so an operator reading
	// a log can see what a button actually did.
	Endpoint string `json:"endpoint"`
	// Performed reports whether the action was carried out. A read-only button
	// is performed too — reading is doing something — but a refused callback
	// never is.
	Performed bool `json:"performed"`
	// Answer is the sentence the newsroom sends back to the chat.
	Answer string `json:"answer"`
	// Run is the run's state after the action, for the read-only buttons. It
	// is omitted when the run could not be read.
	Run *RunDetailResponse `json:"run,omitempty"`
	// Review is the verdict behind the review button.
	Review *ReviewResponse `json:"review,omitempty"`
	// ArtifactBytes is the size of the artifact the article button read. The
	// bytes themselves are not repeated here: the artifact route the button
	// maps to already serves them, and a callback response that grew to the
	// size of an article would be a second way to fetch it.
	ArtifactBytes int64 `json:"artifact_bytes,omitempty"`
}

// handleNotifyCallback answers a button press.
func (s *server) handleNotifyCallback(w http.ResponseWriter, r *http.Request) {
	if s.notify == nil {
		writeError(w, &apiError{
			status: http.StatusNotImplemented,
			code:   codeNotAvailable,
			err:    errors.New("this newsroom has no review surface configured"),
		})
		return
	}
	var req notifyCallbackRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, asBadRequest(err))
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		writeError(w, &apiError{status: http.StatusBadRequest, code: codeBadRequest, err: errors.New("token is required")})
		return
	}

	cb, err := s.notify.VerifyCallback(token)
	if err != nil {
		// A refusal is not a server error and not a bad request: the request
		// was well formed and the newsroom is declining to act on it. 403 says
		// exactly that, and the reason says which of the three it was.
		reason, refused := notify.Refused(err)
		status := http.StatusForbidden
		if !refused {
			status = http.StatusInternalServerError
		}
		// The reason is the notifier's, not this package's: two packages
		// inventing the same code is two codes.
		writeError(w, &apiError{status: status, code: callbackCodePrefix + reason, err: err})
		return
	}

	button := notify.Button{Action: cb.Action, RunID: cb.RunID, Stage: cb.Stage}
	endpoint, ok := button.Endpoint()
	if !ok {
		writeError(w, &apiError{
			status: http.StatusBadRequest,
			code:   codeBadRequest,
			err:    fmt.Errorf("the button names an action with no endpoint"),
		})
		return
	}

	out := NotifyCallbackResponse{
		Action:   string(cb.Action),
		RunID:    cb.RunID,
		Stage:    cb.Stage,
		Endpoint: endpoint.String(),
	}
	out, err = s.performCallback(r, cb, out)
	if err != nil {
		// The action was refused by the application (a run that is not there,
		// a stage that cannot be retried). The button was still valid, so this
		// is a conflict about the run rather than a refusal of the callback.
		out.Answer = s.notify.Answer(cb, err)
		writeError(w, &apiError{status: http.StatusConflict, code: codeConflict, err: err})
		return
	}
	out.Answer = s.notify.Answer(cb, nil)
	writeJSON(w, http.StatusOK, out)
}

// performCallback carries out what the button asked for and reports whether an
// answer is worth returning.
//
// The action goes through the same Service the REST routes use, so a button
// cannot reach a capability the API does not offer: there is no second path
// into the pipeline here.
func (s *server) performCallback(r *http.Request, cb notify.Callback, out NotifyCallbackResponse) (NotifyCallbackResponse, error) {
	out.Performed = true
	switch cb.Action {
	case notify.ActionOpenRun:
		detail, err := s.svc.RunDetail(r.Context(), cb.RunID)
		if err != nil {
			return out, err
		}
		resp := runDetailResponse(detail)
		out.Run = &resp
		return out, nil
	case notify.ActionReview:
		v, err := s.svc.Review(cb.RunID)
		if err != nil {
			return out, err
		}
		resp := reviewResponse(cb.RunID, v)
		out.Review = &resp
		return out, nil
	case notify.ActionArtifact:
		// The article is confirmed rather than quoted back: the route's job is
		// to say the button did what it said, and the bytes are already
		// available from the artifact route the button maps to.
		art, err := s.svc.RunArtifact(cb.RunID, "article")
		if err != nil {
			return out, err
		}
		out.ArtifactBytes = art.Size
		return out, nil
	case notify.ActionCancel:
		// Cancel signals the in-flight run. It is not an error when nothing is
		// in flight: the button was honest about what it does and the run's
		// state is unchanged, which the answer says.
		s.svc.Cancel()
		return out, nil
	case notify.ActionRetry:
		if err := s.svc.RetryStage(r.Context(), cb.RunID, cb.Stage); err != nil {
			return out, err
		}
		return out, nil
	default:
		out.Performed = false
		return out, fmt.Errorf("unknown action %q", cb.Action)
	}
}

// MountCallback registers the review surface's callback route on mux.
//
// It is a separate mount rather than another argument to the existing ones:
// the route belongs to the review surface, and a newsroom that never configured
// one should not have to pass a nil through four layers to say so.
func MountCallback(mux *http.ServeMux, svc Service, cb CallbackResponder) {
	s := &server{svc: svc, notify: cb}
	mux.HandleFunc("POST "+APIVersion+"/notify/callback", s.write(s.handleNotifyCallback))
}
