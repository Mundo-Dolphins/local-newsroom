package search

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"testing"
)

// failureReporter is a test double for an error that classifies itself.
type failureReporter struct {
	available bool
}

func (f failureReporter) Error() string { return "reported failure" }
func (f failureReporter) Unavailable() bool {
	return f.available
}

func TestClassifyRequestFailures(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want Failure
	}{
		{"typed validation error", &ValidationError{Field: "query", Message: "empty"}, FailureRequest},
		{"wrapped validation error", fmt.Errorf("invalid request: %w", &ValidationError{Field: "query"}), FailureRequest},
		{"cancel", context.Canceled, FailureAbandoned},
		{"wrapped cancel", fmt.Errorf("request cancelled: %w", context.Canceled), FailureAbandoned},
		{"self-reported request failure", failureReporter{available: false}, FailureRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.err); got != tc.want {
				t.Errorf("Classify(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestClassifyAvailabilityFailures(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want Failure
	}{
		{"connection refused", &net.OpError{Op: "dial", Err: errors.New("connection refused")}, FailureUnavailable},
		{"dns failure", &net.DNSError{Err: "no such host", Name: "searxng.local"}, FailureUnavailable},
		{"network timeout", &timeoutError{}, FailureUnavailable},
		{"url error wrapping a network failure", &url.Error{Op: "Get", URL: "http://x", Err: errors.New("connection refused")}, FailureUnavailable},
		{"deadline exceeded", context.DeadlineExceeded, FailureUnavailable},
		{"self-reported availability failure", failureReporter{available: true}, FailureUnavailable},
		{"unrecognised error", errors.New("something new"), FailureUnavailable},
		{"nil", nil, FailureUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.err); got != tc.want {
				t.Errorf("Classify(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// timeoutError is a net.Error whose Timeout() is true, the shape net/http
// produces for a client timeout.
type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestFailureStringsAreStable(t *testing.T) {
	// The names appear in diagnostics and run records.
	for f, want := range map[Failure]string{
		FailureUnavailable: "unavailable",
		FailureRequest:     "request",
		FailureAbandoned:   "abandoned",
		Failure(99):        "unavailable",
	} {
		if got := f.String(); got != want {
			t.Errorf("Failure(%d).String() = %q, want %q", f, got, want)
		}
	}
}

func TestUnavailableIsTheZeroValue(t *testing.T) {
	// An unrecognised failure defaults to "this backend could not serve it",
	// so a forgotten case fails towards resilience rather than towards a
	// silently disabled fallback.
	var f Failure
	if f != FailureUnavailable {
		t.Errorf("zero Failure = %v, want unavailable", f)
	}
}

// statusError stands in for an adapter error that reports an HTTP status.
type statusError struct{ status int }

func (e *statusError) Error() string { return fmt.Sprintf("http %d", e.status) }
func (e *statusError) Unavailable() bool {
	return e.status >= 500 || e.status == http.StatusTooManyRequests
}

func TestUnavailableDecisionIsCarriedByTheErrorItself(t *testing.T) {
	// The classifier asks the error, it does not guess from the message. This
	// is what keeps the decision out of the wrapper.
	for _, tc := range []struct {
		status int
		want   Failure
	}{
		{http.StatusInternalServerError, FailureUnavailable},
		{http.StatusServiceUnavailable, FailureUnavailable},
		{http.StatusTooManyRequests, FailureUnavailable},
		{http.StatusBadRequest, FailureRequest},
		{http.StatusForbidden, FailureRequest},
		{http.StatusUnauthorized, FailureRequest},
	} {
		if got := Classify(&statusError{status: tc.status}); got != tc.want {
			t.Errorf("status %d classified as %v, want %v", tc.status, got, tc.want)
		}
	}
}
