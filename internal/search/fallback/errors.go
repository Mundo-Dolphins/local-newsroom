package fallback

import (
	"errors"
	"fmt"
	"strings"
)

// Failure pairs one backend with the error it returned and the class the
// newsroom assigns to it.
type Failure struct {
	// Backend is the configured name of the backend that failed.
	Backend string
	// Err is the error the backend returned (or the reason it was skipped).
	Err error
	// Class is how the failure was classified.
	Class class
}

// class is the fallback wrapper's own view of a failure. It mirrors
// search.Failure but stays unexported so the public vocabulary lives in one
// place.
type class int

const (
	classUnavailable class = iota
	classRequest
	classAbandoned
)

// String names the class.
func (c class) String() string {
	switch c {
	case classRequest:
		return "request"
	case classAbandoned:
		return "abandoned"
	default:
		return "unavailable"
	}
}

// errCircuitOpen is the reason recorded for a backend the circuit breaker
// skipped. It is not a network failure: the backend was never called.
var errCircuitOpen = errors.New("circuit breaker open: backend recently unavailable")

// Aggregate reports that no backend in the chain could serve the request.
//
// It carries every backend's failure so the operator can see the whole chain
// at once — "search is down" is only actionable when it says which backends
// were tried and what each of them said. errors.Is and errors.As walk every
// wrapped failure, so a caller can still match on a specific cause.
type Aggregate struct {
	// Failures holds one entry per backend, in the order they were tried.
	Failures []Failure
}

// Error implements the error interface.
func (a *Aggregate) Error() string {
	if len(a.Failures) == 0 {
		return "no search provider answered"
	}
	parts := make([]string, 0, len(a.Failures))
	for _, f := range a.Failures {
		parts = append(parts, fmt.Sprintf("%s (%s): %v", f.Backend, f.Class, f.Err))
	}
	return fmt.Sprintf("all %d search providers failed: %s", len(a.Failures), strings.Join(parts, "; "))
}

// Unwrap exposes every failure so errors.Is and errors.As see through the
// aggregate.
func (a *Aggregate) Unwrap() []error {
	if len(a.Failures) == 0 {
		return nil
	}
	errs := make([]error, 0, len(a.Failures))
	for _, f := range a.Failures {
		if f.Err != nil {
			errs = append(errs, f.Err)
		}
	}
	return errs
}

// AttemptedProviders reports the backends the chain tried, in order. It
// satisfies search.AttemptedReader, so a run that could not search at all
// still records which providers it walked — exactly the case an audit needs.
func (a *Aggregate) AttemptedProviders() []string {
	if a == nil || len(a.Failures) == 0 {
		return nil
	}
	out := make([]string, 0, len(a.Failures))
	for _, f := range a.Failures {
		if f.Backend != "" {
			out = append(out, f.Backend)
		}
	}
	return out
}

// IsAggregate reports whether err is (or wraps) an Aggregate.
func IsAggregate(err error) bool {
	var agg *Aggregate
	return errors.As(err, &agg)
}

// Causes returns the failures behind an aggregate error, or nil when err is
// not an aggregate.
func Causes(err error) []Failure {
	var agg *Aggregate
	if errors.As(err, &agg) {
		return agg.Failures
	}
	return nil
}
