package brave

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// Provider implements search.Provider against the Brave Search API.
//
// A Provider is safe for concurrent use: it holds an http.Client and
// immutable configuration.
type Provider struct {
	client    *http.Client
	config    Config
	searchURL string
}

// Compile-time check that Provider implements the contract.
//
// Brave deliberately does not implement search.Diagnostician. It publishes no
// health or readiness endpoint, and its Admin API — the only place that
// reports usage — needs a separate admin key that cannot run searches.
// Inventing a probe would either spend the operator's money to learn what the
// search call below was about to tell them anyway, or report something that
// is not a live fact. `newsroom search check` therefore reports "not
// reported" for the self-report, and gets Brave's real answer from the search
// call itself.
var _ search.Provider = (*Provider)(nil)

// NewProvider creates a Brave provider from config.
// It returns an error wrapping ErrInvalidConfig when the configuration is
// unusable.
func NewProvider(config *Config) (*Provider, error) {
	if config == nil {
		return nil, fmt.Errorf("%w: config is nil", ErrInvalidConfig)
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	cfg := config.effective()

	searchURL, err := cfg.endpoint()
	if err != nil {
		return nil, &ValidationError{Field: "base_url", Message: err.Error()}
	}

	return &Provider{
		client:    cfg.BuildHTTPClient(),
		config:    cfg,
		searchURL: searchURL,
	}, nil
}

// Name reports the provider name used for provenance when a result carries
// none of its own.
func (p *Provider) Name() string { return search.ProviderBrave }

// Search implements search.Provider.Search.
//
// A Limit above one page is satisfied by paging. Every page is a billable
// request, so the adapter asks for as much as Brave will serve per request
// (ServiceMaxResultsPerPage) rather than matching the Limit exactly.
func (p *Provider) Search(ctx context.Context, req search.Request) (search.Response, error) {
	if err := req.Validate(); err != nil {
		return search.Response{}, fmt.Errorf("invalid request: %w", err)
	}
	if strings.TrimSpace(req.Query) == "" {
		// Brave rejects a whitespace-only query, and a rejected request is
		// still a round trip: fail before it rather than after it.
		return search.Response{}, &search.ValidationError{
			Field:   "query",
			Message: "query cannot be empty",
		}
	}
	if err := checkQuery(req.Query); err != nil {
		return search.Response{}, err
	}

	base, err := p.buildParams(req)
	if err != nil {
		return search.Response{}, err
	}

	limit := req.Limit
	if limit <= 0 {
		limit = search.DefaultLimit
	}

	var (
		results  = make([]search.SearchResult, 0, limit)
		warnings []string
	)

	for page := 0; page < p.config.MaxPages && len(results) < limit; page++ {
		if err := ctx.Err(); err != nil {
			return search.Response{}, contextError(err)
		}

		params := base
		params.Set("count", strconv.Itoa(p.config.ResultsPerPage))
		params.Set("offset", strconv.Itoa(page))

		var resp searchResponse
		quota, err := p.get(ctx, params, &resp)
		if err != nil {
			return search.Response{}, err
		}
		if quota.quotaExhausted() {
			// The search worked; the account will not work much longer. Saying
			// so now is the difference between an operator topping up and one
			// discovering the outage at the next run.
			warnings = append(warnings, fmt.Sprintf(
				"the Brave monthly request quota is exhausted (%d of %d used); further searches will be refused until it resets",
				quota.MonthlyLimit-quota.MonthlyRemaining, quota.MonthlyLimit))
		}

		for _, raw := range resp.Web.Results {
			if len(results) >= limit {
				break
			}
			results = append(results, convertResult(raw, len(results)+1))
		}

		// An empty page ends the search whatever Brave claims. Otherwise
		// more_results_available is authoritative when reported, and only then
		// does a short page mean "this is all there is".
		if len(resp.Web.Results) == 0 {
			break
		}
		if resp.Query != nil && resp.Query.MoreResultsAvailable != nil {
			if !*resp.Query.MoreResultsAvailable {
				break
			}
		} else if len(resp.Web.Results) < p.config.ResultsPerPage {
			break
		}
	}

	info := providerInfo(p.config, warnings)
	return search.Response{
		OriginalQuery: req.Query,
		// Results is never nil, so downstream code can range over it without
		// a nil check — the invariant the other adapters keep.
		Results:      results,
		ProviderInfo: info,
	}, nil
}

// checkQuery enforces Brave's documented query limits before the request is
// billed. Brave would answer 422, which is the same news at one round trip
// later.
func checkQuery(query string) error {
	trimmed := strings.TrimSpace(query)
	if len(trimmed) > QueryMaxChars {
		return &search.ValidationError{
			Field: "query",
			Message: fmt.Sprintf("query is %d characters; the Brave Search API accepts at most %d",
				len(trimmed), QueryMaxChars),
		}
	}
	if words := len(strings.Fields(trimmed)); words > QueryMaxWords {
		return &search.ValidationError{
			Field: "query",
			Message: fmt.Sprintf("query has %d words; the Brave Search API accepts at most %d",
				words, QueryMaxWords),
		}
	}
	return nil
}

// buildParams maps the newsroom request onto Brave's query parameters.
// count and offset are filled in per page by Search.
func (p *Provider) buildParams(req search.Request) (url.Values, error) {
	params := url.Values{}
	params.Set("q", strings.TrimSpace(req.Query))

	for _, filter := range p.config.ResultFilter {
		params.Add("result_filter", strings.TrimSpace(filter))
	}

	if lang, ok := searchLanguage(req.Language); ok {
		params.Set("search_lang", lang)
	}
	if country := strings.TrimSpace(p.config.Country); country != "" {
		params.Set("country", country)
	}
	if safe := strings.TrimSpace(p.config.SafeSearch); safe != "" {
		params.Set("safesearch", safe)
	}
	if p.config.ExtraSnippets != nil {
		params.Set("extra_snippets", strconv.FormatBool(*p.config.ExtraSnippets))
	}
	if p.config.TextDecorations != nil {
		params.Set("text_decorations", strconv.FormatBool(*p.config.TextDecorations))
	}

	if req.TimeRange != "" {
		freshness, ok := TimeRange(req.TimeRange, time.Now())
		if !ok {
			// Refuse rather than drop. Silently widening a recency filter the
			// operator asked for would return stale sources as if they were
			// current ones, and on a paid provider the refused request is the
			// cheap outcome.
			return nil, &BraveError{
				Type: TypeValidation,
				Message: fmt.Sprintf("time range %q has no equivalent in the Brave contract (supported: %s)",
					req.TimeRange, strings.Join(SupportedTimeRanges(), ", ")),
			}
		}
		params.Set("freshness", freshness)
	}

	return params, nil
}

// searchLanguage reduces an RFC 5646 tag to the language code Brave's
// search_lang accepts.
//
// Brave documents search_lang as a two-or-more-character language code, and
// the newsroom's language is a full tag ("en-US"). The primary subtag is the
// part that names the language; the region is a targeting concern Brave
// expresses separately with `country`, which this adapter does not derive from
// a tag because a region in a language tag is not always the country the
// operator wants results from.
func searchLanguage(tag string) (string, bool) {
	trimmed := strings.TrimSpace(tag)
	if trimmed == "" {
		return "", false
	}
	// RFC 5646 separates the language from its region with a hyphen, but a
	// configured language is often typed with an underscore. Both are cut so a
	// tag does not silently become a language that does not exist.
	primary, _, _ := strings.Cut(trimmed, "-")
	primary, _, _ = strings.Cut(primary, "_")
	if primary == "" {
		return "", false
	}
	return strings.ToLower(primary), true
}

// get performs one search request with retries for transient failures, and
// returns the rate-limit report Brave sent with it.
func (p *Provider) get(ctx context.Context, params url.Values, out *searchResponse) (rateLimit, error) {
	target := p.searchURL + "?" + params.Encode()

	attempts := p.config.RetryAttempts
	var lastErr error

	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return rateLimit{}, contextError(ctx.Err())
			case <-time.After(p.config.RetryBackoff << uint(attempt-1)):
			}
		}

		limit, resp, err := p.do(ctx, target)
		if err == nil {
			if err := unmarshalJSON(resp, out); err != nil {
				return limit, fmt.Errorf("%w: %w", ErrMalformedJSON, err)
			}
			return limit, nil
		}

		lastErr = err
		var be *BraveError
		if !errors.As(err, &be) || !be.Retryable {
			// A 4xx describes the request, not the moment: retrying would only
			// repeat it. An exhausted quota is the clearest case — the next
			// attempt meets the same wall.
			return rateLimit{}, err
		}
	}

	return rateLimit{}, lastErr
}

// do executes the HTTP request and returns the bounded response body.
func (p *Provider) do(ctx context.Context, target string) (rateLimit, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return rateLimit{}, nil, fmt.Errorf("brave request build: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	p.applyAuth(req)

	resp, err := p.client.Do(req)
	if err != nil {
		// A cancelled caller is not a transient failure worth retrying, and
		// the caller must be able to tell it apart from a Brave problem.
		if ctx.Err() != nil {
			return rateLimit{}, nil, contextError(ctx.Err())
		}
		return rateLimit{}, nil, transportError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	limit := parseRateLimit(resp.Header)

	body, err := p.readBounded(resp.Body)
	if err != nil {
		return limit, nil, err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return limit, nil, decodeError(resp.StatusCode, body)
	}
	return limit, body, nil
}

// readBounded reads a response body up to the configured maximum, reporting
// ErrResponseTooLarge rather than truncating a payload it cannot parse.
func (p *Provider) readBounded(r io.Reader) ([]byte, error) {
	limit := p.config.MaxResponseSize
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("brave response read: %w", err)
	}
	if int64(len(body)) > limit {
		return nil, ErrResponseTooLarge
	}
	return body, nil
}

// applyAuth attaches the subscription token. The key is only ever written to
// this request; it is never logged, stored or included in an error message.
func (p *Provider) applyAuth(req *http.Request) {
	if p.config.APIKey == "" {
		return
	}
	req.Header.Set(p.config.APIHeader, p.config.APIKey)
}

// providerInfo builds the diagnostic map the search contract exposes.
//
// The keys are the contract's vocabulary, not Brave's wire field names: a
// consumer reading a run record asks "which backend answered?" in one
// vocabulary, and a key written here under Brave's own name would be a
// provenance record that silently stops being read.
func providerInfo(cfg Config, warnings []string) map[string]string {
	info := map[string]string{
		search.InfoProvider: search.ProviderBrave,
	}
	if len(warnings) > 0 {
		info[search.InfoWarnings] = strings.Join(warnings, search.WarningSeparator)
	}
	// The API host is not a credential, so it is safe to report.
	info["service"] = cfg.BaseURL
	return info
}

// convertResult maps one Brave web result onto the contract's result.
func convertResult(raw webResult, rank int) search.SearchResult {
	result := search.SearchResult{
		// The URL is the stable identifier a result has; Brave offers no
		// document ID of its own.
		ID:           raw.URL,
		URL:          raw.URL,
		ProviderName: search.ProviderBrave,
		Rank:         rank,
		SourceDomain: sourceDomain(raw.URL),
	}
	if title := strings.TrimSpace(raw.Title); title != "" {
		result.Title = &title
	}
	if snippet := strings.TrimSpace(raw.Description); snippet != "" {
		result.Snippet = &snippet
	}
	if published, ok := parsePageAge(raw.PageAge); ok {
		result.PublishedAt = &published
	}
	return result
}

// pageAgeLayouts are the date forms Brave's page_age has been observed to
// carry. Brave documents the field as "the page's date, based on its
// published or last modified date" without pinning the format, so the parser
// accepts the common ones and reports "unknown" rather than guessing at
// anything else: a wrong publication date is worse than a missing one,
// because the dossier would cite a page as newer or older than it is.
var pageAgeLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05",
	dateLayout,
	"2006-01-02T15:04:05Z07:00",
	"January 2, 2006",
	"2 January 2006",
}

// parsePageAge reads Brave's page_age into a timestamp.
func parsePageAge(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	for _, layout := range pageAgeLayouts {
		if parsed, err := time.Parse(layout, trimmed); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

// unmarshalJSON is the package's JSON entry point, kept in one place so the
// decoder can be tightened later without touching every call site.
func unmarshalJSON(data []byte, out any) error {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	return dec.Decode(out)
}

// contextError wraps a context error so callers can use errors.Is.
func contextError(err error) error {
	return fmt.Errorf("brave request cancelled: %w", err)
}

// sourceDomain extracts the host of a result URL, tolerating a malformed one.
func sourceDomain(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}
