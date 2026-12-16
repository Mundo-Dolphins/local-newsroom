package mojeek

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

const testKey = "mj_test-key"

// newTestProvider builds a provider pointed at a test server, failing the test
// when the configuration is not usable.
func newTestProvider(t *testing.T, server *httptest.Server, mutate func(*Config)) *Provider {
	t.Helper()
	cfg := &Config{APIKey: testKey, BaseURL: server.URL}
	if mutate != nil {
		mutate(cfg)
	}
	provider, err := NewProvider(cfg)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	return provider
}

// payload is a Mojeek-shaped response body. It is built here rather than
// written as a literal so a test can change one field without repeating the
// whole envelope.
func payload(status string, head responseHead, results []result) []byte {
	if results == nil {
		results = []result{}
	}
	body, err := json.Marshal(map[string]any{
		"response": map[string]any{
			"status":  status,
			"head":    head,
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
	if got := provider.Name(); got != search.ProviderMojeek {
		t.Errorf("Name() = %q, want %q", got, search.ProviderMojeek)
	}
}

func TestNewProviderRejectsUnusableConfig(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		field  string
	}{
		{"missing key", func(c *Config) { c.APIKey = "  " }, "api_key"},
		{"non-http scheme", func(c *Config) { c.BaseURL = "ftp://example.test" }, "base_url"},
		{"no host", func(c *Config) { c.BaseURL = "https://" }, "base_url"},
		{"key in the base URL", func(c *Config) { c.BaseURL = "https://api.mojeek.com/?api_key=x" }, "base_url"},
		{"three-letter language", func(c *Config) { c.Language = "eng" }, "language"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{APIKey: testKey, BaseURL: "https://api.mojeek.com"}
			tc.mutate(cfg)

			_, err := NewProvider(cfg)
			if err == nil {
				t.Fatal("NewProvider accepted a configuration it should refuse")
			}
			if !errors.Is(err, ErrInvalidConfig) {
				t.Errorf("error %v does not wrap ErrInvalidConfig", err)
			}
			var ve *ValidationError
			if !errors.As(err, &ve) || ve.Field != tc.field {
				t.Errorf("error %v is not a %s validation error", err, tc.field)
			}
		})
	}

	t.Run("nil config", func(t *testing.T) {
		if _, err := NewProvider(nil); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("NewProvider(nil) = %v, want ErrInvalidConfig", err)
		}
	})
}

func TestSearchMapsRequestOntoMojeekParameters(t *testing.T) {
	var got url.Values
	var path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		got = r.URL.Query()
		_, _ = w.Write(payload("OK", responseHead{Results: 1, Return: 1}, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) {
		c.SafeSearch = true
		c.ResultsPerPage = 10
	})

	if _, err := provider.Search(context.Background(), search.Request{
		Query:     "Miami Dolphins roster changes",
		Language:  "en-US",
		TimeRange: "last_week",
		Limit:     5,
	}); err != nil {
		t.Fatalf("Search: %v", err)
	}

	if path != "/search" {
		t.Errorf("path = %q, want /search", path)
	}
	if want := "Miami Dolphins roster changes"; got.Get("q") != want {
		t.Errorf("q = %q, want %q", got.Get("q"), want)
	}
	// Mojeek's default format is XML. Asking for JSON every time is not an
	// optimisation: a lost parameter would produce a body the adapter cannot
	// parse, and the failure would look like an outage.
	if got.Get("fmt") != "json" {
		t.Errorf("fmt = %q, want json", got.Get("fmt"))
	}
	if got.Get("t") != "10" {
		t.Errorf("t = %q, want 10", got.Get("t"))
	}
	// Mojeek's `s` is one-based.
	if got.Get("s") != "1" {
		t.Errorf("s = %q, want 1 on the first page", got.Get("s"))
	}
	// A language setting means "results in this language": the adapter
	// restricts rather than boosts, because a boost still returns every other
	// language whenever the restricted set is thin.
	if got.Get("lr") != "en" {
		t.Errorf("lr = %q, want en", got.Get("lr"))
	}
	if got.Get("lb") != "" {
		t.Errorf("lb = %q, want empty: the adapter restricts rather than boosts", got.Get("lb"))
	}
	if got.Get("safe") != "1" {
		t.Errorf("safe = %q, want 1", got.Get("safe"))
	}
	if got.Get("date") != "1" {
		t.Errorf("date = %q, want 1: the contract's PublishedAt needs a date", got.Get("date"))
	}
	if got.Get("since") == "" {
		t.Error("since is empty; last_week was dropped rather than translated")
	}
}

func TestSearchBoostsWhenRestrictionIsDisabled(t *testing.T) {
	var got url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_, _ = w.Write(payload("OK", responseHead{}, nil))
	}))
	defer server.Close()

	boost := false
	provider := newTestProvider(t, server, func(c *Config) { c.RestrictLanguage = &boost })
	if _, err := provider.Search(context.Background(), search.Request{Query: "q", Language: "es"}); err != nil {
		t.Fatalf("Search: %v", err)
	}

	if got.Get("lb") != "ES" {
		t.Errorf("lb = %q, want ES", got.Get("lb"))
	}
	if got.Get("lbb") == "" {
		t.Error("lbb is empty; the boost strength was not sent")
	}
	if got.Get("lr") != "" {
		t.Errorf("lr = %q, want empty: the operator chose a boost", got.Get("lr"))
	}
}

func TestSearchUsesTheConfiguredLanguageWhenTheRequestHasNone(t *testing.T) {
	var got url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_, _ = w.Write(payload("OK", responseHead{}, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) { c.Language = "de" })
	if _, err := provider.Search(context.Background(), search.Request{Query: "q"}); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if got.Get("lr") != "de" {
		t.Errorf("lr = %q, want de", got.Get("lr"))
	}
}

func TestSearchSendsTheCredentialAsAQueryParameter(t *testing.T) {
	var got url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_, _ = w.Write(payload("OK", responseHead{}, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) { c.APIKey = "mj_secret" })
	if _, err := provider.Search(context.Background(), search.Request{Query: "q"}); err != nil {
		t.Fatalf("Search: %v", err)
	}

	if got.Get("api_key") != "mj_secret" {
		t.Errorf("api_key = %q, want the resolved key", got.Get("api_key"))
	}
	// Mojeek authenticates with the key in the query string, so the key is on
	// the wire by design. What must not happen is it being reported: the
	// provider info is stored in a run record.
	resp, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	for key, value := range resp.ProviderInfo {
		if strings.Contains(value, "mj_secret") {
			t.Errorf("provider info %q = %q contains the credential", key, value)
		}
	}
}

func TestSearchMapsResults(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload("OK",
			responseHead{Results: 2, Return: 2, Exact: boolPtr(true)},
			[]result{
				{URL: "https://example.test/a", Title: "Dolphins sign receiver", Desc: "Snippet.", PDate: 1796000000},
				{URL: "https://example.test/b", Title: "  ", Desc: "  "},
			}))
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
	if first.ProviderName != search.ProviderMojeek {
		t.Errorf("provider name = %q, want mojeek", first.ProviderName)
	}
	if first.Rank != 1 || first.ID != "https://example.test/a" || first.SourceDomain != "example.test" {
		t.Errorf("provenance = rank %d, id %q, domain %q", first.Rank, first.ID, first.SourceDomain)
	}
	if first.PublishedAt == nil {
		t.Fatal("published_at is nil; pdate was not mapped")
	}
	if first.PublishedAt.UTC().Unix() != 1796000000 {
		t.Errorf("published_at = %v, want the pdate timestamp", first.PublishedAt)
	}
	// A blank title or snippet is unknown, not an empty string.
	if resp.Results[1].Title != nil || resp.Results[1].Snippet != nil {
		t.Error("blank title or snippet was mapped instead of left unknown")
	}
	// pdate 0 means Mojeek did not report a date. Reporting it as the epoch
	// would make a dossier cite a page as published in 1970.
	if resp.Results[1].PublishedAt != nil {
		t.Error("a zero pdate was mapped to a date")
	}

	if resp.ProviderInfo[search.InfoProvider] != search.ProviderMojeek {
		t.Errorf("provenance provider = %q, want mojeek", resp.ProviderInfo[search.InfoProvider])
	}
	if resp.ProviderInfo["results_total"] != "2" {
		t.Errorf("results_total = %q, want 2", resp.ProviderInfo["results_total"])
	}
	if resp.ProviderInfo["results_exact"] != "true" {
		t.Errorf("results_exact = %q, want true", resp.ProviderInfo["results_exact"])
	}
}

func TestSearchPagesUntilTheLimit(t *testing.T) {
	var offsets []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		offsets = append(offsets, r.URL.Query().Get("s"))
		results := make([]result, 0, 10)
		for i := 0; i < 10; i++ {
			results = append(results, result{URL: "https://example.test/" + strings.Repeat("x", i+1)})
		}
		_, _ = w.Write(payload("OK", responseHead{Results: 100, Return: 10}, results))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) { c.ResultsPerPage = 10 })
	resp, err := provider.Search(context.Background(), search.Request{Query: "q", Limit: 25})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	if len(resp.Results) != 25 {
		t.Errorf("results = %d, want 25", len(resp.Results))
	}
	if len(offsets) != 3 {
		t.Fatalf("requests = %d, want 3", len(offsets))
	}
	// Mojeek's `s` is one-based and counts results, not pages.
	if offsets[0] != "1" || offsets[1] != "11" || offsets[2] != "21" {
		t.Errorf("s values = %v, want [1 11 21]", offsets)
	}
	for i, r := range resp.Results {
		if r.Rank != i+1 {
			t.Errorf("rank at %d = %d, want %d", i, r.Rank, i+1)
		}
	}
}

func TestSearchStopsWhenTheResultSetIsExhausted(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write(payload("OK",
			responseHead{Results: 3, Return: 3},
			[]result{{URL: "https://example.test/a"}, {URL: "https://example.test/b"}, {URL: "https://example.test/c"}}))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) { c.ResultsPerPage = 3 })
	if _, err := provider.Search(context.Background(), search.Request{Query: "q", Limit: 30}); err != nil {
		t.Fatalf("Search: %v", err)
	}
	// head.results is the whole set: fetching more would be a billable request
	// for results Mojeek has already said do not exist.
	if calls != 1 {
		t.Errorf("requests = %d, want 1", calls)
	}
}

func TestSearchBoundsPagingByMaxPages(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write(payload("OK",
			responseHead{Results: 10000, Return: 1},
			[]result{{URL: "https://example.test/a"}}))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) {
		c.ResultsPerPage = 1
		c.MaxPages = 2
	})
	resp, err := provider.Search(context.Background(), search.Request{Query: "q", Limit: 50})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if calls != 2 {
		t.Errorf("requests = %d, want 2: MaxPages is a cost bound", calls)
	}
	if len(resp.Results) != 2 {
		t.Errorf("results = %d, want 2", len(resp.Results))
	}
}

// TestSearchTreatsAnInBodyErrorAsAFailure is the case Mojeek's contract
// actually uses: failures arrive inside an HTTP 200.
func TestSearchTreatsAnInBodyErrorAsAFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload("ERROR: Something went wrong", responseHead{}, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if err == nil {
		t.Fatal("Search reported success for a response whose status was ERROR")
	}
	if !IsType(err, TypeProviderError) {
		t.Errorf("error type = %v, want provider_error", err)
	}
	// Mojeek publishes no error codes, so the adapter cannot know whether
	// another backend would help. The contract's rule settles it: an
	// unanticipated shape defaults to an availability failure, because a
	// needless fallback costs one request while a missed one silently
	// disables resilience during an outage.
	if be, _ := AsMojeekError(err); be == nil || !be.Unavailable() {
		t.Error("an unclassifiable in-body error was not classified as an availability problem")
	}
	if !strings.Contains(err.Error(), "Something went wrong") {
		t.Errorf("error %q does not carry Mojeek's message", err)
	}
}

func TestSearchClassifiesADailyLimitAsARateLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Mojeek's own documentation uses this exact message.
		_, _ = w.Write(payload("ERROR: Daily Limit Reached", responseHead{}, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if !IsType(err, TypeRateLimited) {
		t.Errorf("error type = %v, want rate_limited", err)
	}
	if be, _ := AsMojeekError(err); be == nil || be.Retryable {
		t.Error("a daily limit was marked retryable: the limit does not reset within a run")
	}
}

func TestSearchClassifiesACredentialRefusal(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write(payload("ERROR: Invalid API key", responseHead{}, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if !IsType(err, TypeAuthentication) {
		t.Errorf("error type = %v, want authentication_error", err)
	}
	// A credential refusal describes the deployment rather than the moment.
	// Falling back would hide a misconfiguration behind a chain that looks
	// like it worked.
	if be, _ := AsMojeekError(err); be == nil || be.Unavailable() {
		t.Error("a rejected credential was classified as an availability problem")
	}
	if calls != 1 {
		t.Errorf("requests = %d, want 1: a credential refusal is not transient", calls)
	}
}

func TestSearchRedactsTheCredentialFromAnError(t *testing.T) {
	const secret = "mj_do-not-log"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Mojeek echoes part of the request back in its failure text, and the
		// key travels in that request.
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("bad request: api_key=" + secret))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, func(c *Config) { c.APIKey = secret })
	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if err == nil {
		t.Fatal("Search ignored a 400")
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("error %q contains the credential", err)
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("error %q does not say the credential was redacted", err)
	}
}

func TestSearchRedactsTheCredentialFromATransportFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	target := server.URL
	server.Close()

	cfg := &Config{APIKey: "mj_do-not-log", BaseURL: target}
	provider, err := NewProvider(cfg)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}

	_, err = provider.Search(context.Background(), search.Request{Query: "q"})
	if !IsType(err, TypeTransport) {
		t.Fatalf("error %v is not a transport error", err)
	}
	// net/http quotes the request URL back in a transport error, and the key
	// travels in that URL.
	if strings.Contains(err.Error(), "mj_do-not-log") {
		t.Errorf("transport error %q contains the credential", err)
	}
}

func TestSearchClassifiesAnHTTPStatus(t *testing.T) {
	cases := []struct {
		status      int
		typ         ErrorType
		unavailable bool
	}{
		{http.StatusUnauthorized, TypeAuthentication, false},
		{http.StatusForbidden, TypeAuthentication, false},
		{http.StatusTooManyRequests, TypeRateLimited, true},
		{http.StatusInternalServerError, TypeUnavailable, true},
		{http.StatusServiceUnavailable, TypeUnavailable, true},
	}

	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"response":{"status":"ERROR"}}`))
			}))
			defer server.Close()

			provider := newTestProvider(t, server, func(c *Config) { c.RetryBackoff = 0 })
			_, err := provider.Search(context.Background(), search.Request{Query: "q"})
			if !IsType(err, tc.typ) {
				t.Errorf("error type = %v, want %v", err, tc.typ)
			}
			be, ok := AsMojeekError(err)
			if !ok {
				t.Fatalf("error %v is not a *MojeekError", err)
			}
			if be.HTTPStatus() != tc.status {
				t.Errorf("HTTP status = %d, want %d", be.HTTPStatus(), tc.status)
			}
			if got := be.Unavailable(); got != tc.unavailable {
				t.Errorf("Unavailable() = %v, want %v", got, tc.unavailable)
			}
		})
	}
}

func TestSearchRejectsAMalformedBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Mojeek answers XML unless fmt=json. A body that is not the JSON
		// contract is a malformed response, not an empty result set.
		_, _ = w.Write([]byte(`<?xml version="1.0"?><search/>`))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if !errors.Is(err, ErrMalformedJSON) {
		t.Errorf("error %v does not wrap ErrMalformedJSON", err)
	}
}

func TestSearchRejectsAResponseWithNoStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"response":{"head":{},"results":[]}}`))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	_, err := provider.Search(context.Background(), search.Request{Query: "q"})
	if err == nil {
		t.Fatal("Search treated a statusless response as a successful search")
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

func TestSearchRetriesAServerErrorThenSucceeds(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(payload("OK", responseHead{Results: 1, Return: 1}, []result{{URL: "https://example.test/a"}}))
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

func TestSearchRefusesAnUntranslatableTimeRange(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("an untranslatable time range must not reach the network: every request is billable")
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	if _, err := provider.Search(context.Background(), search.Request{Query: "q", TimeRange: "this-fortnight"}); err == nil {
		t.Fatal("Search accepted a time range the contract cannot express")
	}
}

func TestSearchTranslatesAnOpenEndedWindow(t *testing.T) {
	var got url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_, _ = w.Write(payload("OK", responseHead{}, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	if _, err := provider.Search(context.Background(), search.Request{
		Query:     "q",
		TimeRange: "to:2024-03-31",
	}); err != nil {
		t.Fatalf("Search: %v", err)
	}
	// Mojeek accepts exact dates, so "before <date>" — which the coarse-filter
	// adapters have to refuse — is expressible here. Inventing a lower bound
	// would be a filter the operator did not ask for.
	if got.Get("before") != "20240401" {
		t.Errorf("before = %q, want 20240401", got.Get("before"))
	}
	if got.Get("since") != "" {
		t.Errorf("since = %q, want empty", got.Get("since"))
	}
}

func TestSearchWithNoResultsReturnsAnEmptyNonNullSlice(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload("OK", responseHead{Results: 0, Return: 0}, nil))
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
	if _, err := provider.Search(context.Background(), search.Request{Query: "  "}); err == nil {
		t.Fatal("Search accepted a whitespace-only query")
	}
}

func TestSearchHonoursCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload("OK", responseHead{}, nil))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := provider.Search(ctx, search.Request{Query: "q"}); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v does not wrap context.Canceled", err)
	}
}

func TestLanguageCodeReducesATagToAnISO6391Code(t *testing.T) {
	cases := map[string]string{
		"en":    "en",
		"en-US": "en",
		"es_AR": "es",
		"  DE":  "de",
	}
	for tag, want := range cases {
		got, ok := languageCode(tag)
		if !ok || got != want {
			t.Errorf("languageCode(%q) = %q, %v; want %q, true", tag, got, ok, want)
		}
	}
	// Mojeek documents `lr` and `lb` as ISO 639-1. A three-letter code would
	// be silently ignored rather than rejected, so the adapter declines to
	// send it instead of pretending the filter applied.
	for _, tag := range []string{"", "   ", "eng", "cat-ES-1979"} {
		if _, ok := languageCode(tag); ok {
			t.Errorf("languageCode(%q) reported a language", tag)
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

// TestSearchDropsAPublicationDateItCannotRepresent covers the bound on Mojeek's
// unsigned `pdate`. The field is uint64 on the wire, so a value above the
// signed range would convert to a negative timestamp and read as a date before
// 1970 — the failure the zero check already exists to prevent, and one that
// would put an impossible date in front of a reader as if it were a fact.
func TestSearchDropsAPublicationDateItCannotRepresent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload("OK",
			responseHead{Results: 1, Return: 1, Exact: boolPtr(true)},
			[]result{{URL: "https://example.test/a", Title: "Dolphins sign receiver", Desc: "Snippet.",
				PDate: math.MaxUint64}}))
	}))
	defer server.Close()

	provider := newTestProvider(t, server, nil)
	resp, err := provider.Search(context.Background(), search.Request{Query: "dolphins", Limit: 5})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(resp.Results) != 1 {
		t.Fatalf("results = %d, want 1", len(resp.Results))
	}
	if resp.Results[0].PublishedAt != nil {
		t.Errorf("published_at = %v, want it dropped: an unrepresentable date is not a date",
			*resp.Results[0].PublishedAt)
	}
	// The result itself is still usable: a missing date is a smaller problem
	// than discarding a source over it.
	if resp.Results[0].URL != "https://example.test/a" {
		t.Errorf("url = %q, want the source kept", resp.Results[0].URL)
	}
}
