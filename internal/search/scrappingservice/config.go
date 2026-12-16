// Package scrappingservice implements search.Provider against the
// scrapping-service search API.
//
// # Why this adapter exists
//
// scrapping-service owns a provider-agnostic search contract
// (`POST /v1/search`, `GET /v1/search/capabilities`) and routes each
// request to the search backends it has registered — SearXNG, Camofox and
// others. Talking to the service instead of to one backend lets the
// newsroom benefit from that routing (capability-aware selection, fallback,
// result cache) without depending on a specific engine.
//
// # Translation boundary
//
// This package is the only place that knows both vocabularies. The
// newsroom's provider-neutral `search.Request`/`search.SearchResult` types
// go in, the service's wire shapes stay here, and no scrapping-service type
// escapes the package.
//
// # Configuration
//
// See Config. Every field has a sane default; only BaseURL is required.
//
// # Usage
//
//	provider, err := scrappingservice.NewProvider(&scrappingservice.Config{
//		BaseURL: "http://localhost:8000",
//		APIKey:  os.Getenv("SCRAPPING_SERVICE_API_KEY"),
//	})
//	results, err := provider.Search(ctx, search.Request{
//		Query:     "Miami Dolphins roster changes",
//		Language:  "en",
//		TimeRange: "last_week",
//		Limit:     20,
//	})
package scrappingservice

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrInvalidConfig is returned when the configuration is unusable.
var ErrInvalidConfig = errors.New("invalid scrapping-service configuration")

// Defaults applied when a Config field is left at its zero value. They match
// the service's own limits so the adapter never asks for more than it can get.
const (
	// DefaultTimeout is the per-request HTTP timeout.
	DefaultTimeout = 30 * time.Second
	// DefaultMaxResponseSize bounds a single response body (1 MiB).
	DefaultMaxResponseSize = 1024 * 1024
	// DefaultUserAgent identifies the newsroom to the service.
	DefaultUserAgent = "local-newsroom/0.10 (scrapping-service-provider)"
	// DefaultAPIHeader is the header carrying the API key. The service
	// authenticates with an HTTP bearer token.
	DefaultAPIHeader = "Authorization"
	// DefaultAuthScheme is the credential scheme sent with DefaultAPIHeader.
	DefaultAuthScheme = "Bearer"

	// ServiceMaxLimit is the service's hard cap on results per request
	// (`limit` is 1-100) and the highest page number it accepts.
	ServiceMaxLimit = 100
	// ServiceMaxPage mirrors the service's `page` upper bound (1-100).
	ServiceMaxPage = 100

	// DefaultResultsPerPage is the page size used when paging. It equals the
	// service maximum so a large Limit costs the fewest round trips.
	DefaultResultsPerPage = ServiceMaxLimit

	// DefaultMaxPages caps how many pages one Search may fetch. It bounds the
	// work a single call can do even if the service keeps reporting more.
	DefaultMaxPages = 5

	// DefaultRetryAttempts is the number of tries for a transient failure
	// (the first attempt plus retries).
	DefaultRetryAttempts = 2
	// DefaultRetryBackoff is the delay before the first retry; it doubles per
	// attempt.
	DefaultRetryBackoff = 250 * time.Millisecond
)

// DefaultVerticals are the verticals requested when Config.Verticals is empty.
// Web and news are the two the newsroom's discovery cares about: general
// pages plus current reporting.
var DefaultVerticals = []string{"web", "news"}

// Config holds the configuration for the scrapping-service provider.
type Config struct {
	// BaseURL is the service root URL (required).
	// Example: "http://localhost:8000". A trailing "/v1" is accepted and
	// normalised away, so both forms of an existing deployment work.
	BaseURL string `json:"base_url"`

	// HTTPTimeout is the maximum duration of one HTTP request.
	// If zero, DefaultTimeout is used.
	HTTPTimeout time.Duration `json:"http_timeout,omitempty"`

	// MaxResponseSize is the maximum size of one response body, in bytes.
	// If zero, DefaultMaxResponseSize is used.
	MaxResponseSize int64 `json:"max_response_size,omitempty"`

	// UserAgent overrides DefaultUserAgent when non-empty.
	UserAgent string `json:"user_agent,omitempty"`

	// APIKey is the resolved credential value. It is sent as
	// `<AuthScheme> <APIKey>` and is never logged or persisted.
	// Leave empty for a deployment that does not require authentication.
	APIKey string `json:"api_key,omitempty"`

	// APIHeader is the header carrying APIKey.
	// If empty while APIKey is set, DefaultAPIHeader is used.
	APIHeader string `json:"api_header,omitempty"`

	// AuthScheme is the credential scheme prefixed to APIKey. When nil it is
	// derived from APIHeader: "Bearer" for the default Authorization header,
	// "" for a custom one. Set it explicitly to override that.
	AuthScheme *string `json:"auth_scheme,omitempty"`

	// Verticals are the search verticals to request (web, news, images, ...).
	// If empty, DefaultVerticals is used.
	Verticals []string `json:"verticals,omitempty"`

	// Provider names the scrapping-service provider to use. Empty means
	// "auto", which lets the service route by capability and fall back on
	// transient failures. An explicit name never falls back silently.
	Provider string `json:"provider,omitempty"`

	// SafeSearch is the safe-search level: "off", "moderate" or "strict".
	// Empty leaves the service default (moderate) in place.
	SafeSearch string `json:"safe_search,omitempty"`

	// ResultsPerPage is the page size used when a Limit needs more than one
	// page. If zero, DefaultResultsPerPage is used. Values above the service
	// maximum are capped.
	ResultsPerPage int `json:"results_per_page,omitempty"`

	// MaxPages caps the pages fetched for one search. If zero, DefaultMaxPages
	// is used. Paging is how a Limit above one page is satisfied.
	MaxPages int `json:"max_pages,omitempty"`

	// RetryAttempts is the number of tries for a transient failure
	// (transport error or 5xx). If zero, DefaultRetryAttempts is used.
	// Values below 1 are clamped to 1 (no retry).
	RetryAttempts int `json:"retry_attempts,omitempty"`

	// RetryBackoff is the delay before the first retry, doubled per attempt.
	// If zero, DefaultRetryBackoff is used.
	RetryBackoff time.Duration `json:"retry_backoff,omitempty"`

	// CheckCapabilities enables the one-shot capabilities probe that verifies
	// the requested verticals and time range are supported. On by default;
	// set false to skip the extra request entirely.
	CheckCapabilities *bool `json:"check_capabilities,omitempty"`
}

// Validate checks the configuration and returns an error if it is unusable.
func (c Config) Validate() error {
	if strings.TrimSpace(c.BaseURL) == "" {
		return &ValidationError{Field: "base_url", Message: "base_url is required"}
	}

	parsed, err := url.Parse(c.BaseURL)
	if err != nil {
		return &ValidationError{Field: "base_url", Message: "invalid URL: " + err.Error()}
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return &ValidationError{Field: "base_url", Message: "base_url must be an http or https URL"}
	}
	if parsed.Host == "" {
		return &ValidationError{Field: "base_url", Message: "base_url must include a host"}
	}

	for _, v := range c.Verticals {
		if strings.TrimSpace(v) == "" {
			return &ValidationError{Field: "verticals", Message: "verticals must not contain empty values"}
		}
	}

	switch c.SafeSearch {
	case "", "off", "moderate", "strict":
	default:
		return &ValidationError{
			Field:   "safe_search",
			Message: "safe_search must be off, moderate or strict",
		}
	}

	if c.ResultsPerPage < 0 {
		return &ValidationError{Field: "results_per_page", Message: "results_per_page must not be negative"}
	}
	if c.MaxPages < 0 {
		return &ValidationError{Field: "max_pages", Message: "max_pages must not be negative"}
	}
	if c.RetryAttempts < 0 {
		return &ValidationError{Field: "retry_attempts", Message: "retry_attempts must not be negative"}
	}

	return nil
}

// effective fills in the defaults, returning a copy so the caller's Config is
// never mutated (NewProvider may be called concurrently with the same value).
func (c Config) effective() Config {
	out := c

	if out.HTTPTimeout <= 0 {
		out.HTTPTimeout = DefaultTimeout
	}
	if out.MaxResponseSize <= 0 {
		out.MaxResponseSize = DefaultMaxResponseSize
	}
	if out.UserAgent == "" {
		out.UserAgent = DefaultUserAgent
	}
	if out.APIKey != "" && out.APIHeader == "" {
		out.APIHeader = DefaultAPIHeader
	}
	if out.APIKey != "" && out.AuthScheme == nil {
		// A bearer token is what the service's Authorization header carries.
		// A custom header receives the key verbatim, since prefixing a scheme
		// onto an arbitrary header is rarely what that deployment expects.
		if strings.EqualFold(out.APIHeader, DefaultAPIHeader) {
			scheme := DefaultAuthScheme
			out.AuthScheme = &scheme
		} else {
			scheme := ""
			out.AuthScheme = &scheme
		}
	}
	if len(out.Verticals) == 0 {
		out.Verticals = append([]string(nil), DefaultVerticals...)
	}
	if out.Provider == "" {
		out.Provider = "auto"
	}
	if out.ResultsPerPage <= 0 {
		out.ResultsPerPage = DefaultResultsPerPage
	}
	// The service rejects limit above 100, so a larger page size would fail
	// every request rather than return more.
	if out.ResultsPerPage > ServiceMaxLimit {
		out.ResultsPerPage = ServiceMaxLimit
	}
	if out.MaxPages <= 0 {
		out.MaxPages = DefaultMaxPages
	}
	if out.RetryAttempts <= 0 {
		out.RetryAttempts = DefaultRetryAttempts
	}
	if out.RetryBackoff <= 0 {
		out.RetryBackoff = DefaultRetryBackoff
	}
	if out.CheckCapabilities == nil {
		enabled := true
		out.CheckCapabilities = &enabled
	}

	return out
}

// endpoint returns the absolute URL of an API path below the service root.
// A BaseURL that already carries a "/v1" prefix is not prefixed twice.
func (c Config) endpoint(path string) (string, error) {
	base := strings.TrimSuffix(c.BaseURL, "/")
	if strings.HasSuffix(base, "/v1") {
		return base + path, nil
	}
	return base + "/v1" + path, nil
}

// capabilitiesEnabled reports whether the one-shot capabilities probe runs.
func (c Config) capabilitiesEnabled() bool {
	return c.CheckCapabilities == nil || *c.CheckCapabilities
}

// BuildHTTPClient returns an http.Client configured from c.
func (c Config) BuildHTTPClient() *http.Client {
	cfg := c.effective()
	return &http.Client{
		Timeout:   cfg.HTTPTimeout,
		Transport: &transportWithUserAgent{userAgent: cfg.UserAgent, base: http.DefaultTransport},
	}
}

// transportWithUserAgent adds the configured User-Agent to every request.
type transportWithUserAgent struct {
	userAgent string
	base      http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (t *transportWithUserAgent) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("User-Agent", t.userAgent)
	return t.base.RoundTrip(clone)
}

// ValidationError describes an unusable Config.
type ValidationError struct {
	Field   string
	Message string
}

// Error implements the error interface.
func (e *ValidationError) Error() string {
	return "validation error [" + e.Field + "]: " + e.Message
}

// Unwrap marks ErrInvalidConfig so callers can classify the failure without
// importing this package's error variable.
func (e *ValidationError) Unwrap() error {
	return ErrInvalidConfig
}
