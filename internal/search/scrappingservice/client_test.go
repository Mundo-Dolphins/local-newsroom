package scrappingservice_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/scrappingservice"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// capturedRequest records what the adapter sent, so tests can assert on the
// wire shape rather than on internal state.
type capturedRequest struct {
	Path    string
	Method  string
	Body    map[string]any
	Header  http.Header
	rawBody []byte
}

// testServer is an httptest server that records requests and answers from a
// queued handler.
type testServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []capturedRequest
}

func newServer(t *testing.T, handler http.HandlerFunc) *testServer {
	t.Helper()
	ts := &testServer{}
	ts.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := capturedRequest{Path: r.URL.Path, Method: r.Method, Header: r.Header.Clone()}
		if r.Body != nil {
			body, _ := io.ReadAll(r.Body)
			rec.rawBody = body
			if len(body) > 0 {
				_ = json.Unmarshal(body, &rec.Body)
			}
			// Put the body back: handlers downstream read it too.
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		ts.mu.Lock()
		ts.requests = append(ts.requests, rec)
		ts.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func (ts *testServer) captured() []capturedRequest {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return append([]capturedRequest(nil), ts.requests...)
}

func (ts *testServer) lastBody() map[string]any {
	reqs := ts.captured()
	if len(reqs) == 0 {
		return nil
	}
	return reqs[len(reqs)-1].Body
}

// --- helpers ------------------------------------------------------------

func ptr[T any](v T) *T { return &v }

func respond(t *testing.T, w http.ResponseWriter, status int, body string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// capabilitiesOK is a capabilities report that supports everything the tests
// ask for, so a test about something else is not derailed by the probe.
const capabilitiesOK = `{
  "default_provider": "auto",
  "providers": [{"name":"searxng","available":true,"verticals":["web","news"],"time_ranges":["day","week","month","year"],"max_results":100}],
  "verticals": ["web","news","images"],
  "time_ranges": ["day","week","month","year"]
}`

func capabilitiesHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, capabilitiesOK)
}

// oneResult answers with a single result and no further pages.
const oneResult = `{
  "query": "dolphins",
  "results": [{
    "title": "Dolphins sign receiver",
    "url": "https://example.com/dolphins",
    "snippet": "Miami agreed terms.",
    "rank": 1,
    "vertical": "news",
    "source": "google",
    "provider": "searxng",
    "published_at": "2026-03-01T09:00:00Z"
  }],
  "pagination": {"page": 1, "has_more": false, "total_pages": 1, "total_results": 1},
  "metadata": {"provider": "searxng", "providers_attempted": ["searxng"], "elapsed_ms": 42}
}`

func newProvider(t *testing.T, baseURL string) *scrappingservice.Provider {
	t.Helper()
	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{BaseURL: baseURL})
	require.NoError(t, err)
	return provider
}

// ---------------------------------------------------------------------------
// Request mapping
// ---------------------------------------------------------------------------

func TestSearchMapsRequestToServiceContract(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		capabilitiesHandler(w, r)
	})
	provider := newProvider(t, srv.URL)

	_, err := provider.Search(context.Background(), search.Request{
		Query:     "dolphins",
		Language:  "es",
		TimeRange: "last_week",
		Limit:     10,
	})
	require.NoError(t, err)

	// The capabilities probe is a GET; the search itself is a POST.
	var searchReq capturedRequest
	for _, req := range srv.captured() {
		if req.Path == "/v1/search" {
			searchReq = req
		}
	}
	require.NotNil(t, searchReq.Body, "a POST /v1/search must have been sent")

	assert.Equal(t, "dolphins", searchReq.Body["query"])
	assert.Equal(t, "es", searchReq.Body["language"])
	// The newsroom's "last_week" is the service's "week".
	assert.Equal(t, "week", searchReq.Body["time_range"])
	assert.Equal(t, float64(10), searchReq.Body["limit"])
	assert.Equal(t, float64(1), searchReq.Body["page"])
	// Discovery cares about general pages and current reporting.
	assert.Equal(t, []any{"web", "news"}, searchReq.Body["verticals"])
	// auto lets the service route by capability and fall back.
	assert.Equal(t, "auto", searchReq.Body["provider"])
}

func TestSearchOmitsUnsetOptionalFields(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		capabilitiesHandler(w, r)
	})
	provider := newProvider(t, srv.URL)

	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)

	body := srv.lastBody()
	for _, field := range []string{"language", "time_range", "safe_search"} {
		_, present := body[field]
		assert.False(t, present, "%s must be absent, not null: the service forbids unexpected semantics", field)
	}
}

func TestSearchBaseURLWithV1SuffixIsNotDoubled(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		capabilitiesHandler(w, r)
	})
	// An existing deployment may already document its URLs with the prefix.
	provider := newProvider(t, srv.URL+"/v1")

	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)

	paths := map[string]bool{}
	for _, req := range srv.captured() {
		paths[req.Path] = true
	}
	assert.True(t, paths["/v1/search"], "paths: %v", paths)
	assert.False(t, paths["/v1/v1/search"])
}

func TestSearchValidatesRequest(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("no request should be sent for an invalid query")
	})
	provider := newProvider(t, srv.URL)

	for _, query := range []string{"", "   ", "\t\n"} {
		_, err := provider.Search(context.Background(), search.Request{Query: query})
		require.Error(t, err, "query %q must be rejected", query)
		assert.Len(t, srv.captured(), 0)
	}
}

// ---------------------------------------------------------------------------
// Response mapping
// ---------------------------------------------------------------------------

func TestSearchMapsResponseToSearchResults(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search" {
			respond(t, w, http.StatusOK, oneResult)
			return
		}
		capabilitiesHandler(w, r)
	})
	provider := newProvider(t, srv.URL)

	resp, err := provider.Search(context.Background(), search.Request{Query: "dolphins"})
	require.NoError(t, err)

	assert.Equal(t, "dolphins", resp.OriginalQuery)
	require.Len(t, resp.Results, 1)

	got := resp.Results[0]
	assert.Equal(t, "https://example.com/dolphins", got.URL)
	require.NotNil(t, got.Title)
	assert.Equal(t, "Dolphins sign receiver", *got.Title)
	require.NotNil(t, got.Snippet)
	assert.Equal(t, "Miami agreed terms.", *got.Snippet)
	assert.Equal(t, 1, got.Rank, "rank is 1-based")
	require.NotNil(t, got.PublishedAt)
	assert.Equal(t, 2026, got.PublishedAt.Year())
	assert.Equal(t, "example.com", got.SourceDomain)
	// Both the provider and the underlying source are provenance.
	assert.Equal(t, "searxng/google", got.ProviderName)
}

func TestSearchResultsAreNeverNil(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search" {
			respond(t, w, http.StatusOK, `{"query":"q","results":[],"pagination":{},"metadata":{"provider":"auto"}}`)
			return
		}
		capabilitiesHandler(w, r)
	})
	provider := newProvider(t, srv.URL)

	resp, err := provider.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)
	assert.NotNil(t, resp.Results, "downstream code ranges over Results without a nil check")
	assert.Empty(t, resp.Results)
}

func TestSearchEmptyStringFieldsBecomeNil(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search" {
			respond(t, w, http.StatusOK, `{
			  "query":"q",
			  "results":[{"title":"","url":"https://example.com","snippet":"","rank":1,"vertical":"web","provider":"searxng"}],
			  "pagination":{"has_more":false},"metadata":{"provider":"searxng"}}`)
			return
		}
		capabilitiesHandler(w, r)
	})
	provider := newProvider(t, srv.URL)

	resp, err := provider.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)
	require.Len(t, resp.Results, 1)
	// "not reported" and "reported empty" must look the same downstream.
	assert.Nil(t, resp.Results[0].Title)
	assert.Nil(t, resp.Results[0].Snippet)
}

func TestSearchProviderInfoCarriesServiceMetadata(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search" {
			respond(t, w, http.StatusOK, `{
			  "query":"q",
			  "results":[],
			  "pagination":{},
			  "metadata":{
			    "provider":"camofox",
			    "providers_attempted":["searxng","camofox"],
			    "fallback_occurred":true,
			    "from_cache":true,
			    "stale":true,
			    "elapsed_ms":128,
			    "warnings":["searxng timed out"],
			    "degraded_capabilities":["time_range"]
			  }}`)
			return
		}
		capabilitiesHandler(w, r)
	})
	provider := newProvider(t, srv.URL)

	resp, err := provider.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)

	// The keys are the contract's vocabulary, not the service's wire names:
	// a consumer reads provenance in one vocabulary whichever backend answered.
	assert.Equal(t, "camofox", resp.ProviderInfo[search.InfoProvider])
	assert.Equal(t, "searxng, camofox", resp.ProviderInfo[search.InfoAttempted])
	assert.Equal(t, "true", resp.ProviderInfo[search.InfoFallback])
	assert.Equal(t, "true", resp.ProviderInfo[search.InfoFromCache])
	assert.Equal(t, "true", resp.ProviderInfo[search.InfoStale])
	assert.Equal(t, "128", resp.ProviderInfo[search.InfoElapsedMS])
	assert.Equal(t, "searxng timed out", resp.ProviderInfo[search.InfoWarnings])
	assert.Equal(t, "time_range", resp.ProviderInfo["degraded_capabilities"])
}

func TestSearchReportsWhenCapabilitiesAreUnavailable(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		// An older service has no capabilities endpoint at all.
		if r.URL.Path == "/v1/search" {
			respond(t, w, http.StatusOK, oneResult)
			return
		}
		respond(t, w, http.StatusNotFound, `{"error":{"type":"not_found","message":"nope"}}`)
	})
	provider := newProvider(t, srv.URL)

	resp, err := provider.Search(context.Background(), search.Request{Query: "dolphins"})
	require.NoError(t, err, "a missing capabilities endpoint must not break discovery")
	require.Len(t, resp.Results, 1)
	assert.Equal(t, "unavailable", resp.ProviderInfo["capabilities"])
}

// ---------------------------------------------------------------------------
// Paging
// ---------------------------------------------------------------------------

// itoa formats a number for building synthetic responses.
func itoa(n int) string { return strconv.Itoa(n) }

// resultJSON builds one synthetic result.
func resultJSON(n int) string {
	return `{"title":"r` + itoa(n) + `","url":"https://example.com/` + itoa(n) +
		`","rank":1,"vertical":"web","provider":"searxng"}`
}

// pagedHandler serves `total` synthetic results in pages of whatever size the
// client asks for, reporting has_more honestly. It behaves like a provider
// that paginates, which is what the paging tests need to exercise.
func pagedHandler(t *testing.T, total int, mu *sync.Mutex, seen *[]int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/search" {
			capabilitiesHandler(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("search body is not JSON: %v", err)
		}
		page := int(req["page"].(float64))
		size := int(req["limit"].(float64))

		mu.Lock()
		*seen = append(*seen, size)
		mu.Unlock()

		start := (page - 1) * size
		results := make([]string, 0, size)
		for i := start; i < total && len(results) < size; i++ {
			results = append(results, resultJSON(i+1))
		}
		hasMore := start+len(results) < total

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"query":"q","results":[`+strings.Join(results, ",")+
			`],"pagination":{"page":`+itoa(page)+`,"has_more":`+boolText(hasMore)+`},`+
			`"metadata":{"provider":"searxng"}}`)
	}
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func TestSearchStopsAfterOnePageWhenTheLimitFits(t *testing.T) {
	var mu sync.Mutex
	var sizes []int
	srv := newServer(t, pagedHandler(t, 10, &mu, &sizes))
	provider := newProvider(t, srv.URL)

	resp, err := provider.Search(context.Background(), search.Request{Query: "q", Limit: 3})
	require.NoError(t, err)

	require.Len(t, resp.Results, 3)
	assert.Equal(t, []int{3}, sizes, "a limit that fits one page costs one request")
	for i, r := range resp.Results {
		assert.Equal(t, i+1, r.Rank, "rank is 1-based and continuous")
	}
}

func TestSearchNeverExceedsTheRequestedLimit(t *testing.T) {
	var mu sync.Mutex
	var sizes []int
	srv := newServer(t, pagedHandler(t, 250, &mu, &sizes))
	provider := newProvider(t, srv.URL)

	resp, err := provider.Search(context.Background(), search.Request{Query: "q", Limit: 150})
	require.NoError(t, err)

	assert.Len(t, resp.Results, 150, "the adapter must not return more than Limit")
	assert.GreaterOrEqual(t, len(sizes), 2, "a limit above one page is satisfied by paging")
	for i, r := range resp.Results {
		assert.Equal(t, i+1, r.Rank)
	}
}

func TestSearchStopsWhenTheServiceRunsOutOfResults(t *testing.T) {
	var mu sync.Mutex
	var sizes []int
	srv := newServer(t, pagedHandler(t, 100, &mu, &sizes))
	provider := newProvider(t, srv.URL)

	resp, err := provider.Search(context.Background(), search.Request{Query: "q", Limit: 500})
	require.NoError(t, err)

	assert.Len(t, resp.Results, 100, "the limit is capped by what the service has")
	assert.Equal(t, []int{100}, sizes, "has_more=false ends paging immediately")
}

func TestSearchCapsPageSizeAtTheServiceMaximum(t *testing.T) {
	var mu sync.Mutex
	var sizes []int
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search/capabilities" {
			// The routed provider caps each request at 25 results.
			respond(t, w, http.StatusOK, `{
			  "default_provider":"auto",
			  "providers":[{"name":"searxng","available":true,"verticals":["web","news"],"time_ranges":["day","week","month","year"],"max_results":25}],
			  "verticals":["web","news"],"time_ranges":["day","week","month","year"]}`)
			return
		}
		pagedHandler(t, 10, &mu, &sizes)(w, r)
	})
	provider := newProvider(t, srv.URL)

	_, err := provider.Search(context.Background(), search.Request{Query: "q", Limit: 100})
	require.NoError(t, err)

	require.NotEmpty(t, sizes)
	for _, size := range sizes {
		assert.LessOrEqual(t, size, 25, "the service's per-request cap must be honoured")
	}
}

func TestSearchPagesWhenTheProviderUnderDelivers(t *testing.T) {
	// A routed provider can return fewer results than asked for while still
	// reporting more. Stopping at the first short page would hand back fewer
	// results than the caller asked for, so paging continues.
	var pages []int
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/search" {
			capabilitiesHandler(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		page := int(req["page"].(float64))
		pages = append(pages, page)
		if page == 1 {
			respond(t, w, http.StatusOK, `{"query":"q","results":[`+resultJSON(1)+`],`+
				`"pagination":{"page":1,"has_more":true},"metadata":{"provider":"searxng"}}`)
			return
		}
		respond(t, w, http.StatusOK, `{"query":"q","results":[`+resultJSON(2)+`],`+
			`"pagination":{"page":2,"has_more":false},"metadata":{"provider":"searxng"}}`)
	})
	provider := newProvider(t, srv.URL)

	resp, err := provider.Search(context.Background(), search.Request{Query: "q", Limit: 5})
	require.NoError(t, err)
	assert.Equal(t, []int{1, 2}, pages)
	require.Len(t, resp.Results, 2)
	assert.Equal(t, []int{1, 2}, []int{resp.Results[0].Rank, resp.Results[1].Rank})
}

func TestSearchStopsAtMaxPages(t *testing.T) {
	// A service that keeps reporting more results must not turn one Search
	// into an unbounded number of requests.
	var pages int
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/search" {
			capabilitiesHandler(w, r)
			return
		}
		pages++
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		page := int(req["page"].(float64))
		respond(t, w, http.StatusOK, `{"query":"q","results":[`+resultJSON(page)+`],`+
			`"pagination":{"page":`+itoa(page)+`,"has_more":true},"metadata":{"provider":"searxng"}}`)
	})

	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL: srv.URL,
		// One result per page, so every page is "short" but never empty.
		ResultsPerPage: 1,
		MaxPages:       3,
	})
	require.NoError(t, err)

	resp, err := provider.Search(context.Background(), search.Request{Query: "q", Limit: 50})
	require.NoError(t, err)
	assert.Equal(t, 3, pages, "MaxPages bounds the work one Search can do")
	assert.Len(t, resp.Results, 3)
}

func TestSearchSendsBearerAuth(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		capabilitiesHandler(w, r)
	})

	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL: srv.URL,
		APIKey:  "s3cret",
	})
	require.NoError(t, err)

	_, err = provider.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)

	var searchReq capturedRequest
	for _, req := range srv.captured() {
		if req.Path == "/v1/search" {
			searchReq = req
		}
	}
	assert.Equal(t, "Bearer s3cret", searchReq.Header.Get("Authorization"))
}

func TestSearchCustomHeaderSendsTheRawKey(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		capabilitiesHandler(w, r)
	})

	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL:   srv.URL,
		APIKey:    "s3cret",
		APIHeader: "X-Api-Key",
	})
	require.NoError(t, err)

	_, err = provider.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)

	var searchReq capturedRequest
	for _, req := range srv.captured() {
		if req.Path == "/v1/search" {
			searchReq = req
		}
	}
	assert.Equal(t, "s3cret", searchReq.Header.Get("X-Api-Key"))
	assert.Empty(t, searchReq.Header.Get("Authorization"))
}

func TestSearchNeverLeaksTheKey(t *testing.T) {
	const key = "super-secret-key"
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search" {
			respond(t, w, http.StatusInternalServerError, `{"error":{"type":"internal_error","message":"boom"}}`)
			return
		}
		respond(t, w, http.StatusNotFound, `{}`)
	})

	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL:       srv.URL,
		APIKey:        key,
		RetryAttempts: 1,
	})
	require.NoError(t, err)

	_, err = provider.Search(context.Background(), search.Request{Query: "q"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), key, "a failure message must never carry the credential")
}

func TestSearchWithoutCredentialsSendsNoAuthHeader(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		capabilitiesHandler(w, r)
	})
	provider := newProvider(t, srv.URL)

	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)

	for _, req := range srv.captured() {
		assert.Empty(t, req.Header.Get("Authorization"), "%s must be unauthenticated", req.Path)
	}
}

// ---------------------------------------------------------------------------
// Error classes
// ---------------------------------------------------------------------------

func TestSearchMapsServiceErrorClasses(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		body     string
		wantType scrappingservice.ErrorType
		retry    bool
	}{
		{
			name:     "validation error",
			status:   http.StatusBadRequest,
			body:     `{"error":{"type":"validation_error","message":"query too long"}}`,
			wantType: scrappingservice.TypeValidation,
		},
		{
			name:     "authentication error",
			status:   http.StatusUnauthorized,
			body:     `{"error":{"type":"authentication_error","message":"missing Authorization header"}}`,
			wantType: scrappingservice.TypeAuthentication,
		},
		{
			name:     "rate limited",
			status:   http.StatusTooManyRequests,
			body:     `{"error":{"type":"rate_limited","message":"slow down"}}`,
			wantType: scrappingservice.TypeRateLimited,
		},
		{
			name:     "unsupported capability",
			status:   http.StatusBadRequest,
			body:     `{"error":{"type":"unsupported_search_capability","message":"no provider supports images"}}`,
			wantType: scrappingservice.TypeUnsupportedCapability,
		},
		{
			name:     "no provider available",
			status:   http.StatusServiceUnavailable,
			body:     `{"error":{"type":"no_provider_available","message":"none healthy"}}`,
			wantType: scrappingservice.TypeNoProviderAvailable,
			retry:    true,
		},
		{
			name:     "provider timeout",
			status:   http.StatusGatewayTimeout,
			body:     `{"error":{"type":"search_provider_timeout","message":"upstream slow"}}`,
			wantType: scrappingservice.TypeProviderTimeout,
			retry:    true,
		},
		{
			name:     "invalid provider response",
			status:   http.StatusBadGateway,
			body:     `{"error":{"type":"invalid_provider_response","message":"unparseable"}}`,
			wantType: scrappingservice.TypeInvalidProviderResponse,
			retry:    true,
		},
		{
			name:     "no envelope falls back to the status",
			status:   http.StatusInternalServerError,
			body:     `not json at all`,
			wantType: scrappingservice.TypeInternal,
			retry:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/search" {
					respond(t, w, tt.status, tt.body)
					return
				}
				respond(t, w, http.StatusNotFound, `{}`)
			})

			provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
				BaseURL:       srv.URL,
				RetryAttempts: 1,
			})
			require.NoError(t, err)

			_, err = provider.Search(context.Background(), search.Request{Query: "q"})
			require.Error(t, err, "an error response must not look like an empty result set")

			serviceErr, ok := scrappingservice.AsServiceError(err)
			require.True(t, ok, "the failure must be a typed service error: %v", err)
			assert.Equal(t, tt.wantType, serviceErr.Type)
			assert.Equal(t, tt.status, serviceErr.Status)
			assert.Equal(t, tt.retry, serviceErr.Retryable)
		})
	}
}

func TestSearchErrorIsDistinguishableFromNoResults(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search" {
			respond(t, w, http.StatusServiceUnavailable,
				`{"error":{"type":"search_provider_unavailable","message":"all providers failed"}}`)
			return
		}
		respond(t, w, http.StatusNotFound, `{}`)
	})
	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL:       srv.URL,
		RetryAttempts: 1,
	})
	require.NoError(t, err)

	_, err = provider.Search(context.Background(), search.Request{Query: "q"})
	require.Error(t, err)
	assert.True(t, scrappingservice.IsType(err, scrappingservice.TypeProviderUnavailable))

	// The same provider answering with an empty list is a success.
	srv2 := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search" {
			respond(t, w, http.StatusOK, `{"query":"q","results":[],"pagination":{},"metadata":{"provider":"auto"}}`)
			return
		}
		respond(t, w, http.StatusNotFound, `{}`)
	})
	provider2 := newProvider(t, srv2.URL)
	resp, err := provider2.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)
	assert.Empty(t, resp.Results)
}

func TestSearchTransportFailureIsDistinguishable(t *testing.T) {
	// A service that is not listening is a different problem from one that
	// answered with an error, and the caller must be able to tell them apart.
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()

	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL:       url,
		RetryAttempts: 1,
	})
	require.NoError(t, err)

	_, err = provider.Search(context.Background(), search.Request{Query: "q"})
	require.Error(t, err)
	assert.True(t, scrappingservice.IsType(err, scrappingservice.TypeTransport), "got %v", err)

	serviceErr, ok := scrappingservice.AsServiceError(err)
	require.True(t, ok)
	assert.Zero(t, serviceErr.Status, "a transport failure has no HTTP status")
	assert.True(t, serviceErr.Retryable, "a refused connection is transient")
}

func TestSearchMalformedJSONIsTyped(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search" {
			respond(t, w, http.StatusOK, `{"results": [`)
			return
		}
		respond(t, w, http.StatusNotFound, `{}`)
	})
	provider := newProvider(t, srv.URL)

	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, scrappingservice.ErrMalformedJSON))
}

func TestSearchRejectsAnOversizedResponse(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search" {
			respond(t, w, http.StatusOK, `{"query":"q","results":[],"padding":"`+strings.Repeat("x", 4096)+`"}`)
			return
		}
		respond(t, w, http.StatusNotFound, `{}`)
	})

	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL:         srv.URL,
		MaxResponseSize: 1024,
	})
	require.NoError(t, err)

	_, err = provider.Search(context.Background(), search.Request{Query: "q"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, scrappingservice.ErrResponseTooLarge))
}

// ---------------------------------------------------------------------------
// Retries
// ---------------------------------------------------------------------------

func TestSearchRetriesTransientFailures(t *testing.T) {
	var attempts int
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/search" {
			respond(t, w, http.StatusNotFound, `{}`)
			return
		}
		attempts++
		if attempts < 3 {
			respond(t, w, http.StatusServiceUnavailable,
				`{"error":{"type":"search_provider_unavailable","message":"try again"}}`)
			return
		}
		respond(t, w, http.StatusOK, oneResult)
	})

	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL:       srv.URL,
		RetryAttempts: 3,
		RetryBackoff:  time.Millisecond,
	})
	require.NoError(t, err)

	resp, err := provider.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)
	assert.Equal(t, 3, attempts)
	require.Len(t, resp.Results, 1)
}

func TestSearchDoesNotRetryClientErrors(t *testing.T) {
	var attempts int
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/search" {
			respond(t, w, http.StatusNotFound, `{}`)
			return
		}
		attempts++
		respond(t, w, http.StatusBadRequest,
			`{"error":{"type":"validation_error","message":"query too long"}}`)
	})

	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL:       srv.URL,
		RetryAttempts: 3,
		RetryBackoff:  time.Millisecond,
	})
	require.NoError(t, err)

	_, err = provider.Search(context.Background(), search.Request{Query: "q"})
	require.Error(t, err)
	assert.Equal(t, 1, attempts, "a 4xx is a property of the request, not of the moment")
}

// ---------------------------------------------------------------------------
// Cancellation
// ---------------------------------------------------------------------------

func TestSearchHonoursCancellation(t *testing.T) {
	var calls int
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		respond(t, w, http.StatusOK, oneResult)
	})

	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL: srv.URL,
		// The probe would otherwise occupy the process-wide cache entry for
		// this URL; this test is about the search call alone.
		CheckCapabilities: ptr(false),
	})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err = provider.Search(ctx, search.Request{Query: "q"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.Canceled), "a cancelled caller must see context.Canceled: %v", err)
	assert.Equal(t, 0, calls, "a cancelled search must not reach the service")
}

func TestSearchDoesNotRetryCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("a cancelled context must not reach the network")
	})

	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL:           srv.URL,
		RetryAttempts:     3,
		RetryBackoff:      time.Millisecond,
		CheckCapabilities: ptr(false),
	})
	require.NoError(t, err)

	_, err = provider.Search(ctx, search.Request{Query: "q"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.Canceled))
	assert.Empty(t, srv.captured())
}

func TestSearchDeadlineExceededIsTyped(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/search" {
			respond(t, w, http.StatusNotFound, `{}`)
			return
		}
		respond(t, w, http.StatusGatewayTimeout,
			`{"error":{"type":"search_provider_timeout","message":"upstream slow"}}`)
	})

	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL:       srv.URL,
		RetryAttempts: 1,
	})
	require.NoError(t, err)

	_, err = provider.Search(context.Background(), search.Request{Query: "q"})
	require.Error(t, err)
	assert.True(t, scrappingservice.IsType(err, scrappingservice.TypeProviderTimeout))
}

// ---------------------------------------------------------------------------
// Capabilities
// ---------------------------------------------------------------------------

func TestSearchRefusesAnUnsupportedVertical(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search" {
			t.Error("an unsupported vertical must be caught before the request is sent")
		}
		respond(t, w, http.StatusOK, `{
		  "default_provider":"auto",
		  "providers":[{"name":"searxng","available":true,"verticals":["web"],"time_ranges":["day"]}],
		  "verticals":["web"],"time_ranges":["day"]}`)
	})

	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL:   srv.URL,
		Verticals: []string{"images"},
	})
	require.NoError(t, err)

	_, err = provider.Search(context.Background(), search.Request{Query: "q"})
	require.Error(t, err)
	assert.True(t, scrappingservice.IsType(err, scrappingservice.TypeUnsupportedCapability), "got %v", err)
}

func TestSearchIgnoresAnEmptyCapabilitiesReport(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search" {
			respond(t, w, http.StatusOK, oneResult)
			return
		}
		// A report that names nothing must not be read as "nothing works".
		respond(t, w, http.StatusOK, `{"default_provider":"auto","providers":[],"verticals":[],"time_ranges":[]}`)
	})
	provider := newProvider(t, srv.URL)

	resp, err := provider.Search(context.Background(), search.Request{
		Query:     "q",
		TimeRange: "last_month",
	})
	require.NoError(t, err)
	require.Len(t, resp.Results, 1)
	assert.Equal(t, "month", srv.lastBody()["time_range"])
}

func TestCapabilitiesAreProbedAtMostOncePerProcess(t *testing.T) {
	var probes int
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search" {
			respond(t, w, http.StatusOK, oneResult)
			return
		}
		probes++
		respond(t, w, http.StatusOK, capabilitiesOK)
	})

	for i := 0; i < 3; i++ {
		provider := newProvider(t, srv.URL)
		_, err := provider.Search(context.Background(), search.Request{Query: "q"})
		require.NoError(t, err)
	}

	assert.Equal(t, 1, probes, "the capabilities endpoint must be read once per process")
}

// ---------------------------------------------------------------------------
// Configuration
// ---------------------------------------------------------------------------

func TestNewProviderValidatesConfig(t *testing.T) {
	tests := []struct {
		name  string
		cfg   scrappingservice.Config
		field string
	}{
		{"missing base url", scrappingservice.Config{}, "base_url"},
		{"no scheme", scrappingservice.Config{BaseURL: "localhost:8000"}, "base_url"},
		{"unsupported scheme", scrappingservice.Config{BaseURL: "ftp://host"}, "base_url"},
		{"empty vertical", scrappingservice.Config{BaseURL: "http://h", Verticals: []string{""}}, "verticals"},
		{"bad safe search", scrappingservice.Config{BaseURL: "http://h", SafeSearch: "extreme"}, "safe_search"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := scrappingservice.NewProvider(&tt.cfg)
			require.Error(t, err)
			var verr *scrappingservice.ValidationError
			require.True(t, errors.As(err, &verr))
			assert.Equal(t, tt.field, verr.Field)
			assert.True(t, errors.Is(err, scrappingservice.ErrInvalidConfig))
		})
	}
}

func TestNewProviderRejectsNilConfig(t *testing.T) {
	_, err := scrappingservice.NewProvider(nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, scrappingservice.ErrInvalidConfig))
}

func TestConfigDefaultsAreAppliedWithoutMutatingTheCaller(t *testing.T) {
	cfg := scrappingservice.Config{BaseURL: "http://host:8000"}
	provider, err := scrappingservice.NewProvider(&cfg)
	require.NoError(t, err)
	require.NotNil(t, provider)

	// A shared Config value must stay usable: defaults are applied to a copy.
	assert.Empty(t, cfg.APIHeader)
	assert.Empty(t, cfg.Verticals)
}

func TestSearchIsSafeForConcurrentUse(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/search" {
			respond(t, w, http.StatusOK, oneResult)
			return
		}
		respond(t, w, http.StatusOK, capabilitiesOK)
	})
	provider := newProvider(t, srv.URL)

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := provider.Search(context.Background(), search.Request{Query: "q"}); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
}

func TestProviderNameIsStable(t *testing.T) {
	provider := newProvider(t, newServer(t, capabilitiesHandler).URL)
	assert.Equal(t, search.ProviderScrappingService, provider.Name())
}
