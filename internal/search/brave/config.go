// Package brave implements search.Provider against the Brave Search API.
//
// # Why this adapter exists
//
// SearXNG and scrapping-service are self-hosted: when they are down, the
// newsroom discovers nothing and there is nowhere else to go. Brave is a
// hosted, first-party index with its own infrastructure, so it gives the
// fallback chain somewhere to go when the operator's own backends are the
// thing that is broken.
//
// It is a *paid* service, and that shapes the design more than anything else
// here:
//
//   - It is never part of a default chain. A backend that bills per request
//     must only run because an operator asked for it, never because a
//     fallback fired unattended (see search.PaidProviders).
//   - Only successful requests are billed, so an untranslatable time range is
//     refused *before* the round trip rather than after it.
//   - Errors that mean "your money ran out" are typed separately from errors
//     that mean "this backend cannot serve you now", because the second one
//     is exactly what the fallback chain exists for.
//
// # Translation boundary
//
// This package is the only place that knows both vocabularies. The
// newsroom's provider-neutral search.Request goes in; Brave's wire shapes
// stay here; no Brave type escapes the package.
//
// # Configuration
//
// See Config. BaseURL has a default (Brave is a hosted service, so the
// endpoint is not something an operator normally configures); the API key is
// what makes a configuration usable.
//
// # Usage
//
//	provider, err := brave.NewProvider(&brave.Config{
//		APIKey: os.Getenv("BRAVE_SEARCH_API_KEY"),
//	})
//	results, err := provider.Search(ctx, search.Request{
//		Query:     "Miami Dolphins roster changes",
//		Language:  "en",
//		TimeRange: "last_week",
//		Limit:     20,
//	})
package brave

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrInvalidConfig is returned when the configuration is unusable.
var ErrInvalidConfig = errors.New("invalid brave configuration")

// Defaults applied when a Config field is left at its zero value.
//
// They follow the published API contract, so the adapter never asks Brave
// for more than it will serve: at most 20 results per page, and at most 10
// pages per query.
const (
	// DefaultBaseURL is the Brave API host. Brave is a hosted service, so
	// this is a default rather than a requirement.
	DefaultBaseURL = "https://api.search.brave.com"

	// DefaultAPIHeader is the header carrying the subscription token. Brave
	// rejects a request that does not present a valid key here.
	DefaultAPIHeader = "X-Subscription-Token"

	// DefaultTimeout is the per-request HTTP timeout.
	DefaultTimeout = 30 * time.Second

	// DefaultMaxResponseSize bounds one response body (2 MiB). Brave answers
	// with more than web results by default — infoboxes, discussions, videos
	// — so the bound is larger than a web-only payload needs, and the adapter
	// narrows the response with ResultFilter rather than by truncating it.
	DefaultMaxResponseSize = 2 * 1024 * 1024

	// DefaultUserAgent identifies the newsroom to Brave.
	DefaultUserAgent = "local-newsroom/0.10 (brave-provider)"

	// ServiceMaxResultsPerPage is Brave's hard cap on `count` per request.
	ServiceMaxResultsPerPage = 20

	// ServiceMaxOffset is Brave's hard cap on the `offset` page index. Brave
	// documents `offset` as "number of pages (of count results) to skip", so it
	// counts pages rather than results, and it is zero-based: the second page
	// is offset=1 with any count.
	ServiceMaxOffset = 9

	// ServiceMaxPages is how many pages one query can reach. It is derived
	// from the offset cap rather than chosen: with zero-based page indices the
	// highest page index Brave serves is ServiceMaxOffset, so a request limit
	// above ServiceMaxPages would be refused rather than served. Accepting one
	// would be worse than capping it — the refusal lands mid-loop, after
	// earlier pages have already been billed and collected.
	ServiceMaxPages = ServiceMaxOffset + 1

	// DefaultResultsPerPage is the page size used when paging. It equals the
	// service maximum so a large Limit costs the fewest billable requests —
	// every extra page is another charge.
	DefaultResultsPerPage = ServiceMaxResultsPerPage

	// DefaultMaxPages caps how many pages one Search may fetch. With
	// ResultsPerPage at the service maximum this reaches 100 results, and it
	// bounds the cost one call can incur even if Brave keeps reporting more.
	DefaultMaxPages = 5

	// DefaultRetryAttempts is the number of tries for a transient failure
	// (transport error or 5xx).
	DefaultRetryAttempts = 2

	// DefaultRetryBackoff is the delay before the first retry; it doubles per
	// attempt.
	DefaultRetryBackoff = 250 * time.Millisecond

	// QueryMaxChars is Brave's documented query length limit.
	QueryMaxChars = 600
	// QueryMaxWords is Brave's documented query word limit.
	QueryMaxWords = 75
)

// searchPath is the Web Search endpoint below the API host.
const searchPath = "/res/v1/web/search"

// DefaultResultFilter narrows the response to the verticals this adapter
// consumes.
//
// Brave returns discussions, FAQs, infoboxes, news, videos and web results in
// one payload unless it is told otherwise. The newsroom maps `web.results`
// only: those are the entries with an absolute page date (`page_age`) and a
// plain snippet. Brave's news vertical is deliberately not consumed — see
// SupportedResultFilters for what is available and why it is left out.
var DefaultResultFilter = []string{"web"}

// SupportedResultFilters lists the result types Brave can return and which
// ones this adapter maps. It is documentation in code form: the news vertical
// is available from Brave and is not used here, and a reader should be able
// to find that out without reading the client.
var SupportedResultFilters = []string{
	"web",         // consumed: title, url, description, page_age, language
	"news",        // available, not consumed (see ResultFilter)
	"discussions", // available, not consumed
	"faq",         // available, not consumed
	"infobox",     // available, not consumed
	"videos",      // available, not consumed
	"locations",   // available, not consumed; needs a second request
}

// Config holds the configuration for the Brave Search provider.
type Config struct {
	// BaseURL is the Brave API host. If empty, DefaultBaseURL is used.
	// Example: "https://api.search.brave.com".
	BaseURL string `json:"base_url,omitempty"`

	// APIKey is the resolved subscription token, sent in APIHeader. It is
	// never logged, persisted, or included in an error message.
	//
	// An empty key is a configuration error rather than an anonymous request:
	// Brave rejects an unauthenticated call, and failing here says so before
	// the operator spends a run discovering it.
	APIKey string `json:"api_key,omitempty"`

	// APIHeader is the header carrying APIKey.
	// If empty while APIKey is set, DefaultAPIHeader is used.
	APIHeader string `json:"api_header,omitempty"`

	// HTTPTimeout is the maximum duration of one HTTP request.
	// If zero, DefaultTimeout is used.
	HTTPTimeout time.Duration `json:"http_timeout,omitempty"`

	// MaxResponseSize is the maximum size of one response body, in bytes.
	// If zero, DefaultMaxResponseSize is used.
	MaxResponseSize int64 `json:"max_response_size,omitempty"`

	// UserAgent overrides DefaultUserAgent when non-empty.
	UserAgent string `json:"user_agent,omitempty"`

	// Country is the two-character country code results come from ("US",
	// "GB", ... or "ALL" for worldwide). If empty, Brave applies its own
	// default.
	Country string `json:"country,omitempty"`

	// SafeSearch is the adult-content filter: "off", "moderate" or "strict".
	// If empty, Brave applies its own default (moderate).
	SafeSearch string `json:"safe_search,omitempty"`

	// ResultFilter lists the result types to request. If empty,
	// DefaultResultFilter is used. Narrowing it keeps the payload — and the
	// parse cost — small; Brave ignores a type the plan does not include
	// rather than failing.
	ResultFilter []string `json:"result_filter,omitempty"`

	// ExtraSnippets asks for up to five alternative excerpts per result. It
	// requires a plan that includes them; Brave ignores the parameter
	// otherwise. Nil leaves the decision to Brave.
	ExtraSnippets *bool `json:"extra_snippets,omitempty"`

	// TextDecorations controls the `<strong>` markers Brave wraps around query
	// matches in a snippet. Nil means "off": the newsroom stores snippets as
	// plain text and feeds them to a model, so markup in them is noise at best
	// and a prompt-injection surface at worst.
	TextDecorations *bool `json:"text_decorations,omitempty"`

	// ResultsPerPage is the page size used when a Limit needs more than one
	// page. If zero, DefaultResultsPerPage is used; values above the service
	// maximum are capped.
	ResultsPerPage int `json:"results_per_page,omitempty"`

	// MaxPages caps the pages fetched for one search. If zero, DefaultMaxPages
	// is used. Every page is a billable request, so this is a cost bound as
	// much as a work bound.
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
			Message: "api_key is required: the Brave Search API rejects a request without a subscription token",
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

	switch c.SafeSearch {
	case "", "off", "moderate", "strict":
	default:
		return &ValidationError{
			Field:   "safe_search",
			Message: "safe_search must be off, moderate or strict",
		}
	}

	for _, filter := range c.ResultFilter {
		if strings.TrimSpace(filter) == "" {
			return &ValidationError{Field: "result_filter", Message: "result_filter must not contain empty values"}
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
	if out.APIHeader == "" {
		out.APIHeader = DefaultAPIHeader
	}
	if len(out.ResultFilter) == 0 {
		out.ResultFilter = append([]string(nil), DefaultResultFilter...)
	}
	if out.ResultsPerPage <= 0 {
		out.ResultsPerPage = DefaultResultsPerPage
	}
	// Brave rejects count above 20, so a larger page size would fail every
	// request rather than return more.
	if out.ResultsPerPage > ServiceMaxResultsPerPage {
		out.ResultsPerPage = ServiceMaxResultsPerPage
	}
	if out.MaxPages <= 0 {
		out.MaxPages = DefaultMaxPages
	}
	// Brave refuses a page index above ServiceMaxOffset, so a larger bound
	// would turn a long Limit into a failure part-way through the search
	// rather than into more results. Capping is what keeps the bound honest:
	// the operator asked for work the service can actually do.
	if out.MaxPages > ServiceMaxPages {
		out.MaxPages = ServiceMaxPages
	}
	if out.RetryAttempts <= 0 {
		out.RetryAttempts = DefaultRetryAttempts
	}
	if out.RetryBackoff <= 0 {
		out.RetryBackoff = DefaultRetryBackoff
	}
	if out.TextDecorations == nil {
		off := false
		out.TextDecorations = &off
	}

	return out
}

// endpoint returns the absolute URL of the Web Search endpoint.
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
