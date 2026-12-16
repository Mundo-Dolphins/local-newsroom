package scrappingservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// Provider implements search.Provider against scrapping-service.
//
// A Provider is safe for concurrent use: it holds an http.Client and
// immutable configuration, and the capabilities probe is shared through a
// process-wide cache.
type Provider struct {
	client  *http.Client
	config  Config
	search  string // absolute URL of POST /v1/search
	capsURL string // absolute URL of GET /v1/search/capabilities
}

// Compile-time checks that Provider implements the contract, including the
// optional self-report the diagnostics command reads (diagnostics.go).
var (
	_ search.Provider      = (*Provider)(nil)
	_ search.Diagnostician = (*Provider)(nil)
)

// NewProvider creates a scrapping-service provider from config.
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

	searchURL, err := cfg.endpoint("/search")
	if err != nil {
		return nil, &ValidationError{Field: "base_url", Message: err.Error()}
	}
	capsURL, err := cfg.endpoint("/search/capabilities")
	if err != nil {
		return nil, &ValidationError{Field: "base_url", Message: err.Error()}
	}

	return &Provider{
		client:  cfg.BuildHTTPClient(),
		config:  cfg,
		search:  searchURL,
		capsURL: capsURL,
	}, nil
}

// Name reports the provider name used for provenance when a result carries
// none of its own.
func (p *Provider) Name() string { return search.ProviderScrappingService }

// Search implements search.Provider.Search.
//
// A Limit above one page is satisfied by paging; the adapter never asks the
// service for more than it allows, and never returns more than Limit.
func (p *Provider) Search(ctx context.Context, req search.Request) (search.Response, error) {
	if err := req.Validate(); err != nil {
		return search.Response{}, fmt.Errorf("invalid request: %w", err)
	}
	if strings.TrimSpace(req.Query) == "" {
		// The service rejects a whitespace-only query; fail before the
		// round trip rather than after it.
		return search.Response{}, &search.ValidationError{
			Field:   "query",
			Message: "query cannot be empty",
		}
	}

	// Build the request body once; paging only changes page and limit.
	body, err := p.buildRequestBody(req)
	if err != nil {
		return search.Response{}, err
	}

	limit := req.Limit
	if limit <= 0 {
		limit = search.DefaultLimit
	}

	caps, capsErr := p.capabilities(ctx)

	results, meta, err := p.collect(ctx, body, limit, caps)
	if err != nil {
		return search.Response{}, err
	}

	info := p.providerInfo(meta)
	if capsErr != nil {
		// Saying so keeps an operator from reading a capability mismatch as
		// a bug when the service is simply too old to report.
		info["capabilities"] = "unavailable"
	}
	return search.Response{
		OriginalQuery: req.Query,
		// Results is never nil, so downstream code can range over it without
		// a nil check — the invariant the SearXNG adapter also keeps.
		Results:      results,
		ProviderInfo: info,
	}, nil
}

// buildRequestBody maps the newsroom request onto the service contract.
// Page and limit are filled in per page by collect.
func (p *Provider) buildRequestBody(req search.Request) (searchRequest, error) {
	out := searchRequest{
		Query:     req.Query,
		Verticals: append([]string(nil), p.config.Verticals...),
		Provider:  p.config.Provider,
	}

	if req.Language != "" {
		out.Language = req.Language
	}
	if p.config.SafeSearch != "" {
		out.SafeSearch = p.config.SafeSearch
	}

	if req.TimeRange != "" {
		translated, ok := TimeRange(req.TimeRange, time.Now())
		if !ok {
			// Refuse rather than drop: silently widening a recency filter the
			// operator asked for would return stale sources as if they were
			// current ones. The typed error lets a caller fall back to a
			// backend that can express the range.
			return searchRequest{}, &ServiceError{
				Type: TypeUnsupportedCapability,
				Message: fmt.Sprintf(
					"time range %q has no equivalent in the service contract (supported: %s)",
					req.TimeRange, strings.Join(SupportedTimeRanges(), ", ")),
			}
		}
		out.TimeRange = translated
	}

	return out, nil
}

// collect fetches results page by page until Limit is met, the service runs
// out of pages, or MaxPages is reached.
//
// caps may be nil (endpoint missing or probe failed); the search then
// proceeds on the configured defaults alone.
func (p *Provider) collect(ctx context.Context, base searchRequest, limit int, caps *Capabilities) ([]search.SearchResult, searchMetadata, error) {
	if err := checkCapabilities(base, caps); err != nil {
		return nil, searchMetadata{}, err
	}

	pageSize := p.config.ResultsPerPage
	// The routed provider may have a lower hard cap than the service default.
	if caps != nil && caps.MaxResults > 0 && pageSize > caps.MaxResults {
		pageSize = caps.MaxResults
	}
	if pageSize > limit {
		pageSize = limit
	}

	// MaxPages, not a computed page count, bounds the loop. A provider that
	// under-delivers on a page while reporting more results would otherwise
	// stop short of Limit; MaxPages still caps the work one call can do.
	results := make([]search.SearchResult, 0, pageSize)
	var meta searchMetadata

	for page := 1; page <= p.config.MaxPages && len(results) < limit; page++ {
		if err := ctx.Err(); err != nil {
			return nil, meta, contextError(err)
		}

		body := base
		body.Page = page
		body.Limit = pageSize

		var resp searchResponse
		if err := p.post(ctx, body, &resp); err != nil {
			return nil, meta, err
		}
		meta = toMetadata(resp.Metadata)

		for _, raw := range resp.Results {
			if len(results) >= limit {
				break
			}
			results = append(results, convertResult(raw, len(results)+1))
		}

		// An empty page ends the search whatever the provider claims: nothing
		// follows it. Otherwise has_more is authoritative when reported, and
		// only then does a short page mean "this is all there is" — a routed
		// provider can under-deliver on one page and still have more.
		if len(resp.Results) == 0 {
			break
		}
		if resp.Pagination.HasMore != nil {
			if !*resp.Pagination.HasMore {
				break
			}
		} else if len(resp.Results) < pageSize {
			break
		}
	}

	return results, meta, nil
}

// post performs one search request with retries for transient failures.
func (p *Provider) post(ctx context.Context, body searchRequest, out *searchResponse) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("scrapping-service request encoding: %w", err)
	}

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

		resp, err := p.do(ctx, payload)
		if err == nil {
			return unmarshalBody(resp.body, out)
		}

		lastErr = err
		var se *ServiceError
		if !errors.As(err, &se) || !se.Retryable {
			// A 4xx is a property of the request, not of the moment: retrying
			// would only repeat it.
			return err
		}
	}

	return lastErr
}

// readResponse is a bounded response body plus its status.
type readResponse struct {
	status int
	body   []byte
}

// do executes the HTTP request and returns the bounded response body.
func (p *Provider) do(ctx context.Context, payload []byte) (readResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.search, bytes.NewReader(payload))
	if err != nil {
		return readResponse{}, fmt.Errorf("scrapping-service request build: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	p.applyAuth(req)

	resp, err := p.client.Do(req)
	if err != nil {
		// A cancelled caller is not a transient failure worth retrying, and
		// the caller must be able to tell it apart from a service problem.
		if ctx.Err() != nil {
			return readResponse{}, contextError(ctx.Err())
		}
		return readResponse{}, transportError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := p.readBounded(resp.Body)
	if err != nil {
		return readResponse{}, err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return readResponse{}, decodeError(resp.StatusCode, body)
	}
	return readResponse{status: resp.StatusCode, body: body}, nil
}

// readBounded reads a response body up to the configured maximum, reporting
// ErrResponseTooLarge rather than truncating a payload it cannot parse.
func (p *Provider) readBounded(r io.Reader) ([]byte, error) {
	limit := p.config.MaxResponseSize
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("scrapping-service response read: %w", err)
	}
	if int64(len(body)) > limit {
		return nil, ErrResponseTooLarge
	}
	return body, nil
}

// applyAuth attaches the credential. The key is only ever written to this
// request; it is never logged, stored or included in an error message.
func (p *Provider) applyAuth(req *http.Request) {
	if p.config.APIKey == "" || p.config.APIHeader == "" {
		return
	}
	value := p.config.APIKey
	if p.config.AuthScheme != nil && *p.config.AuthScheme != "" {
		value = *p.config.AuthScheme + " " + p.config.APIKey
	}
	req.Header.Set(p.config.APIHeader, value)
}

// capabilities returns the service's capabilities report, probing at most
// once per process.
//
// The error is returned for callers that care, but Search deliberately
// ignores it: an older service without the endpoint, or a probe that failed,
// must not break discovery. Capabilities are an optimisation.
func (p *Provider) capabilities(ctx context.Context) (*Capabilities, error) {
	if !p.config.capabilitiesEnabled() {
		return nil, nil
	}
	return processCapabilities(ctx, p.client, p.capsURL, p.config)
}

// providerEntries lifts the service's provider report onto the contract's
// shape, keeping unavailable entries so the report is complete.
func providerEntries(raw []struct {
	Name       string   `json:"name"`
	Available  bool     `json:"available"`
	Verticals  []string `json:"verticals"`
	TimeRanges []string `json:"time_ranges"`
	MaxResults *int     `json:"max_results"`
}) []search.ProviderEntry {
	if len(raw) == 0 {
		return nil
	}
	out := make([]search.ProviderEntry, 0, len(raw))
	for _, p := range raw {
		entry := search.ProviderEntry{
			Name:       p.Name,
			Available:  p.Available,
			Verticals:  p.Verticals,
			TimeRanges: p.TimeRanges,
		}
		if p.MaxResults != nil {
			entry.MaxResults = *p.MaxResults
		}
		out = append(out, entry)
	}
	return out
}

// checkCapabilities refuses a request the service has already said it cannot
// serve, instead of sending it and waiting for a 400.
//
// An empty list in the report means "unknown", not "nothing is supported",
// so the check only fires when the report actually names what it supports.
func checkCapabilities(req searchRequest, caps *Capabilities) error {
	if caps == nil {
		return nil
	}

	if len(caps.Verticals) > 0 {
		for _, v := range req.Verticals {
			if !containsFold(caps.Verticals, v) {
				return &ServiceError{
					Type:    TypeUnsupportedCapability,
					Message: fmt.Sprintf("vertical %q is not supported by any available provider", v),
				}
			}
		}
	}

	if req.TimeRange != "" && len(caps.TimeRanges) > 0 && !containsFold(caps.TimeRanges, req.TimeRange) {
		return &ServiceError{
			Type:    TypeUnsupportedCapability,
			Message: fmt.Sprintf("time range %q is not supported by any available provider", req.TimeRange),
		}
	}

	return nil
}

// containsFold reports whether list contains value, ignoring case.
func containsFold(list []string, value string) bool {
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), value) {
			return true
		}
	}
	return false
}

// providerInfo flattens the service metadata into the diagnostic map the
// search contract exposes. Lists are joined with ", " because the contract
// carries map[string]string.
// providerInfo lifts the service's metadata onto the contract's diagnostic
// map.
//
// The keys are the contract's vocabulary (search.InfoProvider and friends),
// not the service's wire field names. The translation is the adapter's job:
// a consumer reading a run record asks "which backend answered?" in one
// vocabulary, and a key written here under the service's own name would be a
// provenance record that silently stops being read.
func (p *Provider) providerInfo(meta searchMetadata) map[string]string {
	info := map[string]string{}
	if meta.Provider != "" {
		info[search.InfoProvider] = meta.Provider
	}
	if len(meta.ProvidersAttempted) > 0 {
		info[search.InfoAttempted] = strings.Join(meta.ProvidersAttempted, search.ListSeparator)
	}
	if meta.FallbackOccurred {
		info[search.InfoFallback] = "true"
	}
	info[search.InfoFromCache] = strconv.FormatBool(meta.FromCache)
	info[search.InfoStale] = strconv.FormatBool(meta.Stale)
	if len(meta.Warnings) > 0 {
		info[search.InfoWarnings] = strings.Join(meta.Warnings, search.WarningSeparator)
	}
	// Degraded capabilities are the service's own account of what it could not
	// honour. They are diagnostics rather than provenance, so they keep the
	// service's name.
	if len(meta.DegradedCapabilities) > 0 {
		info["degraded_capabilities"] = strings.Join(meta.DegradedCapabilities, search.ListSeparator)
	}
	info[search.InfoElapsedMS] = strconv.Itoa(meta.ElapsedMS)
	if !meta.CachedAt.IsZero() {
		info["cached_at"] = meta.CachedAt.UTC().Format(time.RFC3339)
	}
	if meta.CacheAgeSeconds != nil {
		info["cache_age_seconds"] = strconv.FormatFloat(*meta.CacheAgeSeconds, 'f', -1, 64)
	}
	// The service root is not a credential, so it is safe to report.
	info["service"] = p.config.BaseURL
	return info
}

// unmarshalBody decodes a successful response body.
func unmarshalBody(body []byte, out *searchResponse) error {
	if err := unmarshalJSON(body, out); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformedJSON, err)
	}
	return nil
}

// unmarshalJSON is the package's JSON entry point, kept in one place so the
// decoder can be tightened later without touching every call site.
func unmarshalJSON(data []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	return dec.Decode(out)
}

// contextError wraps a context error so callers can use errors.Is.
func contextError(err error) error {
	return fmt.Errorf("scrapping-service request cancelled: %w", err)
}

// sourceDomain extracts the host of a result URL, tolerating a malformed one.
func sourceDomain(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

// ---------------------------------------------------------------------------
// Capabilities (once per process)
// ---------------------------------------------------------------------------

// Capabilities is the subset of the service's capabilities report the
// adapter acts on.
type Capabilities struct {
	// Verticals is the union of verticals the available providers support.
	Verticals []string
	// TimeRanges is the union of time-range filters they support.
	TimeRanges []string
	// MaxResults is the lowest hard per-request cap among available
	// providers (0 when unknown).
	MaxResults int
	// DefaultProvider describes the routing mode for `provider: auto`.
	DefaultProvider string
	// Providers lists the backends behind the service, in routing order,
	// including the ones it currently cannot route to. An operator reading a
	// capability report wants to see "camofox: unavailable" as much as the
	// engines that are up, so the reduction keeps every entry.
	Providers []search.ProviderEntry
}

// capabilityEntry holds one in-flight or finished probe.
type capabilityEntry struct {
	once sync.Once
	caps *Capabilities
	err  error
}

// capabilityCache memoises probes per service URL for the lifetime of the
// process, which is what "at most once per process" means when several
// providers or runs share a service.
var capabilityCache = struct {
	sync.Mutex
	byURL map[string]*capabilityEntry
}{byURL: map[string]*capabilityEntry{}}

// processCapabilities returns the cached capabilities for url, probing at
// most once.
//
// The probe runs on its own bounded context rather than the caller's: one
// caller cancelling must not cache a failure for every other caller.
func processCapabilities(ctx context.Context, client *http.Client, url string, cfg Config) (*Capabilities, error) {
	if err := ctx.Err(); err != nil {
		return nil, contextError(err)
	}

	capabilityCache.Lock()
	entry, ok := capabilityCache.byURL[url]
	if !ok {
		entry = &capabilityEntry{}
		capabilityCache.byURL[url] = entry
	}
	capabilityCache.Unlock()

	entry.once.Do(func() {
		probeCtx, cancel := context.WithTimeout(context.Background(), cfg.HTTPTimeout)
		defer cancel()
		entry.caps, entry.err = fetchCapabilities(probeCtx, client, url)
	})

	return entry.caps, entry.err
}

// capabilitiesResponse is the wire shape of GET /v1/search/capabilities.
type capabilitiesResponse struct {
	DefaultProvider string `json:"default_provider"`
	Providers       []struct {
		Name       string   `json:"name"`
		Available  bool     `json:"available"`
		Verticals  []string `json:"verticals"`
		TimeRanges []string `json:"time_ranges"`
		MaxResults *int     `json:"max_results"`
	} `json:"providers"`
	Verticals  []string `json:"verticals"`
	TimeRanges []string `json:"time_ranges"`
}

// fetchCapabilities reads and reduces the capabilities report.
func fetchCapabilities(ctx context.Context, client *http.Client, url string) (*Capabilities, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCapabilitiesUnavailable, err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCapabilitiesUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()

	// An older service has no capabilities endpoint; that is a graceful
	// degradation, not a failure the caller should see.
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusNotImplemented ||
		resp.StatusCode == http.StatusMethodNotAllowed {
		return nil, fmt.Errorf("%w: endpoint returned HTTP %d", ErrCapabilitiesUnavailable, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, DefaultMaxResponseSize+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCapabilitiesUnavailable, err)
	}
	if int64(len(body)) > DefaultMaxResponseSize {
		return nil, fmt.Errorf("%w: response too large", ErrCapabilitiesUnavailable)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: HTTP %d", ErrCapabilitiesUnavailable, resp.StatusCode)
	}

	var raw capabilitiesResponse
	if err := unmarshalJSON(body, &raw); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCapabilitiesUnavailable, err)
	}

	caps := &Capabilities{
		Verticals:       raw.Verticals,
		TimeRanges:      raw.TimeRanges,
		DefaultProvider: raw.DefaultProvider,
		Providers:       providerEntries(raw.Providers),
	}
	// The report's unions already cover the available providers; the fallback
	// below only matters for a service that omits them. A per-provider cap is
	// honoured as the smallest one reported.
	if len(caps.Verticals) == 0 {
		seen := map[string]bool{}
		caps.Verticals = nil
		for _, prov := range raw.Providers {
			if !prov.Available {
				continue
			}
			for _, v := range prov.Verticals {
				if !seen[v] {
					seen[v] = true
					caps.Verticals = append(caps.Verticals, v)
				}
			}
		}
	}
	if len(caps.TimeRanges) == 0 {
		seen := map[string]bool{}
		caps.TimeRanges = nil
		for _, prov := range raw.Providers {
			if !prov.Available {
				continue
			}
			for _, t := range prov.TimeRanges {
				if !seen[t] {
					seen[t] = true
					caps.TimeRanges = append(caps.TimeRanges, t)
				}
			}
		}
	}
	for _, prov := range raw.Providers {
		if !prov.Available || prov.MaxResults == nil {
			continue
		}
		if caps.MaxResults == 0 || *prov.MaxResults < caps.MaxResults {
			caps.MaxResults = *prov.MaxResults
		}
	}

	return caps, nil
}
