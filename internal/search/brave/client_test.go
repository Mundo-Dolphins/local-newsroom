package brave

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// newTestProvider builds a provider pointed at a test server, failing the test
// when the configuration is not usable.
func newTestProvider(t *testing.T, server *httptest.Server, mutate func(*Config)) *Provider {
	t.Helper()
	cfg := &Config{APIKey: "bsk_live_test-key", BaseURL: server.URL}
	if mutate != nil {
		mutate(cfg)
	}
	provider, err := NewProvider(cfg)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	return provider
}

// webPayload is a Brave-shaped response body. It is built here rather than
// written as a literal so a test can change one field without repeating the
// whole envelope.
func webPayload(results []webResult, more *bool) []byte {
	query := map[string]any{"original": "dolphins"}
	if more != nil {
		query["more_results_available"] = *more
	}
	body, err := json.Marshal(map[string]any{
		"type":  "search",
		"query": query,
		"web": map[string]any{
			"type": "search",
			// news, discussions and the rest are deliberately absent: the adapter
			// asks for the web vertical only and must not need them.
			"results": results,
		},
	})
	if err != nil {
		panic(err)
	}
	return body
}

func TestNameIsContractName(t *testing.T) {
	provider := newTestProvider(t, httptest.NewServer(http.NotFoundHandler()), nil)
	if got := provider.Name(); got != search.ProviderBrave {
		t.Errorf("Name() = %q, want %q", got, search.ProviderBrave)
	}
}

func TestNewProviderRejectsUnusableConfig(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		field  string
	}{
		{"missing key", func(c *Config) { c.APIKey = "" }, "api_key"},
		{"non-http scheme", func(c *Config) { c.BaseURL = "ftp://example.test" }, "base_url"},
		{"no host", func(c *Config) { c.BaseURL = "https://" }, "base_url"},
		{"unknown moderation", func(c *Config) { c.SafeSearch = "maximum" }, "safe_search"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{APIKey: "bsk_live_test", BaseURL: "https://api.search.brave.com"}
			tc.mutate(cfg)

			_, err := NewProvider(cfg)
			if err == nil {
				t.Fatalf("NewProvider accepted a configuration it should refuse")
			}
			if !errors.Is(err, ErrInvalidConfig) {
				t.Errorf("error %v does not wrap ErrInvalidConfig", err)
			}
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("error %v is not a *ValidationError", err)
			}
			if ve.Field != tc.field {
				t.Errorf("field = %q, want %q", ve.Field, tc.field)
			}
		})
	}

	t.Run("nil config", func(t *testing.T) {
		if _, err := NewProvider(nil); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("NewProvider(nil) = %v, want ErrInvalidConfig", err)
		}
	})
}

func TestSearchMapsRequestOntoBraveParameters(t *testing.T) {
	var got url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(webPayload([]webResult{{Title: "T", URL: "https://example.test/a"}}, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) {
		c.Country = "GB"
		c.SafeSearch = "strict"
		c.ResultsPerPage = 5
		extra := true
		c.ExtraSnippets = &extra
	})

	if _, err := provider.Search(context.Background(), search.Request{
		Query:     "Miami Dolphins roster changes",
		Language:  "en-US",
		TimeRange: "last_week",
		Limit:     3,
	}); err != nil {
		t.Fatalf("Search: %v", err)
	}

	if want := "Miami Dolphins roster changes"; got.Get("q") != want {
		t.Errorf("q = %q, want %q", got.Get("q"), want)
	}
	// The language arrives as an RFC 5646 tag and Brave wants a language
	// code: the primary subtag is what names the language.
	if want := "en"; got.Get("search_lang") != want {
		t.Errorf("search_lang = %q, want %q", got.Get("search_lang"), want)
	}
	if got.Get("country") != "GB" {
		t.Errorf("country = %q, want GB", got.Get("country"))
	}
	if got.Get("safesearch") != "strict" {
		t.Errorf("safesearch = %q, want strict", got.Get("safesearch"))
	}
	if got.Get("count") != "5" {
		t.Errorf("count = %q, want 5", got.Get("count"))
	}
	if got.Get("offset") != "0" {
		t.Errorf("offset = %q, want 0 on the first page", got.Get("offset"))
	}
	if got.Get("freshness") != "pw" {
		t.Errorf("freshness = %q, want pw for last_week", got.Get("freshness"))
	}
	if got.Get("extra_snippets") != "true" {
		t.Errorf("extra_snippets = %q, want true", got.Get("extra_snippets"))
	}
	// Text decorations are markup inside a snippet: noise for a pipeline that
	// feeds snippets to a model, so the adapter turns them off unless told
	// otherwise.
	if got.Get("text_decorations") != "false" {
		t.Errorf("text_decorations = %q, want false", got.Get("text_decorations"))
	}
	if filters := got["result_filter"]; len(filters) != 1 || filters[0] != "web" {
		t.Errorf("result_filter = %v, want [web]", filters)
	}
}

func TestSearchSendsTheSubscriptionTokenAsAHeader(t *testing.T) {
	var header, userAgent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header.Get("X-Subscription-Token")
		userAgent = r.Header.Get("User-Agent")
		_, _ = w.Write(webPayload(nil, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) { c.APIKey = "bsk_live_secret" })
	if _, err := provider.Search(context.Background(), search.Request{Query: "q"}); err != nil {
		t.Fatalf("Search: %v", err)
	}

	if header != "bsk_live_secret" {
		t.Errorf("X-Subscription-Token = %q, want the resolved key", header)
	}
	if !strings.Contains(userAgent, "local-newsroom") {
		t.Errorf("User-Agent = %q, want it to identify the newsroom", userAgent)
	}
	// A Brave credential travels in a header, so it must never appear in a
	// URL the way Mojeek's does.
	if strings.Contains(server.URL, "bsk_live_secret") {
		t.Error("the credential leaked into the request URL")
	}
}

func TestSearchMapsResults(t *testing.T) {
	published := "2026-12-01"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(webPayload([]webResult{
			{Title: "Dolphins sign receiver", URL: "https://example.test/a", Description: "Snippet.", PageAge: published},
			{Title: "  ", URL: "https://example.test/b"},
		}, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	resp, err := provider.Search(context.Background(), search.Request{Query: "dolphins", Limit: 5})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	if len(resp.Results) != 2 {
		t.Fatalf("results = %d, want 2", len(resp.Results))
	}
	first := resp.Results[0]
	if first.Title == nil || *first.Title != "Dolphins sign receiver" {
		t.Errorf("title = %v", first.Title)
	}
	if first.Snippet == nil || *first.Snippet != "Snippet." {
		t.Errorf("snippet = %v", first.Snippet)
	}
	if first.ProviderName != search.ProviderBrave {
		t.Errorf("provider name = %q, want brave", first.ProviderName)
	}
	if first.Rank != 1 {
		t.Errorf("rank = %d, want 1", first.Rank)
	}
	if first.SourceDomain != "example.test" {
		t.Errorf("source domain = %q, want example.test", first.SourceDomain)
	}
	if first.PublishedAt == nil || first.PublishedAt.Format("2006-01-02") != published {
		t.Errorf("published_at = %v, want %s", first.PublishedAt, published)
	}
	// A blank title is unknown, not an empty string: the contract distinguishes
	// the two.
	if resp.Results[1].Title != nil {
		t.Errorf("blank title mapped to %v, want nil", *resp.Results[1].Title)
	}
	if resp.Results[1].PublishedAt != nil {
		t.Error("a missing page_age was mapped to a date")
	}

	if resp.ProviderInfo[search.InfoProvider] != search.ProviderBrave {
		t.Errorf("provenance provider = %q, want brave", resp.ProviderInfo[search.InfoProvider])
	}
}

func TestSearchStopsAtTheLimit(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		results := make([]webResult, 0, 20)
		for i := 0; i < 20; i++ {
			results = append(results, webResult{URL: fmt.Sprintf("https://example.test/%d", i)})
		}
		_, _ = w.Write(webPayload(results, boolPtr(true)))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) { c.ResultsPerPage = 20 })
	resp, err := provider.Search(context.Background(), search.Request{Query: "dolphins", Limit: 25})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	if len(resp.Results) != 25 {
		t.Errorf("results = %d, want 25", len(resp.Results))
	}
	// Two billable requests: 20 on the first page, then enough of the second
	// to reach the limit. A third would be money spent on results the caller
	// will not read.
	if calls != 2 {
		t.Errorf("requests = %d, want 2", calls)
	}
	for i, r := range resp.Results {
		if r.Rank != i+1 {
			t.Errorf("rank at %d = %d, want %d", i, r.Rank, i+1)
		}
	}
}

func TestSearchStopsWhenBraveReportsNoMorePages(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		results := []webResult{{URL: "https://example.test/a"}, {URL: "https://example.test/b"}}
		_, _ = w.Write(webPayload(results, boolPtr(false)))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) { c.ResultsPerPage = 2 })
	if _, err := provider.Search(context.Background(), search.Request{Query: "q", Limit: 10}); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if calls != 1 {
		t.Errorf("requests = %d, want 1: more_results_available was false", calls)
	}
}

func TestSearchBoundsPagingByMaxPages(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		results := []webResult{{URL: "https://example.test/a"}}
		_, _ = w.Write(webPayload(results, boolPtr(true)))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) {
		c.ResultsPerPage = 1
		c.MaxPages = 3
	})
	resp, err := provider.Search(context.Background(), search.Request{Query: "q", Limit: 50})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if calls != 3 {
		t.Errorf("requests = %d, want 3: MaxPages is a cost bound", calls)
	}
	if len(resp.Results) != 3 {
		t.Errorf("results = %d, want 3", len(resp.Results))
	}
}

// TestSearchAdvancesOffsetByPageNotByResults pins the meaning of Brave's
// `offset`: it counts *pages*, not results, so the second page of two is
// offset=1 rather than offset=2. Reading it as a result offset would ask for a
// page index Brave caps at 9, and the refusal would land after the first page
// had already been billed.
func TestSearchAdvancesOffsetByPageNotByResults(t *testing.T) {
	var offsets []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		offsets = append(offsets, r.URL.Query().Get("offset"))
		results := []webResult{
			{URL: "https://example.test/a"}, {URL: "https://example.test/b"},
		}
		_, _ = w.Write(webPayload(results, boolPtr(true)))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) {
		c.ResultsPerPage = 2
		c.MaxPages = 3
	})
	if _, err := provider.Search(context.Background(), search.Request{Query: "q", Limit: 100}); err != nil {
		t.Fatalf("Search: %v", err)
	}

	if want := []string{"0", "1", "2"}; !reflect.DeepEqual(offsets, want) {
		t.Errorf("offsets = %v, want %v: offset is a zero-based page index", offsets, want)
	}
}

// TestSearchNeverRequestsAPageBraveRefuses guards the service ceiling: a Limit
// that would need more pages than Brave serves must stop at the ceiling rather
// than ask for a page index it will refuse.
func TestSearchNeverRequestsAPageBraveRefuses(t *testing.T) {
	var offsets []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		offsets = append(offsets, r.URL.Query().Get("offset"))
		results := []webResult{{URL: "https://example.test/a"}}
		_, _ = w.Write(webPayload(results, boolPtr(true)))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) {
		c.ResultsPerPage = 1
		// Above the ceiling: the config caps it rather than passing it on.
		c.MaxPages = 50
	})
	if _, err := provider.Search(context.Background(), search.Request{Query: "q", Limit: 500}); err != nil {
		t.Fatalf("Search: %v", err)
	}

	if len(offsets) != ServiceMaxPages {
		t.Fatalf("requests = %d, want %d (ServiceMaxPages)", len(offsets), ServiceMaxPages)
	}
	for i, offset := range offsets {
		if want := strconv.Itoa(i); offset != want {
			t.Fatalf("offsets = %v: page %d asked for offset %s, want %s", offsets, i, offset, want)
		}
	}
}

func TestSearchRefusesAnUntranslatableTimeRange(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("a refused time range must not reach the network: every request is billable")
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	_, err := provider.Search(context.Background(), search.Request{Query: "q", TimeRange: "this-fortnight"})
	if err == nil {
		t.Fatal("Search accepted a time range the contract cannot express")
	}
	if !IsType(err, TypeValidation) {
		t.Errorf("error %v is not a validation error", err)
	}
}

func TestSearchRefusesAnOverlongQuery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("an overlong query must not reach the network: Brave would answer 422 and the round trip is billable")
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	_, err := provider.Search(context.Background(), search.Request{Query: strings.Repeat("a", QueryMaxChars+1)})
	if err == nil {
		t.Fatal("Search accepted a query longer than Brave's documented maximum")
	}
	var ve *search.ValidationError
	if !errors.As(err, &ve) || ve.Field != "query" {
		t.Errorf("error %v is not a query validation error", err)
	}
}

func TestSearchTranslatesAnAbsoluteWindow(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query().Get("freshness")
		_, _ = w.Write(webPayload(nil, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	if _, err := provider.Search(context.Background(), search.Request{
		Query:     "q",
		TimeRange: "2024-01-01..2024-03-31",
	}); err != nil {
		t.Fatalf("Search: %v", err)
	}
	// An absolute window is translated exactly rather than rounded to a
	// preset: rounding would silently widen or narrow a filter the operator
	// wrote down.
	if want := "2024-01-01to2024-03-31"; got != want {
		t.Errorf("freshness = %q, want %q", got, want)
	}
}

func TestSearchRefusesATOrientedWindowBraveCannotExpress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("a window Brave cannot express must not be widened into one it can")
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	if _, err := provider.Search(context.Background(), search.Request{Query: "q", TimeRange: "to:2024-03-31"}); err == nil {
		t.Fatal("Search accepted a lower bound Brave has no parameter for")
	}
}

func TestSearchClassifiesAuthenticationFailure(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"type":"ErrorResponse","error":{"code":null,"status":401,"detail":"Invalid subscription token"}}`))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) { c.RetryAttempts = 3 })
	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if err == nil {
		t.Fatal("Search ignored a 401")
	}
	if !IsType(err, TypeAuthentication) {
		t.Errorf("error type = %v, want authentication", err)
	}
	// A rejected credential describes the deployment, not the moment: falling
	// back to a free backend would hide the misconfiguration behind a chain
	// that appears to work.
	be, ok := AsBraveError(err)
	if !ok {
		t.Fatalf("error %v is not a *BraveError", err)
	}
	if be.Unavailable() {
		t.Error("a rejected credential was classified as an availability problem")
	}
	if be.Retryable {
		t.Error("a 401 was marked retryable")
	}
	if calls != 1 {
		t.Errorf("requests = %d, want 1: a 401 is not transient", calls)
	}
}

func TestSearchRetriesAServerErrorThenSucceeds(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"type":"ErrorResponse","error":{"status":500,"detail":"Internal error"}}`))
			return
		}
		_, _ = w.Write(webPayload([]webResult{{URL: "https://example.test/a"}}, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) { c.RetryBackoff = 0 })
	resp, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if calls != 2 {
		t.Errorf("requests = %d, want 2", calls)
	}
	if len(resp.Results) != 1 {
		t.Errorf("results = %d, want 1", len(resp.Results))
	}
}

func TestSearchGivesUpAfterTheRetryBudget(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) {
		c.RetryAttempts = 2
		c.RetryBackoff = 0
	})
	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if err == nil {
		t.Fatal("Search ignored a persistent 502")
	}
	if calls != 2 {
		t.Errorf("requests = %d, want 2 (the retry budget)", calls)
	}
	if !IsType(err, TypeUnavailable) {
		t.Errorf("error type = %v, want service_unavailable", err)
	}
	if be, _ := AsBraveError(err); be == nil || !be.Unavailable() {
		t.Error("a 502 was not classified as an availability problem, so the fallback chain would not advance")
	}
}

func TestSearchClassifiesARateLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"type":"ErrorResponse","error":{"code":"RATE_LIMITED","status":429,"detail":"Too many requests"}}`))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) { c.RetryBackoff = 0 })
	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if !IsType(err, TypeRateLimited) {
		t.Errorf("error type = %v, want rate_limited", err)
	}
	if be, _ := AsBraveError(err); be == nil || !be.Unavailable() {
		t.Error("a rate limit is an availability problem: the next backend should be tried")
	}
}

func TestSearchReportsAnExhaustedMonthlyQuotaAsAWarning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Brave reports its quotas in rate-limit headers. A search that still
		// succeeds should say the account is about to stop working.
		w.Header().Set("X-RateLimit-Limit", "20,20000")
		w.Header().Set("X-RateLimit-Remaining", "20,0")
		w.Header().Set("X-RateLimit-Policy", "w=2592000")
		_, _ = w.Write(webPayload([]webResult{{URL: "https://example.test/a"}}, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	resp, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	warnings := resp.ProviderInfo[search.InfoWarnings]
	if !strings.Contains(warnings, "monthly request quota is exhausted") {
		t.Errorf("warnings = %q, want the quota warning", warnings)
	}
}

func TestSearchRejectsAMalformedBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>not json</html>"))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if !errors.Is(err, ErrMalformedJSON) {
		t.Errorf("error %v does not wrap ErrMalformedJSON", err)
	}
}

func TestSearchRejectsAnOversizedBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 4096)))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) { c.MaxResponseSize = 1024 })
	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Errorf("error %v does not wrap ErrResponseTooLarge", err)
	}
}

func TestSearchReportsATransportFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := server.URL
	server.Close()

	cfg := &Config{APIKey: "bsk_live_test", BaseURL: url}
	provider, err := NewProvider(cfg)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	_, err = provider.Search(context.Background(), search.Request{Query: "q"})
	if !IsType(err, TypeTransport) {
		t.Errorf("error %v is not a transport error", err)
	}
	if be, _ := AsBraveError(err); be == nil || !be.Unavailable() {
		t.Error("a transport failure is an availability problem")
	}
}

func TestSearchHonoursCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(webPayload(nil, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := provider.Search(ctx, search.Request{Query: "q"}); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v does not wrap context.Canceled", err)
	}
}

func TestSearchWithNoResultsReturnsAnEmptyNonNullSlice(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(webPayload(nil, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	resp, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if resp.Results == nil {
		t.Error("Results is nil; the contract says it is never nil")
	}
	if resp.OriginalQuery != "q" {
		t.Errorf("original query = %q, want q", resp.OriginalQuery)
	}
}

func TestSearchEmptyQueryNeverReachesTheNetwork(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("an empty query must not reach the network")
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	if _, err := provider.Search(context.Background(), search.Request{Query: "   "}); err == nil {
		t.Fatal("Search accepted a whitespace-only query")
	}
}

func TestParseRateLimitReadsPerSecondAndMonthlyQuotas(t *testing.T) {
	headers := http.Header{}
	headers.Set("X-RateLimit-Limit", "25,20000")
	headers.Set("X-RateLimit-Remaining", "24,19999")
	headers.Set("X-RateLimit-Reset", "1,2592000")
	parsed := parseRateLimit(headers)
	if !parsed.Present {
		t.Fatal("no rate-limit headers were reported")
	}
	if parsed.MonthlyLimit != 20000 || parsed.MonthlyRemaining != 19999 {
		t.Errorf("monthly quota = %d/%d, want 19999/20000",
			parsed.MonthlyRemaining, parsed.MonthlyLimit)
	}
	if parsed.PerSecondRemaining != 24 {
		t.Errorf("per-second remaining = %d, want 24", parsed.PerSecondRemaining)
	}
	if parsed.MonthlyResetSeconds != 2592000 {
		t.Errorf("monthly reset = %d, want 2592000", parsed.MonthlyResetSeconds)
	}
	if parsed.quotaExhausted() {
		t.Error("a quota with 19999 of 20000 left was reported as exhausted")
	}

	// Brave reports each quota as a comma-separated list, per-second first.
	// A header carrying a single value is a per-second quota only, and must
	// not be read as a monthly one that has run out.
	exhaustedHeaders := http.Header{}
	exhaustedHeaders.Set("X-RateLimit-Limit", "25,20000")
	exhaustedHeaders.Set("X-RateLimit-Remaining", "24,0")
	exhausted := parseRateLimit(exhaustedHeaders)
	if !exhausted.quotaExhausted() {
		t.Error("an exhausted quota was not detected")
	}

	perSecondOnly := http.Header{}
	perSecondOnly.Set("X-RateLimit-Remaining", "0")
	if got := parseRateLimit(perSecondOnly); got.quotaExhausted() {
		t.Error("a per-second header with no monthly value was read as an exhausted monthly quota")
	}

	if got := parseRateLimit(http.Header{}); got.Present {
		t.Error("absent headers were reported as a rate-limit report")
	}
}

func TestParsePageAgeAcceptsTheDocumentedForms(t *testing.T) {
	for _, raw := range []string{
		"2026-12-01",
		"2026-12-01T10:20:30Z",
		"2026-12-01T10:20:30+02:00",
		"December 1, 2026",
	} {
		if _, ok := parsePageAge(raw); !ok {
			t.Errorf("parsePageAge(%q) reported no date", raw)
		}
	}
	// An unparsable date is reported as unknown rather than guessed: a wrong
	// publication date would make a dossier cite a page as newer or older
	// than it is.
	for _, raw := range []string{"", "   ", "yesterday", "Dec 2026"} {
		if _, ok := parsePageAge(raw); ok {
			t.Errorf("parsePageAge(%q) guessed a date", raw)
		}
	}
}

func TestSearchLanguageReducesATagToALanguageCode(t *testing.T) {
	cases := map[string]string{
		"en":      "en",
		"en-US":   "en",
		"en_US":   "en",
		"  es-AR": "es",
	}
	for tag, want := range cases {
		got, ok := searchLanguage(tag)
		if !ok || got != want {
			t.Errorf("searchLanguage(%q) = %q, %v; want %q, true", tag, got, ok, want)
		}
	}
	for _, tag := range []string{"", "   ", "-US"} {
		if _, ok := searchLanguage(tag); ok {
			t.Errorf("searchLanguage(%q) reported a language", tag)
		}
	}
}

func TestSourceDomainToleratesAMalformedURL(t *testing.T) {
	if got := sourceDomain("://no host"); got != "" {
		t.Errorf("sourceDomain of a malformed URL = %q, want empty", got)
	}
	if got := sourceDomain("https://news.example.test/a?b=1"); got != "news.example.test" {
		t.Errorf("sourceDomain = %q, want news.example.test", got)
	}
}

func boolPtr(v bool) *bool { return &v }
