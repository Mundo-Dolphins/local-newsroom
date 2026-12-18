package config

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// ---------------------------------------------------------------------------
// Setting table
// ---------------------------------------------------------------------------

// Setting name constants.
const (
	SettingLLMBaseURL = "llm.base_url"
	SettingLLMModel   = "llm.model"
	// #nosec G101 -- setting-name constant, not a credential value
	SettingLLMAPIKey              = "llm.api_key"
	SettingLLMTimeout             = "llm.timeout"
	SettingLLMProviders           = "llm.providers"
	SettingLLMParkMinutes         = "llm.park_minutes"
	SettingLLMParkAfter           = "llm.park_after_failures"
	SettingSearchProvider         = "search.provider"
	SettingSearchProviders        = "search.providers"
	SettingSearchFallbackTry      = "search.fallback_threshold"
	SettingSearchFallbackCoolDown = "search.fallback_cool_down"
	SettingSearchBaseURL          = "search.base_url"
	SettingSearchLanguage         = "search.language"
	SettingSearchTimeRange        = "search.time_range"
	SettingSearchMaxQueries       = "search.max_queries"
	SettingSearchResults          = "search.results_per_query"
	SettingSearchMaxSources       = "search.max_sources"
	SettingSearchAPIKey           = "search.api_key"
	SettingSearchAPIHeader        = "search.api_header"
	SettingSearchScrappingURL     = "search.scrapping_service.base_url"
	SettingSearchScrappingTimeout = "search.scrapping_service.timeout"
	// #nosec G101 -- setting-name constant, not a credential value
	SettingSearchScrappingAPIKey    = "search.scrapping_service.api_key"
	SettingSearchScrappingAPIHeader = "search.scrapping_service.api_header"
	// #nosec G101 -- setting-name constant, not a credential value
	SettingSearchBraveAPIKey   = "search.brave.api_key"
	SettingSearchBraveURL      = "search.brave.base_url"
	SettingSearchBraveTimeout  = "search.brave.timeout"
	SettingSearchBraveCountry  = "search.brave.country"
	SettingSearchBraveSafe     = "search.brave.safe_search"
	SettingSearchBraveResults  = "search.brave.results_per_page"
	SettingSearchBraveMaxPages = "search.brave.max_pages"
	// #nosec G101 -- setting-name constant, not a credential value
	SettingSearchMojeekAPIKey   = "search.mojeek.api_key"
	SettingSearchMojeekURL      = "search.mojeek.base_url"
	SettingSearchMojeekTimeout  = "search.mojeek.timeout"
	SettingSearchMojeekLanguage = "search.mojeek.language"
	// #nosec G101 -- setting-name constant, not a credential value
	SettingSearchMojeekRestrictLanguage = "search.mojeek.restrict_language"
	SettingSearchMojeekSafe             = "search.mojeek.safe_search"
	SettingSearchMojeekResults          = "search.mojeek.results_per_page"
	SettingSearchMojeekMaxPages         = "search.mojeek.max_pages"
	SettingEmbeddingBaseURL             = "embedding.base_url"
	SettingEmbeddingModel               = "embedding.model"
	// #nosec G101 -- setting-name constant, not a credential value
	SettingEmbeddingAPIKey      = "embedding.api_key"
	SettingEmbeddingTimeout     = "embedding.timeout"
	SettingRerankEnabled        = "rerank.enabled"
	SettingRerankModel          = "rerank.model"
	SettingArchiveDBPath        = "archive.db_path"
	SettingArchiveTopK          = "archive.top_k"
	SettingArchiveFormat        = "archive.format"
	SettingFetchTimeout         = "fetch.timeout"
	SettingFetchMaxSize         = "fetch.max_size"
	SettingFetchMaxWords        = "fetch.max_words"
	SettingFetchParallel        = "fetch.parallel"
	SettingChunkTargetSize      = "chunk.target_size"
	SettingChunkMaxSize         = "chunk.max_size"
	SettingChunkOverlapRatio    = "chunk.overlap_ratio"
	SettingProfilesRoot         = "profiles.root"
	SettingProfilesName         = "profiles.name"
	SettingEditorialBundle      = "editorial.bundle_root"
	SettingEditorialPublication = "editorial.publication"
	SettingMemoryEnabled        = "memory.enabled"
	SettingMemoryDBPath         = "memory.db_path"
	SettingMemoryMaxEntities    = "memory.max_entities"
	SettingFactCheckEnabled     = "factcheck.enabled"
	SettingFactCheckMaxPost     = "factcheck.max_post_graphemes"
	SettingDefaultsLanguage     = "defaults.language"
	SettingOutputFormat         = "defaults.output_format"
	SettingTemperature          = "defaults.temperature"
	SettingMaxTokens            = "defaults.max_tokens"
	SettingTone                 = "defaults.tone"
	SettingServerAddr           = "server.addr"
	SettingServerToken          = "server.token"

	// Notify settings configure the Telegram review surface (issue #250).
	SettingNotifyEnabled = "notify.enabled"
	// #nosec G101 -- setting-name constant, not a credential value
	SettingNotifyBotToken    = "notify.bot_token"
	SettingNotifyChatID      = "notify.chat_id"
	SettingNotifyBaseURL     = "notify.base_url"
	SettingNotifyTimeout     = "notify.timeout"
	SettingNotifyCallbackTTL = "notify.callback_ttl_days"

	// Telegram settings configure the chat surface (issue #251). The binding
	// table itself is a list, not a scalar setting, so it is read from the
	// parsed file and never enters the resolver's chain.
	SettingTelegramPollTimeout = "telegram.poll_timeout"
)

// SettingTelegramAuditRetainDays is how many days of the Telegram conversation
// record are kept (issue #253).
const SettingTelegramAuditRetainDays = "telegram.audit_retain_days"

// DefaultTelegramAuditRetainDays is the retention window of the conversation
// record. A quarter is long enough to answer "what did this chat ask last week"
// and short enough that a newsroom which stopped using Telegram does not keep
// months of somebody's sentences on disk.
const DefaultTelegramAuditRetainDays = "90"

// SettingTelegramAuditMaxRecords bounds how many conversation records are kept.
const SettingTelegramAuditMaxRecords = "telegram.audit_max_records"

// DefaultTelegramAuditMaxRecords bounds the conversation record. It is the
// ceiling that holds when a group types far more than a quarter of messages a
// day, so the record cannot grow without bound however the window is set.
const DefaultTelegramAuditMaxRecords = "5000"

// MaxTelegramAuditRetainDays is the largest retention window accepted, ten
// years. A larger number is a config file that says "forever", which is the one
// setting this feature must not have.
const MaxTelegramAuditRetainDays = 3650

// SettingTelegramFlowTimeoutMinutes is how long a keyboard-driven run waits for
// its next answer (issue #254).
const SettingTelegramFlowTimeoutMinutes = "telegram.flow_timeout_minutes"

// DefaultTelegramFlowTimeoutMinutes is how long an unanswered question waits.
// Fifteen minutes is long enough to pick up a phone and short enough that the
// keyboard on the screen is not stale by the time it is answered.
const DefaultTelegramFlowTimeoutMinutes = "15"

// MaxTelegramFlowTimeoutMinutes is the longest a conversation is kept open, one
// day. A pending state older than that is a memory leak with a friendly name.
const MaxTelegramFlowTimeoutMinutes = 1440

// MaxTelegramAuditMaxRecords is the largest record bound accepted, one hundred
// thousand. The record is one JSON document rewritten per update, so a bound
// large enough to matter would make every update rewrite a file large enough to
// notice.
const MaxTelegramAuditMaxRecords = 100000

// DefaultTelegramPollTimeout is how long the chat surface holds one update
// request open before asking again, in seconds.
//
// Long rather than short because an idle newsroom would otherwise spend a
// request per second on an empty answer, and Telegram rate-limits a bot that
// does. Short enough that a proxy or a mobile connection that drops an idle
// connection notices within the time a human waits for a reply.
const DefaultTelegramPollTimeout = "25"

// Setting classifies one configuration value: its canonical name, the
// environment variable that supplies it, its built-in default, and the
// validation rules applied to the resolved value.
type Setting struct {
	// Name is the canonical dot-separated key (e.g. "llm.base_url").
	Name string
	// EnvVar is the environment variable consulted in the environment
	// layer ("" when the setting has no environment variable).
	EnvVar string
	// Default is the built-in default ("": unset, the consuming stage
	// applies its own fallback).
	Default string
	// Secret marks credential settings. Their resolved values are always
	// redacted in effective output and run-manifest snapshots, and their
	// config-file value is an environment reference, not a credential.
	Secret bool

	kind     valueKind
	validate validator
	file     func(File) (string, bool)
}

// valueKind classifies the scalar type of a setting.
type valueKind int

// Setting scalar kinds.
const (
	kindString valueKind = iota
	kindInt
	kindFloat
	kindBool
)

// validator checks a resolved string value. Validators must accept ""
// (unset); presence requirements are enforced by the consuming command.
type validator func(raw string) error

// validateAny accepts any value.
func validateAny(string) error { return nil }

// validateURL accepts only absolute http(s) URLs.
func validateURL(raw string) error {
	if raw == "" {
		return nil
	}
	if !urlRe.MatchString(raw) {
		return fmt.Errorf("%q must be an absolute http(s) URL", raw)
	}
	return nil
}

// urlRe is a conservative absolute http(s) URL check.
var urlRe = regexp.MustCompile(`^https?://[^\s]+$`)

// validateSeconds accepts positive durations up to one day.
func validateSeconds(raw string) error {
	return validateFloatRange(0, 86400, "seconds")(raw)
}

// validateNonNegative accepts a duration or a count that may be zero, meaning
// "use the default", but never a negative value.
func validateNonNegative(raw string) error {
	if raw == "" {
		return nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return fmt.Errorf("%q is not a number", raw)
	}
	if v < 0 {
		return fmt.Errorf("%q is negative; zero means \"use the default\"", raw)
	}
	return nil
}

// validateFloatRange accepts floats within [min, max].
func validateFloatRange(min, max float64, unit string) validator {
	return func(raw string) error {
		if raw == "" {
			return nil
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return fmt.Errorf("%q is not a number", raw)
		}
		if v < min || v > max {
			return fmt.Errorf("must be between %g and %g %s, got %s", min, max, unit, raw)
		}
		return nil
	}
}

// validateIntRange accepts integers within [min, max].
func validateIntRange(min, max int) validator {
	return func(raw string) error {
		if raw == "" {
			return nil
		}
		v, err := strconv.Atoi(raw)
		if err != nil {
			return fmt.Errorf("%q is not an integer", raw)
		}
		if v < min || v > max {
			return fmt.Errorf("must be between %d and %d, got %d", min, max, v)
		}
		return nil
	}
}

// validatePositiveInt accepts integers >= 1.
func validatePositiveInt(raw string) error {
	return validateIntRange(1, 1<<30)(raw)
}

// validateNonNegativeInt accepts zero and up. Zero is a real value for a
// ceiling: it means "not configured", which is not the same as "no limit".
func validateNonNegativeInt(raw string) error {
	if raw == "" {
		return nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Errorf("%q is not an integer", raw)
	}
	if v < 0 {
		return fmt.Errorf("%q is negative; zero means \"no ceiling\"", raw)
	}
	return nil
}

// validateEnum accepts one of the allowed values.
func validateEnum(allowed ...string) validator {
	return func(raw string) error {
		if raw == "" {
			return nil
		}
		for _, a := range allowed {
			if raw == a {
				return nil
			}
		}
		return fmt.Errorf("must be one of %s, got %q", strings.Join(allowed, ", "), raw)
	}
}

// validateProviderList accepts an ordered list of provider names.
//
// The order is the whole point of the setting — it is the order backends are
// tried — so it is preserved verbatim rather than sorted. A repeated name is
// rejected rather than deduplicated: the chain would silently lose a link the
// operator wrote down, and "searxng, searxng" is always a mistake.
func validateProviderList(allowed ...string) validator {
	return func(raw string) error {
		if raw == "" {
			return nil
		}
		seen := make(map[string]bool)
		for _, item := range strings.Split(raw, ListSeparator) {
			name := strings.TrimSpace(item)
			if name == "" {
				return fmt.Errorf("%q contains an empty provider name", raw)
			}
			if seen[name] {
				return fmt.Errorf("%q repeats the provider %q; an ordered chain must not repeat a backend", raw, name)
			}
			seen[name] = true
			known := false
			for _, a := range allowed {
				if name == a {
					known = true
					break
				}
			}
			if !known {
				return fmt.Errorf("%q is not a search provider; must be one of %s", name, strings.Join(allowed, ", "))
			}
		}
		return nil
	}
}

// SplitProviders splits a configured provider chain back into names.
//
// It is the inverse of the join the resolution chain performs, and it trims
// whitespace so "searxng, scrapping-service" and "searxng,scrapping-service"
// mean the same thing.
func SplitProviders(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ListSeparator)
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if name := strings.TrimSpace(part); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// validatePathNoTraversal accepts a path with no ".." segments.
//
// Absolute, relative, and tilde-style paths are all accepted; only an actual
// traversal segment is rejected, because a ".." in a directory pointer lets
// a config file reach outside the tree the operator meant to point at.
func validatePathNoTraversal(raw string) error {
	if raw == "" {
		return nil
	}
	for _, segment := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == '/' || r == '\\'
	}) {
		if segment == ".." {
			return fmt.Errorf("%q must not contain '..' path segments", raw)
		}
	}
	return nil
}

// validateAddr accepts a "host:port" listen address. The host may be empty
// (all interfaces) or an IPv4/IPv6 literal or name; only the port form is
// enforced here — the interface policy (loopback by default) is enforced by
// the serve command. Bracketed IPv6 hosts ("[::1]:8787") are parsed with
// net.SplitHostPort so they are not mistaken for a missing port.
func validateAddr(raw string) error {
	if raw == "" {
		return nil
	}
	_, port, err := net.SplitHostPort(raw)
	if err != nil {
		return fmt.Errorf("%q must be a host:port address (e.g. 127.0.0.1:8787)", raw)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("%q has an invalid port", raw)
	}
	return nil
}

// publicationNameRe allows conservative publication preset identifiers.
var publicationNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// validatePublicationName accepts a conservative publication preset name.
func validatePublicationName(raw string) error {
	if raw == "" {
		return nil
	}
	if !publicationNameRe.MatchString(raw) {
		return fmt.Errorf("%q is not a valid publication name: use letters, digits, '.', '-', '_' (1-64 chars, must not start with a separator)", raw)
	}
	return nil
}

// Settings is the canonical, ordered table of every resolvable setting.
//
// The order is the display order of `newsroom config show` and is grouped by
// section. Every environment variable name referenced here is documented in
// the README; none of the built-in defaults contains a host name or a
// credential.
var Settings = []Setting{
	{
		Name:     SettingLLMBaseURL,
		EnvVar:   "OMLX_BASE_URL",
		kind:     kindString,
		validate: validateURL,
		file:     func(f File) (string, bool) { return str(f.LLM.BaseURL) },
	},
	{
		Name:     SettingLLMModel,
		EnvVar:   "OMLX_MODEL",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.LLM.Model) },
	},
	{
		Name:     SettingLLMAPIKey,
		EnvVar:   "OMLX_API_KEY",
		Secret:   true,
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return apiKeyEnv(f.LLM.APIKey) },
	},
	{
		Name:     SettingLLMTimeout,
		EnvVar:   "OMLX_TIMEOUT",
		Default:  "120",
		kind:     kindFloat,
		validate: validateSeconds,
		file:     func(f File) (string, bool) { return fnum(f.LLM.Timeout) },
	},
	{
		// SettingLLMProviders is the ordered rotation (issue #246). Unset, the
		// rotation is the single endpoint in llm.base_url and llm.model, which
		// keeps every configuration written before the list existed working.
		Name:     SettingLLMProviders,
		EnvVar:   "LLM_PROVIDERS",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return llmProviderSummaries(f.LLM.Providers) },
	},
	{
		// SettingLLMParkMinutes is how long an endpoint is skipped after
		// repeated availability failures.
		Name:     SettingLLMParkMinutes,
		EnvVar:   "LLM_PARK_MINUTES",
		Default:  "30",
		kind:     kindFloat,
		validate: validateNonNegative,
		file:     func(f File) (string, bool) { return fnum(f.LLM.ParkMinutes) },
	},
	{
		// SettingLLMParkAfter is how many consecutive availability failures
		// park an endpoint. One dropped connection is ordinary, so the default
		// is more than one.
		Name:     SettingLLMParkAfter,
		EnvVar:   "LLM_PARK_AFTER_FAILURES",
		Default:  "2",
		kind:     kindInt,
		validate: validateIntRange(1, 20),
		file:     func(f File) (string, bool) { return inum(f.LLM.ParkAfter) },
	},
	{
		Name:     SettingSearchProvider,
		EnvVar:   "SEARCH_PROVIDER",
		Default:  search.ProviderSearxNG,
		kind:     kindString,
		validate: validateEnum(search.ProviderNames()...),
		file:     func(f File) (string, bool) { return str(f.Search.Provider) },
	},
	{
		// SettingSearchProviders is the ordered fallback chain (issue #186).
		// Unset, the chain is just search.provider — the pre-v0.10 behaviour.
		Name:     SettingSearchProviders,
		EnvVar:   "SEARCH_PROVIDERS",
		kind:     kindString,
		validate: validateProviderList(search.ProviderNames()...),
		file:     func(f File) (string, bool) { return strs(f.Search.Providers) },
	},
	{
		Name:     SettingSearchFallbackTry,
		EnvVar:   "SEARCH_FALLBACK_THRESHOLD",
		Default:  "2",
		kind:     kindInt,
		validate: validateIntRange(1, 20),
		file:     func(f File) (string, bool) { return inum(f.Search.FallbackThreshold) },
	},
	{
		Name:     SettingSearchFallbackCoolDown,
		EnvVar:   "SEARCH_FALLBACK_COOL_DOWN",
		Default:  "30",
		kind:     kindFloat,
		validate: validateSeconds,
		file:     func(f File) (string, bool) { return fnum(f.Search.FallbackCoolDown) },
	},
	{
		Name:     SettingSearchBaseURL,
		EnvVar:   "SEARXNG_BASE_URL",
		kind:     kindString,
		validate: validateURL,
		file:     func(f File) (string, bool) { return str(f.Search.BaseURL) },
	},
	{
		Name:     SettingSearchLanguage,
		EnvVar:   "SEARXNG_SEARCH_LANGUAGE",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.Search.Language) },
	},
	{
		Name:     SettingSearchTimeRange,
		EnvVar:   "SEARXNG_SEARCH_TIME_RANGE",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.Search.TimeRange) },
	},
	{
		Name:     SettingSearchMaxQueries,
		EnvVar:   "SEARXNG_MAX_QUERIES",
		Default:  "5",
		kind:     kindInt,
		validate: validateIntRange(1, 10),
		file:     func(f File) (string, bool) { return inum(f.Search.MaxQueries) },
	},
	{
		Name:     SettingSearchResults,
		EnvVar:   "SEARXNG_RESULTS_PER_QUERY",
		Default:  "10",
		kind:     kindInt,
		validate: validateIntRange(1, 100),
		file:     func(f File) (string, bool) { return inum(f.Search.ResultsPerQuery) },
	},
	{
		Name:     SettingSearchMaxSources,
		EnvVar:   "SEARXNG_MAX_SOURCES",
		Default:  "0",
		kind:     kindInt,
		validate: validateIntRange(0, 100000),
		file:     func(f File) (string, bool) { return inum(f.Search.MaxSources) },
	},
	{
		Name:     SettingSearchAPIKey,
		EnvVar:   "SEARXNG_API_KEY",
		Secret:   true,
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return apiKeyEnv(f.Search.APIKey) },
	},
	{
		Name:     SettingSearchAPIHeader,
		EnvVar:   "SEARXNG_API_HEADER",
		Default:  "X-API-Key",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.Search.APIHeader) },
	},
	{
		Name:     SettingSearchScrappingURL,
		EnvVar:   "SCRAPPING_SERVICE_BASE_URL",
		kind:     kindString,
		validate: validateURL,
		file:     func(f File) (string, bool) { return str(f.scrappingService().BaseURL) },
	},
	{
		Name:     SettingSearchScrappingTimeout,
		EnvVar:   "SCRAPPING_SERVICE_TIMEOUT",
		Default:  "30",
		kind:     kindFloat,
		validate: validateSeconds,
		file:     func(f File) (string, bool) { return fnum(f.scrappingService().Timeout) },
	},
	{
		Name:     SettingSearchScrappingAPIKey,
		EnvVar:   "SCRAPPING_SERVICE_API_KEY",
		Secret:   true,
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return apiKeyEnv(f.scrappingService().APIKey) },
	},
	{
		Name:     SettingSearchScrappingAPIHeader,
		EnvVar:   "SCRAPPING_SERVICE_API_HEADER",
		Default:  "Authorization",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.scrappingService().APIHeader) },
	},
	{
		// SettingSearchBraveAPIKey is the Brave subscription token. There is no
		// default: Brave bills every request against it, so an unkeyed run
		// would fail at the first search rather than at configuration time.
		Name:     SettingSearchBraveAPIKey,
		EnvVar:   "BRAVE_SEARCH_API_KEY",
		Secret:   true,
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return apiKeyEnv(f.brave().APIKey) },
	},
	{
		// SettingSearchBraveURL is unset in normal use: the adapter defaults to
		// Brave's published host. An operator sets it only to route the
		// requests through a proxy they control.
		Name:     SettingSearchBraveURL,
		EnvVar:   "BRAVE_SEARCH_BASE_URL",
		kind:     kindString,
		validate: validateURL,
		file:     func(f File) (string, bool) { return str(f.brave().BaseURL) },
	},
	{
		Name:     SettingSearchBraveTimeout,
		EnvVar:   "BRAVE_SEARCH_TIMEOUT",
		Default:  "30",
		kind:     kindFloat,
		validate: validateSeconds,
		file:     func(f File) (string, bool) { return fnum(f.brave().Timeout) },
	},
	{
		Name:     SettingSearchBraveCountry,
		EnvVar:   "BRAVE_SEARCH_COUNTRY",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.brave().Country) },
	},
	{
		Name:     SettingSearchBraveSafe,
		EnvVar:   "BRAVE_SEARCH_SAFE_SEARCH",
		kind:     kindString,
		validate: validateEnum("off", "moderate", "strict"),
		file:     func(f File) (string, bool) { return str(f.brave().SafeSearch) },
	},
	{
		// SettingSearchBraveResults is capped at Brave's per-request maximum:
		// a larger value is a 422 rather than a truncated page. The default is
		// that maximum, because every extra page is another billable request and
		// a large Limit should cost the fewest of them.
		Name:     SettingSearchBraveResults,
		EnvVar:   "BRAVE_SEARCH_RESULTS_PER_PAGE",
		Default:  "20",
		kind:     kindInt,
		validate: validateIntRange(1, 20),
		file:     func(f File) (string, bool) { return inum(f.brave().ResultsPerPage) },
	},
	{
		Name:    SettingSearchBraveMaxPages,
		EnvVar:  "BRAVE_SEARCH_MAX_PAGES",
		Default: "5",
		kind:    kindInt,
		// 10 is Brave's own ceiling: `offset` is a zero-based page index and it
		// is capped at 9, so an 11th page would be refused rather than served.
		// Validating the range here means a configuration that cannot work is
		// refused at load time instead of failing part-way through a search.
		validate: validateIntRange(1, 10),
		file:     func(f File) (string, bool) { return inum(f.brave().MaxPages) },
	},
	{
		// SettingSearchMojeekAPIKey is the Mojeek API key. Mojeek authenticates
		// with the key in the query string and bills per request against the
		// account it belongs to.
		Name:     SettingSearchMojeekAPIKey,
		EnvVar:   "MOJEEK_API_KEY",
		Secret:   true,
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return apiKeyEnv(f.mojeek().APIKey) },
	},
	{
		Name:     SettingSearchMojeekURL,
		EnvVar:   "MOJEEK_BASE_URL",
		kind:     kindString,
		validate: validateURL,
		file:     func(f File) (string, bool) { return str(f.mojeek().BaseURL) },
	},
	{
		Name:     SettingSearchMojeekTimeout,
		EnvVar:   "MOJEEK_TIMEOUT",
		Default:  "30",
		kind:     kindFloat,
		validate: validateSeconds,
		file:     func(f File) (string, bool) { return fnum(f.mojeek().Timeout) },
	},
	{
		// SettingSearchMojeekLanguage is the language the Mojeek backend
		// favours, or restricts to when
		// SettingSearchMojeekRestrictLanguage is on (the default).
		Name:     SettingSearchMojeekLanguage,
		EnvVar:   "MOJEEK_SEARCH_LANGUAGE",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.mojeek().Language) },
	},
	{
		// SettingSearchMojeekRestrictLanguage defaults to on. Mojeek's own
		// quickstart recommends a language *boost* instead, but a boost still
		// returns other languages whenever the restricted set is thin, and a
		// source list holding pages the operator cannot read is worse than a
		// shorter one. Turning it off restores the boost.
		Name:     SettingSearchMojeekRestrictLanguage,
		EnvVar:   "MOJEEK_RESTRICT_LANGUAGE",
		Default:  "true",
		kind:     kindBool,
		validate: validateBool,
		file:     func(f File) (string, bool) { return bstr(f.mojeek().RestrictLanguage) },
	},
	{
		Name:     SettingSearchMojeekSafe,
		EnvVar:   "MOJEEK_SAFE_SEARCH",
		Default:  "false",
		kind:     kindBool,
		validate: validateBool,
		file:     func(f File) (string, bool) { return bstr(f.mojeek().SafeSearch) },
	},
	{
		// SettingSearchMojeekResults defaults to the cap of Mojeek's lowest
		// plan: a higher value is rejected rather than truncated on a lower
		// plan, so the safe default is the one that works everywhere.
		Name:     SettingSearchMojeekResults,
		EnvVar:   "MOJEEK_RESULTS_PER_PAGE",
		Default:  "10",
		kind:     kindInt,
		validate: validateIntRange(1, 100),
		file:     func(f File) (string, bool) { return inum(f.mojeek().ResultsPerPage) },
	},
	{
		Name:     SettingSearchMojeekMaxPages,
		EnvVar:   "MOJEEK_MAX_PAGES",
		Default:  "5",
		kind:     kindInt,
		validate: validateIntRange(1, 20),
		file:     func(f File) (string, bool) { return inum(f.mojeek().MaxPages) },
	},
	{
		Name:     SettingEmbeddingBaseURL,
		EnvVar:   "EMBEDDING_BASE_URL",
		Default:  "http://localhost:8000/v1",
		kind:     kindString,
		validate: validateURL,
		file:     func(f File) (string, bool) { return str(f.Embedding.BaseURL) },
	},
	{
		Name:     SettingEmbeddingModel,
		EnvVar:   "EMBEDDING_MODEL",
		Default:  "all-MiniLM-L6-v2",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.Embedding.Model) },
	},
	{
		Name:     SettingEmbeddingAPIKey,
		EnvVar:   "EMBEDDING_API_KEY",
		Secret:   true,
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return apiKeyEnv(f.Embedding.APIKey) },
	},
	{
		Name:     SettingEmbeddingTimeout,
		EnvVar:   "EMBEDDING_TIMEOUT",
		Default:  "30",
		kind:     kindFloat,
		validate: validateSeconds,
		file:     func(f File) (string, bool) { return fnum(f.Embedding.Timeout) },
	},
	{
		Name:     SettingRerankEnabled,
		EnvVar:   "RERANK_ENABLED",
		Default:  "false",
		kind:     kindBool,
		validate: validateBool,
		file:     func(f File) (string, bool) { return bstr(f.Rerank.Enabled) },
	},
	{
		Name:     SettingRerankModel,
		EnvVar:   "RERANK_MODEL",
		Default:  "bge-reranker",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.Rerank.Model) },
	},
	{
		Name:     SettingArchiveDBPath,
		EnvVar:   "ARCHIVE_DB_PATH",
		Default:  "./archive.db",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.Archive.DBPath) },
	},
	{
		Name:     SettingArchiveTopK,
		EnvVar:   "ARCHIVE_TOP_K",
		Default:  "10",
		kind:     kindInt,
		validate: validateIntRange(1, 1000),
		file:     func(f File) (string, bool) { return inum(f.Archive.TopK) },
	},
	{
		Name:     SettingArchiveFormat,
		EnvVar:   "ARCHIVE_FORMAT",
		Default:  "text",
		kind:     kindString,
		validate: validateEnum("text", "json"),
		file:     func(f File) (string, bool) { return str(f.Archive.Format) },
	},
	{
		Name:     SettingFetchTimeout,
		EnvVar:   "FETCH_TIMEOUT",
		Default:  "30",
		kind:     kindFloat,
		validate: validateSeconds,
		file:     func(f File) (string, bool) { return fnum(f.Fetch.Timeout) },
	},
	{
		Name:     SettingFetchMaxSize,
		EnvVar:   "FETCH_MAX_SIZE",
		Default:  "10485760",
		kind:     kindInt,
		validate: validatePositiveInt,
		file:     func(f File) (string, bool) { return inum(f.Fetch.MaxSize) },
	},
	{
		Name:     SettingFetchMaxWords,
		EnvVar:   "FETCH_MAX_WORDS",
		Default:  "50000",
		kind:     kindInt,
		validate: validatePositiveInt,
		file:     func(f File) (string, bool) { return inum(f.Fetch.MaxWords) },
	},
	{
		Name:     SettingFetchParallel,
		EnvVar:   "FETCH_PARALLEL",
		Default:  "5",
		kind:     kindInt,
		validate: validateIntRange(1, 64),
		file:     func(f File) (string, bool) { return inum(f.Fetch.Parallel) },
	},
	{
		Name:     SettingChunkTargetSize,
		EnvVar:   "CHUNK_TARGET_SIZE",
		Default:  "300",
		kind:     kindInt,
		validate: validatePositiveInt,
		file:     func(f File) (string, bool) { return inum(f.Chunk.TargetSize) },
	},
	{
		Name:     SettingChunkMaxSize,
		EnvVar:   "CHUNK_MAX_SIZE",
		Default:  "500",
		kind:     kindInt,
		validate: validatePositiveInt,
		file:     func(f File) (string, bool) { return inum(f.Chunk.MaxSize) },
	},
	{
		Name:     SettingChunkOverlapRatio,
		EnvVar:   "CHUNK_OVERLAP_RATIO",
		Default:  "0.1",
		kind:     kindFloat,
		validate: validateFloatRange(0, 0.99, ""),
		file:     func(f File) (string, bool) { return fnum(f.Chunk.OverlapRatio) },
	},
	{
		Name:     SettingProfilesRoot,
		EnvVar:   "NEWSROOM_PROFILES_ROOT",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.Profiles.Root) },
	},
	{
		Name:     SettingProfilesName,
		EnvVar:   "NEWSROOM_PROFILE_NAME",
		Default:  "default",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.Profiles.Name) },
	},
	{
		Name:     SettingEditorialBundle,
		EnvVar:   "NEWSROOM_EDITORIAL_BUNDLE",
		kind:     kindString,
		validate: validatePathNoTraversal,
		file:     func(f File) (string, bool) { return str(f.Editorial.BundleRoot) },
	},
	{
		Name:     SettingEditorialPublication,
		EnvVar:   "NEWSROOM_PUBLICATION",
		kind:     kindString,
		validate: validatePublicationName,
		file:     func(f File) (string, bool) { return str(f.Editorial.Publication) },
	},
	{
		// Built-in default is intentionally unset (""): memory hints are
		// enabled only when the operator turns them on. A run over a missing
		// or unreadable memory database proceeds without hints (degraded, not
		// failed) — hints are optional context, never a dependency.
		Name:     SettingMemoryEnabled,
		EnvVar:   "NEWSROOM_MEMORY_ENABLED",
		kind:     kindBool,
		validate: validateBool,
		file:     func(f File) (string, bool) { return bstr(f.Memory.Enabled) },
	},
	{
		// Built-in default is intentionally unset (""): consumers fall back
		// to the memory package's default root ("./.newsroom/memory").
		Name:     SettingMemoryDBPath,
		EnvVar:   "NEWSROOM_MEMORY_DB",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.Memory.DBPath) },
	},
	{
		Name:     SettingMemoryMaxEntities,
		EnvVar:   "NEWSROOM_MEMORY_MAX_ENTITIES",
		Default:  "10",
		kind:     kindInt,
		validate: validateIntRange(1, 10),
		file:     func(f File) (string, bool) { return inum(f.Memory.MaxEntities) },
	},
	{
		// Built-in default is "true": the gate is free (no model call, no
		// network) and its findings are warnings, not failures.
		Name:     SettingFactCheckEnabled,
		EnvVar:   "NEWSROOM_FACTCHECK_ENABLED",
		Default:  "true",
		kind:     kindBool,
		validate: validateBool,
		file:     func(f File) (string, bool) { return bstr(f.FactCheck.Enabled) },
	},
	{
		// Built-in default is intentionally unset (""): no ceiling means no
		// claim about length, and the length check stays out of the way.
		Name:     SettingFactCheckMaxPost,
		EnvVar:   "NEWSROOM_FACTCHECK_MAX_POST_GRAPHEMES",
		kind:     kindInt,
		validate: validateNonNegativeInt,
		file:     func(f File) (string, bool) { return inum(f.FactCheck.MaxPostGraphemes) },
	},
	{
		Name:     SettingDefaultsLanguage,
		EnvVar:   "NEWSROOM_LANGUAGE",
		Default:  "en",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.Defaults.Language) },
	},
	{
		Name:     SettingOutputFormat,
		EnvVar:   "NEWSROOM_OUTPUT_FORMAT",
		Default:  "article",
		kind:     kindString,
		validate: validateEnum("article", "thread", "hybrid"),
		file:     func(f File) (string, bool) { return str(f.Defaults.OutputFormat) },
	},
	{
		// Built-in default is intentionally unset (""): each stage keeps its
		// own built-in temperature (write 0.3, final-check 0.1, ...) unless
		// the user sets a global preference via flag, env, or config file.
		Name:     SettingTemperature,
		EnvVar:   "NEWSROOM_TEMPERATURE",
		kind:     kindFloat,
		validate: validateFloatRange(0, 2, ""),
		file:     func(f File) (string, bool) { return fnum(f.Defaults.Temperature) },
	},
	{
		// Built-in default is intentionally unset (""): each stage keeps its
		// own built-in token budget (write 20000, final-check 5000, ...)
		// unless the user sets a global preference.
		Name:     SettingMaxTokens,
		EnvVar:   "NEWSROOM_MAX_TOKENS",
		kind:     kindInt,
		validate: validateIntRange(1, 1000000),
		file:     func(f File) (string, bool) { return inum(f.Defaults.MaxTokens) },
	},
	{
		Name:     SettingTone,
		EnvVar:   "NEWSROOM_TONE",
		Default:  "neutral",
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return str(f.Defaults.Tone) },
	},
	{
		Name:     SettingServerAddr,
		EnvVar:   "NEWSROOM_SERVER_ADDR",
		Default:  "127.0.0.1:8787",
		kind:     kindString,
		validate: validateAddr,
		file:     func(f File) (string, bool) { return str(f.Server.Addr) },
	},
	{
		Name:     SettingServerToken,
		EnvVar:   "NEWSROOM_WEB_TOKEN",
		Secret:   true,
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return apiKeyEnv(f.Server.Token) },
	},
	{
		// The review surface is off until it is turned on: a newsroom that has
		// never heard of Telegram must not start messaging an operator because
		// a config file grew a section.
		Name:     SettingNotifyEnabled,
		EnvVar:   "NEWSROOM_NOTIFY_ENABLED",
		Default:  "false",
		kind:     kindBool,
		validate: validateBool,
		file:     func(f File) (string, bool) { return bstr(f.Notify.Enabled) },
	},
	{
		// The bot token is the credential that lets the newsroom talk to
		// Telegram. It is a secret: the resolved value is redacted everywhere
		// it is reported, and the config file may only name an environment
		// variable.
		Name:     SettingNotifyBotToken,
		EnvVar:   "NEWSROOM_TELEGRAM_BOT_TOKEN",
		Secret:   true,
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return apiKeyEnv(f.Notify.BotToken) },
	},
	{
		// The chat is marked a secret for the same reason the token is: it is
		// an operator-private conversation, and a config file is copied,
		// committed and screenshared. It is not a credential, and treating it
		// as one costs nothing.
		Name:     SettingNotifyChatID,
		EnvVar:   "NEWSROOM_TELEGRAM_CHAT_ID",
		Secret:   true,
		kind:     kindString,
		validate: validateAny,
		file:     func(f File) (string, bool) { return apiKeyEnv(f.Notify.ChatID) },
	},
	{
		Name:     SettingNotifyBaseURL,
		EnvVar:   "NEWSROOM_NOTIFY_BASE_URL",
		Default:  "https://api.telegram.org",
		kind:     kindString,
		validate: validateURL,
		file:     func(f File) (string, bool) { return str(f.Notify.BaseURL) },
	},
	{
		Name:     SettingNotifyTimeout,
		EnvVar:   "NEWSROOM_NOTIFY_TIMEOUT",
		kind:     kindFloat,
		validate: validateSeconds,
		file:     func(f File) (string, bool) { return fnum(f.Notify.Timeout) },
	},
	{
		Name:     SettingNotifyCallbackTTL,
		EnvVar:   "NEWSROOM_NOTIFY_CALLBACK_TTL_DAYS",
		kind:     kindFloat,
		validate: validateFloatRange(0, 30, "days"),
		file:     func(f File) (string, bool) { return fnum(f.Notify.CallbackTTLDays) },
	},
	{
		// SettingTelegramPollTimeout is how long the chat surface waits for an
		// update before asking again. A long poll is one request held open, so
		// it needs a bound of its own: notify.timeout is sized for a send, which
		// is over in a second, and reusing it would make the poll time out on the
		// very requests that are working.
		Name:     SettingTelegramPollTimeout,
		EnvVar:   "NEWSROOM_TELEGRAM_POLL_TIMEOUT",
		Default:  DefaultTelegramPollTimeout,
		kind:     kindFloat,
		validate: validateSeconds,
		file:     func(f File) (string, bool) { return fnum(f.Telegram.PollTimeout) },
	},
	{
		// SettingTelegramAuditRetainDays bounds the conversation record by age
		// (issue #253). Zero is a real value and means "the default", not "never
		// expire": an unbounded record of message text is a file that grows
		// forever and holds other people's sentences.
		Name:     SettingTelegramAuditRetainDays,
		EnvVar:   "NEWSROOM_TELEGRAM_AUDIT_RETAIN_DAYS",
		Default:  DefaultTelegramAuditRetainDays,
		kind:     kindInt,
		validate: validateIntRange(0, MaxTelegramAuditRetainDays),
		file:     func(f File) (string, bool) { return inum(f.Telegram.AuditRetainDays) },
	},
	{
		// SettingTelegramFlowTimeoutMinutes bounds how long a half-answered
		// conversation is kept (issue #254). Zero is refused rather than read as
		// "never": an unanswered question holds a pending state and a keyboard on
		// somebody's screen, and the newsroom has no way to say when it stopped
		// mattering.
		Name:     SettingTelegramFlowTimeoutMinutes,
		EnvVar:   "NEWSROOM_TELEGRAM_FLOW_TIMEOUT_MINUTES",
		Default:  DefaultTelegramFlowTimeoutMinutes,
		kind:     kindInt,
		validate: validateIntRange(1, MaxTelegramFlowTimeoutMinutes),
		file:     func(f File) (string, bool) { return inum(f.Telegram.FlowTimeoutMinutes) },
	},
	{
		// SettingTelegramAuditMaxRecords bounds the same record by count, which
		// is the bound that holds when the window is generous and the chat is
		// busy.
		Name:     SettingTelegramAuditMaxRecords,
		EnvVar:   "NEWSROOM_TELEGRAM_AUDIT_MAX_RECORDS",
		Default:  DefaultTelegramAuditMaxRecords,
		kind:     kindInt,
		validate: validateIntRange(0, MaxTelegramAuditMaxRecords),
		file:     func(f File) (string, bool) { return inum(f.Telegram.AuditMaxRecords) },
	},
}

// settingIndex maps canonical names to Settings positions.
var settingIndex = func() map[string]int {
	m := make(map[string]int, len(Settings))
	for i := range Settings {
		m[Settings[i].Name] = i
	}
	return m
}()

// apiKeyEnv returns the referenced environment variable name of an APIKey
// leaf, if present.
func apiKeyEnv(a *APIKey) (string, bool) {
	if a == nil || a.Env == "" {
		return "", false
	}
	return a.Env, true
}

// validateBool accepts true/false spellings.
func validateBool(raw string) error {
	if raw == "" {
		return nil
	}
	if _, err := strconv.ParseBool(raw); err != nil {
		return fmt.Errorf("%q is not a boolean (use true or false)", raw)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Config
// ---------------------------------------------------------------------------

// Config is the in-memory configuration for one CLI process: the parsed
// config file (when one was found) plus the environment lookup.
//
// Config is immutable after construction; resolution methods are safe for
// concurrent use.
type Config struct {
	// FilePath is the config file that was loaded, or "" when running on
	// environment variables and built-in defaults only.
	FilePath string
	// File is the parsed config file (zero value when none was found).
	File File
	// Env reads an environment variable. Defaults to os.LookupEnv; tests
	// may substitute a fake.
	Env func(key string) (string, bool)

	fileValues map[string]string
}

// New builds a Config from a loaded file.
//
// A nil file is allowed and yields a defaults-only configuration.
func New(f *File, path string) *Config {
	if f == nil {
		f = &File{}
	}
	c := &Config{
		FilePath:   path,
		File:       *f,
		Env:        os.LookupEnv,
		fileValues: make(map[string]string, len(Settings)),
	}
	for i := range Settings {
		if v, ok := f.fileValue(&Settings[i]); ok {
			c.fileValues[Settings[i].Name] = v
		}
	}
	return c
}

// Override is a CLI flag value together with whether the user provided it.
type Override struct {
	// Value is the flag value as given (may be "").
	Value string
	// Changed reports whether the user explicitly provided the flag.
	Changed bool
}

// FromFlag builds an Override from a (value, changed) flag pair.
func FromFlag(value string, changed bool) Override {
	return Override{Value: value, Changed: changed}
}

// Resolve applies the precedence CLI > environment > config file > built-in
// default for the named setting.
//
// It returns the winning value, a human-readable source label ("cli",
// "env:NAME", "config", "config (env:NAME)", "default", or "unset"), and an
// error when the winning value fails validation.
//
// An explicitly empty CLI value is treated as "not provided" and falls
// through to the next layer.
func (c *Config) Resolve(name string, ov Override) (string, string, error) {
	i, ok := settingIndex[name]
	if !ok {
		return "", "", fmt.Errorf("unknown setting %q", name)
	}
	s := &Settings[i]

	if ov.Changed && ov.Value != "" {
		if err := s.validateResolved(ov.Value); err != nil {
			return "", "cli", fmt.Errorf("setting %s: %w", s.Name, err)
		}
		return ov.Value, "cli", nil
	}
	if s.EnvVar != "" {
		if v, ok := c.Env(s.EnvVar); ok && v != "" {
			if err := s.validateResolved(v); err != nil {
				return "", "env:" + s.EnvVar, fmt.Errorf("setting %s: %w", s.Name, err)
			}
			return v, "env:" + s.EnvVar, nil
		}
	}
	if v, ok := c.fileValues[name]; ok && v != "" {
		if s.Secret {
			// The file value is the name of an environment variable to
			// consult; a missing referenced variable falls through.
			if rv, ok := c.Env(v); ok && rv != "" {
				return rv, "config (env:" + v + ")", nil
			}
		} else {
			if err := s.validateResolved(v); err != nil {
				return "", "config", fmt.Errorf("setting %s: %w", s.Name, err)
			}
			return v, "config", nil
		}
	}
	if s.Default == "" {
		return "", "unset", nil
	}
	if err := s.validateResolved(s.Default); err != nil {
		return "", "default", fmt.Errorf("setting %s: %w", s.Name, err)
	}
	return s.Default, "default", nil
}

// validateResolved validates a resolved string against the setting's kind
// and range/enum rules.
func (s *Setting) validateResolved(raw string) error {
	if s.validate != nil {
		if err := s.validate(raw); err != nil {
			return err
		}
	}
	switch s.kind {
	case kindInt:
		if _, err := strconv.Atoi(raw); err != nil {
			return fmt.Errorf("%q is not an integer", raw)
		}
	case kindFloat:
		if _, err := strconv.ParseFloat(raw, 64); err != nil {
			return fmt.Errorf("%q is not a number", raw)
		}
	case kindBool:
		if _, err := strconv.ParseBool(raw); err != nil {
			return fmt.Errorf("%q is not a boolean", raw)
		}
	}
	return nil
}

// Names returns the canonical setting names in display order.
func (c *Config) Names() []string {
	names := make([]string, len(Settings))
	for i := range Settings {
		names[i] = Settings[i].Name
	}
	return names
}

// GetString resolves a string setting.
//
// ok is false when the setting is unset in every layer (the returned value
// is "").
func (c *Config) GetString(name string, ov Override) (string, bool, error) {
	v, _, err := c.Resolve(name, ov)
	return v, v != "", err
}

// GetInt resolves an integer setting.
//
// ok is false when the setting is unset in every layer.
func (c *Config) GetInt(name string, ov Override) (int, bool, error) {
	v, _, err := c.Resolve(name, ov)
	if err != nil {
		return 0, false, err
	}
	if v == "" {
		return 0, false, nil
	}
	n, err := strconv.Atoi(v)
	return n, true, err
}

// GetFloat resolves a float setting.
//
// ok is false when the setting is unset in every layer.
func (c *Config) GetFloat(name string, ov Override) (float64, bool, error) {
	v, _, err := c.Resolve(name, ov)
	if err != nil {
		return 0, false, err
	}
	if v == "" {
		return 0, false, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	return f, true, err
}

// GetBool resolves a boolean setting.
//
// ok is false when the setting is unset in every layer.
func (c *Config) GetBool(name string, ov Override) (bool, bool, error) {
	v, _, err := c.Resolve(name, ov)
	if err != nil {
		return false, false, err
	}
	if v == "" {
		return false, false, nil
	}
	b, err := strconv.ParseBool(v)
	return b, true, err
}

// ---------------------------------------------------------------------------
// Effective output and snapshots
// ---------------------------------------------------------------------------

// EffectiveEntry is one resolved setting for display.
type EffectiveEntry struct {
	// Key is the canonical setting name.
	Key string `json:"key"`
	// Value is the resolved value; always redacted for secret-like content.
	Value string `json:"value"`
	// Source names the precedence layer that won ("cli", "env:NAME",
	// "config", "config (env:NAME)", "default", or "unset").
	Source string `json:"source"`
}

// SecretValues returns the in-memory values of every secret setting that
// resolves to a non-empty value, deduplicated, in a stable (table) order.
//
// SECURITY: the returned slice holds live credentials. It exists so a
// persistence layer can redact the exact configured secret values — e.g.
// `workspace.NewStoreWithSanitizer(root, run.NewSanitizer(cfg.SecretValues(overrides)...))`.
// Callers must never persist, log, or print the returned values.
func (c *Config) SecretValues(overrides map[string]Override) []string {
	seen := make(map[string]bool)
	var values []string
	for i := range Settings {
		s := &Settings[i]
		if !s.Secret {
			continue
		}
		v, _, err := c.Resolve(s.Name, overrides[s.Name])
		if err != nil || v == "" || seen[v] {
			continue
		}
		seen[v] = true
		values = append(values, v)
	}
	return values
}

// Effective resolves every known setting with the given per-setting CLI
// overrides and returns display-safe entries in a stable order.
//
// Security: secret settings always render as run.RedactedPlaceholder when a
// value was resolved, and every non-secret value is passed through
// run.RedactSecrets as defence in depth, so this output is safe for debug
// logging, terminals, and manifest snapshots.
func (c *Config) Effective(overrides map[string]Override) []EffectiveEntry {
	entries := make([]EffectiveEntry, 0, len(Settings))
	for i := range Settings {
		s := &Settings[i]
		v, source, err := c.Resolve(s.Name, overrides[s.Name])
		if err != nil {
			entries = append(entries, EffectiveEntry{Key: s.Name, Value: "invalid: " + err.Error(), Source: source})
			continue
		}
		display := ""
		if v != "" {
			if s.Secret {
				display = run.RedactedPlaceholder
			} else {
				display = run.RedactSecrets(v)
			}
		}
		entries = append(entries, EffectiveEntry{Key: s.Name, Value: display, Source: source})
	}
	return entries
}

// Snapshot renders the resolved configuration (with the given per-setting CLI
// overrides) as a run.ConfigSnapshot for run-manifest records.
//
// All secret-like values are redacted by the run package, and the snapshot
// is validated before being returned, so the result is guaranteed to be
// credential-free.
func (c *Config) Snapshot(overrides map[string]Override) (*run.ConfigSnapshot, error) {
	snap := run.ConfigSnapshot{}
	for i := range Settings {
		s := &Settings[i]
		v, _, err := c.Resolve(s.Name, overrides[s.Name])
		if err != nil {
			return nil, fmt.Errorf("setting %s: %w", s.Name, err)
		}
		if err := snap.Set(s.Name, v); err != nil {
			return nil, fmt.Errorf("setting %s: %w", s.Name, err)
		}
	}
	if err := snap.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config snapshot: %w", err)
	}
	return &snap, nil
}

// EffectiveJSON renders the effective configuration as an indented JSON
// document with all secrets redacted. Safe for debug output and CI logs.
func (c *Config) EffectiveJSON(overrides map[string]Override) ([]byte, error) {
	type report struct {
		ConfigFile string           `json:"config_file"`
		Entries    []EffectiveEntry `json:"entries"`
	}
	return json.MarshalIndent(report{ConfigFile: c.FilePath, Entries: c.Effective(overrides)}, "", "  ")
}

// TextReport renders the effective configuration as an indented, sectioned,
// human-readable report with all secrets redacted.
func (c *Config) TextReport(overrides map[string]Override) string {
	var b strings.Builder
	if c.FilePath != "" {
		fmt.Fprintf(&b, "Config file: %s\n", c.FilePath)
	} else {
		b.WriteString("Config file: (none; environment variables and built-in defaults)\n")
	}

	currentSection := ""
	// The key column widens to fit the longest setting name, so a long
	// nested key (search.scrapping_service.base_url) cannot push the value
	// and source columns out of alignment for every other row.
	keyWidth := 22
	for _, e := range c.Effective(overrides) {
		if n := len(e.Key) + 1; n > keyWidth {
			keyWidth = n
		}
	}
	for _, e := range c.Effective(overrides) {
		section := strings.SplitN(e.Key, ".", 2)[0]
		if section != currentSection {
			currentSection = section
			fmt.Fprintf(&b, "\n  %s\n", section)
		}
		display := e.Value
		if display == "" {
			display = "(unset)"
		}
		fmt.Fprintf(&b, "    %-*s %-44s (%s)\n", keyWidth, e.Key, display, e.Source)
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// LLM rotation (issue #246)
// ---------------------------------------------------------------------------

// LLMEndpoint is one resolved endpoint in the LLM rotation.
//
// It is plain data: this package decides where a value came from, and never
// builds a client. The caller maps it onto whatever the LLM layer needs.
type LLMEndpoint struct {
	// Name identifies the endpoint in logs, in the run manifest and in the
	// parked list.
	Name string
	// BaseURL is the OpenAI-compatible endpoint.
	BaseURL string
	// Model is the model this endpoint serves.
	Model string
	// APIKey is the resolved credential, empty when the endpoint needs none.
	APIKey string
	// Timeout bounds a single request to this endpoint.
	Timeout time.Duration
	// Quota429MeansExhausted says a 429 means "the daily quota is spent".
	Quota429MeansExhausted bool
}

// LLMRotation is the resolved llm section: the ordered endpoints and how long
// a failing endpoint is skipped.
type LLMRotation struct {
	// Endpoints is the ordered rotation. Empty when nothing is configured.
	Endpoints []LLMEndpoint
	// Park is how long an endpoint is skipped after repeated failures.
	Park time.Duration
	// ParkAfter is how many consecutive availability failures park an endpoint.
	ParkAfter int
}

// Configured reports whether there is an endpoint to call.
func (r LLMRotation) Configured() bool { return len(r.Endpoints) > 0 }

// LLMRotation resolves the llm section, honouring the same precedence as every
// other setting: CLI flag, then environment, then config file, then default.
//
// # Why this lives here rather than in the LLM layer
//
// The rotation has two shapes that have to resolve identically: a config file
// with an ordered `llm.providers` list, and a config file (or environment) with
// the single `llm.base_url` and `llm.model` that every configuration written
// before the list existed uses. Deciding between them is a configuration
// question, and answering it in four different call sites is how the four
// sites would end up disagreeing about which endpoint a run uses.
func (c *Config) LLMRotation(overrides map[string]Override) (LLMRotation, error) {
	rotation := LLMRotation{}

	// The park settings are scalar and resolve like anything else.
	parkMinutes, _, err := c.GetFloat(SettingLLMParkMinutes, overrides[SettingLLMParkMinutes])
	if err != nil {
		return rotation, fmt.Errorf("%s: %w", SettingLLMParkMinutes, err)
	}
	rotation.Park = time.Duration(parkMinutes * float64(time.Minute))

	parkAfter, _, err := c.GetInt(SettingLLMParkAfter, overrides[SettingLLMParkAfter])
	if err != nil {
		return rotation, fmt.Errorf("%s: %w", SettingLLMParkAfter, err)
	}
	rotation.ParkAfter = parkAfter

	// A config-file list wins over the section-level endpoint. Validate rejects
	// a file that sets both, so reaching here with both means the list.
	if len(c.File.LLM.Providers) > 0 {
		defaultTimeout, _, err := c.GetFloat(SettingLLMTimeout, overrides[SettingLLMTimeout])
		if err != nil {
			return rotation, fmt.Errorf("%s: %w", SettingLLMTimeout, err)
		}
		for _, p := range c.File.LLM.Providers {
			timeout := defaultTimeout
			if p.Timeout != nil {
				timeout = *p.Timeout
			}
			apiKey := ""
			if env, ok := apiKeyEnv(p.APIKey); ok {
				apiKey, _ = c.Env(env)
			}
			rotation.Endpoints = append(rotation.Endpoints, LLMEndpoint{
				Name:                   p.Name,
				BaseURL:                p.BaseURL,
				Model:                  p.Model,
				APIKey:                 apiKey,
				Timeout:                time.Duration(timeout * float64(time.Second)),
				Quota429MeansExhausted: p.Quota429MeansExhausted != nil && *p.Quota429MeansExhausted,
			})
		}
		return rotation, nil
	}

	baseURL, _, err := c.GetString(SettingLLMBaseURL, overrides[SettingLLMBaseURL])
	if err != nil {
		return rotation, fmt.Errorf("%s: %w", SettingLLMBaseURL, err)
	}
	model, _, err := c.GetString(SettingLLMModel, overrides[SettingLLMModel])
	if err != nil {
		return rotation, fmt.Errorf("%s: %w", SettingLLMModel, err)
	}
	apiKey, _, err := c.GetString(SettingLLMAPIKey, overrides[SettingLLMAPIKey])
	if err != nil {
		return rotation, fmt.Errorf("%s: %w", SettingLLMAPIKey, err)
	}
	timeout, _, err := c.GetFloat(SettingLLMTimeout, overrides[SettingLLMTimeout])
	if err != nil {
		return rotation, fmt.Errorf("%s: %w", SettingLLMTimeout, err)
	}

	if baseURL == "" {
		return rotation, nil
	}
	rotation.Endpoints = []LLMEndpoint{{
		Name:    llmProviderNameFor(baseURL),
		BaseURL: baseURL,
		Model:   model,
		APIKey:  apiKey,
		Timeout: time.Duration(timeout * float64(time.Second)),
	}}
	return rotation, nil
}

// llmProviderNameFor names a single endpoint from its base URL, because a
// single-endpoint configuration has no operator-chosen name and an unnamed
// provider cannot be recorded in the run manifest.
func llmProviderNameFor(baseURL string) string {
	rest := baseURL
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	// Drop the userinfo: the derived name is logged after every completion and
	// recorded in the run manifest, and a base URL may carry credentials.
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	if rest == "" {
		return "llm"
	}
	return rest
}
