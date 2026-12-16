// Package factory builds search.Provider implementations from resolved
// newsroom configuration.
//
// # Why a factory
//
// Before v0.10 the newsroom assumed a single search backend (SearXNG) and
// built it in two places: the run service stack (internal/app) and the
// workflow discovery builder (internal/workflow). Both copies had to be
// updated in lockstep whenever a setting was added, and neither could
// express "use a different backend".
//
// The factory is the single place that turns resolved configuration into a
// search.Provider. Callers resolve settings through their own configuration
// layer (the CLI resolution chain in internal/config, or the workflow
// Config struct) and hand the result to Build; the mapping from provider
// name to concrete adapter lives only here.
//
// # Backends
//
// Each backend has its own settings struct. A backend whose name is not
// registered — or whose settings are incomplete — yields a typed error the
// caller can surface as a configuration problem rather than a crash.
//
// Registered: SearXNG (internal/search/searxng) and scrapping-service
// (internal/search/scrappingservice) — both operator-hosted and free — plus
// Brave (internal/search/brave) and Mojeek (internal/search/mojeek), which
// are hosted paid services and are never in a default chain
// (search.PaidProviders).
//
// # Ordered fallback
//
// Settings.Providers names an ordered chain of backends (v0.10, issue #186).
// When it holds more than one name, Build returns a fallback.Provider that
// tries them in order and returns the first answer; when it holds one name or
// none, Build returns that backend directly, so a configuration without a
// fallback pays nothing for the layer. An explicitly configured chain is
// built in full: a link that cannot be constructed fails the whole build,
// because silently dropping it would make the configured order lie about what
// a run actually does.
//
// A configured chain may mix paid and free backends — that is exactly what an
// operator who wants coverage wants — but no chain this package builds by
// default contains a paid backend, because a chain the operator did not
// write is not a licence to spend their money.
//
// # Usage
//
//	provider, err := factory.Build(factory.Settings{
//		Provider: search.ProviderSearxNG,
//		SearxNG: factory.SearxNGSettings{BaseURL: baseURL},
//	})
package factory

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/brave"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/fallback"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/mojeek"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/scrappingservice"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/searxng"
)

// ErrInvalidConfig is returned when the resolved settings do not describe a
// usable backend (missing base URL, unknown provider name, ...). Callers
// surface it as a configuration error.
var ErrInvalidConfig = errors.New("invalid search configuration")

// ErrProviderNotRegistered is returned when the selected provider name is
// known to the configuration vocabulary but has no adapter in this build.
// It is distinct from ErrInvalidConfig so an operator can tell "you did not
// configure it" from "this binary cannot run it".
var ErrProviderNotRegistered = errors.New("search provider is not available in this build")

// Defaults applied when a setting is unset. They mirror the adapter's own
// defaults so a factory-built provider behaves like a hand-built one.
const (
	// DefaultTimeout is the per-request HTTP timeout.
	DefaultTimeout = 30 * time.Second
	// DefaultMaxResponseSize bounds a single response body (1 MiB).
	DefaultMaxResponseSize = 1024 * 1024
	// DefaultUserAgent identifies the newsroom to search backends.
	DefaultUserAgent = "local-newsroom/0.10"
	// DefaultSearxNGAPIHeader is the header carrying the SearXNG API key.
	DefaultSearxNGAPIHeader = "X-API-Key"
	// DefaultScrappingServiceAPIHeader is the header carrying the
	// scrapping-service API key (the service authenticates with an
	// HTTP bearer token).
	DefaultScrappingServiceAPIHeader = "Authorization"
	// DefaultBraveAPIHeader is the header carrying the Brave subscription
	// token.
	DefaultBraveAPIHeader = "X-Subscription-Token"
	// DefaultMojeekAPIKeyParam is the query parameter carrying the Mojeek
	// API key. Mojeek authenticates with the key in the query string; it
	// documents no header alternative.
	DefaultMojeekAPIKeyParam = "api_key"
)

// SearxNGSettings holds the resolved settings for the SearXNG backend.
type SearxNGSettings struct {
	// BaseURL is the SearXNG instance URL (required).
	BaseURL string
	// APIKey is the resolved credential value, or "" when unauthenticated.
	APIKey string
	// APIHeader is the header name carrying APIKey ("" uses the default).
	APIHeader string
	// UserAgent overrides the default User-Agent ("" uses the default).
	UserAgent string
	// HTTPTimeout is the request timeout (0 uses DefaultTimeout).
	HTTPTimeout time.Duration
	// MaxResponseSize bounds the response body (0 uses the default).
	MaxResponseSize int64
}

// ScrappingServiceSettings holds the resolved settings for the
// scrapping-service backend.
type ScrappingServiceSettings struct {
	// BaseURL is the service root URL (required).
	BaseURL string
	// APIKey is the resolved credential value, or "" when the deployment
	// does not require authentication.
	APIKey string
	// APIHeader is the header name carrying APIKey ("" uses the default).
	APIHeader string
	// HTTPTimeout is the request timeout (0 uses DefaultTimeout).
	HTTPTimeout time.Duration
	// MaxResponseSize bounds the response body (0 uses the default).
	MaxResponseSize int64
}

// BraveSettings holds the resolved settings for the Brave Search API
// backend.
//
// APIKey is what makes this backend usable: Brave bills every request against
// the subscription the token belongs to, so an unkeyed configuration would
// fail at the first search rather than at configuration time.
type BraveSettings struct {
	// APIKey is the resolved subscription token ("" is not usable).
	APIKey string
	// APIHeader is the header carrying APIKey ("" uses Brave's header).
	APIHeader string
	// BaseURL overrides Brave's published host ("" uses the default).
	BaseURL string
	// UserAgent overrides the default User-Agent ("" uses the default).
	UserAgent string
	// HTTPTimeout is the request timeout (0 uses DefaultTimeout).
	HTTPTimeout time.Duration
	// MaxResponseSize bounds the response body (0 uses the default).
	MaxResponseSize int64
	// Country is the two-letter country to target results at.
	Country string
	// SafeSearch is the moderation level (off, moderate or strict).
	SafeSearch string
	// ResultsPerPage is results per billable request (0 uses the adapter's
	// default, which is Brave's per-request maximum).
	ResultsPerPage int
	// MaxPages caps the billable requests one search may make (0 uses the
	// adapter's default).
	MaxPages int
}

// MojeekSettings holds the resolved settings for the Mojeek Search API
// backend.
//
// As with Brave, APIKey is what makes the backend usable: Mojeek bills per
// request against the account the key belongs to.
type MojeekSettings struct {
	// APIKey is the resolved API key ("" is not usable).
	APIKey string
	// APIKeyParam is the query parameter carrying APIKey ("" uses Mojeek's
	// parameter).
	APIKeyParam string
	// BaseURL overrides Mojeek's published host ("" uses the default).
	BaseURL string
	// UserAgent overrides the default User-Agent ("" uses the default).
	UserAgent string
	// HTTPTimeout is the request timeout (0 uses DefaultTimeout).
	HTTPTimeout time.Duration
	// MaxResponseSize bounds the response body (0 uses the default).
	MaxResponseSize int64
	// Language restricts results to an ISO 639-1 language.
	Language string
	// RestrictLanguage restricts results to Language instead of merely
	// favouring it. Nil uses the adapter's own default (restrict). A false
	// sends Mojeek's language *boost*, which still returns other languages
	// when the restricted set is thin — so the zero value must not mean
	// "false", which is why this is a pointer.
	RestrictLanguage *bool
	// SafeSearch turns adult filtering on.
	SafeSearch bool
	// ResultsPerPage is results per billable request (0 uses the adapter's
	// default, which is the cap of Mojeek's lowest plan).
	ResultsPerPage int
	// MaxPages caps the billable requests one search may make (0 uses the
	// adapter's default).
	MaxPages int
}

// Settings is the resolved search configuration handed to Build.
//
// Provider selects the backend; the matching settings struct must be
// populated. Settings for unselected backends are ignored.
type Settings struct {
	// Provider is the selected backend name (one of the
	// search.ProviderName* constants). "" selects SearXNG, which keeps a
	// legacy configuration that only sets search.base_url working.
	Provider string

	// Providers is the ordered fallback chain (v0.10, issue #186). When it
	// holds more than one name, Build returns a provider that tries them in
	// order. When empty, the chain is just Provider — the pre-v0.10 behaviour.
	Providers []string

	// FallbackThreshold is how many consecutive availability failures open a
	// backend's circuit breaker (0 uses the fallback package default).
	FallbackThreshold int

	// FallbackCoolDown is how long an open circuit stays open before one call
	// is let through as a probe (0 uses the fallback package default).
	FallbackCoolDown time.Duration

	// SearxNG holds the SearXNG backend settings.
	SearxNG SearxNGSettings

	// ScrappingService holds the scrapping-service backend settings.
	ScrappingService ScrappingServiceSettings

	// Brave holds the Brave Search API backend settings.
	Brave BraveSettings

	// Mojeek holds the Mojeek Search API backend settings.
	Mojeek MojeekSettings
}

// EffectiveProvider returns the selected provider name, applying the
// "unset means SearXNG" rule that keeps pre-v0.10 configurations working.
func (s Settings) EffectiveProvider() string {
	if s.Provider == "" {
		return search.ProviderSearxNG
	}
	return s.Provider
}

// EffectiveProviders returns the ordered fallback chain: the configured
// chain, deduplicated and with empty entries dropped, or — when no chain is
// configured — the single selected provider.
//
// Duplicates are dropped because re-trying the same backend twice in one
// chain cannot help: it already failed, and its breaker is open by the time
// the second copy would run.
func (s Settings) EffectiveProviders() []string {
	var chain []string
	seen := make(map[string]bool, len(s.Providers))
	for _, name := range s.Providers {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		chain = append(chain, name)
	}
	if len(chain) == 0 {
		return []string{s.EffectiveProvider()}
	}
	return chain
}

// Configured reports whether every backend in the chain has the settings it
// requires to be usable. It answers the "is search configured?" question
// every front end (TUI, run wizard, web UI) used to derive from
// search.base_url alone.
//
// A chain is only as usable as its least configured link: Build refuses the
// whole chain when one link cannot be built, so "configured" has to mean the
// same thing or the wizard would offer a run that then fails at startup.
func (s Settings) Configured() bool {
	for _, name := range s.EffectiveProviders() {
		if !s.providerConfigured(name) {
			return false
		}
	}
	return true
}

// providerConfigured reports whether one named backend has what it needs.
func (s Settings) providerConfigured(name string) bool {
	switch name {
	case search.ProviderSearxNG:
		return s.SearxNG.BaseURL != ""
	case search.ProviderScrappingService:
		return s.ScrappingService.BaseURL != ""
	case search.ProviderBrave:
		// Brave needs a credential, not an endpoint: its host has a default.
		// Requiring the token here is what turns a paid backend from "the run
		// will fail at the first search" into "the wizard will not offer it".
		return s.Brave.APIKey != ""
	case search.ProviderMojeek:
		return s.Mojeek.APIKey != ""
	default:
		return false
	}
}

// BaseURL returns the endpoint of the selected provider ("" when unset).
// It is never a credential, so callers may display it.
func (s Settings) BaseURL() string {
	switch s.EffectiveProvider() {
	case search.ProviderSearxNG:
		return s.SearxNG.BaseURL
	case search.ProviderScrappingService:
		return s.ScrappingService.BaseURL
	case search.ProviderBrave:
		return s.Brave.BaseURL
	case search.ProviderMojeek:
		return s.Mojeek.BaseURL
	default:
		return ""
	}
}

// builder constructs one backend's provider from its settings.
type builder func(Settings) (search.Provider, error)

// builders maps a provider name to the code that constructs it. Registering
// a backend here is the only step needed to make it selectable; adapters
// never learn about each other.
var builders = map[string]builder{
	search.ProviderSearxNG:          buildSearxNG,
	search.ProviderScrappingService: buildScrappingService,
	search.ProviderBrave:            buildBrave,
	search.ProviderMojeek:           buildMojeek,
}

// buildSearxNG constructs the SearXNG adapter.
func buildSearxNG(s Settings) (search.Provider, error) {
	cfg := &searxng.Config{
		BaseURL:         s.SearxNG.BaseURL,
		HTTPTimeout:     s.SearxNG.HTTPTimeout,
		MaxResponseSize: s.SearxNG.MaxResponseSize,
		UserAgent:       s.SearxNG.UserAgent,
		APIKey:          s.SearxNG.APIKey,
		APIHeader:       s.SearxNG.APIHeader,
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%w: searxng: %w", ErrInvalidConfig, err)
	}
	provider, err := searxng.NewProvider(cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: searxng: %w", ErrInvalidConfig, err)
	}
	return provider, nil
}

// buildScrappingService constructs the scrapping-service adapter.
func buildScrappingService(s Settings) (search.Provider, error) {
	cfg := &scrappingservice.Config{
		BaseURL:         s.ScrappingService.BaseURL,
		HTTPTimeout:     s.ScrappingService.HTTPTimeout,
		MaxResponseSize: s.ScrappingService.MaxResponseSize,
		APIKey:          s.ScrappingService.APIKey,
		APIHeader:       s.ScrappingService.APIHeader,
		// The service authenticates with an HTTP bearer token; a custom
		// header set by the operator is sent raw, since a scheme prefixed to
		// an arbitrary header is rarely what that deployment expects.
		AuthScheme: authSchemeFor(s.ScrappingService.APIHeader),
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%w: scrapping-service: %w", ErrInvalidConfig, err)
	}
	provider, err := scrappingservice.NewProvider(cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: scrapping-service: %w", ErrInvalidConfig, err)
	}
	return provider, nil
}

// buildBrave constructs the Brave Search API adapter.
func buildBrave(s Settings) (search.Provider, error) {
	cfg := &brave.Config{
		APIKey:          s.Brave.APIKey,
		APIHeader:       s.Brave.APIHeader,
		BaseURL:         s.Brave.BaseURL,
		UserAgent:       s.Brave.UserAgent,
		HTTPTimeout:     s.Brave.HTTPTimeout,
		MaxResponseSize: s.Brave.MaxResponseSize,
		Country:         s.Brave.Country,
		SafeSearch:      s.Brave.SafeSearch,
		ResultsPerPage:  s.Brave.ResultsPerPage,
		MaxPages:        s.Brave.MaxPages,
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%w: brave: %w", ErrInvalidConfig, err)
	}
	provider, err := brave.NewProvider(cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: brave: %w", ErrInvalidConfig, err)
	}
	return provider, nil
}

// buildMojeek constructs the Mojeek Search API adapter.
func buildMojeek(s Settings) (search.Provider, error) {
	cfg := &mojeek.Config{
		APIKey:           s.Mojeek.APIKey,
		APIKeyParam:      s.Mojeek.APIKeyParam,
		BaseURL:          s.Mojeek.BaseURL,
		UserAgent:        s.Mojeek.UserAgent,
		HTTPTimeout:      s.Mojeek.HTTPTimeout,
		MaxResponseSize:  s.Mojeek.MaxResponseSize,
		Language:         s.Mojeek.Language,
		RestrictLanguage: s.Mojeek.RestrictLanguage,
		SafeSearch:       s.Mojeek.SafeSearch,
		ResultsPerPage:   s.Mojeek.ResultsPerPage,
		MaxPages:         s.Mojeek.MaxPages,
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%w: mojeek: %w", ErrInvalidConfig, err)
	}
	provider, err := mojeek.NewProvider(cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: mojeek: %w", ErrInvalidConfig, err)
	}
	return provider, nil
}

// authSchemeFor picks the credential scheme for a header name. The default
// Authorization header carries a bearer token; any other header receives the
// key verbatim.
func authSchemeFor(header string) *string {
	if header == "" || strings.EqualFold(header, scrappingservice.DefaultAPIHeader) {
		scheme := scrappingservice.DefaultAuthScheme
		return &scheme
	}
	empty := ""
	return &empty
}

// Build constructs the search.Provider for s's ordered chain.
//
// The result is always a fallback.Provider, even when the chain holds a
// single backend: "every search.Response records which provider answered" is
// an invariant the rest of the code can rely on, and a single-backend run
// then records its provenance the same way a chained one does. Wrapping one
// backend costs a slice walk and does not add a request.
//
// A chain of several is tried in order until one answers; see fallback's
// package documentation for when it falls back.
//
// The returned error always wraps either ErrInvalidConfig or
// ErrProviderNotRegistered, so callers can classify it with errors.Is.
func Build(s Settings) (search.Provider, error) {
	chain := s.EffectiveProviders()

	backends := make([]fallback.Backend, 0, len(chain))
	for _, name := range chain {
		provider, err := buildOne(s, name)
		if err != nil {
			// An explicitly configured chain is built in full. Dropping an
			// unusable link would leave the operator believing a fallback they
			// do not have, so the failure names the link instead.
			return nil, err
		}
		backends = append(backends, fallback.Backend{Name: name, Provider: provider})
	}

	return fallback.New(backends,
		fallback.Threshold(s.FallbackThreshold),
		fallback.CoolDown(s.FallbackCoolDown)), nil
}

// BuildSingle constructs the single backend named name, without the fallback
// wrapper.
//
// A diagnostics command needs this: the question "is this backend healthy?"
// is about the backend, not about the chain wrapped around it. Wrapping would
// also hide the backend's own self-report, since the chain is not a
// Diagnostician.
func BuildSingle(s Settings, name string) (search.Provider, error) {
	return buildOne(s, name)
}

// buildOne constructs the single backend named name.
func buildOne(s Settings, name string) (search.Provider, error) {
	b, ok := builders[name]
	if !ok {
		if !knownProvider(name) {
			return nil, fmt.Errorf("%w: unknown search provider %q", ErrInvalidConfig, name)
		}
		return nil, fmt.Errorf("%w: %q", ErrProviderNotRegistered, name)
	}
	return b(s)
}

// knownProvider reports whether name is part of the configuration
// vocabulary even though no adapter is registered for it in this build.
func knownProvider(name string) bool {
	for _, known := range search.ProviderNames() {
		if known == name {
			return true
		}
	}
	return false
}

// IsConfigError reports whether err describes a configuration problem
// (bad settings or an unavailable provider) rather than a runtime failure.
func IsConfigError(err error) bool {
	return errors.Is(err, ErrInvalidConfig) || errors.Is(err, ErrProviderNotRegistered)
}
