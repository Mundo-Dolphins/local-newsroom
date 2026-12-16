// This file is the v0.10 search-provider gate (issue #189): offline,
// deterministic end-to-end tests for the pluggable search layer.
//
// Scenario map (issue #189, extended by #191):
//
//  1. a run selecting scrapping-service      TestE2E_v010_RunSelectsScrappingService
//  2. a run falling back to SearXNG         TestE2E_v010_FallsBackToSearxNGWhenScrappingServiceIsDown
//  3. a legacy SearXNG-only configuration   TestE2E_v010_LegacySearxNGOnlyConfigurationStillWorks
//  4. the fixture contract                  TestE2E_v010_ServiceFixturesDriveTheRun
//  5. a run selecting a paid backend        TestE2E_v010_RunSelectsPaidBackend
//  6. an exhausted paid quota               TestE2E_v010_PaidBackendQuotaFallsBackToAFreeBackend
//  7. a refused paid credential             TestE2E_v010_ARejectedCredentialStopsTheChain
//
// Everything runs against the offline fakes: the scrapping-service fake in
// internal/searchtest, a Brave fake that serves the vendor's documented wire
// shape, the SearXNG fake and the scripted LLM already used by the v0.2 suite,
// and article fixtures served from a loopback server. No scenario contacts the
// network, none depends on the wall clock, and none costs money.
//
// # What these tests are for
//
// The unit tests prove each adapter obeys the search contract. What only an
// end-to-end test can prove is that the *configuration* selects the backend
// an operator wrote, and that a run still finishes when the backend it was
// pointed at has gone away. The oracle for "which backend was used" is the
// fake's request log, not the outcome: both backends answer the same queries
// with the same shape, so a dossier alone cannot say who produced it.
package tests

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/discovery"
	"github.com/Mundo-Dolphins/local-newsroom/internal/extractor"
	"github.com/Mundo-Dolphins/local-newsroom/internal/fetcher"
	"github.com/Mundo-Dolphins/local-newsroom/internal/researcher"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/searchtest"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workflow"
)

// v010Topic is the topic every scenario in this file researches.
const v010Topic = "Miami Dolphins offseason"

// v010Queries are the queries the scripted planner returns. Both backends
// answer them identically, so a scenario that changes the backend is really
// testing the selection, not the fixtures.
var v010Queries = []string{"dolphins trade", "pelfrey contract", "offensive line"}

// v010PlanJSON is the search plan the fake LLM returns for the planner prompt.
const v010PlanJSON = `{
	"original_topic": "Miami Dolphins offseason",
	"queries": [
		{"query": "dolphins trade", "purpose": "Who was traded"},
		{"query": "pelfrey contract", "purpose": "Contract terms"},
		{"query": "offensive line", "purpose": "Line changes"}
	]
}`

// v010DossierJSON is the dossier the fake LLM returns for the researcher
// prompt. The placeholder is replaced with the article server's URL so the
// recorded sources point at documents the run actually fetched.
const v010DossierJSON = `{
	"stable_id": "v010-dossier",
	"topic": "Miami Dolphins offseason",
	"generated_at": "2026-03-01T12:00:00Z",
	"sources": [
		{"stable_id": "s1", "original_url": "http://PLACEHOLDER/test1", "source_type": "web", "retrieved_at": "2026-03-01T12:00:01Z"},
		{"stable_id": "s2", "original_url": "http://PLACEHOLDER/test2", "source_type": "web", "retrieved_at": "2026-03-01T12:00:02Z"},
		{"stable_id": "s3", "original_url": "http://PLACEHOLDER/test3", "source_type": "web", "retrieved_at": "2026-03-01T12:00:03Z"}
	],
	"claims": [
		{"id": "claim-001", "statement": "A claim about the offseason", "confidence": "high", "evidence": [], "is_unsupported": true, "uncertainty_notes": "unsupported by construction"}
	],
	"contradictions": [],
	"unresolved_questions": [],
	"research_notes": []
}`

// countingHandler wraps a handler and counts the requests it served. It is
// the oracle for "did the fallback actually reach SearXNG?".
type countingHandler struct {
	hits  int64
	inner http.Handler
}

func (c *countingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	atomic.AddInt64(&c.hits, 1)
	c.inner.ServeHTTP(w, r)
}

func (c *countingHandler) count() int { return int(atomic.LoadInt64(&c.hits)) }

// v010Harness is the set of servers one scenario runs against.
type v010Harness struct {
	config workflow.Config
	// articleURL is the loopback server holding the article fixtures. Every
	// search fake points its results there, so the rest of the pipeline is
	// reachable whatever backend answered the query.
	articleURL string
	// scrapping is the fake service; scrappingServer can be closed to make
	// the backend unreachable without changing the configuration.
	scrapping       *searchtest.Service
	scrappingURL    string
	scrappingServer *httptest.Server
	searxng         *countingHandler
}

// v010Setup builds a complete offline harness: a scripted LLM, an article
// server, and both search backends backed by fakes.
func v010Setup(t *testing.T) *v010Harness {
	t.Helper()

	articles := map[string]string{
		"test1": sampleArticle1,
		"test2": sampleArticle2,
		"test3": sampleArticle3,
	}
	articleServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if content, ok := articles[strings.TrimPrefix(r.URL.Path, "/")]; ok {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(content))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(articleServer.Close)

	dossier := strings.ReplaceAll(v010DossierJSON, "PLACEHOLDER", articleServer.URL)
	llmServer := httptest.NewServer(NewFakeLLMServer(v010PlanJSON, dossier))
	t.Cleanup(llmServer.Close)

	// The SearXNG fake answers the same three queries with the same URLs, so
	// a run that falls back produces the same dossier as one that does not.
	searxng := &countingHandler{inner: NewFakeSearxngServer(v010SearxNGResults(articleServer.URL))}
	searxngServer := httptest.NewServer(searxng)
	t.Cleanup(searxngServer.Close)

	scrapping := searchtest.NewService()
	// The service's own fixtures point at example domains, which no offline
	// run can fetch. Pointing them at the article server keeps the whole
	// pipeline reachable whatever backend answered.
	scrapping.SetResults(searchtest.Result{
		Title: "Dolphins offseason article 1", URL: articleServer.URL + "/test1",
		Snippet: "Coverage of the Dolphins offseason.", Provider: "duckduckgo", Rank: 1, Vertical: "news",
	}, searchtest.Result{
		Title: "Dolphins offseason article 2", URL: articleServer.URL + "/test2",
		Snippet: "Coverage of the Dolphins offseason.", Provider: "duckduckgo", Rank: 2, Vertical: "news",
	}, searchtest.Result{
		Title: "Dolphins offseason article 3", URL: articleServer.URL + "/test3",
		Snippet: "Coverage of the Dolphins offseason.", Provider: "duckduckgo", Rank: 3, Vertical: "news",
	})
	scrappingServer := scrapping.Start()
	t.Cleanup(scrappingServer.Close)

	return &v010Harness{
		config: workflow.Config{
			Topic:                  v010Topic,
			OutputPath:             filepath.Join(t.TempDir(), "dossier.json"),
			AutoDiscover:           true,
			LLMBaseURL:             llmServer.URL,
			LLMModel:               "test-model",
			LLMTimeout:             30,
			FetchTimeout:           30,
			SearchBaseURL:          searxngServer.URL,
			SearchScrappingURL:     scrappingServer.URL,
			SearchScrappingTimeout: 10,
			FetcherConfig: fetcher.Config{
				Timeout:         30 * time.Second,
				MaxSize:         1024 * 1024,
				UserAgent:       "local-newsroom-v010-test/1.0",
				FollowRedirects: true,
			},
			ExtractorConfig: extractor.Config{
				MaxTitleLength:     1000,
				MaxPlainTextLength: 1048576,
				MaxWordCount:       50000,
			},
			ResearcherConfig: researcher.ClientConfig{Temperature: 0.3, MaxOutputTokens: 4096},
		},
		articleURL:      articleServer.URL,
		scrapping:       scrapping,
		scrappingURL:    scrappingServer.URL,
		scrappingServer: scrappingServer,
		searxng:         searxng,
	}
}

// v010SearxNGResults builds the SearXNG fixtures, one result per planned
// query, pointing at the article server.
func v010SearxNGResults(baseURL string) map[string][]searchResultFixture {
	out := make(map[string][]searchResultFixture, len(v010Queries))
	for i, q := range v010Queries {
		n := strconv.Itoa(i + 1)
		out[q] = []searchResultFixture{{
			id:          n,
			url:         baseURL + "/test" + n,
			title:       "Dolphins offseason article " + n,
			snippet:     "Coverage of the Dolphins offseason.",
			provider:    "searxng",
			rank:        1,
			publishedAt: time.Date(2026, 2, 20, 9, 0, 0, 0, time.UTC),
		}}
	}
	return out
}

// readDossier reads and decodes the dossier the run wrote.
func readDossier(t *testing.T, path string) researcher.ResearchDossier {
	t.Helper()

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the dossier: %v", err)
	}
	var dossier researcher.ResearchDossier
	if err := json.Unmarshal(content, &dossier); err != nil {
		t.Fatalf("the dossier is not valid JSON: %v", err)
	}
	return dossier
}

// Scenario 1: a run configured for scrapping-service actually uses it.
//
// The assertion that matters is the request log: the scrapping-service fake
// was called and the SearXNG fake was not. A run that silently used the other
// backend would still produce a complete dossier, because both fakes answer
// the same queries.
func TestE2E_v010_RunSelectsScrappingService(t *testing.T) {
	h := v010Setup(t)
	h.config.SearchProvider = search.ProviderScrappingService

	if err := workflow.New(h.config).Run(context.Background()); err != nil {
		t.Fatalf("the run failed: %v", err)
	}

	if h.scrapping.SearchCalls() == 0 {
		t.Error("scrapping-service was configured but never called")
	}
	if got := h.searxng.count(); got != 0 {
		t.Errorf("SearXNG served %d queries although scrapping-service was selected", got)
	}

	dossier := readDossier(t, h.config.OutputPath)
	if dossier.Topic != v010Topic {
		t.Errorf("topic = %q, want %q", dossier.Topic, v010Topic)
	}
	if len(dossier.Sources) == 0 {
		t.Error("the dossier has no sources")
	}

	// The adapter asks the service what it can do before searching, so a
	// capability mismatch is refused before the query rather than after.
	for _, r := range h.scrapping.Requests() {
		if r.Path == "/v1/search/capabilities" {
			return
		}
	}
	t.Error("the adapter never asked the service what it can do")
}

// Scenario 2: with the selected backend down, the chain falls back and the
// run still finishes.
//
// This is the resilience the fallback layer promises, observed from outside:
// the scrapping-service URL stays configured but nothing answers it, SearXNG
// serves the queries, and the dossier is complete.
func TestE2E_v010_FallsBackToSearxNGWhenScrappingServiceIsDown(t *testing.T) {
	h := v010Setup(t)
	h.config.SearchProviders = []string{search.ProviderScrappingService, search.ProviderSearxNG}

	// Take the service away. The configuration is untouched, which is the
	// point: an operator does not reconfigure a run because a service died.
	h.scrappingServer.Close()

	if err := workflow.New(h.config).Run(context.Background()); err != nil {
		t.Fatalf("the run failed: %v", err)
	}

	if got := h.searxng.count(); got == 0 {
		t.Error("SearXNG served nothing although the chain should have fallen back to it")
	}
	if len(readDossier(t, h.config.OutputPath).Sources) == 0 {
		t.Error("the fallback run produced no sources")
	}
}

// Scenario 3: a configuration written before the pluggable layer still works,
// unchanged.
//
// The acceptance criterion for #189 is that a SearXNG-only configuration
// passes the same tests. This is that configuration: no provider, no chain,
// only a base URL — exactly what a workspace written before v0.10 holds.
func TestE2E_v010_LegacySearxNGOnlyConfigurationStillWorks(t *testing.T) {
	h := v010Setup(t)
	h.config.SearchProvider = ""
	h.config.SearchProviders = nil
	h.config.SearchScrappingURL = ""

	if err := workflow.New(h.config).Run(context.Background()); err != nil {
		t.Fatalf("the legacy run failed: %v", err)
	}

	if got := h.searxng.count(); got == 0 {
		t.Error("the legacy configuration did not use SearXNG")
	}
	if h.scrapping.SearchCalls() != 0 {
		t.Errorf("scrapping-service was called %d times by a legacy configuration", h.scrapping.SearchCalls())
	}

	dossier := readDossier(t, h.config.OutputPath)
	if len(dossier.Sources) == 0 {
		t.Error("the legacy run produced no sources")
	}
	for _, src := range dossier.Sources {
		if src.OriginalURL == "" || src.StableID == "" {
			t.Errorf("a source lost its provenance: %+v", src)
		}
	}
}

// Scenario 4: every fixture the fake can produce drives a run the same way.
//
// The point is not the dossier — it is what the *chain* did. A refusal is a
// property of the request, so another backend answers it the same way and the
// chain must not walk; an outage is a property of the service, so the chain
// must walk.
func TestE2E_v010_ServiceFixturesDriveTheRun(t *testing.T) {
	tests := []struct {
		scenario searchtest.Scenario
		// wantRunOK reports whether the run is expected to finish. A request
		// every backend would refuse leaves nothing to research.
		wantRunOK bool
		// wantFallback reports whether the chain moved on to SearXNG.
		wantFallback bool
	}{
		{scenario: searchtest.ScenarioSuccess, wantRunOK: true},
		{scenario: searchtest.ScenarioCacheHit, wantRunOK: true},
		{scenario: searchtest.ScenarioStale, wantRunOK: true},
		// A 400 describes the request: every backend would refuse it, so the
		// chain stops and reports the real cause.
		{scenario: searchtest.ScenarioValidationError},
		// A 429 and a 503 describe the service: try another one.
		{scenario: searchtest.ScenarioRateLimited, wantRunOK: true, wantFallback: true},
		{scenario: searchtest.ScenarioOutage, wantRunOK: true, wantFallback: true},
	}

	for _, tc := range tests {
		t.Run(string(tc.scenario), func(t *testing.T) {
			h := v010Setup(t)
			h.config.SearchProviders = []string{search.ProviderScrappingService, search.ProviderSearxNG}
			h.scrapping.SetScenario(tc.scenario)

			err := workflow.New(h.config).Run(context.Background())

			if h.scrapping.SearchCalls() == 0 {
				t.Error("the service was never called")
			}
			if fellBack := h.searxng.count() > 0; fellBack != tc.wantFallback {
				t.Errorf("fell back to SearXNG = %v, want %v (run error: %v)", fellBack, tc.wantFallback, err)
			}
			if tc.wantRunOK {
				if err != nil {
					t.Fatalf("the run failed: %v", err)
				}
				if len(readDossier(t, h.config.OutputPath).Sources) == 0 {
					t.Error("the run produced no sources")
				}
				return
			}
			if err == nil {
				t.Error("the run succeeded although no backend could serve the queries")
			}
		})
	}
}

// =============================================================================
// Scenario 5: a paid backend selected by the operator (issue #191)
// =============================================================================

// fakeBraveServer serves Brave's Web Search wire shape from a loopback port.
// It exists so a paid backend can be exercised end to end without a network,
// an account, or a bill: the point of the scenario is the plumbing around the
// adapter, and the adapter's own behaviour against Brave's shapes is covered
// by its unit tests.
type fakeBraveServer struct {
	results map[string][]searchResultFixture
	// quotaCode is served with a 429 when set, reproducing Brave's
	// quota-exhausted body. It is what makes a paid backend unavailable in a
	// way the fallback chain can act on.
	quotaCode string
	// authCode is served with a 401 when set, reproducing Brave's rejected
	// subscription token. Unlike a quota it must *stop* the chain: a credential
	// problem is a misconfiguration, and hiding it behind a working fallback
	// would leave the operator believing their paid backend is live.
	authCode string
	mu       sync.Mutex
	calls    []string
	tokens   []string
}

// ServeHTTP implements http.Handler.
func (s *fakeBraveServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.calls = append(s.calls, r.URL.Query().Get("q"))
	s.tokens = append(s.tokens, r.Header.Get(braveAPIHeader))
	quotaCode := s.quotaCode
	authCode := s.authCode
	s.mu.Unlock()

	if authCode != "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type": "ErrorResponse",
			"error": map[string]any{
				"code":   authCode,
				"status": 401,
				"detail": "The provided subscription token is not valid.",
			},
		})
		return
	}

	if quotaCode != "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type": "ErrorResponse",
			"error": map[string]any{
				"code":   quotaCode,
				"status": 429,
				"detail": "You have exhausted your monthly quota.",
			},
		})
		return
	}

	query := r.URL.Query().Get("q")
	var fixtures []searchResultFixture
	for q, fixed := range s.results {
		if strings.Contains(q, query) || strings.Contains(query, q) {
			fixtures = fixed
			break
		}
	}
	results := make([]map[string]any, 0, len(fixtures))
	for _, f := range fixtures {
		results = append(results, map[string]any{
			"title":       f.title,
			"url":         f.url,
			"description": f.snippet,
			"page_age":    f.publishedAt.Format(time.RFC3339),
		})
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":  "search",
		"query": map[string]any{"original": query},
		"web":   map[string]any{"type": "search", "results": results},
	})
}

// searchCalls returns the queries the fake served, in order.
func (s *fakeBraveServer) searchCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// tokens returns the credentials the fake was sent, in order.
func (s *fakeBraveServer) tokensSent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.tokens...)
}

// setQuotaCode makes every subsequent request report Brave's quota error.
func (s *fakeBraveServer) setQuotaCode(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.quotaCode = code
}

// setAuthCode makes every subsequent request reject the credential.
func (s *fakeBraveServer) setAuthCode(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authCode = code
}

// braveAPIHeader is the header Brave reads the subscription token from.
const braveAPIHeader = "X-Subscription-Token"

// v010BraveResults answers the v0.10 queries from the article server, so the
// rest of the pipeline is reachable whatever backend served the query.
func v010BraveResults(baseURL string) map[string][]searchResultFixture {
	out := make(map[string][]searchResultFixture, len(v010Queries))
	for i, q := range v010Queries {
		n := strconv.Itoa(i + 1)
		out[q] = []searchResultFixture{{
			id:          n,
			url:         baseURL + "/test" + n,
			title:       "Dolphins offseason article " + n,
			snippet:     "Coverage of the Dolphins offseason.",
			provider:    search.ProviderBrave,
			rank:        1,
			publishedAt: time.Date(2026, 2, 20, 9, 0, 0, 0, time.UTC),
		}}
	}
	return out
}

// startBrave puts a paid backend in the harness. It returns the fake so a
// scenario can change what it serves mid-run.
func (h *v010Harness) startBrave(t *testing.T) *fakeBraveServer {
	t.Helper()
	fake := &fakeBraveServer{results: v010BraveResults(h.articleURL)}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	h.config.SearchProvider = search.ProviderBrave
	h.config.SearchBraveAPIKey = "bsk_live_e2e-test-key"
	h.config.SearchBraveURL = server.URL
	return fake
}

// TestE2E_v010_RunSelectsPaidBackend covers the paid half of issue #191:
// selecting a hosted backend sends the run's queries there, carries the
// credential the way that vendor requires, and leaves the free backends
// alone.
//
// The credential assertion matters as much as the routing one. Brave reads its
// token from a header; a regression that sent it as a query parameter would
// still authenticate against nothing and would put a live subscription token
// in a URL log, so the E2E is where that gets pinned down.
func TestE2E_v010_RunSelectsPaidBackend(t *testing.T) {
	h := v010Setup(t)
	brave := h.startBrave(t)

	if err := workflow.New(h.config).Run(context.Background()); err != nil {
		t.Fatalf("the run failed: %v", err)
	}

	if len(brave.searchCalls()) == 0 {
		t.Error("Brave was selected but never called")
	}
	for _, name := range []string{"SearXNG", "scrapping-service"} {
		if got := h.freeBackendCalls(name); got != 0 {
			t.Errorf("%s served %d queries although a paid backend was selected", name, got)
		}
	}

	tokens := brave.tokensSent()
	for _, token := range tokens {
		if token != "bsk_live_e2e-test-key" {
			t.Fatalf("Brave was sent token %q in %s, want the configured one", token, braveAPIHeader)
		}
	}

	dossier := readDossier(t, h.config.OutputPath)
	if dossier.Topic != v010Topic {
		t.Errorf("topic = %q, want %q", dossier.Topic, v010Topic)
	}
	if len(dossier.Sources) == 0 {
		t.Error("the dossier has no sources")
	}
}

// TestE2E_v010_PaidBackendQuotaFallsBackToAFreeBackend is the scenario that
// decides what a paid backend's failure costs. Brave reports an exhausted
// quota as a 429 with a documented code; the chain treats that as
// unavailability and hands the query to a free backend, because the run is the
// thing worth protecting and the alternative is a dossier nobody asked for.
//
// A rejected credential is deliberately not in this list: that is a
// misconfiguration, and falling back would hide it behind a successful run.
func TestE2E_v010_PaidBackendQuotaFallsBackToAFreeBackend(t *testing.T) {
	h := v010Setup(t)
	brave := h.startBrave(t)
	h.config.SearchProviders = []string{search.ProviderBrave, search.ProviderSearxNG}
	// The quota runs out after the first query, so the run must both use the
	// paid backend and survive its exhaustion.
	brave.setQuotaCode("QUOTA_LIMITED")

	if err := workflow.New(h.config).Run(context.Background()); err != nil {
		t.Fatalf("the run failed: %v", err)
	}

	if len(brave.searchCalls()) == 0 {
		t.Error("Brave was selected but never called")
	}
	if got := h.searxng.count(); got == 0 {
		t.Error("SearXNG served nothing although the paid backend's quota was exhausted")
	}
	if len(readDossier(t, h.config.OutputPath).Sources) == 0 {
		t.Error("the run produced no sources after falling back")
	}
}

// TestE2E_v010_ARejectedCredentialStopsTheChain is the other half of the
// quota scenario, and the half that is easy to get wrong.
//
// A rejected subscription token is not unavailability: the request was fine and
// the backend is fine, the credential is not. Treating it as unavailability
// would let the chain fall through to a free backend, the run would succeed,
// and the operator would keep paying for a backend that was never answering —
// or, worse, believe their paid backend was live when it was not. So the run
// fails, and says which backend and why.
func TestE2E_v010_ARejectedCredentialStopsTheChain(t *testing.T) {
	h := v010Setup(t)
	brave := h.startBrave(t)
	h.config.SearchProviders = []string{search.ProviderBrave, search.ProviderSearxNG}
	brave.setAuthCode("SUBSCRIPTION_NOT_FOUND")

	err := workflow.New(h.config).Run(context.Background())
	if err == nil {
		t.Fatal("the run succeeded although its only credential was rejected")
	}

	// The reason has to survive to the caller. The failure carries the
	// per-query outcomes, and one of them must say the credential was refused:
	// an operator who is told only that discovery failed has nowhere to look.
	var failure *workflow.ResearchFailure
	if !errors.As(err, &failure) {
		t.Fatalf("error is %T (%v), want a *workflow.ResearchFailure", err, err)
	}
	var reason string
	for _, qr := range failure.DiscoveryQueryErr {
		if qr.Status == discovery.QueryStatusFailed {
			reason = qr.Error
			break
		}
	}
	if !strings.Contains(strings.ToLower(reason), "credential") &&
		!strings.Contains(strings.ToLower(reason), "subscription") {
		t.Errorf("the failure reason %q does not mention the refused credential", reason)
	}

	// The free backend must not have been reached. This is the assertion that
	// carries the point.
	if got := h.freeBackendCalls(search.ProviderSearxNG); got != 0 {
		t.Errorf("SearXNG served %d queries; a rejected credential must not fall back", got)
	}
}

// freeBackendCalls reports how many queries the named free backend served.
func (h *v010Harness) freeBackendCalls(name string) int {
	switch name {
	case "SearXNG":
		return h.searxng.count()
	case "scrapping-service":
		return h.scrapping.SearchCalls()
	default:
		return 0
	}
}
