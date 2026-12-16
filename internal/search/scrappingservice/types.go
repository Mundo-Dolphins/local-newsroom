package scrappingservice

import (
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// searchRequest is the body of POST /v1/search.
//
// The service rejects unknown fields (`extra="forbid"`), so this struct must
// stay a subset of the documented contract: no provider-specific parameter
// names, no fields the service does not define.
type searchRequest struct {
	Query      string   `json:"query"`
	Verticals  []string `json:"verticals,omitempty"`
	Language   string   `json:"language,omitempty"`
	TimeRange  string   `json:"time_range,omitempty"`
	SafeSearch string   `json:"safe_search,omitempty"`
	Page       int      `json:"page"`
	Limit      int      `json:"limit,omitempty"`
	Provider   string   `json:"provider,omitempty"`
}

// searchResponse is the envelope of a successful POST /v1/search.
type searchResponse struct {
	Query      string        `json:"query"`
	Results    []apiResult   `json:"results"`
	Pagination apiPagination `json:"pagination"`
	Metadata   apiMetadata   `json:"metadata"`
}

// apiResult is one normalized result in the service's public shape.
type apiResult struct {
	Title        *string    `json:"title"`
	URL          string     `json:"url"`
	Snippet      *string    `json:"snippet"`
	Rank         int        `json:"rank"`
	Vertical     string     `json:"vertical"`
	Source       *string    `json:"source"`
	Provider     string     `json:"provider"`
	ThumbnailURL *string    `json:"thumbnail_url"`
	PublishedAt  *time.Time `json:"published_at"`
}

// apiPagination describes result paging. The pointers matter: null means the
// provider does not report that field, which is different from zero.
type apiPagination struct {
	Page         *int  `json:"page"`
	HasMore      *bool `json:"has_more"`
	TotalPages   *int  `json:"total_pages"`
	TotalResults *int  `json:"total_results"`
}

// searchMetadata is the service's response metadata, flattened onto the
// diagnostic fields the newsroom exposes.
type searchMetadata struct {
	Provider             string
	ProvidersAttempted   []string
	FallbackOccurred     bool
	FromCache            bool
	Stale                bool
	CachedAt             time.Time
	CacheAgeSeconds      *float64
	ElapsedMS            int
	Warnings             []string
	DegradedCapabilities []string
}

// apiMetadata is the wire shape of the metadata block.
type apiMetadata struct {
	Provider             string     `json:"provider"`
	ProvidersAttempted   []string   `json:"providers_attempted"`
	FallbackOccurred     bool       `json:"fallback_occurred"`
	FromCache            bool       `json:"from_cache"`
	Stale                bool       `json:"stale"`
	CachedAt             *time.Time `json:"cached_at"`
	CacheAgeSeconds      *float64   `json:"cache_age_seconds"`
	ElapsedMS            int        `json:"elapsed_ms"`
	Warnings             []string   `json:"warnings"`
	DegradedCapabilities []string   `json:"degraded_capabilities"`
}

// toMetadata lifts the wire metadata onto the internal diagnostic shape.
func toMetadata(raw apiMetadata) searchMetadata {
	out := searchMetadata{
		Provider:             raw.Provider,
		ProvidersAttempted:   raw.ProvidersAttempted,
		FallbackOccurred:     raw.FallbackOccurred,
		FromCache:            raw.FromCache,
		Stale:                raw.Stale,
		ElapsedMS:            raw.ElapsedMS,
		Warnings:             raw.Warnings,
		DegradedCapabilities: raw.DegradedCapabilities,
		CacheAgeSeconds:      raw.CacheAgeSeconds,
	}
	if raw.CachedAt != nil {
		out.CachedAt = *raw.CachedAt
	}
	return out
}

// convertResult maps a service result onto the newsroom's SearchResult.
//
// rank is the position within the whole result set (1-based), which is what
// the contract promises; the service's own per-vertical rank is a narrower
// notion and is not the same thing once several verticals are combined.
func convertResult(raw apiResult, rank int) search.SearchResult {
	out := search.SearchResult{
		// The service contract has no result identifier. The URL is the only
		// stable per-result value it offers, and downstream code treats the ID
		// as opaque, so it doubles as the identifier.
		ID:           raw.URL,
		URL:          raw.URL,
		Title:        nonEmpty(raw.Title),
		Snippet:      nonEmpty(raw.Snippet),
		ProviderName: provenance(raw),
		Rank:         rank,
		PublishedAt:  raw.PublishedAt,
		SourceDomain: sourceDomain(raw.URL),
	}
	return out
}

// provenance names the backend that produced a result.
//
// The service reports the provider that answered plus, when known, the
// underlying source it used. Both are provenance the operator may need, so
// the source is appended when it differs from the provider.
func provenance(raw apiResult) string {
	provider := raw.Provider
	if provider == "" {
		// A result without a provider still came from somewhere; naming the
		// adapter is more useful than an empty string.
		return search.ProviderScrappingService
	}
	source := ""
	if raw.Source != nil {
		source = *raw.Source
	}
	if source == "" || source == provider {
		return provider
	}
	return provider + "/" + source
}

// nonEmpty turns an empty string pointer into nil, so "not reported" and
// "reported empty" look the same downstream — matching how the SearXNG
// adapter presents unknown titles and snippets.
func nonEmpty(s *string) *string {
	if s == nil || *s == "" {
		return nil
	}
	return s
}
