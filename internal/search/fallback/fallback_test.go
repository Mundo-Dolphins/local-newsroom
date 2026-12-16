package fallback

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/searxng"
)

// fakeProvider is a configurable search.Provider: it either answers with a
// canned response or fails with a canned error, and it records every call so
// a test can assert on the chain's behaviour rather than guess at it.
type fakeProvider struct {
	name string

	mu      sync.Mutex
	calls   int
	queries []string

	resp search.Response
	err  error
	// hang, when set, blocks Search until the context is done. It stands in
	// for a backend that accepts the connection and never answers.
	hang bool
}

func (f *fakeProvider) Search(ctx context.Context, req search.Request) (search.Response, error) {
	f.mu.Lock()
	f.calls++
	f.queries = append(f.queries, req.Query)
	f.mu.Unlock()

	if f.hang {
		<-ctx.Done()
		return search.Response{}, ctx.Err()
	}
	if f.err != nil {
		return search.Response{}, f.err
	}
	resp := f.resp
	if resp.ProviderInfo == nil {
		resp.ProviderInfo = map[string]string{}
	}
	resp.ProviderInfo["fake"] = f.name
	resp.OriginalQuery = req.Query
	if resp.Results == nil {
		resp.Results = []search.SearchResult{}
	}
	return resp, nil
}

func (f *fakeProvider) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// ok builds a provider that answers with n results.
func ok(name string, n int) *fakeProvider {
	results := make([]search.SearchResult, 0, n)
	for i := range n {
		results = append(results, search.SearchResult{
			ID:           fmt.Sprintf("%s-%d", name, i),
			URL:          fmt.Sprintf("https://%s.example.com/%d", name, i),
			ProviderName: name,
			Rank:         i + 1,
			SourceDomain: fmt.Sprintf("%s.example.com", name),
		})
	}
	return &fakeProvider{name: name, resp: search.Response{Results: results}}
}

// down builds a provider that fails as though the backend were unreachable.
func down(name string, err error) *fakeProvider {
	return &fakeProvider{name: name, err: err}
}

// unreachable is the error a connection-refused failure produces.
func unreachable(backend string) error {
	return &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
}

// chain builds a chain over the given providers.
func chain(t *testing.T, opts []Option, providers ...*fakeProvider) *Provider {
	t.Helper()
	links := make([]Backend, 0, len(providers))
	for _, p := range providers {
		links = append(links, Backend{Name: p.name, Provider: p})
	}
	return New(links, opts...)
}

// clock is a manually advanced clock, so cool-downs are tested in microseconds
// instead of real waiting.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func newClock() *clock {
	return &clock{at: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)}
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

func clockOption(c *clock) Option { return WithClock(c.now) }

// req is the request every test sends.
func req() search.Request {
	return search.Request{Query: "dolphins training schedule", Limit: 5}
}

// ---------------------------------------------------------------------------
// The first provider that answers wins
// ---------------------------------------------------------------------------

func TestFirstProviderAnswersAndTheRestAreNeverCalled(t *testing.T) {
	first := ok("searxng", 2)
	second := ok("scrapping-service", 2)

	p := chain(t, nil, first, second)
	resp, err := p.Search(context.Background(), req())
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if first.callCount() != 1 {
		t.Errorf("first provider called %d times, want 1", first.callCount())
	}
	if second.callCount() != 0 {
		t.Errorf("healthy chain called the fallback %d times, want 0", second.callCount())
	}
	if len(resp.Results) != 2 {
		t.Fatalf("got %d results, want 2", len(resp.Results))
	}
	for _, r := range resp.Results {
		if r.ProviderName != "searxng" {
			t.Errorf("result came from %q, want searxng", r.ProviderName)
		}
	}
}

func TestResultsAreNeverMergedAcrossProviders(t *testing.T) {
	// The first provider answers with two results; the second would answer
	// with two different ones. Merging them would produce a list neither
	// backend produced.
	first := &fakeProvider{
		name: "searxng",
		resp: search.Response{Results: []search.SearchResult{
			{ID: "a", URL: "https://a.example.com", ProviderName: "searxng", Rank: 1, SourceDomain: "a.example.com"},
			{ID: "b", URL: "https://b.example.com", ProviderName: "searxng", Rank: 2, SourceDomain: "b.example.com"},
		}},
	}
	second := ok("scrapping-service", 3)

	p := chain(t, nil, first, second)
	resp, err := p.Search(context.Background(), req())
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(resp.Results) != 2 {
		t.Fatalf("got %d results, want the first provider's 2 (no merging)", len(resp.Results))
	}
	for _, r := range resp.Results {
		if r.ProviderName != "searxng" {
			t.Errorf("result %q came from %q, want searxng", r.ID, r.ProviderName)
		}
	}
}

func TestFallbackIsUsedWhenTheFirstProviderIsDown(t *testing.T) {
	first := down("searxng", unreachable("searxng"))
	second := ok("scrapping-service", 2)

	p := chain(t, nil, first, second)
	resp, err := p.Search(context.Background(), req())
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if second.callCount() != 1 {
		t.Errorf("fallback called %d times, want 1", second.callCount())
	}
	if resp.ProviderInfo[InfoProvider] != "scrapping-service" {
		t.Errorf("answering provider = %q, want scrapping-service", resp.ProviderInfo[InfoProvider])
	}
	if got := resp.ProviderInfo[InfoFallback]; got != "true" {
		t.Errorf("search_fallback = %q, want true", got)
	}
	// The failure that triggered the fallback is reported, not swallowed.
	if !strings.Contains(resp.ProviderInfo[InfoFailures], "searxng") {
		t.Errorf("search_provider_failures must name the backend that failed: %q", resp.ProviderInfo[InfoFailures])
	}
}

func TestFallbackStopsAtTheFirstBackendThatAnswers(t *testing.T) {
	down1 := down("searxng", unreachable("searxng"))
	down2 := down("scrapping-service", &searxng.SearchError{Status: http.StatusBadGateway, Message: "bad gateway"})
	winner := ok("third", 1)

	p := chain(t, nil, down1, down2, winner)
	resp, err := p.Search(context.Background(), req())
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if got := resp.ProviderInfo[InfoAttempted]; got != "searxng, scrapping-service, third" {
		t.Errorf("attempted = %q, want all three in order", got)
	}
	if resp.ProviderInfo[InfoProvider] != "third" {
		t.Errorf("answering provider = %q, want third", resp.ProviderInfo[InfoProvider])
	}
	if strings.Contains(resp.ProviderInfo[InfoFailures], "third") {
		t.Errorf("the winning backend must not be listed as a failure: %q", resp.ProviderInfo[InfoFailures])
	}
}

// ---------------------------------------------------------------------------
// What does *not* trigger a fallback
// ---------------------------------------------------------------------------

func TestValidationErrorDoesNotFallBack(t *testing.T) {
	// An empty query is rejected by every backend. Falling back would double
	// the latency and replace the actionable message with "all providers
	// failed".
	second := ok("scrapping-service", 1)
	first := &fakeProvider{name: "searxng", err: fmt.Errorf("invalid request: %w", &search.ValidationError{Field: "query", Message: "query cannot be empty"})}

	p := chain(t, nil, first, second)
	_, err := p.Search(context.Background(), search.Request{Query: ""})
	var verr *search.ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("err = %v, want a *search.ValidationError", err)
	}
	if verr.Field != "query" {
		t.Errorf("validation field = %q, want query", verr.Field)
	}
	if second.callCount() != 0 {
		t.Errorf("validation error triggered the fallback %d times, want 0", second.callCount())
	}
	if IsAggregate(err) {
		t.Errorf("a request failure must be reported as itself, not aggregated: %v", err)
	}
}

func TestEmptySuccessfulResultIsNotAFailure(t *testing.T) {
	// "No sources about this topic" is an answer. Treating it as an outage
	// would make every quiet topic run the whole chain.
	first := &fakeProvider{name: "searxng", resp: search.Response{Results: []search.SearchResult{}}}
	second := ok("scrapping-service", 3)

	p := chain(t, nil, first, second)
	resp, err := p.Search(context.Background(), req())
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if second.callCount() != 0 {
		t.Errorf("an empty result triggered the fallback, want 0 calls, got %d", second.callCount())
	}
	if len(resp.Results) != 0 {
		t.Errorf("got %d results, want none", len(resp.Results))
	}
	if resp.ProviderInfo[InfoFallback] != "false" {
		t.Errorf("search_fallback = %q, want false", resp.ProviderInfo[InfoFallback])
	}
}

func TestRequestLevelFailureFromAHealthyBackendDoesNotFallBack(t *testing.T) {
	// A 403 from SearXNG usually means JSON output is not enabled: a
	// configuration problem, not an outage. Another backend would not be
	// configured differently by accident.
	first := &fakeProvider{name: "searxng", err: &searxng.SearchError{Status: http.StatusForbidden, Message: "forbidden"}}
	second := ok("scrapping-service", 1)

	p := chain(t, nil, first, second)
	_, err := p.Search(context.Background(), req())
	if second.callCount() != 0 {
		t.Errorf("a 403 triggered the fallback %d times, want 0", second.callCount())
	}
	var searchErr *searxng.SearchError
	if !errors.As(err, &searchErr) {
		t.Fatalf("err = %v, want the SearXNG error itself", err)
	}
}

func TestEveryAvailabilityFailureClassFallsBack(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"connection refused", unreachable("searxng")},
		{"dns failure", &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "searxng.local"}}},
		{"timeout", context.DeadlineExceeded},
		{"http 500", &searxng.SearchError{Status: http.StatusInternalServerError, Message: "boom"}},
		{"http 503", &searxng.SearchError{Status: http.StatusServiceUnavailable, Message: "unavailable"}},
		{"http 429", &searxng.SearchError{Status: http.StatusTooManyRequests, Message: "slow down"}},
		{"unclassified", errors.New("something nobody has seen before")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first := down("searxng", tc.err)
			second := ok("scrapping-service", 1)

			p := chain(t, nil, first, second)
			resp, err := p.Search(context.Background(), req())
			if err != nil {
				t.Fatalf("search: %v", err)
			}
			if resp.ProviderInfo[InfoProvider] != "scrapping-service" {
				t.Errorf("%s did not fall back: answered by %q", tc.name, resp.ProviderInfo[InfoProvider])
			}
		})
	}
}

// ---------------------------------------------------------------------------
// All providers down
// ---------------------------------------------------------------------------

func TestAllProvidersDownAggregatesEveryFailure(t *testing.T) {
	firstErr := unreachable("searxng")
	secondErr := &searxng.SearchError{Status: http.StatusServiceUnavailable, Message: "unavailable"}

	first := down("searxng", firstErr)
	second := down("scrapping-service", secondErr)

	p := chain(t, nil, first, second)
	resp, err := p.Search(context.Background(), req())
	if err == nil {
		t.Fatal("expected an error when every backend is down")
	}
	if len(resp.Results) != 0 {
		t.Errorf("a failed chain must not return results, got %d", len(resp.Results))
	}
	if !IsAggregate(err) {
		t.Fatalf("err = %T (%v), want an aggregate", err, err)
	}

	// The aggregate names every backend and keeps the original causes
	// reachable, so an operator sees the whole chain at once.
	msg := err.Error()
	for _, want := range []string{"searxng", "scrapping-service", "connection refused", "503"} {
		if !strings.Contains(msg, want) {
			t.Errorf("aggregate message %q must mention %q", msg, want)
		}
	}
	// errors.Is walks through the aggregate to the underlying causes.
	wrapped := fmt.Errorf("discovery: %w", err)
	if !errors.Is(wrapped, firstErr) {
		t.Error("errors.Is must reach the first backend's cause through the aggregate")
	}
	if !errors.Is(wrapped, secondErr) {
		t.Error("errors.Is must reach the second backend's cause through the aggregate")
	}

	causes := Causes(err)
	if len(causes) != 2 {
		t.Fatalf("got %d causes, want 2", len(causes))
	}
	if causes[0].Backend != "searxng" || causes[1].Backend != "scrapping-service" {
		t.Errorf("causes out of order: %+v", causes)
	}
	for _, c := range causes {
		if c.Class != classUnavailable {
			t.Errorf("%s classified as %q, want unavailable", c.Backend, c.Class)
		}
	}
}

func TestAggregateWithNoFailuresStillExplains(t *testing.T) {
	p := New(nil)
	_, err := p.Search(context.Background(), req())
	if err == nil {
		t.Fatal("an empty chain must fail rather than pretend to have searched")
	}
	if !strings.Contains(err.Error(), "no search provider") {
		t.Errorf("err = %v, want it to say there is no provider", err)
	}
}

// ---------------------------------------------------------------------------
// Circuit breaker
// ---------------------------------------------------------------------------

func TestCircuitOpensAfterRepeatedAvailabilityFailures(t *testing.T) {
	c := newClock()
	first := down("searxng", unreachable("searxng"))
	second := ok("scrapping-service", 1)

	p := chain(t, []Option{clockOption(c), Threshold(2), CoolDown(30 * time.Second)}, first, second)

	// Two failing searches: the second one trips the breaker.
	for range 2 {
		if _, err := p.Search(context.Background(), req()); err != nil {
			t.Fatalf("search: %v", err)
		}
	}
	if first.callCount() != 2 {
		t.Fatalf("first provider called %d times before the breaker opened, want 2", first.callCount())
	}
	if got := stateOf(t, p, "searxng"); got != "open" {
		t.Fatalf("circuit = %q, want open", got)
	}

	// The third search skips the down backend entirely: no call, no timeout.
	before := first.callCount()
	resp, err := p.Search(context.Background(), req())
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if first.callCount() != before {
		t.Errorf("an open circuit still called the backend, %d extra calls", first.callCount()-before)
	}
	if resp.ProviderInfo[InfoProvider] != "scrapping-service" {
		t.Errorf("answered by %q, want scrapping-service", resp.ProviderInfo[InfoProvider])
	}
	if got := resp.ProviderInfo[InfoSkipped]; got != "searxng" {
		t.Errorf("search_providers_skipped = %q, want searxng", got)
	}
	// A skipped backend is not an *attempted* one; the record must not lie.
	if got := resp.ProviderInfo[InfoAttempted]; got != "scrapping-service" {
		t.Errorf("search_providers_attempted = %q, want only the backend actually called", got)
	}
}

func TestCircuitHalfOpenLetsOneProbeThroughAndClosesOnSuccess(t *testing.T) {
	c := newClock()
	first := down("searxng", unreachable("searxng"))
	second := ok("scrapping-service", 1)

	p := chain(t, []Option{clockOption(c), Threshold(2), CoolDown(30 * time.Second)}, first, second)
	for range 2 {
		if _, err := p.Search(context.Background(), req()); err != nil {
			t.Fatalf("search: %v", err)
		}
	}
	if got := stateOf(t, p, "searxng"); got != "open" {
		t.Fatalf("circuit = %q, want open", got)
	}

	// Inside the cool-down the backend is still skipped.
	c.advance(10 * time.Second)
	if _, err := p.Search(context.Background(), req()); err != nil {
		t.Fatalf("search: %v", err)
	}
	if first.callCount() != 2 {
		t.Errorf("backend called inside the cool-down, %d calls total", first.callCount())
	}

	// Once the cool-down has passed, one call is let through as a probe. The
	// backend recovered, so the circuit closes again.
	c.advance(25 * time.Second)
	first.err = nil
	first.resp = ok("searxng", 1).resp

	resp, err := p.Search(context.Background(), req())
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if first.callCount() != 3 {
		t.Fatalf("probe was not made: %d calls, want 3", first.callCount())
	}
	if resp.ProviderInfo[InfoProvider] != "searxng" {
		t.Errorf("answered by %q, want the recovered searxng", resp.ProviderInfo[InfoProvider])
	}
	if got := stateOf(t, p, "searxng"); got != "closed" {
		t.Errorf("circuit = %q after a successful probe, want closed", got)
	}
	if resp.ProviderInfo[InfoFallback] != "false" {
		t.Errorf("a recovered head backend is not a fallback, got %q", resp.ProviderInfo[InfoFallback])
	}
}

func TestCircuitHalfOpenReopensWhenTheProbeFails(t *testing.T) {
	c := newClock()
	first := down("searxng", unreachable("searxng"))
	second := ok("scrapping-service", 1)

	p := chain(t, []Option{clockOption(c), Threshold(2), CoolDown(30 * time.Second)}, first, second)
	for range 2 {
		if _, err := p.Search(context.Background(), req()); err != nil {
			t.Fatalf("search: %v", err)
		}
	}

	c.advance(31 * time.Second)
	// The probe fails: the circuit goes straight back open for another
	// cool-down instead of being re-tried on the next query.
	if _, err := p.Search(context.Background(), req()); err != nil {
		t.Fatalf("search: %v", err)
	}
	if first.callCount() != 3 {
		t.Fatalf("probe not made: %d calls, want 3", first.callCount())
	}
	if got := stateOf(t, p, "searxng"); got != "open" {
		t.Fatalf("circuit = %q after a failed probe, want open", got)
	}

	before := first.callCount()
	c.advance(5 * time.Second) // still inside the fresh cool-down
	if _, err := p.Search(context.Background(), req()); err != nil {
		t.Fatalf("search: %v", err)
	}
	if first.callCount() != before {
		t.Errorf("backend re-tried inside the fresh cool-down")
	}
}

func TestCircuitAllowsOnlyOneProbeAtATime(t *testing.T) {
	b := newBreaker(1, time.Minute)
	now := time.Now()

	if !b.allow(now) {
		t.Fatal("a fresh breaker must allow the first call")
	}
	b.record(false, true, now)
	if b.snapshot() != circuitOpen {
		t.Fatalf("circuit = %v, want open", b.snapshot())
	}

	now = now.Add(2 * time.Minute)
	if !b.allow(now) {
		t.Fatal("after the cool-down the first caller must be let through")
	}
	if b.allow(now) {
		t.Fatal("a half-open circuit admitted a second concurrent probe")
	}
}

func TestCircuitIsNotTrippedByRequestLevelFailures(t *testing.T) {
	c := newClock()
	// A 403 says nothing about whether the backend is up. Opening the circuit
	// on it would take a healthy backend out of the chain because of a query.
	first := down("searxng", &searxng.SearchError{Status: http.StatusForbidden, Message: "forbidden"})
	second := ok("scrapping-service", 1)

	p := chain(t, []Option{clockOption(c), Threshold(1)}, first, second)
	for range 4 {
		if _, err := p.Search(context.Background(), req()); err == nil {
			t.Fatal("expected the request failure to surface")
		}
	}
	if got := stateOf(t, p, "searxng"); got != "closed" {
		t.Errorf("circuit = %q after request-level failures, want closed", got)
	}
}

func TestSuccessClosesAnOpenCircuitWithoutWaitingForAProbe(t *testing.T) {
	b := newBreaker(2, time.Hour)
	now := time.Now()

	b.record(false, true, now)
	b.record(false, true, now)
	if b.snapshot() != circuitOpen {
		t.Fatalf("circuit = %v, want open", b.snapshot())
	}
	// A success from somewhere else in the chain is not this backend's
	// success, but a success recorded against it closes the circuit.
	b.record(true, false, now)
	if b.snapshot() != circuitClosed {
		t.Errorf("circuit = %v after a success, want closed", b.snapshot())
	}
	if !b.allow(now) {
		t.Error("a closed circuit must allow calls")
	}
}

func TestCircuitStateNamesAreStable(t *testing.T) {
	for _, tc := range []struct {
		state circuitState
		want  string
	}{{circuitClosed, "closed"}, {circuitOpen, "open"}, {circuitHalfOpen, "half-open"}} {
		if got := tc.state.String(); got != tc.want {
			t.Errorf("state %d = %q, want %q", tc.state, got, tc.want)
		}
	}
}

func stateOf(t *testing.T, p *Provider, backend string) string {
	t.Helper()
	for _, s := range p.Circuits() {
		if s.Backend == backend {
			return s.State
		}
	}
	t.Fatalf("no circuit reported for %q", backend)
	return ""
}

// ---------------------------------------------------------------------------
// Cancellation
// ---------------------------------------------------------------------------

func TestContextCancellationStopsTheChain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	first := ok("searxng", 1)
	second := ok("scrapping-service", 1)

	p := chain(t, nil, first, second)
	_, err := p.Search(ctx, req())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if first.callCount() != 0 || second.callCount() != 0 {
		t.Errorf("a cancelled context still called backends (%d, %d)", first.callCount(), second.callCount())
	}
}

func TestContextCancelledMidChainStopsBeforeTheNextBackend(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	first := &fakeProvider{
		name: "searxng",
		err:  unreachable("searxng"),
	}
	// The first backend fails with an availability error, and the caller
	// cancels while the chain is walking. The second backend must not be
	// called: the caller is no longer waiting for an answer.
	second := ok("scrapping-service", 1)
	_ = first

	watcher := &cancelOnCall{cancel: cancel}
	p := New([]Backend{
		{Name: "searxng", Provider: &cancelThenFail{onCall: watcher}},
		{Name: "scrapping-service", Provider: second},
	})

	if _, err := p.Search(ctx, req()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if second.callCount() != 0 {
		t.Errorf("the chain called the next backend after cancellation (%d calls)", second.callCount())
	}
}

// cancelThenFail fails with an availability error after running a hook, which
// is how the test cancels the caller's context mid-chain.
type cancelThenFail struct {
	onCall *cancelOnCall
}

func (c *cancelThenFail) Search(ctx context.Context, _ search.Request) (search.Response, error) {
	c.onCall.cancel()
	return search.Response{}, unreachable("searxng")
}

type cancelOnCall struct {
	cancel context.CancelFunc
}

// ---------------------------------------------------------------------------
// Provenance
// ---------------------------------------------------------------------------

func TestResponseRecordsTheAnsweringProviderAndTheAttemptedChain(t *testing.T) {
	first := down("searxng", unreachable("searxng"))
	second := ok("scrapping-service", 1)

	p := chain(t, nil, first, second)
	resp, err := p.Search(context.Background(), req())
	if err != nil {
		t.Fatalf("search: %v", err)
	}

	if got := resp.ProviderInfo[InfoProvider]; got != "scrapping-service" {
		t.Errorf("%s = %q, want scrapping-service", InfoProvider, got)
	}
	if got := resp.ProviderInfo[InfoAttempted]; got != "searxng, scrapping-service" {
		t.Errorf("%s = %q, want the full attempted chain", InfoAttempted, got)
	}
	// The answering backend's own diagnostics survive: the wrapper extends
	// them, it does not replace them.
	if got := resp.ProviderInfo["fake"]; got != "scrapping-service" {
		t.Errorf("the answering backend's own metadata was lost (%q)", got)
	}
}

func TestSingleBackendChainStillRecordsProvenance(t *testing.T) {
	// "every search.Response records which provider answered" holds even
	// without a fallback configured.
	only := ok("searxng", 1)
	p := chain(t, nil, only)
	resp, err := p.Search(context.Background(), req())
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if got := resp.ProviderInfo[InfoProvider]; got != "searxng" {
		t.Errorf("%s = %q, want searxng", InfoProvider, got)
	}
	if got := resp.ProviderInfo[InfoAttempted]; got != "searxng" {
		t.Errorf("%s = %q, want searxng", InfoAttempted, got)
	}
	if got := resp.ProviderInfo[InfoFallback]; got != "false" {
		t.Errorf("%s = %q, want false", InfoFallback, got)
	}
}

func TestAdapterMetadataIsPreservedAlongsideChainProvenance(t *testing.T) {
	// scrapping-service already reports its own upstream fallback under
	// "providers_attempted". The newsroom's chain uses a different key, so an
	// operator can tell the two apart.
	inner := &fakeProvider{
		name: "scrapping-service",
		resp: search.Response{
			Results: []search.SearchResult{{ID: "a", URL: "https://a.example.com", ProviderName: "searxng/google", Rank: 1, SourceDomain: "a.example.com"}},
			ProviderInfo: map[string]string{
				"provider":            "searxng",
				"providers_attempted": "searxng, camofox",
				"fallback_occurred":   "true",
				"from_cache":          "false",
			},
		},
	}
	p := chain(t, nil, inner)
	resp, err := p.Search(context.Background(), req())
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	for key, want := range map[string]string{
		"provider":            "searxng",
		"providers_attempted": "searxng, camofox",
		"fallback_occurred":   "true",
		InfoProvider:          "scrapping-service",
		InfoAttempted:         "scrapping-service",
	} {
		if got := resp.ProviderInfo[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestBackendsReportsTheConfiguredOrder(t *testing.T) {
	p := chain(t, nil, ok("searxng", 1), ok("scrapping-service", 1))
	got := p.Backends()
	if len(got) != 2 || got[0] != "searxng" || got[1] != "scrapping-service" {
		t.Errorf("Backends() = %v, want [searxng scrapping-service]", got)
	}
}

func TestConcurrentSearchesAreSafe(t *testing.T) {
	// Discovery fans queries out; the chain and its breakers must not race.
	first := down("searxng", unreachable("searxng"))
	second := ok("scrapping-service", 1)
	p := chain(t, nil, first, second)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := p.Search(context.Background(), req()); err != nil {
				t.Errorf("search: %v", err)
			}
		}()
	}
	wg.Wait()
	_ = p.Circuits()
}
