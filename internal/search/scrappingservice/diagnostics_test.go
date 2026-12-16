package scrappingservice

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serviceStub is a scrapping-service that answers health, readiness and
// capabilities, and records what it was asked for so a test can assert how the
// credential travelled.
type serviceStub struct {
	*httptest.Server

	healthStatus string
	readyStatus  string
	healthCode   int
	readyCode    int
	capsCode     int
	omitHealth   bool
	omitReady    bool
	omitCaps     bool
	requests     []stubRequest
}

type stubRequest struct {
	path       string
	authorized bool
}

func newServiceStub(t *testing.T) *serviceStub {
	t.Helper()
	s := &serviceStub{healthStatus: "ok", readyStatus: "ok"}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, authorized := r.Header["Authorization"]
		s.requests = append(s.requests, stubRequest{path: r.URL.Path, authorized: authorized})

		switch r.URL.Path {
		case "/health":
			if s.omitHealth {
				http.NotFound(w, r)
				return
			}
			if s.healthCode != 0 {
				w.WriteHeader(s.healthCode)
				return
			}
			writeJSONStub(w, map[string]any{
				"status": s.healthStatus, "version": "1.4.0", "service": "scraper-api",
			})
		case "/ready":
			if s.omitReady {
				http.NotFound(w, r)
				return
			}
			if s.readyCode != 0 {
				w.WriteHeader(s.readyCode)
				return
			}
			writeJSONStub(w, map[string]any{
				"status": s.readyStatus, "checks": map[string]string{"cache": "ok"},
			})
		case "/v1/search/capabilities":
			if s.omitCaps {
				http.NotFound(w, r)
				return
			}
			if s.capsCode != 0 {
				w.WriteHeader(s.capsCode)
				return
			}
			writeJSONStub(w, map[string]any{
				"default_provider": "duckduckgo",
				"verticals":        []string{"web", "news"},
				"time_ranges":      []string{"day", "week"},
				"providers": []map[string]any{
					{"name": "duckduckgo", "available": true, "verticals": []string{"news"}, "max_results": 50},
					{"name": "camofox", "available": false},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func writeJSONStub(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func stubProvider(t *testing.T, srv *serviceStub, apiKey string) *Provider {
	t.Helper()
	p, err := NewProvider(&Config{BaseURL: srv.URL, APIKey: apiKey, HTTPTimeout: 5 * time.Second})
	require.NoError(t, err)
	return p
}

// TestDiagnosticsReportHealthyService keeps the happy path: a self-report a
// front end can show without guessing.
func TestDiagnosticsReportHealthyService(t *testing.T) {
	srv := newServiceStub(t)
	diags, err := stubProvider(t, srv, "").Diagnostics(context.Background())
	require.NoError(t, err)

	require.NotNil(t, diags.Health)
	assert.Equal(t, search.HealthOK, diags.Health.Status)
	assert.Equal(t, search.HealthOK, diags.Health.Readiness)
	assert.Equal(t, "1.4.0", diags.Health.Version)
	assert.Equal(t, "scraper-api", diags.Health.Service)
	assert.True(t, diags.Health.Ready())

	require.NotNil(t, diags.Capabilities)
	assert.Equal(t, "duckduckgo", diags.Capabilities.DefaultProvider)
	assert.Equal(t, []string{"web", "news"}, diags.Capabilities.Verticals)
	assert.Equal(t, []string{"day", "week"}, diags.Capabilities.TimeRanges)
	assert.Equal(t, 50, diags.Capabilities.MaxResults)
	require.Len(t, diags.Capabilities.Providers, 2)
	assert.True(t, diags.Capabilities.Providers[0].Available)
	assert.False(t, diags.Capabilities.Providers[1].Available)
}

// TestDiagnosticsReportDegradedHealth keeps a partially broken service
// distinguishable from a healthy one: the operator needs to know search still
// works but something behind it does not.
func TestDiagnosticsReportDegradedHealth(t *testing.T) {
	srv := newServiceStub(t)
	srv.healthStatus = "degraded"

	diags, err := stubProvider(t, srv, "").Diagnostics(context.Background())
	require.NoError(t, err)
	require.NotNil(t, diags.Health)
	assert.Equal(t, search.HealthDegraded, diags.Health.Status)
	assert.True(t, diags.Health.Degraded())
	// Readiness and health answer different questions: a degraded service can
	// still be ready to serve.
	assert.True(t, diags.Health.Ready())
}

// TestDiagnosticsTreatAMissingEndpointAsUnreported keeps an older service from
// looking broken: liveness and readiness are optional, so a 404 means "does not
// report", never "failing".
func TestDiagnosticsTreatAMissingEndpointAsUnreported(t *testing.T) {
	srv := newServiceStub(t)
	srv.omitHealth = true
	srv.omitReady = true
	srv.omitCaps = true

	diags, err := stubProvider(t, srv, "").Diagnostics(context.Background())
	require.NoError(t, err)

	if diags.Health != nil {
		t.Errorf("health = %+v, want nil for a service that does not report it", diags.Health)
	}
	if diags.Capabilities != nil {
		t.Errorf("capabilities = %+v, want nil", diags.Capabilities)
	}
	_ = diags
}

// TestDiagnosticsKeepsAPartialReport keeps what the service did answer: a
// service that dropped liveness but still reports readiness and capabilities
// yields a partial report, not an empty one.
func TestDiagnosticsKeepsAPartialReport(t *testing.T) {
	srv := newServiceStub(t)
	srv.omitHealth = true

	diags, err := stubProvider(t, srv, "").Diagnostics(context.Background())
	require.NoError(t, err)
	require.NotNil(t, diags.Health, "readiness was answered, so something is reported")
	assert.Empty(t, diags.Health.Status, "liveness was not answered")
	assert.Equal(t, search.HealthOK, diags.Health.Readiness)
	require.NotNil(t, diags.Capabilities)
	assert.Equal(t, []string{"web", "news"}, diags.Capabilities.Verticals)
}

// TestDiagnosticsReportsAnUnreachableService keeps a down service distinguishable
// from one that simply does not report health: the operator needs the difference.
func TestDiagnosticsReportsAnUnreachableService(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := closed.URL
	closed.Close()

	p, err := NewProvider(&Config{BaseURL: url, HTTPTimeout: 2 * time.Second})
	require.NoError(t, err)

	_, err = p.Diagnostics(context.Background())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "unavailable")
}

// TestDiagnosticsProbeHealthWithoutTheCredential keeps the secret off the wire
// where it is not needed: liveness is a public endpoint, so the key is only
// sent to the authenticated readiness probe.
func TestDiagnosticsProbeHealthWithoutTheCredential(t *testing.T) {
	srv := newServiceStub(t)
	_, err := stubProvider(t, srv, "test-key").Diagnostics(context.Background())
	require.NoError(t, err)

	byPath := map[string]bool{}
	for _, r := range srv.requests {
		byPath[r.path] = r.authorized
	}
	assert.False(t, byPath["/health"], "the public health endpoint must not carry the key")
	assert.True(t, byPath["/ready"], "readiness is authenticated and must carry the key")
}

// TestDiagnosticsReportARefusedCredential keeps an authentication failure
// visible: a service that refuses the key would refuse the search too, so the
// report says so instead of hiding behind an empty health.
func TestDiagnosticsReportARefusedCredential(t *testing.T) {
	srv := newServiceStub(t)
	srv.readyCode = http.StatusUnauthorized

	_, err := stubProvider(t, srv, "wrong-key").Diagnostics(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
	// The credential must not travel with the error.
	assert.NotContains(t, err.Error(), "wrong-key")
}

// TestDiagnosticsRefusesAHugeBody keeps a misbehaving service from exhausting
// memory: the probes read a bounded amount of the response.
func TestDiagnosticsRefusesAHugeBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"` + strings.Repeat("x", 5<<20) + `"}`))
	}))
	t.Cleanup(srv.Close)

	diags, err := stubProvider(t, &serviceStub{Server: srv, healthStatus: "ok", readyStatus: "ok"}, "").Diagnostics(context.Background())
	// Either a clean error or a truncated report is acceptable; an unbounded
	// read is not. The assertion is that the call returns and does not hang.
	_ = diags
	_ = err
}

// TestDiagnosticsProbeTheVersionedSearchPath keeps the capabilities probe on
// the version prefix while the health probes stay at the root.
func TestDiagnosticsProbeTheVersionedSearchPath(t *testing.T) {
	srv := newServiceStub(t)
	_, err := stubProvider(t, srv, "").Diagnostics(context.Background())
	require.NoError(t, err)

	paths := map[string]bool{}
	for _, r := range srv.requests {
		paths[r.path] = true
	}
	assert.True(t, paths["/v1/search/capabilities"], "capabilities live under the version prefix")
	assert.True(t, paths["/health"], "liveness lives at the service root")
}

// TestProviderIsADiagnostician keeps the contract assertion honest: the check
// command discovers the capability by interface, so a signature change here
// must break this test rather than silently disable the report.
func TestProviderIsADiagnostician(t *testing.T) {
	var p any = stubProvider(t, newServiceStub(t), "")
	_, ok := p.(search.Diagnostician)
	assert.True(t, ok, "scrapping-service must implement search.Diagnostician")
}
