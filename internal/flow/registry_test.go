package flow

import (
	"errors"
	"sync"
	"testing"
	"time"
)

// clock returns a clock a test can move, so a timeout is tested by moving time
// rather than by sleeping through it.
func clock() (func() time.Time, func(time.Duration)) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) { now = now.Add(d) }
	return func() time.Time { return now }, advance
}

// registryOptions is the newsroom the registry tests drive with: one profile,
// because nothing here is about the shape of a menu.
func registryOptions() Options {
	return &fakeOptions{answers: map[Step]Answers{
		StepProfile: {Options: []Option{{Label: "mundodolphins", Value: "mundodolphins"}}},
	}}
}

func TestRegistryBeginOpensTheFirstQuestion(t *testing.T) {
	r := NewRegistry()
	now, _ := clock()
	r.WithClock(now)

	f, menu, err := r.Begin("100", "7", registryOptions())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if r.Len() != 1 {
		t.Fatalf("the registry holds %d flows, want 1", r.Len())
	}
	if f.ChatID != "100" || f.UserID != "7" {
		t.Errorf("the flow belongs to chat %q user %q, want 100 and 7", f.ChatID, f.UserID)
	}
	if f.Step() != StepProfile {
		t.Errorf("step = %s, want %s", f.Step(), StepProfile)
	}
	if menu.Step != StepProfile || len(menu.Choices) == 0 {
		t.Errorf("the first question is %+v", menu)
	}
	if !f.Expires.After(f.Created) {
		t.Errorf("a flow expires at %s, which is not after it began at %s", f.Expires, f.Created)
	}
	if want := DefaultTTL; f.Expires.Sub(f.Created) != want {
		t.Errorf("a flow waits %s, want %s", f.Expires.Sub(f.Created), want)
	}
	// Two flows never share an id, which is the whole reason the id is random
	// rather than a counter.
	other, _, err := r.Begin("100", "7", registryOptions())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if other.ID == f.ID {
		t.Errorf("two flows share the id %q", f.ID)
	}
}

func TestRegistryBeginRefusesANewroomThatCannotAnswer(t *testing.T) {
	r := NewRegistry()
	options := registryOptions()
	options.(*fakeOptions).err = errors.New("no profiles are configured")
	if _, _, err := r.Begin("100", "7", options); err == nil {
		t.Fatal("Begin accepted a newsroom that could not answer the first question")
	}
	if r.Len() != 0 {
		t.Errorf("the registry holds %d flows after a refusal, want 0", r.Len())
	}
}

func TestRegistryGetDropsAFlowWhoseTimeRanOut(t *testing.T) {
	r := NewRegistry()
	now, advance := clock()
	r.WithClock(now)
	f, _, err := r.Begin("100", "7", registryOptions())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	got, ok := r.Get(f.ID)
	if !ok || got != f {
		t.Fatalf("Get returned %v, %v; want the flow", got, ok)
	}

	// A press a second before the timeout still finds the flow.
	advance(DefaultTTL - time.Second)
	if _, ok := r.Get(f.ID); !ok {
		t.Error("a press just inside the timeout was refused")
	}
	// One second later the flow is gone, and gone for good.
	advance(2 * time.Second)
	if _, ok := r.Get(f.ID); ok {
		t.Error("Get returned a flow whose time had run out")
	}
	if r.Len() != 0 {
		t.Errorf("the registry holds %d flows after the timeout, want 0", r.Len())
	}
}

func TestRegistryTakeRemovesTheFlow(t *testing.T) {
	r := NewRegistry()
	now, _ := clock()
	r.WithClock(now)
	f, _, err := r.Begin("100", "7", registryOptions())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	got, ok := r.Take(f.ID)
	if !ok || got != f {
		t.Fatalf("Take returned %v, %v; want the flow", got, ok)
	}
	if r.Len() != 0 {
		t.Errorf("the registry holds %d flows after Take, want 0", r.Len())
	}
	// The reason Take exists: a second press on "yes, start it" must not find
	// a flow that can be confirmed a second time.
	if _, ok := r.Take(f.ID); ok {
		t.Error("the flow could be taken twice")
	}
	if _, ok := r.Get("000000000000"); ok {
		t.Error("Get found a flow under an id nobody minted")
	}
}

func TestRegistryPruneReportsWhatItDropped(t *testing.T) {
	r := NewRegistry()
	now, advance := clock()
	r.WithClock(now)
	r.WithTimeout(time.Minute)

	// Two flows with different waits, so "which one went" has one answer.
	fast, _, err := r.Begin("100", "7", registryOptions())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	r.WithTimeout(time.Hour)
	slow, _, err := r.Begin("200", "8", registryOptions())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if got := r.Prune(); len(got) != 0 {
		t.Fatalf("Prune dropped %d flows before any of them expired", len(got))
	}

	advance(2 * time.Minute)
	gone := r.Prune()
	if len(gone) != 1 || gone[0].ID != fast.ID {
		t.Fatalf("Prune dropped %v, want only %q", gone, fast.ID)
	}
	if _, ok := r.Get(slow.ID); !ok {
		t.Error("Prune dropped a flow that had not expired")
	}
	if r.Len() != 1 {
		t.Errorf("the registry holds %d flows, want 1", r.Len())
	}
}

func TestRegistryDropsTheOldestWhenItIsFull(t *testing.T) {
	r := NewRegistry()
	now, _ := clock()
	r.WithClock(now)
	r.WithMax(3)

	var ids []string
	for i := 0; i < 3; i++ {
		f, _, err := r.Begin("100", "7", registryOptions())
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		ids = append(ids, f.ID)
	}
	if _, _, err := r.Begin("100", "7", registryOptions()); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if r.Len() != 3 {
		t.Fatalf("the registry holds %d flows, want the bound of 3", r.Len())
	}
	if _, ok := r.Get(ids[0]); ok {
		t.Error("the oldest flow survived a registry that was full")
	}
	if _, ok := r.Get(ids[2]); !ok {
		t.Error("the newest flow was the one dropped")
	}
}

func TestRegistryPrefersToDropAFlowThatAlreadyExpired(t *testing.T) {
	r := NewRegistry()
	now, advance := clock()
	r.WithClock(now)
	r.WithTimeout(time.Minute)
	r.WithMax(2)

	stale, _, err := r.Begin("100", "7", registryOptions())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	advance(2 * time.Minute)
	fresh, _, err := r.Begin("100", "7", registryOptions())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	// The registry is full and both flows are candidates: the one nobody is
	// answering goes first.
	if _, _, err := r.Begin("100", "7", registryOptions()); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if r.Len() != 2 {
		t.Fatalf("the registry holds %d flows, want the bound of 2", r.Len())
	}
	if _, ok := r.Get(stale.ID); ok {
		t.Error("an expired flow was kept while a live one was dropped")
	}
	if _, ok := r.Get(fresh.ID); !ok {
		t.Error("the live flow was dropped")
	}
}

func TestRegistryBoundsFallBackToTheDefaults(t *testing.T) {
	r := NewRegistry()
	r.WithTimeout(0)
	if r.TTL() != DefaultTTL {
		t.Errorf("TTL = %s, want the default %s", r.TTL(), DefaultTTL)
	}
	r.WithTimeout(-time.Second)
	if r.TTL() != DefaultTTL {
		t.Errorf("TTL = %s after a negative timeout, want the default %s", r.TTL(), DefaultTTL)
	}
	r.WithMax(0)
	r.WithMax(-1)
	if r.max != DefaultMaxFlows {
		t.Errorf("max = %d, want the default %d", r.max, DefaultMaxFlows)
	}
	// A nil clock is refused rather than installed: the registry would then
	// panic on the first press. The comparison goes through a clock the test
	// owns, because two calls of time.Now never agree.
	installed := NewRegistry()
	stamp, _ := clock()
	installed.WithClock(stamp)
	installed.WithClock(nil)
	if !stamp().Equal(installed.now()) {
		t.Error("WithClock(nil) replaced the clock")
	}
}

func TestRegistryIsSafeForConcurrentUse(t *testing.T) {
	r := NewRegistry()
	now, _ := clock()
	r.WithClock(now)
	r.WithMax(64)

	const workers = 8
	const each = 25
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				f, _, err := r.Begin("100", "7", registryOptions())
				if err != nil {
					t.Errorf("Begin: %v", err)
					return
				}
				r.Get(f.ID)
				r.Prune()
				r.Drop(f.ID)
			}
		}()
	}
	wg.Wait()
	if r.Len() > DefaultMaxFlows {
		t.Errorf("the registry holds %d flows, over the bound", r.Len())
	}
}

func TestNewIDIsUnguessableAndWellFormed(t *testing.T) {
	seen := make(map[string]bool, 500)
	for i := 0; i < 500; i++ {
		id, err := newID()
		if err != nil {
			t.Fatalf("newID: %v", err)
		}
		if len(id) != idBytes*2 {
			t.Fatalf("id %q is %d characters, want %d", id, len(id), idBytes*2)
		}
		if _, err := Parse(Prefix + ":" + id + ":o0"); err != nil {
			// A minted id must survive the round trip through the codec, or the
			// buttons would be refused by the parser that is meant to accept
			// them.
			t.Fatalf("the id this package minted does not parse: %q: %v", id, err)
		}
		if seen[id] {
			t.Fatalf("newID minted %q twice", id)
		}
		seen[id] = true
	}
}

// TestRegistryTakeDropsAnExpiredFlow covers the path where the press arrives
// after the timeout but the sweeper has not run yet.
func TestRegistryTakeDropsAnExpiredFlow(t *testing.T) {
	r := NewRegistry()
	now, advance := clock()
	r.WithClock(now)
	r.WithTimeout(time.Minute)
	f, _, err := r.Begin("100", "7", registryOptions())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	advance(2 * time.Minute)
	if got, ok := r.Take(f.ID); ok {
		t.Errorf("Take returned the flow %v after its time ran out", got)
	}
	if r.Len() != 0 {
		t.Errorf("the registry holds %d flows, want 0", r.Len())
	}
}

// TestRegistryBeginRefusesAQuestionWithNoButtons covers the newsroom whose
// first question has nothing to answer it with: no flow is left behind.
func TestRegistryBeginRefusesAQuestionWithNoButtons(t *testing.T) {
	r := NewRegistry()
	options := &fakeOptions{answers: map[Step]Answers{StepProfile: {}}}
	if _, _, err := r.Begin("100", "7", options); !errors.Is(err, ErrNoOptions) {
		t.Fatalf("Begin error = %v, want %v", err, ErrNoOptions)
	}
	if r.Len() != 0 {
		t.Errorf("the registry holds %d flows, want 0", r.Len())
	}
}
