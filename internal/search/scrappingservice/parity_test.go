package scrappingservice_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/candidate"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/scrappingservice"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/searxng"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This file proves the acceptance criterion of the ticket: scrapping-service
// results are indistinguishable from SearXNG results for downstream discovery.
//
// Both providers are pointed at fake backends that report the same three
// logical results, and the responses are pushed through the same downstream
// aggregation the workflow uses. Everything downstream reads must match.

// canonicalResults are the results both backends report, expressed in each
// backend's own wire format.
var canonicalResults = []struct {
	url     string
	title   string
	snippet string
}{
	{"https://example.com/dolphins-sign", "Dolphins sign receiver", "Miami agreed terms."},
	{"https://example.com/auction", "Receiver auction preview", "Seven rounds are expected."},
	{"https://other.example/training-camp", "Training camp opens", "Rookies reported early."},
}

func searxngBackend(t *testing.T) *httptest.Server {
	t.Helper()
	results := make([]map[string]any, 0, len(canonicalResults))
	for i, r := range canonicalResults {
		results = append(results, map[string]any{
			"title":       r.title,
			"url":         r.url,
			"content":     r.snippet,
			"engine":      "google",
			"publishedAt": "2026-03-0" + string(rune('1'+i)) + "T09:00:00Z",
		})
	}
	body, err := json.Marshal(map[string]any{
		"results":  results,
		"metadata": map[string]any{"engines": "google"},
	})
	require.NoError(t, err)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func scrappingServiceBackend(t *testing.T) *httptest.Server {
	t.Helper()
	results := make([]map[string]any, 0, len(canonicalResults))
	for i, r := range canonicalResults {
		results = append(results, map[string]any{
			"title":        r.title,
			"url":          r.url,
			"snippet":      r.snippet,
			"rank":         i + 1,
			"vertical":     "news",
			"source":       "google",
			"provider":     "searxng",
			"published_at": "2026-03-0" + string(rune('1'+i)) + "T09:00:00Z",
		})
	}
	searchBody, err := json.Marshal(map[string]any{
		"query":      "dolphins",
		"results":    results,
		"pagination": map[string]any{"page": 1, "has_more": false},
		"metadata":   map[string]any{"provider": "searxng"},
	})
	require.NoError(t, err)
	caps, err := json.Marshal(map[string]any{
		"default_provider": "auto",
		"providers":        []any{map[string]any{"name": "searxng", "available": true}},
		"verticals":        []string{"web", "news"},
		"time_ranges":      []string{"day", "week", "month", "year"},
	})
	require.NoError(t, err)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/search/capabilities" {
			_, _ = w.Write(caps)
			return
		}
		_, _ = w.Write(searchBody)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestScrappingServiceResultsMatchSearxNGDownstream(t *testing.T) {
	searxngProvider, err := searxng.NewProvider(&searxng.Config{BaseURL: searxngBackend(t).URL})
	require.NoError(t, err)
	scrappingProvider, err := scrappingservice.NewProvider(&scrappingservice.Config{BaseURL: scrappingServiceBackend(t).URL})
	require.NoError(t, err)

	ctx := context.Background()
	req := search.Request{Query: "dolphins", Limit: 10}

	searxngResp, err := searxngProvider.Search(ctx, req)
	require.NoError(t, err)
	scrappingResp, err := scrappingProvider.Search(ctx, req)
	require.NoError(t, err)

	// The results themselves must line up field for field on everything that
	// downstream consumers read.
	require.Len(t, searxngResp.Results, len(canonicalResults))
	require.Len(t, scrappingResp.Results, len(canonicalResults))

	for i := range canonicalResults {
		want, got := searxngResp.Results[i], scrappingResp.Results[i]
		assert.Equal(t, want.URL, got.URL, "result %d URL", i)
		assert.Equal(t, deref(want.Title), deref(got.Title), "result %d title", i)
		assert.Equal(t, deref(want.Snippet), deref(got.Snippet), "result %d snippet", i)
		assert.Equal(t, want.Rank, got.Rank, "result %d rank", i)
		assert.Equal(t, want.SourceDomain, got.SourceDomain, "result %d source domain", i)
		require.NotNil(t, want.PublishedAt, "result %d published date", i)
		require.NotNil(t, got.PublishedAt, "result %d published date", i)
		assert.True(t, want.PublishedAt.Equal(*got.PublishedAt), "result %d published date", i)
	}

	// The full downstream aggregation must produce the same candidates, with
	// identical ordering, ranks and provenance apart from the provider name
	// that identifies which backend served the result.
	want := candidate.BuildCandidates([]search.Response{searxngResp}, candidate.DefaultConfig())
	got := candidate.BuildCandidates([]search.Response{scrappingResp}, candidate.DefaultConfig())

	require.Len(t, got.Candidates, len(want.Candidates))
	for i := range want.Candidates {
		assert.Equal(t, want.Candidates[i].CandidateURL, got.Candidates[i].CandidateURL, "candidate %d URL", i)
		assert.Equal(t, want.Candidates[i].BestRank, got.Candidates[i].BestRank, "candidate %d rank", i)
		assert.Equal(t, want.Candidates[i].BestQueryIndex, got.Candidates[i].BestQueryIndex, "candidate %d query", i)
		assert.Equal(t, want.Candidates[i].SelectionRank, got.Candidates[i].SelectionRank, "candidate %d selection", i)

		require.Len(t, got.Candidates[i].Provenance, len(want.Candidates[i].Provenance))
		for j := range want.Candidates[i].Provenance {
			assert.Equal(t, want.Candidates[i].Provenance[j].Rank, got.Candidates[i].Provenance[j].Rank)
			assert.Equal(t, want.Candidates[i].Provenance[j].OriginalURL, got.Candidates[i].Provenance[j].OriginalURL)
			assert.Equal(t, deref(want.Candidates[i].Provenance[j].Title), deref(got.Candidates[i].Provenance[j].Title))
			assert.Equal(t, deref(want.Candidates[i].Provenance[j].Snippet), deref(got.Candidates[i].Provenance[j].Snippet))
			// Provenance still explains where the URL came from; only the
			// provider label differs, which is the point of the ticket.
			assert.NotEmpty(t, got.Candidates[i].Provenance[j].ProviderName)
		}
	}

	assert.Equal(t, want.TotalCandidates, got.TotalCandidates)
	assert.Equal(t, want.SelectedCount, got.SelectedCount)
}

func TestScrappingServiceResponseMarshalsLikeSearxNG(t *testing.T) {
	// Both responses travel the same JSON path into reports and run artifacts,
	// so the shape must be interchangeable.
	scrappingProvider, err := scrappingservice.NewProvider(&scrappingservice.Config{BaseURL: scrappingServiceBackend(t).URL})
	require.NoError(t, err)

	resp, err := scrappingProvider.Search(context.Background(), search.Request{Query: "dolphins"})
	require.NoError(t, err)

	encoded, err := json.Marshal(resp)
	require.NoError(t, err)

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	_, hasResults := decoded["results"]
	assert.True(t, hasResults, "the response must serialise with the shared contract's field names: %s", encoded)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// TestNoScrappingServiceTypeLeaksDownstream asserts that nothing
// provider-specific survives the contract: the response serialises with the
// shared field names and carries no scrapping-service vocabulary.
func TestNoScrappingServiceTypeLeaksDownstream(t *testing.T) {
	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{BaseURL: scrappingServiceBackend(t).URL})
	require.NoError(t, err)

	// The workflow only ever holds the contract type, never the adapter.
	var asInterface search.Provider = provider
	resp, err := asInterface.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)

	body, err := json.Marshal(resp.Results)
	require.NoError(t, err)
	for _, term := range []string{"vertical", "safe_search", "pagination", "capabilities"} {
		assert.NotContains(t, string(body), term)
	}
}
