package llm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Provider is one LLM endpoint in the rotation.
//
// The fields mirror what a single-endpoint configuration already carried, so
// adding endpoints to the list is the only change an operator has to make.
type Provider struct {
	// Name identifies the endpoint in logs, the run manifest and the parked
	// list. It must be unique within the rotation: it is the key the park is
	// recorded under, so two providers sharing a name would park each other.
	Name string

	// BaseURL is the OpenAI-compatible endpoint, e.g. "http://mac-studio:8000/v1".
	BaseURL string

	// Model is the model this endpoint serves.
	Model string

	// APIKey is the resolved credential. It is sent as a bearer token and is
	// never written to a log, a manifest or an error message.
	APIKey string

	// Timeout bounds a single request to this endpoint.
	Timeout time.Duration

	// Quota429MeansExhausted says a 429 from this endpoint means "the daily
	// quota is spent" rather than "slow down". OpenRouter's daily credit limit
	// answers 429 and will not recover for hours; a burst limit answers 429
	// and recovers in seconds. Parking for the same short interval in the two
	// cases either hammers a spent quota or gives up on a burst far too
	// early, so the difference has to be declared per endpoint.
	Quota429MeansExhausted bool
}

// RotationConfig configures a RotatingClient.
type RotationConfig struct {
	// Providers is the ordered list to try. The first entry is the preferred
	// endpoint; later entries exist to be used when the earlier ones cannot
	// answer. At least one provider is required.
	Providers []Provider

	// Park is how long an endpoint is skipped after it fails. Zero means the
	// default park. A negative value is rejected.
	Park time.Duration

	// ParkAfter is how many consecutive availability failures park an
	// endpoint. One failure should not remove an endpoint from the rotation —
	// a single dropped connection is normal — so the default is more than one.
	// A value below one is treated as one.
	ParkAfter int

	// DayPark is how long a provider that declared Quota429MeansExhausted is
	// skipped after a 429. Zero means the rest of the current UTC day.
	DayPark time.Duration

	// Clock supplies the current time. It is a field so tests can move time
	// forward without waiting for a real park to expire.
	Clock func() time.Time

	// Logf receives one line per answer and per failure. Nil means nothing is
	// logged. The rotation logs the accepted answer because that is the only
	// record of which model wrote the text: without it, a run whose article
	// came out short cannot be traced to the endpoint that produced it.
	Logf func(format string, args ...any)
}

// DefaultPark is how long an endpoint is skipped after repeated failures when
// the configuration does not say. Thirty minutes is long enough that a
// multi-stage run does not keep hammering an endpoint that is restarting, and
// short enough that a genuine outage resolves inside the day.
const DefaultPark = 30 * time.Minute

// DefaultParkAfter is the number of consecutive availability failures that
// parks an endpoint when the configuration does not say.
//
// Two rather than one: a single failed connection is ordinary, and removing an
// endpoint from the rotation on the first sign of trouble would make the
// rotation itself the least reliable part of a run.
const DefaultParkAfter = 2

// AnswerRecorder is implemented by a client that records which endpoint
// answered its completions.
//
// It is the read side of the run manifest's model provenance: the orchestrator
// asks the model layer what happened once the run is over, rather than the
// stages threading that fact back up through every result type. A single
// endpoint client does not implement it, because there is nothing to report —
// the manifest's model section already says where the text came from.
type AnswerRecorder interface {
	// Answer returns the most recent answer recorded by this client.
	Answer() (Answer, bool)
}

// Answer records which endpoint served a completion. It is the LLM counterpart
// of the search provenance recorded for a run's sources.
type Answer struct {
	// Provider is the name of the endpoint that answered.
	Provider string

	// Model is the model that answered.
	Model string

	// Duration is how long the answering request took.
	Duration time.Duration

	// Attempts is the order the endpoints were tried, including the skipped
	// and failed ones. It is what tells an operator reading a run whether the
	// answer came from the preferred endpoint or from the last resort.
	Attempts []Attempt
}

// Attempt is one endpoint tried during a completion, in order.
type Attempt struct {
	// Provider is the endpoint's name.
	Provider string

	// Skipped is why the endpoint was not called: it was parked. Empty when
	// the endpoint was called.
	Skipped string

	// Err describes the failure, empty when the endpoint answered.
	Err error

	// Duration is how long the call took.
	Duration time.Duration
}

// AllProvidersFailed is returned when no endpoint produced an answer.
//
// It wraps the individual failures so the operator can see what each endpoint
// said; the run record needs one aggregated error rather than four, because
// the run had one failure and reporting four would suggest four problems.
var ErrAllProvidersFailed = errors.New("all LLM providers failed")

// ErrNoProviders is returned when the rotation was built with no endpoints.
var ErrNoProviders = errors.New("LLM rotation has no providers")

// RotatingClient tries an ordered list of OpenAI-compatible endpoints and
// returns the first answer it gets.
//
// # Why a rotation
//
// With one endpoint, a machine that is rebooting, a cloud provider that is
// rate limiting, or a daily quota that is spent stops the run entirely. The
// stages downstream have no way to tell "the model is unavailable" from "the
// model wrote nonsense", and no way to recover. Putting the ordering here
// means the writer, the verifier, the final checker and the researcher keep
// talking to a single Client and never learn that resilience exists.
//
// # When it falls back
//
// Only on availability failures: no response at all, a client timeout, a 5xx,
// and a 429. Classify decides, and the decision is a closed allowlist rather
// than a catch-all. In particular a 4xx does not fall back: the request is
// wrong, every endpoint will reject it, and quietly answering with a different
// model would hide the mistake behind text that looks fine.
//
// # Parking
//
// An endpoint that fails repeatedly is skipped for a while instead of being
// retried on every request. The park lives in this process only: two newsroom
// processes each learn their own lesson, which is the right trade for state
// that is this disposable. Parks expire, and an endpoint that comes back is
// used again.
type RotatingClient struct {
	providers []Provider
	park      time.Duration
	parkAfter int
	dayPark   time.Duration
	clock     func() time.Time
	logf      func(format string, args ...any)

	mu          sync.Mutex
	parkedUntil map[string]time.Time
	failures    map[string]int
	answers     []Answer
}

// compile-time proof that the rotation is a Client like any other, and that
// the run manifest can ask it what answered.
var (
	_ Client         = (*RotatingClient)(nil)
	_ AnswerRecorder = (*RotatingClient)(nil)
)

// NewRotatingClient builds a rotation over the ordered provider list.
//
// It fails when the list is empty or when two providers share a name. Both are
// configuration mistakes that would otherwise surface as confusing behaviour:
// an empty list fails on the first completion, and a shared name makes two
// endpoints park each other.
func NewRotatingClient(cfg RotationConfig) (*RotatingClient, error) {
	if len(cfg.Providers) == 0 {
		return nil, fmt.Errorf("%w: configure at least one entry under llm.providers", ErrNoProviders)
	}

	seen := make(map[string]bool, len(cfg.Providers))
	for i, p := range cfg.Providers {
		if p.Name == "" {
			return nil, fmt.Errorf("LLM rotation provider at index %d has no name; every provider needs a unique name", i)
		}
		if seen[p.Name] {
			return nil, fmt.Errorf("duplicate LLM provider name %q: names identify a provider in the run manifest and in the parked list, so they must be unique", p.Name)
		}
		seen[p.Name] = true
		if p.BaseURL == "" {
			return nil, fmt.Errorf("LLM provider %q has no base_url", p.Name)
		}
	}

	r := &RotatingClient{
		providers:   make([]Provider, len(cfg.Providers)),
		park:        cfg.Park,
		parkAfter:   cfg.ParkAfter,
		clock:       cfg.Clock,
		logf:        cfg.Logf,
		parkedUntil: make(map[string]time.Time, len(cfg.Providers)),
		failures:    make(map[string]int, len(cfg.Providers)),
	}
	copy(r.providers, cfg.Providers)

	if r.park <= 0 {
		r.park = DefaultPark
	}
	if r.parkAfter < 1 {
		r.parkAfter = DefaultParkAfter
	}
	if r.dayPark <= 0 {
		r.dayPark = 0 // resolved per park, from the clock
	}
	if r.clock == nil {
		r.clock = time.Now
	}
	return r, nil
}

// Complete implements Client.
//
// It walks the ordered list, skipping parked endpoints, and returns the first
// answer. The caller's context is honoured throughout: a cancellation stops
// the walk immediately and is returned as-is rather than being buried behind
// an aggregate, because "you went away" is a different problem from "no
// endpoint could answer".
func (r *RotatingClient) Complete(ctx context.Context, req Request) (Response, error) {
	attempts := make([]Attempt, 0, len(r.providers))
	var reasons []string

	for _, p := range r.providers {
		if until, parked := r.parked(p.Name); parked {
			attempts = append(attempts, Attempt{
				Provider: p.Name,
				Skipped:  fmt.Sprintf("parked until %s", until.Format(time.RFC3339)),
			})
			reasons = append(reasons, fmt.Sprintf("%s: parked until %s", p.Name, until.Format("15:04:05")))
			continue
		}

		start := r.clock()
		client := NewClient(Config{
			BaseURL: p.BaseURL,
			Model:   p.Model,
			APIKey:  p.APIKey,
			Timeout: p.Timeout,
		})

		// The provider's model wins: the endpoint decides what it serves, and
		// a caller that asked for a model this endpoint does not have would
		// be answered with a 404 from every endpoint in the list.
		call := req
		if p.Model != "" {
			call.Model = p.Model
		}

		resp, err := client.Complete(ctx, call)
		elapsed := r.clock().Sub(start)

		if err == nil {
			// The answering attempt is part of the order, so it is recorded
			// like the failures rather than only the failures.
			attempts = append(attempts, Attempt{Provider: p.Name, Duration: elapsed})
			r.succeeded(p.Name)
			answer := Answer{Provider: p.Name, Model: p.Model, Duration: elapsed, Attempts: attempts}
			r.remember(answer)
			r.logAnswer(p, elapsed, len(attempts))
			return resp, nil
		}

		// A caller that left is not a provider failure. Returning the
		// context error unwrapped lets the pipeline tell the two apart.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Response{}, ctxErr
		}

		attempt := Attempt{Provider: p.Name, Err: err, Duration: elapsed}
		attempts = append(attempts, attempt)

		failure := Classify(err)
		switch failure {
		case FailureUnavailable:
			r.noteFailure(p, err)
			reasons = append(reasons, fmt.Sprintf("%s: %v", p.Name, err))
			r.logFailure(p, elapsed, err)
		default:
			// The request or the answer is the problem, not the endpoint.
			// Stopping here keeps the real cause in front of the operator
			// instead of trading it for a different model's answer.
			r.logRejected(p, elapsed, failure, err)
			return Response{}, fmt.Errorf("llm provider %s rejected the request (%s): %w", p.Name, failure, err)
		}
	}

	return Response{}, newAggregate(attempts, reasons)
}

// newAggregate builds the single error reported when no endpoint answered.
func newAggregate(attempts []Attempt, reasons []string) error {
	available := 0
	for _, a := range attempts {
		if a.Err != nil {
			available++
		}
	}

	if len(attempts) > 0 && available == 0 {
		// Every endpoint was parked before it was called.
		var names []string
		for _, a := range attempts {
			names = append(names, a.Provider)
		}
		return fmt.Errorf("%w: every provider is parked (%s)", ErrAllProvidersFailed, strings.Join(names, ", "))
	}

	details := append([]string(nil), reasons...)
	if len(details) == 0 {
		return fmt.Errorf("%w: no provider was tried", ErrAllProvidersFailed)
	}
	return fmt.Errorf("%w: %s", ErrAllProvidersFailed, strings.Join(details, "; "))
}

// parked reports whether an endpoint is currently skipped, and until when.
func (r *RotatingClient) parked(name string) (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	until, ok := r.parkedUntil[name]
	if !ok || !r.clock().Before(until) {
		return time.Time{}, false
	}
	return until, true
}

// noteFailure counts an availability failure and parks the endpoint once the
// configured number has been reached.
func (r *RotatingClient) noteFailure(p Provider, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.failures[p.Name]++
	if r.failures[p.Name] < r.parkAfter {
		return
	}

	now := r.clock()
	until := now.Add(r.park)

	// A daily quota does not come back in half an hour. Park until the next
	// UTC midnight, which is when the quota resets, rather than pretending the
	// endpoint might be usable again shortly.
	if p.Quota429MeansExhausted && IsRateLimited(err) {
		until = nextUTCMidnight(now)
	}

	r.parkedUntil[p.Name] = until
	delete(r.failures, p.Name)

	if r.logf != nil {
		r.logf("newsroom: LLM provider %s parked until %s after repeated failures\n",
			p.Name, until.Format(time.RFC3339))
	}
}

// succeeded clears the failure count for an endpoint that answered.
func (r *RotatingClient) succeeded(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.failures, name)
	delete(r.parkedUntil, name)
}

// remember records the last answer for the run manifest.
func (r *RotatingClient) remember(a Answer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers = append(r.answers, a)
}

// logAnswer writes the one line recorded per accepted answer.
//
// It names the endpoint, the model and the duration because that is the only
// place the fact "this text was written by that model on that box" is recorded.
// The credential is never mentioned: this line goes to a log an operator reads.
func (r *RotatingClient) logAnswer(p Provider, elapsed time.Duration, attempts int) {
	if r.logf == nil {
		return
	}
	r.logf("newsroom: llm answered provider=%s model=%s duration=%s attempts=%d\n",
		p.Name, p.Model, elapsed, attempts)
}

// logFailure writes one line for an endpoint that could not serve the request.
func (r *RotatingClient) logFailure(p Provider, elapsed time.Duration, cause error) {
	if r.logf == nil {
		return
	}
	r.logf("newsroom: llm provider failed provider=%s model=%s duration=%s failure=%s error=%v\n",
		p.Name, p.Model, elapsed, Classify(cause), cause)
}

// logRejected writes one line for an endpoint that answered and refused.
func (r *RotatingClient) logRejected(p Provider, elapsed time.Duration, failure Failure, cause error) {
	if r.logf == nil {
		return
	}
	r.logf("newsroom: llm request rejected by provider=%s model=%s duration=%s failure=%s error=%v\n",
		p.Name, p.Model, elapsed, failure, cause)
}

// Answer returns the most recent answer recorded by this rotation, and whether
// there is one.
//
// The run manifest records which provider answered and in what order, the same
// way it records which search provider supplied the sources. Keeping the last
// answer here rather than threading it through every stage means the stages
// never learn the rotation exists.
func (r *RotatingClient) Answer() (Answer, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.answers) == 0 {
		return Answer{}, false
	}
	return r.answers[len(r.answers)-1], true
}

// Parked returns the names of the endpoints currently skipped, in the order
// they were configured, together with when each park expires. It backs
// "newsroom config show", which reports the rotation an operator has
// configured rather than the rotation at some arbitrary moment.
func (r *RotatingClient) Parked() []Parked {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock()

	var out []Parked
	for _, p := range r.providers {
		until, ok := r.parkedUntil[p.Name]
		if !ok || !now.Before(until) {
			continue
		}
		out = append(out, Parked{Provider: p.Name, Until: until})
	}
	return out
}

// Parked is one endpoint's skip window.
type Parked struct {
	// Provider is the endpoint's name.
	Provider string

	// Until is when the endpoint becomes eligible again.
	Until time.Time
}

// Providers returns the configured endpoints in order.
func (r *RotatingClient) Providers() []Provider {
	out := make([]Provider, len(r.providers))
	copy(out, r.providers)
	return out
}

// nextUTCMidnight returns the start of the next UTC day, when a daily quota
// resets.
func nextUTCMidnight(now time.Time) time.Time {
	u := now.UTC()
	return time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
}
