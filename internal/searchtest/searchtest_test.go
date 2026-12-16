package searchtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// These tests are not about the code under test — they are about the fake.
//
// A fixture that drifts from the contract it imitates makes every test built
// on it a lie, so the fake gets the same treatment a production component
// would: each endpoint, each scenario and each failure mode is pinned here.

func newStarted(t *testing.T) (*Service, *httptest.Server) {
	t.Helper()
	svc := NewService()
	srv := svc.Start()
	t.Cleanup(srv.Close)
	return svc, srv
}

func getJSON(t *testing.T, url string, out any) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("decoding the body of %s: %v", url, err)
	}
	return resp.StatusCode
}

func postSearch(t *testing.T, url string, body SearchRequest, out any) int {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshalling the request: %v", err)
	}
	resp, err := http.Post(url+"/v1/search", "application/json", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatalf("POST /v1/search: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("decoding the response: %v", err)
		}
	}
	return resp.StatusCode
}

// TestHealthIsPublicAndDescribesTheService pins the liveness endpoint: it
// answers without a credential, because the real service's health check does.
func TestHealthIsPublicAndDescribesTheService(t *testing.T) {
	svc, srv := newStarted(t)

	var body map[string]any
	if status := getJSON(t, srv.URL+"/health", &body); status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	assertField(t, body, "status", "ok")
	assertField(t, body, "service", "scraper-api")

	// The health endpoint must not carry a credential even once one is
	// configured: sending a secret to a public endpoint is a leak the fake
	// must not model as normal behaviour.
	svc.RequireKey("s3cret")
	svc.Reset()
	if status := getJSON(t, srv.URL+"/health", &body); status != http.StatusOK {
		t.Fatalf("status with a key configured = %d, want 200", status)
	}
	for _, r := range svc.Requests() {
		if r.Path == "/health" && r.Credentialed {
			t.Error("the health probe carried a credential to a public endpoint")
		}
	}
}

// TestCapabilitiesDescribesTheBackendsBehindTheService pins the routing
// report, including an unavailable backend: the newsroom keeps those entries
// on purpose, so the fake must produce one.
func TestCapabilitiesDescribesTheBackendsBehindTheService(t *testing.T) {
	_, srv := newStarted(t)

	var body struct {
		DefaultProvider string `json:"default_provider"`
		Providers       []struct {
			Name       string   `json:"name"`
			Available  bool     `json:"available"`
			Verticals  []string `json:"verticals"`
			TimeRanges []string `json:"time_ranges"`
			MaxResults *int     `json:"max_results"`
		} `json:"providers"`
		Verticals  []string `json:"verticals"`
		TimeRanges []string `json:"time_ranges"`
	}
	getJSON(t, srv.URL+"/v1/search/capabilities", &body)

	if body.DefaultProvider != "duckduckgo" {
		t.Errorf("default_provider = %q, want duckduckgo", body.DefaultProvider)
	}
	if len(body.Providers) != 2 {
		t.Fatalf("providers = %+v, want two entries", body.Providers)
	}
	if body.Providers[0].Name != "duckduckgo" || !body.Providers[0].Available {
		t.Errorf("first provider = %+v, want duckduckgo available", body.Providers[0])
	}
	if body.Providers[1].Name != "camofox" || body.Providers[1].Available {
		t.Errorf("second provider = %+v, want camofox unavailable", body.Providers[1])
	}
	if body.Providers[0].MaxResults == nil || *body.Providers[0].MaxResults != 50 {
		t.Errorf("max_results = %v, want 50", body.Providers[0].MaxResults)
	}
	if len(body.Verticals) == 0 || len(body.TimeRanges) == 0 {
		t.Errorf("the capability report is missing its unions: %+v", body)
	}
}

// TestCapabilitiesCanBeAbsent models an older service: the endpoint is gone,
// and the newsroom degrades quietly rather than failing.
func TestCapabilitiesCanBeAbsent(t *testing.T) {
	svc, srv := newStarted(t)
	svc.SetCapabilities(nil)

	if status := getJSON(t, srv.URL+"/v1/search/capabilities", &map[string]any{}); status != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", status)
	}
	// The search itself must still work: capabilities are an optimisation.
	if status := postSearch(t, srv.URL, SearchRequest{Query: "q", Page: 1}, &map[string]any{}); status != http.StatusOK {
		t.Fatalf("search status = %d, want 200 without capabilities", status)
	}
}

// TestEveryScenarioAnswersAsTheContractDescribes walks the six fixtures and
// pins the status and the error type each one produces.
func TestEveryScenarioAnswersAsTheContractDescribes(t *testing.T) {
	tests := []struct {
		scenario Scenario
		status   int
		errType  string
	}{
		{ScenarioSuccess, http.StatusOK, ""},
		{ScenarioCacheHit, http.StatusOK, ""},
		{ScenarioStale, http.StatusOK, ""},
		{ScenarioValidationError, http.StatusBadRequest, "validation_error"},
		{ScenarioRateLimited, http.StatusTooManyRequests, "rate_limited"},
		{ScenarioOutage, http.StatusServiceUnavailable, "search_provider_unavailable"},
	}

	for _, tc := range tests {
		t.Run(string(tc.scenario), func(t *testing.T) {
			svc, srv := newStarted(t)
			svc.SetScenario(tc.scenario)

			var body struct {
				Results  []map[string]any `json:"results"`
				Metadata map[string]any   `json:"metadata"`
				Error    struct {
					Type    string `json:"type"`
					Message string `json:"message"`
				} `json:"error"`
			}
			status := postSearch(t, srv.URL, SearchRequest{Query: "dolphins", Page: 1}, &body)

			if status != tc.status {
				t.Fatalf("status = %d, want %d", status, tc.status)
			}
			if tc.errType != "" {
				if body.Error.Type != tc.errType {
					t.Errorf("error type = %q, want %q", body.Error.Type, tc.errType)
				}
				if body.Error.Message == "" {
					t.Error("the error envelope carries no message")
				}
				if len(body.Results) != 0 {
					t.Errorf("a failure returned %d results", len(body.Results))
				}
				return
			}
			if len(body.Results) != len(DefaultResults()) {
				t.Errorf("results = %d, want %d", len(body.Results), len(DefaultResults()))
			}
		})
	}
}

// TestCacheFixturesCarryTheCacheProvenance pins the fields the newsroom reads
// to say a result came from a cache, and from a stale one.
func TestCacheFixturesCarryTheCacheProvenance(t *testing.T) {
	fixed := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		scenario Scenario
		cached   bool
		stale    bool
	}{
		{ScenarioSuccess, false, false},
		{ScenarioCacheHit, true, false},
		{ScenarioStale, true, true},
	}

	for _, tc := range tests {
		t.Run(string(tc.scenario), func(t *testing.T) {
			svc, srv := newStarted(t)
			svc.SetScenario(tc.scenario)
			svc.SetClock(func() time.Time { return fixed })

			var body struct {
				Metadata map[string]any `json:"metadata"`
			}
			postSearch(t, srv.URL, SearchRequest{Query: "q", Page: 1}, &body)

			if got := body.Metadata["from_cache"]; got != tc.cached {
				t.Errorf("from_cache = %v, want %v", got, tc.cached)
			}
			if got := body.Metadata["stale"]; got != tc.stale {
				t.Errorf("stale = %v, want %v", got, tc.stale)
			}
			if tc.cached {
				if _, ok := body.Metadata["cached_at"]; !ok {
					t.Error("cached_at is missing from a cached answer")
				}
				if body.Metadata["cache_age_seconds"] == nil {
					t.Error("cache_age_seconds is missing from a cached answer")
				}
			}
			if tc.stale && len(warnings(body.Metadata)) == 0 {
				t.Error("a stale answer carries no warning")
			}
		})
	}
}

// TestTheFakeRecordsWhatItWasAskedFor is what makes the fake an oracle for
// "which backend was actually used": the log has to be trustworthy.
func TestTheFakeRecordsWhatItWasAskedFor(t *testing.T) {
	svc, srv := newStarted(t)

	postSearch(t, srv.URL, SearchRequest{Query: "tuca pelfrey", Page: 1, Limit: 5}, &map[string]any{})

	reqs := svc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("recorded %d requests, want 1", len(reqs))
	}
	if reqs[0].Method != http.MethodPost || reqs[0].Path != "/v1/search" {
		t.Errorf("recorded %+v, want POST /v1/search", reqs[0])
	}
	if reqs[0].Body.Query != "tuca pelfrey" {
		t.Errorf("query = %q, want the queried text", reqs[0].Body.Query)
	}
	if reqs[0].Body.Limit != 5 {
		t.Errorf("limit = %d, want 5", reqs[0].Body.Limit)
	}
	if svc.SearchCalls() != 1 {
		t.Errorf("SearchCalls = %d, want 1", svc.SearchCalls())
	}
}

// TestRequireKeyRefusesAnUncredentialedCaller pins the authentication path:
// the newsroom must be able to tell a rejected credential from a broken one.
func TestRequireKeyRefusesAnUncredentialedCaller(t *testing.T) {
	svc, srv := newStarted(t)
	svc.RequireKey("right-key")

	if status := postSearch(t, srv.URL, SearchRequest{Query: "q", Page: 1}, nil); status != http.StatusUnauthorized {
		t.Fatalf("status without a key = %d, want 401", status)
	}

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/search",
		strings.NewReader(`{"query":"q","page":1}`))
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer right-key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST with a key: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status with the bearer key = %d, want 200", resp.StatusCode)
	}

	// The bare value is accepted too: the newsroom can be configured to send
	// the key in a custom header without a scheme.
	req2, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/search",
		strings.NewReader(`{"query":"q","page":1}`))
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}
	req2.Header.Set("Authorization", "right-key")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("POST with a bare key: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("status with the bare key = %d, want 200", resp2.StatusCode)
	}
}

// TestAnUnknownPathIsNotFound keeps the fake honest about its surface: a test
// that asks for a path the fake does not serve must not be handed a search.
func TestAnUnknownPathIsNotFound(t *testing.T) {
	_, srv := newStarted(t)

	resp, err := http.Get(srv.URL + "/v1/nope")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
}

// TestHealthAndReadyCanBeIndividuallyAbsent pins the partial self-report the
// diagnostics command renders: a service may answer one and not the other.
func TestHealthAndReadyCanBeIndividuallyAbsent(t *testing.T) {
	svc, srv := newStarted(t)

	svc.SetHealth(nil)
	if status := getJSON(t, srv.URL+"/health", &map[string]any{}); status != http.StatusNotFound {
		t.Errorf("health status = %d, want 404", status)
	}
	svc.SetHealth(&Health{Status: "ok"})

	svc.SetReady(nil)
	if status := getJSON(t, srv.URL+"/ready", &map[string]any{}); status != http.StatusNotFound {
		t.Errorf("ready status = %d, want 404", status)
	}
}

// warnings reads the metadata warnings, which arrive as a generic slice once
// they have been through JSON.
func warnings(meta map[string]any) []any {
	list, _ := meta["warnings"].([]any)
	return list
}

func assertField(t *testing.T, body map[string]any, key, want string) {
	t.Helper()
	if got, _ := body[key].(string); got != want {
		t.Errorf("%s = %q, want %q", key, got, want)
	}
}
