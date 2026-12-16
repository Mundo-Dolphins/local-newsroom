package mojeek

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// Provider implements search.Provider against the Mojeek Search API.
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
// Mojeek deliberately does not implement search.Diagnostician. It publishes
// no health, readiness or status endpoint, and reports its failures inside a
// successful search response instead. A probe would therefore either be a
// billable search — telling the operator what the check's own query was about
// to tell them — or a claim that is not a live fact. `newsroom search check`
// leaves the self-report out entirely and reads Mojeek's real answer from the
// search call.
var _ search.Provider = (*Provider)(nil)

// NewProvider creates a Mojeek provider from config.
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
func (p *Provider) Name() string { return search.ProviderMojeek }

// Search implements search.Provider.Search.
//
// A Limit above one page is satisfied by paging with `s`. Every page is a
// billable request, so the adapter asks for ResultsPerPage rather than
// matching the Limit exactly.
func (p *Provider) Search(ctx context.Context, req search.Request) (search.Response, error) {
	if err := req.Validate(); err != nil {
		return search.Response{}, fmt.Errorf("invalid request: %w", err)
	}
	if strings.TrimSpace(req.Query) == "" {
		return search.Response{}, &search.ValidationError{
			Field:   "query",
			Message: "query cannot be empty",
		}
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
		results = make([]search.SearchResult, 0, limit)
		head    responseHead
	)

	for page := 0; page < p.config.MaxPages && len(results) < limit; page++ {
		if err := ctx.Err(); err != nil {
			return search.Response{}, contextError(err)
		}

		params := cloneParams(base)
		params.Set("t", strconv.Itoa(p.config.ResultsPerPage))
		// Mojeek's `s` is one-based: 1 is the first result.
		params.Set("s", strconv.Itoa(page*p.config.ResultsPerPage+1))

		var resp searchResponse
		if err := p.get(ctx, params, &resp); err != nil {
			return search.Response{}, err
		}
		head = resp.Response.Head

		for _, raw := range resp.Response.Results {
			if len(results) >= limit {
				break
			}
			results = append(results, convertResult(raw, len(results)+1))
		}

		// An empty page ends the search whatever Mojeek claims: nothing
		// follows it.
		if len(resp.Response.Results) == 0 {
			break
		}
		// head.results is the size of the whole set and head.return the number
		// served on this page. Either one reaching its end means there is
		// nothing left to fetch, and reading both keeps a plan with a lower
		// per-request cap from looping.
		if head.Results > 0 && len(results) >= head.Results {
			break
		}
		if head.Return > 0 && len(resp.Response.Results) < head.Return {
			break
		}
		if len(resp.Response.Results) < p.config.ResultsPerPage {
			break
		}
	}

	info := providerInfo(p.config, head, len(results))
	return search.Response{
		OriginalQuery: req.Query,
		// Results is never nil, so downstream code can range over it without
		// a nil check — the invariant the other adapters keep.
		Results:      results,
		ProviderInfo: info,
	}, nil
}

// buildParams maps the newsroom request onto Mojeek's query parameters.
// s and t are filled in per page by Search.
func (p *Provider) buildParams(req search.Request) (url.Values, error) {
	params := url.Values{}
	params.Set("q", strings.TrimSpace(req.Query))
	// Mojeek defaults to XML. Asking for JSON every time is not an
	// optimisation: a lost parameter would otherwise produce a body the
	// adapter cannot parse, and the failure would look like an outage.
	params.Set("fmt", "json")

	language := strings.TrimSpace(req.Language)
	if language == "" {
		language = p.config.Language
	}
	if code, ok := languageCode(language); ok {
		if p.config.RestrictLanguage == nil || *p.config.RestrictLanguage {
			params.Set("lr", code)
		} else {
			params.Set("lb", strings.ToUpper(code))
			params.Set("lbb", strconv.Itoa(DefaultLanguageBoost))
		}
	}

	if p.config.SafeSearch {
		params.Set("safe", "1")
	}
	if p.config.IncludeDates == nil || *p.config.IncludeDates {
		// The contract's PublishedAt needs a date, and Mojeek only sends the
		// last-modified one when asked.
		params.Set("date", "1")
	}

	if req.TimeRange != "" {
		filter, ok := TimeRange(req.TimeRange, time.Now())
		if !ok {
			// Refuse rather than drop: silently widening a recency filter the
			// operator asked for would return stale sources as if they were
			// current ones.
			return nil, &MojeekError{
				Type: TypeProviderError,
				Message: fmt.Sprintf("time range %q has no equivalent in the Mojeek contract (supported: %s)",
					req.TimeRange, strings.Join(SupportedTimeRanges(), ", ")),
			}
		}
		if filter.Since != "" {
			params.Set("since", filter.Since)
		}
		if filter.Before != "" {
			params.Set("before", filter.Before)
		}
	}

	return params, nil
}

// cloneParams copies a parameter set so one page's mutation cannot leak into
// the next request.
func cloneParams(params url.Values) url.Values {
	out := make(url.Values, len(params))
	for key, values := range params {
		out[key] = append([]string(nil), values...)
	}
	return out
}

// languageCode reduces a language value to the ISO 639-1 code Mojeek's `lr`
// and `lb` expect.
//
// The newsroom's language is an RFC 5646 tag ("en-US"); Mojeek wants the two
// letter language. The primary subtag is the part that names the language,
// and Mojeek expresses region separately with `rb`, which this adapter does
// not derive from a tag: a region inside a language tag is not always the
// country the operator wants results from.
func languageCode(value string) (string, bool) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", false
	}
	primary, _, _ := strings.Cut(trimmed, "-")
	// A configured language is often typed with an underscore rather than a
	// hyphen; both name the same language.
	primary, _, _ = strings.Cut(primary, "_")
	if len(primary) != 2 {
		// Mojeek documents `lr` and `lb` as ISO 639-1. A three-letter code
		// would be silently ignored rather than rejected, so the adapter
		// declines to send it instead of pretending the filter applied.
		return "", false
	}
	return strings.ToLower(primary), true
}

// get performs one search request with retries for transient failures.
func (p *Provider) get(ctx context.Context, params url.Values, out *searchResponse) error {
	attempts := p.config.RetryAttempts
	var lastErr error

	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return contextError(ctx.Err())
			case <-time.After(p.config.RetryBackoff << uint(attempt-1)):
			}
		}

		body, err := p.do(ctx, params)
		if err == nil {
			if err := unmarshalJSON(body, out); err != nil {
				return fmt.Errorf("%w: %w", ErrMalformedJSON, err)
			}
			// Mojeek reports failures inside a 200. Reading the status field
			// is the documented way to find out, and skipping it would turn
			// "your daily limit is reached" into "the search found nothing".
			if message, failed := respStatus(out.Response); failed {
				return decodeBodyError(message, p.config.APIKey)
			}
			return nil
		}

		lastErr = err
		var me *MojeekError
		if !errors.As(err, &me) || !me.Retryable {
			// A 4xx describes the request, not the moment: retrying would only
			// repeat it.
			return err
		}
	}

	return lastErr
}

// respStatus reads Mojeek's in-body status field, reporting the message when
// it signals a failure.
func respStatus(resp responsePayload) (string, bool) {
	status := strings.TrimSpace(resp.Status)
	if status == "" {
		// A response with no status at all is not the contract Mojeek
		// documents; the JSON decode would already have failed on a truly
		// unrelated body, so this is treated as a failure rather than as a
		// success with no results.
		return "response carried no status field", true
	}
	if strings.EqualFold(status, "OK") {
		return "", false
	}
	if lowered := strings.ToLower(status); strings.HasPrefix(lowered, "error:") {
		return strings.TrimSpace(status[len("error:"):]), true
	}
	// Any other value is not a status the contract describes. Treating it as
	// a failure is the safe reading: reporting its results as though the
	// search had succeeded would be a claim the adapter cannot support.
	return status, true
}

// do executes the HTTP request and returns the bounded response body.
func (p *Provider) do(ctx context.Context, params url.Values) ([]byte, error) {
	// The credential is attached here rather than in buildParams so that the
	// request URL — the one string a transport error quotes back — is built
	// in exactly one place, and so that every error message this package can
	// produce has passed through redact.
	query := cloneParams(params)
	if p.config.APIKey != "" {
		query.Set(p.config.APIKeyParam, p.config.APIKey)
	}
	target := p.searchURL + "?" + query.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("mojeek request build: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		// A cancelled caller is not a transient failure worth retrying, and
		// the caller must be able to tell it apart from a Mojeek problem. A
		// transport error quotes the request URL, which carries the key.
		if ctx.Err() != nil {
			return nil, contextError(ctx.Err())
		}
		return nil, transportError(err, p.config.APIKey)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := p.readBounded(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, decodeStatus(resp.StatusCode, body, p.config.APIKey)
	}
	return body, nil
}

// readBounded reads a response body up to the configured maximum, reporting
// ErrResponseTooLarge rather than truncating a payload it cannot parse.
func (p *Provider) readBounded(r io.Reader) ([]byte, error) {
	limit := p.config.MaxResponseSize
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("mojeek response read: %w", err)
	}
	if int64(len(body)) > limit {
		return nil, ErrResponseTooLarge
	}
	return body, nil
}

// providerInfo builds the diagnostic map the search contract exposes.
//
// The keys are the contract's vocabulary, not Mojeek's wire field names.
func providerInfo(cfg Config, head responseHead, returned int) map[string]string {
	info := map[string]string{
		search.InfoProvider: search.ProviderMojeek,
	}
	// Mojeek reports the size of the whole result set and whether the count
	// is exact. That is the difference between "these are all the sources"
	// and "these are the first ten of ten thousand", and a dossier built on
	// the first reading would be wrong.
	if head.Results > 0 {
		info["results_total"] = strconv.Itoa(head.Results)
	}
	if head.Exact != nil {
		info["results_exact"] = strconv.FormatBool(*head.Exact)
	}
	if head.More > 0 {
		info["results_hidden"] = strconv.Itoa(head.More)
	}
	info["results_returned"] = strconv.Itoa(returned)
	// The API host is not a credential, so it is safe to report.
	info["service"] = cfg.BaseURL
	return info
}

// convertResult maps one Mojeek result onto the contract's result.
func convertResult(raw result, rank int) search.SearchResult {
	result := search.SearchResult{
		// The URL is the stable identifier a result has; Mojeek offers no
		// document ID of its own.
		ID:           raw.URL,
		URL:          raw.URL,
		ProviderName: search.ProviderMojeek,
		Rank:         rank,
		SourceDomain: sourceDomain(raw.URL),
	}
	if title := strings.TrimSpace(raw.Title); title != "" {
		result.Title = &title
	}
	if snippet := strings.TrimSpace(raw.Desc); snippet != "" {
		result.Snippet = &snippet
	}
	if published, ok := parseUnixDate(raw.PDate); ok {
		result.PublishedAt = &published
	}
	return result
}

// parseUnixDate reads Mojeek's `pdate` (published date, Unix seconds).
//
// A zero value means Mojeek did not report a publication date, which is
// common; reporting it as the epoch would make the dossier cite a page as
// published in 1970.
//
// The bound is not decoration. `pdate` is an unsigned field on the wire, so a
// corrupt or hostile value above the signed range would wrap around and read
// as a date *before* 1970 — the same failure the zero check exists to prevent,
// only worse. A date nobody can vouch for is dropped instead.
func parseUnixDate(seconds uint64) (time.Time, bool) {
	if seconds == 0 || seconds > uint64(math.MaxInt64) {
		return time.Time{}, false
	}
	return time.Unix(int64(seconds), 0).UTC(), true
}

// unmarshalJSON is the package's JSON entry point, kept in one place so the
// decoder can be tightened later without touching every call site.
func unmarshalJSON(data []byte, out any) error {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	return dec.Decode(out)
}

// contextError wraps a context error so callers can use errors.Is.
func contextError(err error) error {
	return fmt.Errorf("mojeek request cancelled: %w", err)
}

// sourceDomain extracts the host of a result URL, tolerating a malformed one.
func sourceDomain(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}
