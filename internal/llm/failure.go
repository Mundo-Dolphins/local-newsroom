package llm

import (
	"context"
	"errors"
)

// Failure classifies why a chat completion produced no answer, in the small
// vocabulary the rest of the newsroom needs.
//
// # Why a closed vocabulary
//
// The distinction that matters is whether trying another provider could help.
// Only an availability failure can be answered by a different endpoint; a
// request the first provider rejects on its merits will be rejected by the
// next one too, and a caller that gave up is not waiting for an answer from
// anyone.
//
// This mirrors the classification internal/search uses for search backends, so
// the two resilience mechanisms in the newsroom are reasoned about the same
// way.
type Failure int

const (
	// FailureUnavailable means the request was fine but this provider could
	// not serve it: the endpoint was unreachable, refused the connection, was
	// slow enough to trip the client timeout, answered 5xx, or rate limited
	// the caller. Another provider plausibly can serve the request.
	FailureUnavailable Failure = iota

	// FailureRequest means the request itself is wrong, or the provider
	// answered with something the client cannot use: a 4xx the API rejected,
	// a body that is not the shape we asked for, an empty completion. Every
	// provider will reject it too, or — worse — a different provider would
	// silently answer with a different model's voice, so the chain stops and
	// reports the real cause instead.
	FailureRequest

	// FailureAbandoned means the caller went away: the context was cancelled
	// or its deadline passed. Starting another completion would only burn the
	// deadline that is already gone.
	FailureAbandoned
)

// String names the failure class. The names are stable because they appear in
// run records and diagnostics.
func (f Failure) String() string {
	switch f {
	case FailureRequest:
		return "request"
	case FailureAbandoned:
		return "abandoned"
	default:
		return "unavailable"
	}
}

// Unavailable is implemented by errors that know whether their failure is an
// availability problem.
//
// Keeping the answer on the error type — rather than in a switch over foreign
// error types inside the rotation — means each client classifies its own
// failures with the knowledge it already has, and the rotation never has to
// import a concrete client.
type Unavailable interface {
	// Unavailable reports whether the failure is an availability problem.
	// Returning false means the failure describes the request or the answer,
	// and another provider is unlikely to do better.
	Unavailable() bool
}

// Unavailable reports whether this error is an availability problem.
//
// The rule is a deliberate allowlist rather than a denylist: a fallback is
// only taken for the failures the rotation is documented to recover from —
// no HTTP response at all, a rate limit, and a 5xx. Everything else,
// including a 200 whose body we cannot use, is reported to the operator.
//
// That strictness is a choice, not an oversight. Falling back on an unusable
// answer would swap the model that wrote the article without telling anyone,
// and a run whose text came out short would then be attributed to a provider
// that in fact answered perfectly well.
func (e Error) Unavailable() bool {
	switch {
	case e.Code == "RateLimited":
		return true
	case e.Status >= 500:
		return true
	case e.Status == 0:
		// No HTTP response ever arrived: the endpoint was unreachable,
		// refused the connection, or was slow enough to trip the client's
		// own timeout. A cancellation is reported under a different code and
		// is classified as abandoned before it gets here.
		return e.Code != "ContextCanceled"
	default:
		return false
	}
}

// Classify reports which class of failure an error from Client.Complete
// describes.
//
// It never panics. A nil error is classified as FailureUnavailable, which is
// unreachable in practice because callers classify only after an error
// occurred; the zero value matches the zero value of the type so an
// uninitialised Failure still reads as the conservative case.
func Classify(err error) Failure {
	if err == nil {
		return FailureUnavailable
	}

	// The caller leaving is checked first: a cancelled context is the one
	// answer that no other provider can change.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return FailureAbandoned
	}

	var e Error
	if errors.As(err, &e) {
		switch {
		case e.Code == "ContextCanceled":
			// The client only reports this code when the caller's own context
			// is done, so this is the caller leaving, not a slow provider.
			return FailureAbandoned
		case e.Status >= 400 && e.Status < 500:
			// The API answered and rejected the request. 429 is classified
			// above by Unavailable, so this is the 4xx that means "your
			// request is wrong".
			if e.Unavailable() {
				return FailureUnavailable
			}
			return FailureRequest
		case e.Status >= 500:
			return FailureUnavailable
		case e.Status == 0:
			// The request never produced a response.
			return FailureUnavailable
		}
		// A response arrived and was not an HTTP error. Whatever is wrong
		// with it, another provider is not going to fix our reading of it.
		return FailureRequest
	}

	// An error that is not ours — an empty completion, a bug in a caller —
	// describes the answer rather than the endpoint, so it does not fall back.
	return FailureRequest
}

// IsAvailabilityFailure reports whether another provider could plausibly serve
// the same request. The rotation calls this before deciding to move on; the
// `newsroom search check` style diagnostics call it to explain a failure.
func IsAvailabilityFailure(err error) bool {
	return Classify(err) == FailureUnavailable
}
