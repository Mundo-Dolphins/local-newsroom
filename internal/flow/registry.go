package flow

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// DefaultTTL is how long a flow waits for a press before it expires.
//
// Fifteen minutes is long enough for an operator who put the phone down to come
// back to it and short enough that a half-answered question does not sit in a
// registry holding somebody's editorial choices. It is configurable
// (telegram.flow_timeout) because a newsroom that reviews on a phone while
// walking needs a longer one, and a newsroom that shares a group chat needs a
// shorter one.
const DefaultTTL = 15 * time.Minute

// DefaultMaxFlows bounds how many flows wait at once.
//
// A registry with no bound is a map anybody in a group can grow by pressing
// /start repeatedly, and every entry holds a chat id and an editorial choice.
// When the bound is reached the oldest flow is dropped and its operator is told
// so, which is a worse experience than a refusal but a bounded one.
const DefaultMaxFlows = 64

// idBytes is how much randomness an id carries.
//
// Six bytes is twelve characters of [0-9a-z], which is 12 bits of id per byte of
// the callback data: enough that two flows started in the same second do not
// collide and enough that a press cannot be guessed from the ids already on
// screen. The ids are hex because that alphabet is the one every other part of
// this package already uses on the wire.
const idBytes = 6

// Registry holds the flows that are waiting for a press.
//
// It is safe for concurrent use because the chat surface reads it from the poll
// loop and prunes it from a sweeper, and because a map that two goroutines
// touch is a race rather than a design.
type Registry struct {
	mu    sync.Mutex
	flows map[string]*Flow
	// order is the ids in the order they began, so the oldest can be dropped
	// when the bound is reached. A map has no order and "the oldest" is
	// otherwise undefined.
	order []string

	ttl time.Duration
	max int

	// now is the clock, replaceable so a test can move time instead of
	// sleeping through a timeout.
	now func() time.Time
}

// NewRegistry returns an empty registry whose flows wait DefaultTTL.
func NewRegistry() *Registry {
	return &Registry{
		flows: make(map[string]*Flow),
		ttl:   DefaultTTL,
		max:   DefaultMaxFlows,
		now:   time.Now,
	}
}

// WithTimeout sets how long a flow waits. Zero or less keeps the default, so a
// configuration that says "no timeout" cannot mean "never".
func (r *Registry) WithTimeout(ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	r.ttl = ttl
}

// WithMax sets how many flows wait at once. Zero or less keeps the default.
func (r *Registry) WithMax(max int) {
	if max <= 0 {
		return
	}
	r.max = max
}

// WithClock replaces the clock. A nil clock keeps the real one: an operator's
// config file cannot ask for a machine that lies about the time.
func (r *Registry) WithClock(now func() time.Time) {
	if now == nil {
		return
	}
	r.now = now
}

// TTL is how long a flow waits.
func (r *Registry) TTL() time.Duration { return r.ttl }

// Len is how many flows are waiting.
func (r *Registry) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.flows)
}

// Begin starts a flow for one chat and returns it with its first question
// already open.
//
// The first question is opened here rather than by the caller because the
// options for it come from the same place the later ones do: a caller that
// opened the first step by hand would be the only place in the code that knew
// what a profile menu looks like.
func (r *Registry) Begin(chatID, userID string, options Options) (*Flow, Menu, error) {
	id, err := newID()
	if err != nil {
		return nil, Menu{}, err
	}
	now := r.now()
	f := &Flow{
		ID:      id,
		ChatID:  chatID,
		UserID:  userID,
		step:    StepProfile,
		Created: now,
		Expires: now.Add(r.ttl),
	}
	answers, err := options.For(StepProfile, f)
	if err != nil {
		return nil, Menu{}, err
	}
	if err := f.Offer(answers); err != nil {
		return nil, Menu{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.evictLocked()
	r.flows[f.ID] = f
	r.order = append(r.order, f.ID)
	return f, f.Menu(), nil
}

// Get returns the flow an id names, or false when nothing waits under it.
//
// An expired flow is reported as missing and dropped, so a press that arrives a
// minute after the timeout is answered with "that flow is gone" rather than
// with a question about a decision the operator already stopped caring about.
func (r *Registry) Get(id string) (*Flow, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, ok := r.flows[id]
	if !ok {
		return nil, false
	}
	if r.expiredLocked(f) {
		r.forgetLocked(id)
		return nil, false
	}
	return f, true
}

// Take returns the flow an id names and removes it.
//
// A flow that has reached its last question is taken rather than read: a double
// tap on "Yes, start it" would otherwise start two runs, and the second press
// would find a flow that is still there to be confirmed.
func (r *Registry) Take(id string) (*Flow, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, ok := r.flows[id]
	if !ok {
		return nil, false
	}
	if r.expiredLocked(f) {
		r.forgetLocked(id)
		return nil, false
	}
	r.forgetLocked(id)
	return f, true
}

// Drop removes a flow and forgets it, whether or not it is still waiting.
func (r *Registry) Drop(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forgetLocked(id)
}

// Prune drops every flow whose time has run out and returns them, oldest first.
//
// The caller is handed the flows rather than their ids because it has to say
// something to the operator whose conversation went: an operator who walked away
// should be told the conversation was cancelled rather than left waiting for a
// keyboard that has been taken away, and saying so needs the chat the question
// was asked in.
func (r *Registry) Prune() []*Flow {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	var gone []*Flow
	for _, id := range r.order {
		f, ok := r.flows[id]
		if !ok {
			continue
		}
		if now.Before(f.Expires) {
			continue
		}
		gone = append(gone, f)
		r.forgetLocked(id)
	}
	return gone
}

// expiredLocked reports whether a flow's time has run out.
func (r *Registry) expiredLocked(f *Flow) bool { return !r.now().Before(f.Expires) }

// forgetLocked removes a flow, keeping the order list without a hole.
func (r *Registry) forgetLocked(id string) {
	delete(r.flows, id)
	for i, kept := range r.order {
		if kept == id {
			r.order = append(r.order[:i], r.order[i+1:]...)
			return
		}
	}
}

// evictLocked makes room for one more flow. An expired flow goes first, because
// losing a conversation nobody is answering costs nothing; when none has expired
// the oldest is dropped, which is the operator who pressed /start over and over.
func (r *Registry) evictLocked() {
	for len(r.flows) >= r.max && len(r.order) > 0 {
		now := r.now()
		victim := ""
		for _, id := range r.order {
			if f, ok := r.flows[id]; ok && !now.Before(f.Expires) {
				victim = id
				break
			}
		}
		if victim == "" {
			victim = r.order[0]
		}
		r.forgetLocked(victim)
	}
}

// newID mints an unguessable flow id.
func newID() (string, error) {
	buf := make([]byte, idBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("flow: minting a flow id: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
