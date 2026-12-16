package fallback

import (
	"sync"
	"testing"
	"time"
)

// base is a fixed instant the breaker tests measure cool-downs from.
var base = time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)

func TestBreakerDefaultsAreApplied(t *testing.T) {
	// A zero-valued configuration must not disable the breaker by accident:
	// threshold 0 would open on the first failure and a zero cool-down would
	// make the circuit pointless.
	b := newBreaker(0, 0)
	if b.threshold != DefaultThreshold {
		t.Errorf("threshold = %d, want the default %d", b.threshold, DefaultThreshold)
	}
	if b.coolDown != DefaultCoolDown {
		t.Errorf("cool-down = %v, want the default %v", b.coolDown, DefaultCoolDown)
	}
}

func TestBreakerStartsClosedAndAllowsCalls(t *testing.T) {
	b := newBreaker(2, time.Minute)
	if b.snapshot() != circuitClosed {
		t.Errorf("state = %v, want closed", b.snapshot())
	}
	if !b.allow(base) {
		t.Error("a closed breaker must allow calls")
	}
}

func TestBreakerOpensAtTheThreshold(t *testing.T) {
	b := newBreaker(3, time.Minute)

	for i := range 2 {
		b.record(false, true, base.Add(time.Duration(i)*time.Second))
		if b.snapshot() != circuitClosed {
			t.Fatalf("opened after %d failures, want the threshold of 3", i+1)
		}
		if !b.allow(base) {
			t.Fatalf("breaker closed after %d failures", i+1)
		}
	}
	b.record(false, true, base.Add(2*time.Second))
	if b.snapshot() != circuitOpen {
		t.Errorf("state = %v after the third failure, want open", b.snapshot())
	}
	if b.allow(base) {
		t.Error("an open breaker must reject calls")
	}
}

func TestBreakerIgnoresRequestLevelFailures(t *testing.T) {
	b := newBreaker(1, time.Minute)
	for range 5 {
		b.record(false, false, base)
	}
	if b.snapshot() != circuitClosed {
		t.Errorf("state = %v after request-level failures, want closed", b.snapshot())
	}
}

func TestBreakerSuccessResetsTheStreak(t *testing.T) {
	b := newBreaker(2, time.Minute)

	b.record(false, true, base)
	if b.snapshot() != circuitClosed {
		t.Fatal("setup: one failure must not open a threshold-of-2 breaker")
	}
	b.record(true, false, base)
	// The streak is cleared, so a single later failure no longer opens it.
	b.record(false, true, base.Add(time.Second))
	if b.snapshot() != circuitClosed {
		t.Error("a success did not reset the failure streak")
	}
	b.record(false, true, base.Add(2*time.Second))
	if b.snapshot() != circuitOpen {
		t.Error("two consecutive failures after a success must open the breaker")
	}
}

func TestBreakerCoolDownGatesTheProbe(t *testing.T) {
	b := newBreaker(1, 30*time.Second)
	b.record(false, true, base)

	if b.allow(base.Add(29 * time.Second)) {
		t.Error("the breaker admitted a call inside the cool-down")
	}
	if !b.allow(base.Add(30 * time.Second)) {
		t.Error("the breaker did not admit a probe exactly at the cool-down boundary")
	}
}

func TestBreakerHalfOpenAdmitsOneProbeOnly(t *testing.T) {
	b := newBreaker(1, 30*time.Second)
	b.record(false, true, base)

	probe := base.Add(31 * time.Second)
	if !b.allow(probe) {
		t.Fatal("the first caller after the cool-down must be let through")
	}
	for range 3 {
		if b.allow(probe) {
			t.Error("a half-open breaker admitted more than one probe")
		}
	}
}

func TestBreakerReopensImmediatelyAfterAFailedProbe(t *testing.T) {
	b := newBreaker(1, 30*time.Second)
	b.record(false, true, base)

	probe := base.Add(31 * time.Second)
	b.allow(probe)
	b.record(false, true, probe)

	if b.snapshot() != circuitOpen {
		t.Fatalf("state = %v after a failed probe, want open", b.snapshot())
	}
	// The fresh cool-down applies: the breaker does not go half-open again on
	// the very next call.
	if b.allow(probe.Add(time.Second)) {
		t.Error("the breaker re-probed inside the fresh cool-down")
	}
	if !b.allow(probe.Add(31 * time.Second)) {
		t.Error("the breaker never probed again after the fresh cool-down")
	}
}

func TestBreakerRequestFailureDuringAProbeKeepsTheCircuitHalfOpen(t *testing.T) {
	// The backend answered — it disagreed with the request, but it is up. The
	// probe is over and the circuit must not be re-opened on that basis.
	b := newBreaker(1, 30*time.Second)
	b.record(false, true, base)

	probe := base.Add(31 * time.Second)
	b.allow(probe)
	b.record(false, false, probe)

	if b.snapshot() != circuitHalfOpen {
		t.Errorf("state = %v, want half-open: the backend answered", b.snapshot())
	}
	// A later success closes it.
	b.allow(probe)
	b.record(true, false, probe)
	if b.snapshot() != circuitClosed {
		t.Errorf("state = %v after a success, want closed", b.snapshot())
	}
}

func TestBreakerIsSafeUnderConcurrentUse(t *testing.T) {
	b := newBreaker(2, time.Millisecond)
	now := base

	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if b.allow(now) {
				b.record(i%2 == 0, true, now)
			}
			_ = b.snapshot()
		}()
	}
	wg.Wait()
}
