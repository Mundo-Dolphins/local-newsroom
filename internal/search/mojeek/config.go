// Package mojeek implements search.Provider against the Mojeek Search API.
//
// # Why this adapter exists
//
// Mojeek is a hosted, independent web index with its own crawler and its own
// infrastructure. Like Brave it gives the newsroom's fallback chain somewhere
// to go when the operator's own SearXNG or scrapping-service deployment is
// the thing that is broken, and like Brave it is paid, so it never joins a
// default chain (see search.PaidProviders).
//
// The two adapters are deliberately not shareable code. Mojeek's contract
// differs from Brave's in the ways that matter most to a fallback chain:
//
//   - The credential travels in a **query parameter**, not a header. That is
//     a leak surface: a URL with the key in it ends up in proxies, access
//     logs and error messages. This package keeps the key out of every string
//     it can produce, and redacts it from the URL it logs.
//   - Failures are reported **inside an HTTP 200**, as
//     `status: "ERROR: <message>"`. Mojeek publishes no HTTP status codes and
//     no error codes, so there is no vocabulary to branch on — only free
//     text. The classification this package applies is a documented
//     heuristic, and its blind spot is documented with it.
//   - Absolute date filtering is exact (`since`/`before` accept `YYYYMMDD`),
//     so a newsroom window is translated exactly rather than rounded to a
//     preset, and "before <date>" — which Brave cannot express — can be.
//
// # Translation boundary
//
// This package is the only place that knows both vocabularies. The
// newsroom's provider-neutral search.Request goes in; Mojeek's wire shapes
// stay here; no Mojeek type escapes the package.
//
// # Configuration
//
// See Config. BaseURL has a default; the API key is what makes a
// configuration usable.
//
// # Usage
//
//	provider, err := mojeek.NewProvider(&mojeek.Config{
//		APIKey: os.Getenv("MOJEEK_API_KEY"),
//	})
//	results, err := provider.Search(ctx, search.Request{
//		Query:     "Miami Dolphins roster changes",
//		Language:  "en",
//		TimeRange: "last_week",
//		Limit:     10,
//	})
package mojeek

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrInvalidConfig is returned when the configuration is unusable.
var ErrInvalidConfig = errors.New("invalid mojeek configuration")

// Defaults applied when a Config field is left at its zero value.
const (
	// DefaultBaseURL is the Mojeek API host.
	DefaultBaseURL = "https://api.mojeek.com"

	// DefaultAPIKeyParam is the query parameter carrying the API key. Mojeek
	// authenticates with the key in the query string; it documents no header
	// alternative.
	DefaultAPIKeyParam = "api_key"

	// DefaultTimeout is the per-request HTTP timeout.
	DefaultTimeout = 30 * time.Second

	// DefaultMaxResponseSize bounds one response body (1 MiB).
	DefaultMaxResponseSize = 1024 * 1024

	// DefaultUserAgent identifies the newsroom to Mojeek.
	DefaultUserAgent = "local-newsroom/0.10 (mojeek-provider)"

	// DefaultResultsPerPage is the `t` (results per page) default.
	//
	// It is deliberately the *lowest* published plan cap: Mojeek's Startup
	// plan serves at most 10 results per request, Business at most 40,
	// Enterprise at most 100. A default that worked on every plan is the
	// only safe default, because a plan with a lower cap would reject the
	// request instead of truncating it. An operator on a higher plan raises
	// ResultsPerPage themselves.
	DefaultResultsPerPage = 10

	// MaxResultsPerPage is the highest per-request count any plan serves.
	MaxResultsPerPage = 100

	// DefaultMaxPages caps how many pages one Search may fetch. Every page is
	// a billable request, so this is a cost bound as much as a work bound.
	DefaultMaxPages = 5

	// DefaultRetryAttempts is the number of tries for a transient failure
	// (transport error or 5xx).
	DefaultRetryAttempts = 2

	// DefaultRetryBackoff is the delay before the first retry; it doubles per
	// attempt.
	DefaultRetryBackoff = 250 * time.Millisecond

	// DefaultLanguageBoost is the strength of the language boost Mojeek
	// recommends (100) when a language is configured.
	DefaultLanguageBoost = 100
)

// searchPath is the search endpoint below the API host.
const searchPath = "/search"

// Config holds the configuration for the Mojeek provider.
type Config struct {
	// BaseURL is the Mojeek API host. If empty, DefaultBaseURL is used.
	// Example: "https://api.mojeek.com".
	BaseURL string `json:"base_url,omitempty"`

	// APIKey is the resolved API key, sent in the APIKeyParam query parameter.
	//
	// An empty key is a configuration error rather than an anonymous request:
	// Mojeek bills per request against an account, so a request without a key
	// is a request that cannot be served, and failing here says so before the
	// operator spends a run discovering it.
	APIKey string `json:"api_key,omitempty"`

	// APIKeyParam is the query parameter carrying APIKey.
	// If empty while APIKey is set, DefaultAPIKeyParam is used.
	APIKeyParam string `json:"api_key_param,omitempty"`

	// HTTPTimeout is the maximum duration of one HTTP request.
	// If zero, DefaultTimeout is used.
	HTTPTimeout time.Duration `json:"http_timeout,omitempty"`

	// MaxResponseSize is the maximum size of one response body, in bytes.
	// If zero, DefaultMaxResponseSize is used.
	MaxResponseSize int64 `json:"max_response_size,omitempty"`

	// UserAgent overrides DefaultUserAgent when non-empty.
	UserAgent string `json:"user_agent,omitempty"`

	// Language is the ISO 639-1 language to *restrict* results to. It applies
	// when the request itself carries no language.
	//
	// Empty leaves the request's own language in charge, which is the normal
	// case: the newsroom's planner sets a language per query.
	Language string `json:"language,omitempty"`

	// RestrictLanguage sends Mojeek's `lr` (restrict to a language) rather
	// than its `lb`/`lbb` (boost pages in a language).
	//
	// The default is true, matching what the rest of the newsroom does: a
	// language setting means "results in this language", and a boost would
	// still return pages in every other language whenever the restricted set
	// was thin. Mojeek's own quickstart recommends the boost; this adapter
	// chooses the restriction and says so, because the two are not the same
	// question.
	RestrictLanguage *bool `json:"restrict_language,omitempty"`

	// SafeSearch turns adult filtering on (`safe=1`). Mojeek's default is off.
	SafeSearch bool `json:"safe_search,omitempty"`

	// IncludeDates asks for the last-modified date (`date=1`). Nil means "ask
	// for it", which is what the contract's PublishedAt needs and costs nothing
	// extra. Mojeek also offers a last-crawled date (`cdate`); it is not asked
	// for, because a crawl date says when Mojeek looked at the page rather than
	// when it changed.
	IncludeDates *bool `json:"include_dates,omitempty"`

	// ResultsPerPage is the `t` value: results per page. If zero,
	// DefaultResultsPerPage is used; values above MaxResultsPerPage are
	// capped. A plan with a lower cap rejects a larger value rather than
	// truncating it.
	ResultsPerPage int `json:"results_per_page,omitempty"`

	// MaxPages caps the pages fetched for one search. If zero, DefaultMaxPages
	// is used.
	MaxPages int `json:"max_pages,omitempty"`

	// RetryAttempts is the number of tries for a transient failure
	// (transport error or 5xx). If zero, DefaultRetryAttempts is used.
	RetryAttempts int `json:"retry_attempts,omitempty"`

	// RetryBackoff is the delay before the first retry, doubled per attempt.
	// If zero, DefaultRetryBackoff is used.
	RetryBackoff time.Duration `json:"retry_backoff,omitempty"`
}

// Validate checks the configuration and returns an error if it is unusable.
func (c Config) Validate() error {
	if strings.TrimSpace(c.APIKey) == "" {
		return &ValidationError{
			Field:   "api_key",
			Message: "api_key is required: the Mojeek Search API bills per request against an account",
		}
	}

	base := c.BaseURL
	if strings.TrimSpace(base) == "" {
		base = DefaultBaseURL
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return &ValidationError{Field: "base_url", Message: "invalid URL: " + err.Error()}
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return &ValidationError{Field: "base_url", Message: "base_url must be an http or https URL"}
	}
	if parsed.Host == "" {
		return &ValidationError{Field: "base_url", Message: "base_url must include a host"}
	}
	// A base URL that already carries the key would put a credential in a
	// place the adapter does not control.
	if parsed.RawQuery != "" {
		return &ValidationError{
			Field:   "base_url",
			Message: "base_url must not carry query parameters",
		}
	}

	if c.Language != "" {
		if _, ok := languageCode(c.Language); !ok {
			return &ValidationError{
				Field:   "language",
				Message: "language must be an ISO 639-1 language code (e.g. \"en\")",
			}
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

	if strings.TrimSpace(out.BaseURL) == "" {
		out.BaseURL = DefaultBaseURL
	}
	if out.HTTPTimeout <= 0 {
		out.HTTPTimeout = DefaultTimeout
	}
	if out.MaxResponseSize <= 0 {
		out.MaxResponseSize = DefaultMaxResponseSize
	}
	if out.UserAgent == "" {
		out.UserAgent = DefaultUserAgent
	}
	if out.APIKeyParam == "" {
		out.APIKeyParam = DefaultAPIKeyParam
	}
	if out.RestrictLanguage == nil {
		restrict := true
		out.RestrictLanguage = &restrict
	}
	if out.IncludeDates == nil {
		ask := true
		out.IncludeDates = &ask
	}
	if out.ResultsPerPage <= 0 {
		out.ResultsPerPage = DefaultResultsPerPage
	}
	if out.ResultsPerPage > MaxResultsPerPage {
		out.ResultsPerPage = MaxResultsPerPage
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

	return out
}

// endpoint returns the absolute URL of the search endpoint.
func (c Config) endpoint() (string, error) {
	base := strings.TrimSuffix(c.effective().BaseURL, "/")
	if base == "" {
		return "", errors.New("base_url is required")
	}
	return base + searchPath, nil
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
