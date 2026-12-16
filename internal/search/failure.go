package search

import (
	"context"
	"errors"
	"net"
)

// Failure classifies why a Search call produced no results, in the small
// vocabulary the rest of the newsroom needs.
//
// The distinction that matters is whether trying another backend could help.
// Only an availability failure can be answered by a different backend; a
// request the first backend rejects on its merits will be rejected by the
// next one too, and a caller that gave up is not waiting for an answer.
type Failure int

const (
	// FailureUnavailable means the request was fine but this backend could
	// not serve it: it is down, unreachable, overloaded, rate limiting, or it
	// answered with something unusable. Another backend plausibly can serve
	// the request.
	//
	// It is deliberately the zero value, and Classify returns it for errors
	// it does not recognise. That default is a judgement call, made
	// explicitly: a false fallback costs one extra request and is recorded in
	// the response and in the aggregated error, while a missed fallback
	// silently disables resilience during an outage whose error shape nobody
	// anticipated. Request-level failures are typed (ValidationError, and the
	// adapters' own classified errors), so they never reach the default.
	FailureUnavailable Failure = iota

	// FailureRequest means the request itself is wrong — an empty query, an
	// unsupported capability, a credential the backend refuses. Every backend
	// will reject it, so the chain must stop and report the real cause.
	FailureRequest

	// FailureAbandoned means the caller went away: the context was cancelled.
	// Starting another search would only burn the deadline that is already
	// gone.
	FailureAbandoned
)

// String names the failure class. The names are stable because they appear in
// diagnostics and run records.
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

// Unavailable is implemented by provider errors that know whether their
// failure is an availability problem.
//
// Keeping the answer on the error type — rather than in a switch over
// foreign error types inside the fallback wrapper — means each adapter
// classifies its own failures with the knowledge it already has, and the
// wrapper never has to import an adapter.
type Unavailable interface {
	// Unavailable reports whether the failure is an availability problem.
	// Returning false means the failure describes the request or the
	// deployment, and another backend is unlikely to do better.
	Unavailable() bool
}

// Classify reports which class of failure an error from Provider.Search
// describes.
//
// It never panics and never returns FailureAbandoned for a nil error; a nil
// error is classified as FailureUnavailable, which is unreachable in practice
// because callers only classify after an error occurred.
func Classify(err error) Failure {
	if err == nil {
		return FailureUnavailable
	}

	// The caller leaving is checked first: a cancelled context is wrapped by
	// every layer below, and starting the next backend would be pointless.
	if errors.Is(err, context.Canceled) {
		return FailureAbandoned
	}

	var validation *ValidationError
	if errors.As(err, &validation) {
		return FailureRequest
	}

	// An error that classifies itself wins over any structural guess.
	var reporter Unavailable
	if errors.As(err, &reporter) {
		if reporter.Unavailable() {
			return FailureUnavailable
		}
		return FailureRequest
	}

	// A deadline the caller did not set is the backend taking too long, which
	// is an availability problem; the caller's own deadline is caught above by
	// the cancellation check when it has already fired.
	if errors.Is(err, context.DeadlineExceeded) {
		return FailureUnavailable
	}

	// Connection refused, DNS failure, reset pipe, TLS handshake failure and
	// network timeouts are all availability problems. They arrive wrapped in
	// *url.Error by net/http; errors.As sees through the wrap.
	var netErr net.Error
	if errors.As(err, &netErr) {
		return FailureUnavailable
	}

	return FailureUnavailable
}
