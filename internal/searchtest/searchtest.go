// Package searchtest provides offline fakes for the search backends the
// newsroom talks to: the scrapping-service search API (Service, in
// searchtest.go), the Brave Search API (BraveService, in brave.go) and the
// Mojeek Search API (MojeekService, in mojeek.go).
//
// # Why a package and not a helper inside a _test.go file
//
// The scrapping-service fake is needed from more than one place: the
// end-to-end suite in tests/, the adapter's own unit tests, and the
// diagnostics command's tests. Go does not let one test package import
// another's test files, so a fake that has to be shared cannot live in a
// _test.go file — it has to be a package that only tests happen to import.
//
// # Why it speaks HTTP rather than implementing search.Provider
//
// The fake serves the wire contract: the same paths, request bodies,
// metadata block and error envelopes the real service answers with. A fake
// that implemented the Go interface would prove nothing about the adapter,
// which is the part that can drift. Keeping the fake at the HTTP boundary
// means the tests exercise the adapter, the JSON decoding, the error
// classification and the capability reduction exactly as they do in
// production, with no network involved.
//
// The paid backends' fakes live beside this one for the same reason the
// scrapping-service fake is a package: the end-to-end suite in tests/ needs
// them, and a fake shared across test packages cannot live in a _test.go
// file. Each fake also carries a contract test that points the real adapter
// at it, so the fake and the adapter cannot drift apart unnoticed.
//
// # What it deliberately does not do
//
// It does not model ranking, caching policy or provider routing. Those are
// the service's business. What it models is the *contract*: the shapes the
// newsroom depends on, and the failures the newsroom must survive.
package searchtest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"
)

// maxBodySize bounds what the fake reads, matching the adapter's own limit:
// a fake that accepts more than the client would is not faithful.
const maxBodySize = 1 << 20

// DefaultAPIHeader is the header the newsroom sends its credential in by
// default, matching scrappingservice.DefaultAPIHeader.
const DefaultAPIHeader = "Authorization"

// Scenario names the behaviour a Service is set to.
//
// The scenarios are the six the search contract has to survive, and the ones
// an operator would first suspect when a run cannot find sources.
type Scenario string

const (
	// ScenarioSuccess is a plain answered query.
	ScenarioSuccess Scenario = "success"
	// ScenarioCacheHit is an answered query served from the service's cache.
	ScenarioCacheHit Scenario = "cache_hit"
	// ScenarioStale is an answered query served from a cache the service
	// itself flags as past its freshness window.
	ScenarioStale Scenario = "stale"
	// ScenarioValidationError is a request the service refuses: 400.
	ScenarioValidationError Scenario = "validation_error"
	// ScenarioRateLimited is the service telling the caller to slow down: 429.
	ScenarioRateLimited Scenario = "rate_limited"
	// ScenarioOutage is the service failing: 503.
	ScenarioOutage Scenario = "outage"
)

// Result is one result the fake returns, in the service's public shape.
type Result struct {
	Title    string
	URL      string
	Snippet  string
	Provider string
	// Source is the underlying engine the routed provider used, when it
	// reports one.
	Source      string
	Rank        int
	Vertical    string
	PublishedAt *time.Time
}

// Health describes what GET /health answers.
type Health struct {
	Status  string
	Version string
	Service string
}

// Ready describes what GET /ready answers. Checks maps a check name to its
// status, exactly as the service reports it.
type Ready struct {
	Status string
	Checks map[string]string
}

// ProviderEntry describes one backend behind the service.
type ProviderEntry struct {
	Name       string
	Available  bool
	Verticals  []string
	TimeRanges []string
	MaxResults *int
}

// Capabilities describes what GET /v1/search/capabilities answers.
type Capabilities struct {
	DefaultProvider string
	Providers       []ProviderEntry
	Verticals       []string
	TimeRanges      []string
}

// Request is one recorded call, kept so a test can assert which backend was
// actually used rather than inferring it from the outcome.
type Request struct {
	Method string
	Path   string
	Query  string
	// Credentialed reports whether the request presented the configured
	// credential. It is recorded whether or not the endpoint enforces it, so
	// a test can assert that a public endpoint was probed *without* a secret.
	Credentialed bool
	// Body is the decoded request body for POST /v1/search.
	Body SearchRequest
}

// SearchRequest is the body of POST /v1/search, as the service sees it.
type SearchRequest struct {
	Query      string   `json:"query"`
	Verticals  []string `json:"verticals"`
	Language   string   `json:"language"`
	TimeRange  string   `json:"time_range"`
	SafeSearch string   `json:"safe_search"`
	Page       int      `json:"page"`
	Limit      int      `json:"limit"`
	Provider   string   `json:"provider"`
}

// Service is an offline fake of the scrapping-service search API.
//
// The zero value is not useful; use NewService. A Service is safe for
// concurrent use: a run may issue several queries at once, and the request
// log is shared.
type Service struct {
	mu sync.Mutex

	scenario Scenario
	results  []Result

	capabilities *Capabilities
	hasCaps      bool
	health       *Health
	hasHealth    bool
	ready        *Ready
	hasReady     bool

	// authKey is the credential the service accepts; empty means it accepts
	// anything. authHeader is the header it reads it from.
	authKey    string
	authHeader string

	requests []Request
	now      func() time.Time
}

// NewService returns a fake service answering the success scenario with the
// default fixtures, a capabilities report and health endpoints.
//
// The defaults describe a healthy, fully-featured service, so a test that
// changes one thing is really testing that one thing.
func NewService() *Service {
	s := &Service{
		scenario: ScenarioSuccess,
		results:  DefaultResults(),
		capabilities: &Capabilities{
			DefaultProvider: "duckduckgo",
			Providers: []ProviderEntry{
				{Name: "duckduckgo", Available: true, Verticals: []string{"web", "news"}, TimeRanges: []string{"day", "week", "month", "year"}, MaxResults: ptrInt(50)},
				{Name: "camofox", Available: false, Verticals: []string{"web"}},
			},
			Verticals:  []string{"web", "news"},
			TimeRanges: []string{"day", "week", "month", "year"},
		},
		hasCaps:    true,
		health:     &Health{Status: "ok", Version: "1.4.0", Service: "scraper-api"},
		hasHealth:  true,
		ready:      &Ready{Status: "ok", Checks: map[string]string{"cache": "ok", "plugins": "ok"}},
		hasReady:   true,
		authHeader: DefaultAPIHeader,
		now:        time.Now,
	}
	return s
}

// DefaultResults is the fixture result set: two results from two different
// routed providers, so a test can tell which one produced a candidate.
func DefaultResults() []Result {
	return []Result{
		{
			Title:    "Dolphins land trade before deadline",
			URL:      "https://example-sports.test/dolphins-trade",
			Snippet:  "Miami complete a trade for a starting receiver.",
			Provider: "duckduckgo",
			Source:   "duckduckgo",
			Rank:     1,
			Vertical: "news",
		},
		{
			Title:    "Tuca Pelfrey offseason analysis",
			URL:      "https://example-news.test/pelfrey-analysis",
			Snippet:  "What the new contract means for the defensive line.",
			Provider: "camofox",
			Source:   "camofox",
			Rank:     2,
			Vertical: "web",
		},
	}
}

// Start serves the fake on a loopback port and returns the test server. The
// caller closes it (normally with t.Cleanup).
func (s *Service) Start() *httptest.Server { return httptest.NewServer(s) }

// ServeHTTP implements http.Handler.
//
// The body is read once, up front: a handler that decoded it later would find
// an empty stream, and the request log needs it anyway.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body SearchRequest
	if r.Method == http.MethodPost {
		_ = json.NewDecoder(io.LimitReader(r.Body, maxBodySize)).Decode(&body)
	}

	s.record(r, body)

	// Liveness is public on the real service; everything else carries the
	// credential, and a refusal there is the behaviour under test.
	if r.URL.Path != "/health" && !s.carriesCredential(r) {
		writeError(w, http.StatusUnauthorized, "authentication_error",
			"missing or invalid credential")
		return
	}

	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/health":
		s.writeHealth(w)
	case r.Method == http.MethodGet && r.URL.Path == "/ready":
		s.writeReady(w)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/search/capabilities":
		s.writeCapabilities(w)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/search":
		s.writeSearch(w, body)
	default:
		writeNotFound(w)
	}
}

// SetScenario sets the behaviour every subsequent request answers with.
func (s *Service) SetScenario(scenario Scenario) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scenario = scenario
}

// SetResults replaces the fixture results returned by a successful query.
func (s *Service) SetResults(results ...Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.results = results
}

// SetCapabilities replaces the capabilities report. Passing nil removes the
// endpoint, which is how an older service behaves.
func (s *Service) SetCapabilities(caps *Capabilities) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.capabilities, s.hasCaps = caps, caps != nil
}

// SetHealth replaces the liveness report. Passing nil removes the endpoint.
func (s *Service) SetHealth(h *Health) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.health, s.hasHealth = h, h != nil
}

// SetReady replaces the readiness report. Passing nil removes the endpoint.
func (s *Service) SetReady(r *Ready) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ready, s.hasReady = r, r != nil
}

// RequireKey makes the service reject requests that do not carry key in
// authHeader, answering 401. Passing "" accepts anything.
func (s *Service) RequireKey(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authKey = key
}

// SetAuthHeader sets the header the credential is read from.
func (s *Service) SetAuthHeader(header string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if header != "" {
		s.authHeader = header
	}
}

// SetClock fixes the timestamps the cache fixtures report, so a test can
// assert on them without depending on the wall clock.
func (s *Service) SetClock(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

// Requests returns the recorded calls in order.
func (s *Service) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// SearchCalls counts the POST /v1/search calls the service received.
func (s *Service) SearchCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.requests {
		if r.Method == http.MethodPost && r.Path == "/v1/search" {
			n++
		}
	}
	return n
}

// Reset clears the request log, leaving the configured behaviour in place.
func (s *Service) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = nil
}

// record appends one call to the log.
func (s *Service) record(r *http.Request, body SearchRequest) {
	entry := Request{
		Method:       r.Method,
		Path:         r.URL.Path,
		Query:        body.Query,
		Credentialed: s.carriesCredential(r),
		Body:         body,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, entry)
}

// carriesCredential reports whether the request presented the configured key.
// The bare value is accepted as well as the bearer form, because the
// newsroom can be configured for either header scheme.
func (s *Service) carriesCredential(r *http.Request) bool {
	s.mu.Lock()
	key, header := s.authKey, s.authHeader
	s.mu.Unlock()

	if key == "" {
		return true
	}
	got := r.Header.Get(header)
	return got == key || got == "Bearer "+key
}

// clock returns the timestamp source, defaulting to the wall clock.
func (s *Service) clock() time.Time {
	s.mu.Lock()
	now := s.now
	s.mu.Unlock()
	if now == nil {
		return time.Now()
	}
	return now()
}

// writeHealth answers GET /health. The endpoint is public on the real
// service, so it never checks a credential.
func (s *Service) writeHealth(w http.ResponseWriter) {
	s.mu.Lock()
	h, ok := s.health, s.hasHealth
	s.mu.Unlock()

	if !ok {
		writeNotFound(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  h.Status,
		"version": h.Version,
		"service": h.Service,
	})
}

// writeReady answers GET /ready.
func (s *Service) writeReady(w http.ResponseWriter) {
	s.mu.Lock()
	ready, ok := s.ready, s.hasReady
	s.mu.Unlock()

	if !ok {
		writeNotFound(w)
		return
	}
	checks := ready.Checks
	if checks == nil {
		checks = map[string]string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": ready.Status,
		"checks": checks,
	})
}

// writeCapabilities answers GET /v1/search/capabilities.
func (s *Service) writeCapabilities(w http.ResponseWriter) {
	s.mu.Lock()
	caps, ok := s.capabilities, s.hasCaps
	s.mu.Unlock()

	if !ok {
		writeNotFound(w)
		return
	}

	providers := make([]map[string]any, 0, len(caps.Providers))
	for _, p := range caps.Providers {
		entry := map[string]any{
			"name":        p.Name,
			"available":   p.Available,
			"verticals":   p.Verticals,
			"time_ranges": p.TimeRanges,
		}
		if p.MaxResults != nil {
			entry["max_results"] = *p.MaxResults
		}
		providers = append(providers, entry)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"default_provider": caps.DefaultProvider,
		"providers":        providers,
		"verticals":        caps.Verticals,
		"time_ranges":      caps.TimeRanges,
	})
}

// writeSearch answers POST /v1/search according to the scenario.
func (s *Service) writeSearch(w http.ResponseWriter, body SearchRequest) {
	s.mu.Lock()
	scenario := s.scenario
	results := s.results
	s.mu.Unlock()

	switch scenario {
	case ScenarioValidationError:
		writeError(w, http.StatusBadRequest, "validation_error", "query must not be empty")
		return
	case ScenarioRateLimited:
		writeError(w, http.StatusTooManyRequests, "rate_limited",
			"too many requests; retry after 30 seconds")
		return
	case ScenarioOutage:
		writeError(w, http.StatusServiceUnavailable, "search_provider_unavailable",
			"no search provider is currently available")
		return
	}

	cachedAt := s.clock().Add(-90 * time.Second)
	writeJSON(w, http.StatusOK, map[string]any{
		"query":      body.Query,
		"results":    wireResults(results),
		"pagination": map[string]any{"page": 1, "has_more": false, "total_pages": 1},
		"metadata":   wireMetadata(scenario, cachedAt),
	})
}

// wireResults maps the fixtures onto the service's public result shape.
func wireResults(results []Result) []map[string]any {
	out := make([]map[string]any, 0, len(results))
	for i, res := range results {
		rank := res.Rank
		if rank == 0 {
			rank = i + 1
		}
		entry := map[string]any{
			"title":    res.Title,
			"url":      res.URL,
			"snippet":  res.Snippet,
			"rank":     rank,
			"vertical": res.Vertical,
			"provider": res.Provider,
		}
		if res.Source != "" {
			entry["source"] = res.Source
		}
		if res.PublishedAt != nil {
			entry["published_at"] = res.PublishedAt
		}
		out = append(out, entry)
	}
	return out
}

// wireMetadata maps a scenario onto the response metadata block. The cache
// fields are what separate a cache hit and a stale answer from a plain one,
// and the newsroom reads them for provenance.
func wireMetadata(scenario Scenario, cachedAt time.Time) map[string]any {
	meta := map[string]any{
		"provider":              "duckduckgo",
		"providers_attempted":   []string{"duckduckgo"},
		"fallback_occurred":     false,
		"from_cache":            false,
		"stale":                 false,
		"elapsed_ms":            120,
		"warnings":              []string{},
		"degraded_capabilities": []string{},
	}

	switch scenario {
	case ScenarioCacheHit:
		meta["from_cache"] = true
		meta["cached_at"] = cachedAt
		meta["cache_age_seconds"] = 90.0
	case ScenarioStale:
		meta["from_cache"] = true
		meta["stale"] = true
		meta["cached_at"] = cachedAt
		meta["cache_age_seconds"] = 3600.0
		meta["warnings"] = []string{"served from a stale cache entry"}
		meta["degraded_capabilities"] = []string{"time_range"}
	}
	return meta
}

// writeError answers with the service's error envelope.
func writeError(w http.ResponseWriter, status int, errType, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{"type": errType, "message": message},
	})
}

// writeJSON encodes v as the response body.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeNotFound answers a path the fake does not serve.
func writeNotFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
}

// ptrInt is a small pointer helper for the fixture literals.
func ptrInt(v int) *int { return &v }

// String describes the service in a test failure message.
func (s *Service) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprintf("searchtest.Service{scenario=%q, requests=%d}", s.scenario, len(s.requests))
}
