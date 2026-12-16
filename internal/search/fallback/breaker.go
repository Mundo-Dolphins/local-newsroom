package fallback

import (
	"sync"
	"time"
)

// Defaults for the circuit breaker. They are deliberately small: the breaker
// exists to stop one run from hammering a backend that is already down, not
// to run a long-lived health-monitoring system.
const (
	// DefaultThreshold is the number of consecutive availability failures
	// that opens a backend's circuit.
	DefaultThreshold = 2
	// DefaultCoolDown is how long an open circuit stays open before one call
	// is let through as a probe.
	DefaultCoolDown = 30 * time.Second
)

// circuitState is one backend's position in the breaker's cycle.
type circuitState int

const (
	// circuitClosed passes every call through and watches for failures.
	circuitClosed circuitState = iota
	// circuitOpen rejects calls until the cool-down has elapsed.
	circuitOpen
	// circuitHalfOpen lets a single probe through to see whether the backend
	// came back.
	circuitHalfOpen
)

// String names the state. The names are stable because they appear in
// diagnostics.
func (s circuitState) String() string {
	switch s {
	case circuitOpen:
		return "open"
	case circuitHalfOpen:
		return "half-open"
	default:
		return "closed"
	}
}

// breaker tracks consecutive availability failures for one backend and
// decides, without calling it, whether a call is worth making.
//
// A run issues several searches in a row. Without a breaker, a backend that
// is down is re-tried — and times out — for every single query, which turns a
// slow fallback into a slow run. After a couple of failures the circuit opens
// and the backend is skipped outright; once the cool-down has passed, one call
// is let through as a probe so a recovered backend rejoins the chain without
// anybody having to restart the run.
type breaker struct {
	mu        sync.Mutex
	state     circuitState
	failures  int
	openedAt  time.Time
	probing   bool
	threshold int
	coolDown  time.Duration
}

// newBreaker builds a breaker. Non-positive threshold or cool-down fall back
// to the defaults, so a zero-valued configuration cannot disable the breaker
// by accident.
func newBreaker(threshold int, coolDown time.Duration) *breaker {
	if threshold < 1 {
		threshold = DefaultThreshold
	}
	if coolDown <= 0 {
		coolDown = DefaultCoolDown
	}
	return &breaker{threshold: threshold, coolDown: coolDown}
}

// allow reports whether a call may be made now, marking the slot as taken
// when it lets one through.
//
// A half-open circuit admits exactly one probe: concurrent callers are turned
// away rather than all stampeding a backend that may still be down.
func (b *breaker) allow(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.state == circuitOpen && !now.Before(b.openedAt.Add(b.coolDown)) {
		b.state = circuitHalfOpen
		b.probing = false
	}
	if b.state == circuitOpen {
		return false
	}
	if b.state == circuitHalfOpen {
		if b.probing {
			return false
		}
		b.probing = true
	}
	return true
}

// record reports the outcome of one call the breaker let through.
//
// Only availability failures move the circuit. A request-level rejection says
// nothing about whether the backend is up — it answered, and answered about
// the request — so opening the circuit on one would take a healthy backend out
// of the chain because of a bad query.
func (b *breaker) record(succeeded, unavailable bool, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if succeeded {
		b.reset()
		return
	}
	if !unavailable {
		// The backend is up; it just disagreed with the request. The probe is
		// over and the circuit stays wherever it was.
		if b.state == circuitHalfOpen {
			b.probing = false
		}
		return
	}

	if b.state == circuitHalfOpen {
		// The probe failed: the backend has not recovered, so the circuit goes
		// straight back open for another cool-down.
		b.open(now)
		return
	}
	b.failures++
	if b.failures >= b.threshold {
		b.open(now)
	}
}

// open trips the circuit. Called with the lock held.
func (b *breaker) open(now time.Time) {
	b.state = circuitOpen
	b.openedAt = now
	b.failures = 0
	b.probing = false
}

// reset closes the circuit. Called with the lock held.
func (b *breaker) reset() {
	b.state = circuitClosed
	b.failures = 0
	b.openedAt = time.Time{}
	b.probing = false
}

// snapshot reports the current state, for diagnostics.
func (b *breaker) snapshot() circuitState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

// describe reports the state and the effective configuration, so a diagnostics
// command can show why a backend is being skipped and under what settings.
// Non-positive inputs are normalised to the defaults here, which is what makes
// the reported values the ones actually in force.
func (b *breaker) describe() (circuitState, int, time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state, b.threshold, b.coolDown
}
