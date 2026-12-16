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
// (internal/search/scrappingservice).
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

// Settings is the resolved search configuration handed to Build.
//
// Provider selects the backend; the matching settings struct must be
// populated. Settings for unselected backends are ignored.
type Settings struct {
	// Provider is the selected backend name (one of the
	// search.ProviderName* constants). "" selects SearXNG, which keeps a
	// legacy configuration that only sets search.base_url working.
	Provider string

	// SearxNG holds the SearXNG backend settings.
	SearxNG SearxNGSettings

	// ScrappingService holds the scrapping-service backend settings.
	ScrappingService ScrappingServiceSettings
}

// EffectiveProvider returns the selected provider name, applying the
// "unset means SearXNG" rule that keeps pre-v0.10 configurations working.
func (s Settings) EffectiveProvider() string {
	if s.Provider == "" {
		return search.ProviderSearxNG
	}
	return s.Provider
}

// Configured reports whether the selected provider has the settings it
// requires to be usable. It answers the "is search configured?" question
// every front end (TUI, run wizard, web UI) used to derive from
// search.base_url alone.
func (s Settings) Configured() bool {
	switch s.EffectiveProvider() {
	case search.ProviderSearxNG:
		return s.SearxNG.BaseURL != ""
	case search.ProviderScrappingService:
		return s.ScrappingService.BaseURL != ""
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

// Build constructs the search.Provider selected by s.
//
// The returned error always wraps either ErrInvalidConfig or
// ErrProviderNotRegistered, so callers can classify it with errors.Is.
func Build(s Settings) (search.Provider, error) {
	name := s.EffectiveProvider()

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
