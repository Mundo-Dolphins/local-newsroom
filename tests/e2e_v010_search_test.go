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
//  8. a run selecting Mojeek                TestE2E_v010_MojeekServesAPaidRun
//  9. Mojeek's daily limit inside a 200     TestE2E_v010_MojeekDailyLimitAdvancesTheChain
//
// 10. Mojeek's in-body credential refusal   TestE2E_v010_MojeekRejectedCredentialStopsTheChain
//
// Everything runs against the offline fakes: the scrapping-service, Brave
// and Mojeek fakes in internal/searchtest, the SearXNG fake and the scripted
// LLM already used by the v0.2 suite, and article fixtures served from a
// loopback server. No scenario contacts the network, none depends on the
// wall clock, and none costs money.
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

// v010BraveResults answers the v0.10 queries from the article server, so the
// rest of the pipeline is reachable whatever backend served the query.
func v010BraveResults(baseURL string) []searchtest.Result {
	published := time.Date(2026, 2, 20, 9, 0, 0, 0, time.UTC)
	out := make([]searchtest.Result, 0, len(v010Queries))
	for i := range v010Queries {
		n := strconv.Itoa(i + 1)
		out = append(out, searchtest.Result{
			Title:       "Dolphins offseason article " + n,
			URL:         baseURL + "/test" + n,
			Snippet:     "Coverage of the Dolphins offseason.",
			Provider:    search.ProviderBrave,
			Rank:        1,
			Vertical:    "news",
			PublishedAt: &published,
		})
	}
	return out
}

// startBrave puts a paid backend in the harness, backed by the Brave fake in
// internal/searchtest. It returns the fake so a scenario can change what it
// serves mid-run.
func (h *v010Harness) startBrave(t *testing.T) *searchtest.BraveService {
	t.Helper()
	fake := searchtest.NewBraveService()
	fake.SetResults(v010BraveResults(h.articleURL)...)
	fake.RequireKey("bsk_live_e2e-test-key")
	server := fake.Start()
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

	if brave.SearchCalls() == 0 {
		t.Error("Brave was selected but never called")
	}
	for _, name := range []string{"SearXNG", "scrapping-service"} {
		if got := h.freeBackendCalls(name); got != 0 {
			t.Errorf("%s served %d queries although a paid backend was selected", name, got)
		}
	}

	for _, r := range brave.Requests() {
		if r.Token != "bsk_live_e2e-test-key" {
			t.Fatalf("Brave was sent token %q in %s, want the configured one", r.Token, searchtest.DefaultBraveAPIHeader)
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
	// The quota is spent for the whole run, so the run must both reach the
	// paid backend and survive its exhaustion.
	brave.SetScenario(searchtest.BraveScenarioQuotaExhausted)

	if err := workflow.New(h.config).Run(context.Background()); err != nil {
		t.Fatalf("the run failed: %v", err)
	}

	if brave.SearchCalls() == 0 {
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
	brave.SetScenario(searchtest.BraveScenarioCredentialRejected)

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

// =============================================================================
// Scenarios 8–10: Mojeek (issue #261)
// =============================================================================

// v010MojeekResults answers the v0.10 queries from the article server, so
// the rest of the pipeline is reachable whatever backend served the query.
// Mojeek supplies a publication date through `pdate`, so the fixtures carry
// one — the freshness signal the research stage reads.
func v010MojeekResults(baseURL string) []searchtest.Result {
	published := time.Date(2026, 2, 20, 9, 0, 0, 0, time.UTC)
	out := make([]searchtest.Result, 0, len(v010Queries))
	for i := range v010Queries {
		n := strconv.Itoa(i + 1)
		out = append(out, searchtest.Result{
			Title:       "Dolphins offseason article " + n,
			URL:         baseURL + "/test" + n,
			Snippet:     "Coverage of the Dolphins offseason.",
			Provider:    search.ProviderMojeek,
			Rank:        1,
			Vertical:    "news",
			PublishedAt: &published,
		})
	}
	return out
}

// v010MojeekKey is the credential the Mojeek scenarios run against.
const v010MojeekKey = "mje_live_e2e-test-key"

// startMojeek puts Mojeek in the harness, backed by the fake in
// internal/searchtest. It returns the fake so a scenario can change what it
// serves mid-run.
func (h *v010Harness) startMojeek(t *testing.T) *searchtest.MojeekService {
	t.Helper()
	fake := searchtest.NewMojeekService()
	fake.SetResults(v010MojeekResults(h.articleURL)...)
	fake.RequireKey(v010MojeekKey)
	server := fake.Start()
	t.Cleanup(server.Close)

	h.config.SearchProvider = search.ProviderMojeek
	h.config.SearchMojeekAPIKey = v010MojeekKey
	h.config.SearchMojeekURL = server.URL
	return fake
}

// assertNoKeyInArtifacts reads every file the run wrote and fails if any of
// them quotes the credential.
//
// Mojeek's key travels in a query parameter, which is the one scheme it
// publishes, so the URL a request goes out on *does* carry it. What must not
// happen is the key being written down anywhere the newsroom keeps: the
// dossier and the files beside it are the run artifacts an operator shares.
func assertNoKeyInArtifacts(t *testing.T, outputDir, key string) {
	t.Helper()

	entries, err := os.ReadDir(outputDir)
	if err != nil {
		t.Fatalf("reading the run artifacts: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		content, err := os.ReadFile(filepath.Join(outputDir, e.Name()))
		if err != nil {
			t.Fatalf("reading %s: %v", e.Name(), err)
		}
		if strings.Contains(string(content), key) {
			t.Errorf("the Mojeek API key was written into the run artifact %s", e.Name())
		}
	}
}

// TestE2E_v010_MojeekServesAPaidRun is the Mojeek half of the paid-backend
// selection: the run's queries go to Mojeek with the credential in the
// api_key query parameter — the only scheme Mojeek publishes — the free
// backends are left alone, and the credential never lands in a run artifact.
func TestE2E_v010_MojeekServesAPaidRun(t *testing.T) {
	h := v010Setup(t)
	mojeek := h.startMojeek(t)

	if err := workflow.New(h.config).Run(context.Background()); err != nil {
		t.Fatalf("the run failed: %v", err)
	}

	if mojeek.SearchCalls() == 0 {
		t.Error("Mojeek was selected but never called")
	}
	for _, name := range []string{"SearXNG", "scrapping-service"} {
		if got := h.freeBackendCalls(name); got != 0 {
			t.Errorf("%s served %d queries although a paid backend was selected", name, got)
		}
	}
	for _, r := range mojeek.Requests() {
		if !r.Keyed {
			t.Errorf("Mojeek was called without the configured api_key: %q", r.RawQuery)
		}
	}

	dossier := readDossier(t, h.config.OutputPath)
	if dossier.Topic != v010Topic {
		t.Errorf("topic = %q, want %q", dossier.Topic, v010Topic)
	}
	if len(dossier.Sources) == 0 {
		t.Error("the dossier has no sources")
	}
	assertNoKeyInArtifacts(t, filepath.Dir(h.config.OutputPath), v010MojeekKey)
}

// TestE2E_v010_MojeekDailyLimitAdvancesTheChain is the scenario #261 exists
// for. Mojeek reports its daily limit **inside an HTTP 200**, as
// `status: "ERROR: Daily Limit Reached"`, and publishes no HTTP status
// codes. An adapter that only inspected the HTTP status would read this as
// a successful, empty search and freeze the fallback chain for the rest of
// the run; this test proves the chain advances to a free backend and the
// run still finishes with sources.
func TestE2E_v010_MojeekDailyLimitAdvancesTheChain(t *testing.T) {
	h := v010Setup(t)
	mojeek := h.startMojeek(t)
	h.config.SearchProviders = []string{search.ProviderMojeek, search.ProviderSearxNG}
	// The daily limit is spent for the whole run: every query comes back as
	// an in-body error inside a 200.
	mojeek.SetScenario(searchtest.MojeekScenarioDailyLimit)

	if err := workflow.New(h.config).Run(context.Background()); err != nil {
		t.Fatalf("the run failed: %v", err)
	}

	if mojeek.SearchCalls() == 0 {
		t.Error("Mojeek was selected but never called")
	}
	if got := h.searxng.count(); got == 0 {
		t.Error("SearXNG served nothing although Mojeek's daily limit was reached")
	}
	if len(readDossier(t, h.config.OutputPath).Sources) == 0 {
		t.Error("the run produced no sources after falling back")
	}
}

// TestE2E_v010_MojeekRejectedCredentialStopsTheChain is the other side of
// the in-body channel. Mojeek refuses a bad key the same way it reports
// everything: free text inside a 200. That refusal describes the
// deployment, not the moment, so the run must fail loudly rather than fall
// through to a free backend and hide the misconfiguration behind a run that
// looks like it worked.
func TestE2E_v010_MojeekRejectedCredentialStopsTheChain(t *testing.T) {
	h := v010Setup(t)
	mojeek := h.startMojeek(t)
	h.config.SearchProviders = []string{search.ProviderMojeek, search.ProviderSearxNG}
	mojeek.SetScenario(searchtest.MojeekScenarioCredentialRejected)

	err := workflow.New(h.config).Run(context.Background())
	if err == nil {
		t.Fatal("the run succeeded although its only credential was refused in-body")
	}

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
	if !strings.Contains(strings.ToLower(reason), "authentication") &&
		!strings.Contains(strings.ToLower(reason), "credential") {
		t.Errorf("the failure reason %q does not mention the refused credential", reason)
	}

	if got := h.freeBackendCalls(search.ProviderSearxNG); got != 0 {
		t.Errorf("SearXNG served %d queries; a refused credential must not fall back", got)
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
