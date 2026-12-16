// Package fallback runs several search backends as one ordered chain.
//
// # Why a chain
//
// A single search backend is a single point of failure for discovery: when it
// is down, blocked, or rate limiting, a run finds nothing and the operator
// reads it as "no sources about this topic". Configuring a second backend —
// typically scrapping-service first, because it already routes and caches, and
// a direct SearXNG behind it — turns that outage into a slower run instead of
// an empty one.
//
// # Rules
//
// The wrapper is deliberately narrow about when it moves on:
//
//   - the first backend that answers wins, and its results are returned
//     untouched. Results are never merged across backends: two engines
//     ranking the same topic differently would produce a list no engine
//     actually produced, and the provenance of each result would stop meaning
//     anything.
//   - a backend is skipped only for an availability failure (unreachable,
//     timed out, 5xx, rate limited). A request the first backend rejects on
//     its merits is reported as-is, because the next backend will reject it
//     too and hiding the cause would cost the operator the real message.
//   - a successful but empty result is a success. "No sources" is an answer,
//     not an outage, and treating it as one would make every quiet topic
//     trigger the whole chain.
//   - a cancelled context stops the chain immediately.
//
// Every response records which backend answered and which were tried, in
// Response.ProviderInfo, so a run's provenance says where its sources came
// from rather than leaving the operator to guess.
//
// # Circuit breaker
//
// A run issues several searches in a row. Re-trying a dead backend for each
// of them — and waiting for each timeout — makes the fallback slower than no
// fallback at all. Each backend therefore has a small circuit breaker: after
// a couple of consecutive availability failures it is skipped until a short
// cool-down has passed, then one call is let through as a probe so a recovered
// backend rejoins the chain without restarting the run.
package fallback

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// ProviderInfo keys the wrapper writes into Response.ProviderInfo.
//
// They are prefixed "search_" because the scrapping-service adapter already
// uses "provider", "providers_attempted" and "fallback_occurred" for its own
// upstream fallback; without the prefix an operator could not tell a
// newsroom-level fallback from a service-level one.
const (
	// InfoProvider names the backend that answered.
	InfoProvider = "search_provider"
	// InfoAttempted lists the backends that were called, in order.
	InfoAttempted = "search_providers_attempted"
	// InfoSkipped lists the backends the circuit breaker bypassed.
	InfoSkipped = "search_providers_skipped"
	// InfoFallback reports whether the answer came from a backend other than
	// the first one.
	InfoFallback = "search_fallback"
	// InfoFailures lists the backends that failed before the winner, as
	// "name: reason" pairs.
	InfoFailures = "search_provider_failures"
)

// Backend is one link in the chain: a configured name and the provider that
// serves it.
type Backend struct {
	// Name is the provider name from the configuration (search.ProviderName
	// values). It is what appears in diagnostics and the run record.
	Name string
	// Provider serves the search.
	Provider search.Provider
}

// Provider tries backends in order and returns the first answer.
//
// It implements search.Provider and is safe for concurrent use.
type Provider struct {
	backends []Backend
	breakers []*breaker
	// now is the clock the breakers read. It is a field so the cool-down is
	// testable without sleeping.
	now func() time.Time
}

// Option configures a Provider.
type Option func(*config)

// config collects the options applied by New.
type config struct {
	threshold int
	coolDown  time.Duration
	now       func() time.Time
}

// Threshold sets how many consecutive availability failures open a backend's
// circuit. Values below 1 use DefaultThreshold.
func Threshold(n int) Option {
	return func(c *config) { c.threshold = n }
}

// CoolDown sets how long an open circuit stays open. Non-positive values use
// DefaultCoolDown.
func CoolDown(d time.Duration) Option {
	return func(c *config) { c.coolDown = d }
}

// WithClock replaces the clock the breakers read. It exists for tests; a
// production chain uses the wall clock.
func WithClock(now func() time.Time) Option {
	return func(c *config) { c.now = now }
}

// New builds a chain over backends.
//
// The order of backends is the order they are tried. A chain of one behaves
// exactly like that backend, so callers that do not configure a fallback pay
// nothing but an extra layer of indirection.
func New(backends []Backend, opts ...Option) *Provider {
	cfg := config{threshold: DefaultThreshold, coolDown: DefaultCoolDown, now: time.Now}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.threshold < 1 {
		cfg.threshold = DefaultThreshold
	}
	if cfg.coolDown <= 0 {
		cfg.coolDown = DefaultCoolDown
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}

	links := make([]Backend, 0, len(backends))
	breakers := make([]*breaker, 0, len(backends))
	for _, b := range backends {
		if b.Provider == nil {
			continue
		}
		links = append(links, b)
		breakers = append(breakers, newBreaker(cfg.threshold, cfg.coolDown))
	}
	return &Provider{backends: links, breakers: breakers, now: cfg.now}
}

// Compile-time check that the chain is a drop-in search.Provider.
var _ search.Provider = (*Provider)(nil)

// Search implements search.Provider.Search.
//
// The chain stops at the first backend that answers, and at the first failure
// that another backend could not have avoided.
func (p *Provider) Search(ctx context.Context, req search.Request) (search.Response, error) {
	// A request the contract rejects is rejected by every backend. Checking
	// here also means the chain never records an attempt that cannot happen.
	if err := req.Validate(); err != nil {
		return search.Response{}, err
	}

	trail := trailState{}
	for i, backend := range p.backends {
		if err := ctx.Err(); err != nil {
			// The caller is gone. Stop rather than start a search that could
			// not be delivered anyway.
			return search.Response{}, err
		}

		if !p.breakers[i].allow(p.now()) {
			trail.skipped = append(trail.skipped, backend.Name)
			trail.failures = append(trail.failures, Failure{
				Backend: backend.Name,
				Err:     errCircuitOpen,
				Class:   classUnavailable,
			})
			continue
		}

		trail.attempted = append(trail.attempted, backend.Name)
		resp, err := backend.Provider.Search(ctx, req)
		if err == nil {
			p.breakers[i].record(true, false, p.now())
			return p.attribute(resp, backend.Name, trail), nil
		}

		failure := search.Classify(err)
		p.breakers[i].record(false, failure == search.FailureUnavailable, p.now())

		if failure != search.FailureUnavailable {
			// The request is wrong, or the caller left. Neither is something
			// another backend can fix, and reporting the last backend's error
			// would bury the real cause under "all providers failed".
			return search.Response{}, err
		}
		trail.failures = append(trail.failures, Failure{
			Backend: backend.Name,
			Err:     err,
			Class:   classUnavailable,
		})
	}

	return search.Response{}, &Aggregate{Failures: trail.failures}
}

// trailState records what happened across the chain as it is walked.
type trailState struct {
	attempted []string
	skipped   []string
	failures  []Failure
}

// attribute copies the answering backend's diagnostics and records the chain's
// own provenance alongside them.
//
// The adapter's ProviderInfo is preserved and extended, never replaced: a
// scrapping-service answer still reports its cache state and upstream
// engines, and the newsroom adds which of *its* backends served the call.
func (p *Provider) attribute(resp search.Response, winner string, trail trailState) search.Response {
	info := make(map[string]string, len(resp.ProviderInfo)+5)
	for k, v := range resp.ProviderInfo {
		info[k] = v
	}
	info[InfoProvider] = winner
	info[InfoAttempted] = strings.Join(trail.attempted, ", ")
	if len(trail.skipped) > 0 {
		info[InfoSkipped] = strings.Join(trail.skipped, ", ")
	}
	// The winner is a fallback when it is not the head of the chain — even if
	// the head was skipped by its breaker and never attempted.
	info[InfoFallback] = strconv.FormatBool(len(p.backends) > 0 && p.backends[0].Name != winner)
	if len(trail.failures) > 0 {
		parts := make([]string, 0, len(trail.failures))
		for _, f := range trail.failures {
			parts = append(parts, f.Backend+": "+f.Err.Error())
		}
		info[InfoFailures] = strings.Join(parts, "; ")
	}

	resp.ProviderInfo = info
	return resp
}

// CircuitState describes one backend's breaker, for diagnostics.
type CircuitState struct {
	// Backend is the configured provider name.
	Backend string
	// State is "closed", "open" or "half-open".
	State string
	// Threshold is the number of consecutive availability failures that
	// opens this backend's circuit.
	Threshold int
	// CoolDown is how long an open circuit stays open before one call is let
	// through as a probe.
	CoolDown time.Duration
}

// Circuits reports every backend's circuit state, in chain order.
//
// It exists so a diagnostics command can show an operator why the chain is
// skipping a backend without running a search.
func (p *Provider) Circuits() []CircuitState {
	states := make([]CircuitState, 0, len(p.backends))
	for i, backend := range p.backends {
		state, threshold, coolDown := p.breakers[i].describe()
		states = append(states, CircuitState{
			Backend:   backend.Name,
			State:     state.String(),
			Threshold: threshold,
			CoolDown:  coolDown,
		})
	}
	return states
}

// Backends returns the chain's provider names, in the order they are tried.
func (p *Provider) Backends() []string {
	names := make([]string, 0, len(p.backends))
	for _, b := range p.backends {
		names = append(names, b.Name)
	}
	return names
}
