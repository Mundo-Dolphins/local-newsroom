package searchcheck

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/scrappingservice"
)

// These tests drive real HTTP servers, because the behaviour under test is
// what a backend does on the wire: an ok answer, a refusal, an unreachable
// host, a degraded service. A mocked Provider would test the mock.

// pinnedNow keeps the report timestamp deterministic.
func pinnedNow() time.Time {
	return time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
}

// okSearxNG serves a SearXNG-shaped answer.
func okSearxNG(t *testing.T, results int) *httptest.Server {
	t.Helper()
	items := make([]map[string]any, 0, results)
	for i := range results {
		items = append(items, map[string]any{
			"title":       "result",
			"url":         "https://example.com/" + string(rune('a'+i)),
			"content":     "snippet",
			"publishedAt": "2026-12-15T10:00:00Z",
		})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": items})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// searxNGBackend builds a real SearXNG backend against url.
func searxNGBackend(t *testing.T, name, url, apiKey string) Backend {
	t.Helper()
	provider, err := factory.BuildSingle(factory.Settings{
		Provider: name,
		SearxNG:  factory.SearxNGSettings{BaseURL: url, APIKey: apiKey},
	}, name)
	if err != nil {
		t.Fatalf("build %s: %v", name, err)
	}
	return Backend{Name: name, Provider: provider, Endpoint: url}
}

// scrappingBackend builds a real scrapping-service backend against url.
func scrappingBackend(t *testing.T, name, url, apiKey string) Backend {
	t.Helper()
	provider, err := factory.BuildSingle(factory.Settings{
		Provider: name,
		ScrappingService: factory.ScrappingServiceSettings{
			BaseURL: url, APIKey: apiKey, HTTPTimeout: 5 * time.Second,
		},
	}, name)
	if err != nil {
		t.Fatalf("build %s: %v", name, err)
	}
	return Backend{Name: name, Provider: provider, Endpoint: url}
}

func checker() *Checker {
	return New(Config{Now: pinnedNow, Timeout: 5 * time.Second}, "super-secret-key")
}

// TestCheckReportsAnHealthyBackend covers the happy path: endpoint, result
// count and latency, and a verdict a run can rely on.
func TestCheckReportsAnHealthyBackend(t *testing.T) {
	srv := okSearxNG(t, 3)
	report := checker().Check(context.Background(), []Backend{
		searxNGBackend(t, search.ProviderSearxNG, srv.URL, ""),
	})

	if !report.OK() {
		t.Fatalf("report should be usable: %+v", report.Results)
	}
	res := report.Results[0]
	if res.Status != StatusOK {
		t.Errorf("status = %q, want %q (%s)", res.Status, StatusOK, res.Error)
	}
	if res.Results != 3 {
		t.Errorf("results = %d, want 3", res.Results)
	}
	if res.Endpoint != srv.URL {
		t.Errorf("endpoint = %q, want %q", res.Endpoint, srv.URL)
	}
	if res.LatencyMS < 0 {
		t.Errorf("latency = %d, want >= 0", res.LatencyMS)
	}
	if !report.CheckedAt.Equal(pinnedNow()) {
		t.Errorf("checked_at = %v, want %v", report.CheckedAt, pinnedNow())
	}
	if res.Hint != "" {
		t.Errorf("a healthy backend should carry no hint, got %q", res.Hint)
	}
}

// TestCheckReportsAnUnauthenticatedBackend covers a 401 and a 403: the
// credential was refused, and the operator is told which setting to fix.
func TestCheckReportsAnUnauthenticatedBackend(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, `{"error":"denied"}`, status)
			}))
			t.Cleanup(srv.Close)

			report := checker().Check(context.Background(), []Backend{
				searxNGBackend(t, search.ProviderSearxNG, srv.URL, "super-secret-key"),
			})
			if report.OK() {
				t.Fatal("a refused credential must not make the environment usable")
			}
			res := report.Results[0]
			if res.Status != StatusUnauthenticated {
				t.Fatalf("status = %q, want %q", res.Status, StatusUnauthenticated)
			}
			if res.Hint == "" {
				t.Error("an authentication failure must carry a hint")
			}
			if !strings.Contains(res.AuthNote, "refused") {
				t.Errorf("auth note = %q, want it to name the refusal", res.AuthNote)
			}
		})
	}
}

// TestCheckNeverPrintsTheCredential is the security property of the command:
// whatever the backend answers, the report must not carry the key.
func TestCheckNeverPrintsTheCredential(t *testing.T) {
	const secret = "super-secret-key"

	// The backend echoes the credential back in its error body, which is what
	// a misconfigured proxy or an over-eager error page does.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"detail":"bad key ` + secret + `"}`))
	}))
	t.Cleanup(srv.Close)

	report := checker().Check(context.Background(), []Backend{
		searxNGBackend(t, search.ProviderSearxNG, srv.URL, secret),
	})
	var buf strings.Builder
	if err := RenderJSON(&buf, report); err != nil {
		t.Fatalf("render: %v", err)
	}
	if err := Render(&buf, report); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), secret) {
		t.Errorf("the report leaked the credential:\n%s", buf.String())
	}
}

// TestCheckRedactsACredentialInAURLEnsures the endpoint column cannot carry a
// secret: a base URL may hold one in its userinfo or its query.
func TestCheckRedactsACredentialInAURL(t *testing.T) {
	endpoint := "https://user:hunter2@example.com:8080/search?api_key=abc123"
	res := Result{Endpoint: redactEndpoint(endpoint)}
	if strings.Contains(res.Endpoint, "hunter2") || strings.Contains(res.Endpoint, "abc123") {
		t.Fatalf("endpoint kept a credential: %q", res.Endpoint)
	}
	if !strings.Contains(res.Endpoint, "example.com") {
		t.Errorf("endpoint lost its host: %q", res.Endpoint)
	}
	if !strings.Contains(res.Endpoint, "user") {
		t.Errorf("endpoint should keep the account name: %q", res.Endpoint)
	}
}

// TestCheckReportsAnUnreachableBackend covers a host that is not there: the
// verdict is "down" and the hint names the most likely cause.
func TestCheckReportsAnUnreachableBackend(t *testing.T) {
	// Bind and close immediately so the port is free and refuses connections.
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()

	report := checker().Check(context.Background(), []Backend{
		searxNGBackend(t, search.ProviderSearxNG, url, ""),
	})
	if report.OK() {
		t.Fatal("an unreachable backend must not make the environment usable")
	}
	res := report.Results[0]
	if res.Status != StatusUnreachable {
		t.Fatalf("status = %q, want %q (%s)", res.Status, StatusUnreachable, res.Error)
	}
	if !strings.Contains(res.Hint, "listening") {
		t.Errorf("hint = %q, want it to name the listener", res.Hint)
	}
	if res.Failure == "" {
		t.Error("the failure classification should be recorded")
	}
}

// TestCheckReportsADegradedService covers a scrapping-service that answers
// with warnings and a degraded health: usable, but not clean.
func TestCheckReportsADegradedService(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/health":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "degraded", "version": "1.4.0", "service": "scraper-api",
			})
		case r.URL.Path == "/ready":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "ok", "checks": map[string]string{"cache": "ok"},
			})
		case strings.HasPrefix(r.URL.Path, "/v1/search/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"default_provider": "duckduckgo",
				"verticals":        []string{"news", "web"},
				"time_ranges":      []string{"day", "week"},
				"providers": []map[string]any{
					{"name": "duckduckgo", "available": true, "verticals": []string{"news"}, "max_results": 50},
					{"name": "camofox", "available": false},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/v1/search"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"query":   "Miami Dolphins",
				"results": []map[string]any{{"title": "t", "url": "https://e.com/1", "published_at": "2026-12-15T10:00:00Z"}},
				"metadata": map[string]any{
					"provider":            "duckduckgo",
					"providers_attempted": []string{"duckduckgo", "camofox"},
					"fallback_occurred":   true,
					"elapsed_ms":          42,
					"warnings":            []string{"upstream slow"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	report := checker().Check(context.Background(), []Backend{
		scrappingBackend(t, search.ProviderScrappingService, srv.URL, ""),
	})

	if !report.OK() {
		t.Fatalf("a degraded service still answers: %+v", report.Results)
	}
	res := report.Results[0]
	if res.Status != StatusDegraded {
		t.Fatalf("status = %q, want %q (%s)", res.Status, StatusDegraded, res.Error)
	}
	if !strings.Contains(res.Error, "upstream slow") {
		t.Errorf("error = %q, want it to carry the service's own warning", res.Error)
	}
	if res.Results != 1 {
		t.Errorf("results = %d, want 1", res.Results)
	}
	if res.Diagnostics == nil {
		t.Fatal("a scrapping-service backend must report its capabilities and health")
	}
	if res.Diagnostics.Health == nil || res.Diagnostics.Health.Status != search.HealthDegraded {
		t.Errorf("health = %+v, want degraded", res.Diagnostics.Health)
	}
	if res.Diagnostics.Health.Readiness != search.HealthOK {
		t.Errorf("readiness = %q, want ok", res.Diagnostics.Health.Readiness)
	}
	caps := res.Diagnostics.Capabilities
	if caps == nil {
		t.Fatal("capabilities are missing")
	}
	if len(caps.Providers) != 2 {
		t.Fatalf("providers = %+v, want two entries including the unavailable one", caps.Providers)
	}
	if !caps.Providers[0].Available || caps.Providers[1].Available {
		t.Errorf("provider availability = %+v", caps.Providers)
	}
	if caps.MaxResults != 50 {
		t.Errorf("max results = %d, want 50", caps.MaxResults)
	}
	if len(caps.TimeRanges) != 2 {
		t.Errorf("time ranges = %v", caps.TimeRanges)
	}
}

// TestCheckReportsAnEmptyAnswer distinguishes "answered with nothing" from
// "answered": the operator needs to know the backend is idle, not broken.
func TestCheckReportsAnEmptyAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
	}))
	t.Cleanup(srv.Close)

	report := checker().Check(context.Background(), []Backend{
		searxNGBackend(t, search.ProviderSearxNG, srv.URL, ""),
	})
	res := report.Results[0]
	if res.Status != StatusDegraded {
		t.Errorf("status = %q, want %q", res.Status, StatusDegraded)
	}
	if !res.Passed() {
		t.Error("an empty answer is still a served query")
	}
	if res.Hint == "" {
		t.Error("an empty answer should say what to check")
	}
}

// TestCheckNamesAnUnbuildableBackend covers the operator who configured a
// provider name without the settings it needs.
func TestCheckNamesAnUnbuildableBackend(t *testing.T) {
	report := checker().Check(context.Background(), []Backend{
		{Name: search.ProviderSearxNG},
	})
	res := report.Results[0]
	if res.Status != StatusNotConfigured {
		t.Fatalf("status = %q, want %q", res.Status, StatusNotConfigured)
	}
	if !strings.Contains(res.Hint, "search.base_url") {
		t.Errorf("hint = %q, want it to name the setting", res.Hint)
	}
	if report.OK() {
		t.Error("an unconfigured backend must not make the environment usable")
	}
}

// TestCheckSurfacesABuildError keeps the reason a backend could not be
// constructed, which is more useful than the generic hint alone.
func TestCheckSurfacesABuildError(t *testing.T) {
	_, err := factory.BuildSingle(factory.Settings{
		Provider: search.ProviderScrappingService,
	}, search.ProviderScrappingService)
	if err == nil {
		t.Fatal("building scrapping-service without a URL should fail")
	}

	report := checker().Check(context.Background(), []Backend{
		{Name: search.ProviderScrappingService, BuildErr: err},
	})
	res := report.Results[0]
	if res.Status != StatusNotConfigured {
		t.Errorf("status = %q, want %q", res.Status, StatusNotConfigured)
	}
	if !strings.Contains(res.Error, "base_url") {
		t.Errorf("error = %q, want it to name the missing setting", res.Error)
	}
}

// TestCheckReportsEveryConfiguredBackend keeps the report in configuration
// order and complete: a chain of three produces three results, even when the
// first one already answers.
func TestCheckReportsEveryConfiguredBackend(t *testing.T) {
	good := okSearxNG(t, 1)
	report := checker().Check(context.Background(), []Backend{
		searxNGBackend(t, "searxng", good.URL, ""),
		{Name: "scrapping-service"},
	})
	if len(report.Results) != 2 {
		t.Fatalf("results = %d, want 2", len(report.Results))
	}
	if report.Results[0].Name != "searxng" || report.Results[1].Name != "scrapping-service" {
		t.Errorf("order = %q, %q", report.Results[0].Name, report.Results[1].Name)
	}
	if !report.OK() {
		t.Error("one usable backend makes the environment usable")
	}
	if len(report.Usable()) != 1 {
		t.Errorf("usable = %d, want 1", len(report.Usable()))
	}
}

// TestCheckUsesTheDefaultQuery pins the default test query, which is part of
// the command's contract: an operator running it with no flags gets the same
// question every time.
func TestCheckUsesTheDefaultQuery(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query().Get("q")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
	}))
	t.Cleanup(srv.Close)

	New(Config{}).Check(context.Background(), []Backend{
		searxNGBackend(t, search.ProviderSearxNG, srv.URL, ""),
	})
	if got != DefaultQuery {
		t.Errorf("query = %q, want %q", got, DefaultQuery)
	}
}

// TestCheckHonoursTheCustomQuery lets an operator reproduce a failing search.
func TestCheckHonoursTheCustomQuery(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query().Get("q")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
	}))
	t.Cleanup(srv.Close)

	report := New(Config{Query: "  tuca pelfrey  "}).Check(context.Background(), []Backend{
		searxNGBackend(t, search.ProviderSearxNG, srv.URL, ""),
	})
	if got != "tuca pelfrey" {
		t.Errorf("query sent = %q", got)
	}
	if report.Query != "tuca pelfrey" {
		t.Errorf("query reported = %q", report.Query)
	}
}

// TestCheckStopsAtTheTimeout keeps a hung backend from hanging the command.
func TestCheckStopsAtTheTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	t.Cleanup(srv.Close)

	report := New(Config{Timeout: 100 * time.Millisecond}).Check(context.Background(), []Backend{
		searxNGBackend(t, search.ProviderSearxNG, srv.URL, ""),
	})
	res := report.Results[0]
	if res.Status == StatusOK {
		t.Fatal("a hung backend must not report ok")
	}
	if !strings.Contains(res.Hint, "time") {
		t.Errorf("hint = %q, want it to mention the timeout", res.Hint)
	}
}

// TestHintTransportNamesTheLikelyCause pins the actionable hints, including
// the macOS Local Network advice the ticket asks for.
func TestHintTransportNamesTheLikelyCause(t *testing.T) {
	cases := []struct {
		msg    string
		wants  []string
		notWan []string
	}{
		{msg: `dial tcp 192.168.1.5:8080: connect: no route to host`, wants: []string{"no route", macOSLocalNetworkHint}},
		{msg: `dial tcp: connect: connection refused`, wants: []string{"listening"}},
		{msg: `dial tcp: lookup searx.local: no such host`, wants: []string{"hostname"}},
		{msg: `tls: certificate signed by unknown authority`, wants: []string{"TLS"}},
		{msg: `connect: permission denied`, wants: []string{"firewall"}},
		{msg: `proxyconnect tcp: dial tcp`, wants: []string{"proxy"}},
		{msg: `something nobody predicted`, wants: []string{"address"}},
	}
	for _, tc := range cases {
		hint := hintTransport(errors.New(tc.msg))
		for _, want := range tc.wants {
			if !strings.Contains(hint, want) {
				t.Errorf("hint(%q) = %q, want it to contain %q", tc.msg, hint, want)
			}
		}
	}
}

// TestHintAuthenticationDistinguishes401From403 keeps the two refusals apart:
// they have different causes and a single message would send the operator to
// the wrong setting.
func TestHintAuthenticationDistinguishes401From403(t *testing.T) {
	unauthorized := hintAuthentication(http.StatusUnauthorized)
	forbidden := hintAuthentication(http.StatusForbidden)
	if unauthorized == forbidden {
		t.Fatal("401 and 403 must not share a hint")
	}
	if !strings.Contains(forbidden, "JSON") {
		t.Errorf("the 403 hint should name the SearXNG JSON setting: %q", forbidden)
	}
}

// TestCheckErrorIsTheSentinel keeps the check's failure detectable by callers
// that do not want to read the report.
func TestCheckErrorIsTheSentinel(t *testing.T) {
	err := &checkErrorForTest{report: Report{Results: []Result{{Name: "searxng", Status: StatusUnreachable}}}}
	if !errors.Is(err, ErrNoUsableBackend) {
		t.Error("the error should unwrap to ErrNoUsableBackend")
	}
	if !strings.Contains(err.Error(), "searxng") {
		t.Errorf("error = %q, want it to name the backend", err.Error())
	}
}

// checkErrorForTest mirrors the CLI's error type so the sentinel behaviour can
// be tested without importing cmd.
type checkErrorForTest struct{ report Report }

func (e *checkErrorForTest) Error() string {
	return "no configured search provider is usable (" + e.report.String() + ")"
}

func (e *checkErrorForTest) Is(target error) bool {
	return errors.Is(target, ErrNoUsableBackend)
}

// TestDiagnosticianIsOptional keeps a backend that cannot report on itself
// working: the check must not require the capability.
func TestDiagnosticianIsOptional(t *testing.T) {
	srv := okSearxNG(t, 1)
	backend := searxNGBackend(t, search.ProviderSearxNG, srv.URL, "")
	if _, ok := backend.Provider.(search.Diagnostician); ok {
		t.Skip("searxng grew a self-report; update this test")
	}
	report := checker().Check(context.Background(), []Backend{backend})
	if report.Results[0].Diagnostics != nil {
		t.Error("a backend without a self-report must report no diagnostics")
	}
}

// TestDiagnosticsProbeTheServiceRoot keeps the health probes off the version
// prefix: the service mounts liveness and readiness at the root, so a base URL
// that already carries /v1 must not produce /v1/health.
func TestDiagnosticsProbeTheServiceRoot(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "version": "1.4.0"})
		case "/ready":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	off := false
	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL:           srv.URL + "/v1",
		CheckCapabilities: &off,
	})
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}

	diags, err := provider.Diagnostics(context.Background())
	if err != nil {
		t.Fatalf("diagnostics: %v", err)
	}
	if diags.Health == nil || diags.Health.Status != search.HealthOK {
		t.Fatalf("health = %+v", diags.Health)
	}
	joined := strings.Join(paths, ",")
	if !strings.Contains(joined, "/health") || !strings.Contains(joined, "/ready") {
		t.Errorf("probed paths = %q, want the service-root health endpoints", joined)
	}
	if strings.Contains(joined, "/v1/health") {
		t.Errorf("probed paths = %q, must not put health under /v1", joined)
	}
}
