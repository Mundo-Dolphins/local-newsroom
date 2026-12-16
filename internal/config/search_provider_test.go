package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// providerFile is a v0.10 configuration that selects the scrapping-service
// backend and configures both backends.
const providerFile = `
schema_version: 1
search:
  provider: scrapping-service
  base_url: http://raspberrypi:8080
  api_key:
    env: SEARXNG_API_KEY
  scrapping_service:
    base_url: http://scraper:8000
    timeout: 45
    api_key:
      env: SCRAPPING_SERVICE_API_KEY
    api_header: Authorization
`

// legacyFile is a pre-v0.10 configuration: search.base_url only, no provider.
const legacyFile = `
schema_version: 1
search:
  base_url: http://raspberrypi:8080
  api_key:
    env: SEARXNG_API_KEY
  api_header: X-Api-Key
`

func TestSearchProviderDefaultsToSearxNG(t *testing.T) {
	cfg := New(nil, "test")
	cfg.Env = fakeEnv(nil)

	got, source, err := cfg.Resolve(SettingSearchProvider, Override{})
	require.NoError(t, err)
	assert.Equal(t, search.ProviderSearxNG, got)
	assert.Equal(t, "default", source)
}

func TestSearchProviderPrecedenceChain(t *testing.T) {
	f, err := LoadBytes([]byte(providerFile), "test")
	require.NoError(t, err)

	t.Run("config file", func(t *testing.T) {
		cfg := New(f, "test")
		cfg.Env = fakeEnv(map[string]string{"SCRAPPING_SERVICE_API_KEY": "k"})
		got, source, err := cfg.Resolve(SettingSearchProvider, Override{})
		require.NoError(t, err)
		assert.Equal(t, "scrapping-service", got)
		assert.Equal(t, "config", source)
	})

	t.Run("env beats config", func(t *testing.T) {
		cfg := New(f, "test")
		cfg.Env = fakeEnv(map[string]string{"SEARCH_PROVIDER": search.ProviderSearxNG})
		got, source, err := cfg.Resolve(SettingSearchProvider, Override{})
		require.NoError(t, err)
		assert.Equal(t, search.ProviderSearxNG, got)
		assert.Equal(t, "env:SEARCH_PROVIDER", source)
	})

	t.Run("cli beats env", func(t *testing.T) {
		cfg := New(f, "test")
		cfg.Env = fakeEnv(map[string]string{"SEARCH_PROVIDER": search.ProviderSearxNG})
		got, source, err := cfg.Resolve(SettingSearchProvider, FromFlag("scrapping-service", true))
		require.NoError(t, err)
		assert.Equal(t, "scrapping-service", got)
		assert.Equal(t, "cli", source)
	})

	t.Run("unknown provider is rejected", func(t *testing.T) {
		cfg := New(f, "test")
		cfg.Env = fakeEnv(nil)
		_, _, err := cfg.Resolve(SettingSearchProvider, FromFlag("elastic", true))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must be one of")
	})
}

// TestLegacySearchConfigUnchanged pins the v0.10 backward-compatibility
// promise: a configuration that only sets search.base_url resolves exactly
// the values it resolved before provider selection existed.
func TestLegacySearchConfigUnchanged(t *testing.T) {
	f, err := LoadBytes([]byte(legacyFile), "test")
	require.NoError(t, err)
	cfg := New(f, "test")
	cfg.Env = fakeEnv(map[string]string{"SEARXNG_API_KEY": "legacy-secret"})

	want := map[string]struct{ value, source string }{
		SettingSearchProvider:     {search.ProviderSearxNG, "default"},
		SettingSearchBaseURL:      {"http://raspberrypi:8080", "config"},
		SettingSearchAPIHeader:    {"X-Api-Key", "config"},
		SettingSearchScrappingURL: {"", "unset"},
	}
	for key, expected := range want {
		got, source, err := cfg.Resolve(key, Override{})
		require.NoError(t, err, key)
		assert.Equal(t, expected.value, got, key)
		assert.Equal(t, expected.source, source, key)
	}

	// The searxng secret still resolves from its environment reference and
	// is still redacted everywhere it can surface.
	got, source, err := cfg.Resolve(SettingSearchAPIKey, Override{})
	require.NoError(t, err)
	assert.Equal(t, "legacy-secret", got)
	assert.Equal(t, "env:SEARXNG_API_KEY", source)

	assert.NotContains(t, cfg.TextReport(nil), "legacy-secret")
}

func TestScrappingServiceSectionResolution(t *testing.T) {
	f, err := LoadBytes([]byte(providerFile), "test")
	require.NoError(t, err)
	cfg := New(f, "test")
	cfg.Env = fakeEnv(map[string]string{"SCRAPPING_SERVICE_API_KEY": "svc-secret"})

	tests := []struct {
		name   string
		key    string
		want   string
		source string
	}{
		{"base_url", SettingSearchScrappingURL, "http://scraper:8000", "config"},
		{"timeout", SettingSearchScrappingTimeout, "45", "config"},
		{"api_header", SettingSearchScrappingAPIHeader, "Authorization", "config"},
		{"api_key", SettingSearchScrappingAPIKey, "svc-secret", "env:SCRAPPING_SERVICE_API_KEY"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, source, err := cfg.Resolve(tt.key, Override{})
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.source, source)
		})
	}

	// The scrapping-service credential is a secret like every other one:
	// redacted in the report, the effective table and the snapshot.
	assert.NotContains(t, cfg.TextReport(nil), "svc-secret")
	for _, e := range cfg.Effective(nil) {
		if e.Key == SettingSearchScrappingAPIKey {
			assert.Equal(t, run.RedactedPlaceholder, e.Value)
		}
	}
	snap, err := cfg.Snapshot(nil)
	require.NoError(t, err)
	for _, v := range snap.Values {
		assert.NotContains(t, v, "svc-secret")
	}
}

func TestScrappingServiceEnvOverrides(t *testing.T) {
	cfg := New(nil, "test")
	cfg.Env = fakeEnv(map[string]string{
		"SCRAPPING_SERVICE_BASE_URL":   "http://env-svc:9000",
		"SCRAPPING_SERVICE_TIMEOUT":    "12",
		"SCRAPPING_SERVICE_API_HEADER": "X-Key",
	})

	tests := []struct {
		key  string
		want string
	}{
		{SettingSearchScrappingURL, "http://env-svc:9000"},
		{SettingSearchScrappingTimeout, "12"},
		{SettingSearchScrappingAPIHeader, "X-Key"},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			got, source, err := cfg.Resolve(tt.key, Override{})
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, "env:"+envNameOf(t, tt.key), source)
		})
	}
}

func TestScrappingServiceDefaults(t *testing.T) {
	cfg := New(nil, "test")
	cfg.Env = fakeEnv(nil)

	got, source, err := cfg.Resolve(SettingSearchScrappingTimeout, Override{})
	require.NoError(t, err)
	assert.Equal(t, "30", got)
	assert.Equal(t, "default", source)

	got, source, err = cfg.Resolve(SettingSearchScrappingAPIHeader, Override{})
	require.NoError(t, err)
	assert.Equal(t, "Authorization", got)
	assert.Equal(t, "default", source)
}

func TestScrappingServiceBaseURLValidated(t *testing.T) {
	cfg := New(nil, "test")
	cfg.Env = fakeEnv(nil)

	_, _, err := cfg.Resolve(SettingSearchScrappingURL, FromFlag("not-a-url", true))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "absolute http(s) URL")
}

// TestNewSettingsAppearInReports guards the "config show / config validate
// cover the new keys" requirement: every new key must be part of the setting
// table, not just resolvable.
func TestNewSettingsAppearInReports(t *testing.T) {
	cfg := New(nil, "test")
	cfg.Env = fakeEnv(nil)

	names := make(map[string]bool, len(cfg.Names()))
	for _, n := range cfg.Names() {
		names[n] = true
	}
	for _, key := range []string{
		SettingSearchProvider,
		SettingSearchScrappingURL,
		SettingSearchScrappingTimeout,
		SettingSearchScrappingAPIKey,
		SettingSearchScrappingAPIHeader,
	} {
		assert.True(t, names[key], "%s must be a known setting", key)
	}

	report := cfg.TextReport(nil)
	for _, key := range []string{
		SettingSearchProvider,
		SettingSearchScrappingURL,
		SettingSearchScrappingTimeout,
		SettingSearchScrappingAPIKey,
		SettingSearchScrappingAPIHeader,
	} {
		assert.Contains(t, report, key)
	}
}

// TestExampleConfigLoads parses the shipped example so the documented
// scrapping_service block cannot drift into invalid YAML.
func TestExampleConfigLoads(t *testing.T) {
	path := filepath.Join("..", "..", "examples", "newsroom.example.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("example config not available: %v", err)
	}
	f, err := LoadBytes(data, path)
	require.NoError(t, err)

	cfg := New(f, path)
	cfg.Env = fakeEnv(nil)

	got, _, err := cfg.Resolve(SettingSearchProvider, Override{})
	require.NoError(t, err)
	assert.Equal(t, "searxng", got)

	got, source, err := cfg.Resolve(SettingSearchScrappingURL, Override{})
	require.NoError(t, err)
	assert.NotEmpty(t, got)
	assert.Equal(t, "config", source)
}

// envNameOf returns the environment variable the named setting reads.
func envNameOf(t *testing.T, key string) string {
	t.Helper()
	i, ok := settingIndex[key]
	require.True(t, ok, "unknown setting %q", key)
	return Settings[i].EnvVar
}

// ---------------------------------------------------------------------------
// Ordered fallback chain (issue #186)
// ---------------------------------------------------------------------------

// chainFile configures both backends and an ordered chain.
const chainFile = `
schema_version: 1
search:
  providers:
    - scrapping-service
    - searxng
  base_url: http://raspberrypi:8080
  fallback_threshold: 3
  fallback_cool_down: 45
  scrapping_service:
    base_url: http://scraper:8000
`

func TestSearchProvidersResolvesTheConfiguredOrder(t *testing.T) {
	// The order is the operator's intent and must survive resolution intact:
	// the first entry is the preferred backend.
	f, err := LoadBytes([]byte(chainFile), "test")
	require.NoError(t, err)

	cfg := New(f, "test")
	cfg.Env = fakeEnv(nil)

	got, source, err := cfg.Resolve(SettingSearchProviders, Override{})
	require.NoError(t, err)
	assert.Equal(t, "scrapping-service,searxng", got, "the chain must keep the configured order")
	assert.Equal(t, "config", source)

	names := SplitProviders(got)
	assert.Equal(t, []string{search.ProviderScrappingService, search.ProviderSearxNG}, names)
}

func TestSearchProvidersDefaultsToEmpty(t *testing.T) {
	// No chain configured means the chain is search.provider alone, which is
	// the pre-v0.10 behaviour. An invented default would silently add a
	// fallback nobody asked for.
	cfg := New(nil, "test")
	cfg.Env = fakeEnv(nil)

	got, source, err := cfg.Resolve(SettingSearchProviders, Override{})
	require.NoError(t, err)
	assert.Equal(t, "", got)
	assert.Equal(t, "unset", source)
	assert.Nil(t, SplitProviders(got))
}

func TestSearchProvidersEnvironmentVariable(t *testing.T) {
	cfg := New(nil, "test")
	cfg.Env = fakeEnv(map[string]string{
		"SEARCH_PROVIDERS": search.ProviderSearxNG + "," + search.ProviderScrappingService,
	})

	got, source, err := cfg.Resolve(SettingSearchProviders, Override{})
	require.NoError(t, err)
	assert.Equal(t, search.ProviderSearxNG+","+search.ProviderScrappingService, got)
	assert.Equal(t, "env:SEARCH_PROVIDERS", source)
}

func TestSearchProvidersYAMLListAndStringSpellTheSameThing(t *testing.T) {
	// A YAML list and a comma-separated string have to be interchangeable,
	// otherwise `config show` and the run record would disagree with the file.
	list, err := LoadBytes([]byte("schema_version: 1\nsearch:\n  providers:\n    - searxng\n    - scrapping-service\n"), "test")
	require.NoError(t, err)
	csv, err := LoadBytes([]byte("schema_version: 1\nsearch:\n  providers: searxng,scrapping-service\n"), "test")
	require.NoError(t, err)

	a, _, err := New(list, "test").Resolve(SettingSearchProviders, Override{})
	require.NoError(t, err)
	b, _, err := New(csv, "test").Resolve(SettingSearchProviders, Override{})
	require.NoError(t, err)

	assert.Equal(t, b, a, "a YAML list and a CSV string must resolve identically")
	assert.Equal(t, search.ProviderSearxNG+","+search.ProviderScrappingService, a)
}

func TestSearchProvidersValidation(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{"unknown backend", "searxng,no-such-provider", "not a search provider"},
		{"repeated backend", "searxng,searxng", "repeats"},
		{"empty entry", "searxng,,scrapping-service", "empty provider name"},
		{"trailing separator", "searxng,", "empty provider name"},
		{"valid chain", "scrapping-service,searxng", ""},
		{"single backend", search.ProviderSearxNG, ""},
		{"unset", "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := New(nil, "test")
			cfg.Env = fakeEnv(map[string]string{"SEARCH_PROVIDERS": tc.raw})
			_, _, err := cfg.Resolve(SettingSearchProviders, Override{})
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, strings.ToLower(err.Error()), strings.ToLower(tc.wantErr))
		})
	}
}

func TestSearchProvidersRejectsAnUnknownNameInTheFile(t *testing.T) {
	// The same validation applies whichever layer the value came from: an
	// unknown name in the config file must not build a chain the factory
	// would refuse at run time. Failing at load is earlier and cheaper than
	// failing when the run starts.
	_, err := LoadBytes([]byte("schema_version: 1\nsearch:\n  providers:\n    - searxng\n    - bogus\n"), "test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bogus")
	assert.Contains(t, err.Error(), SettingSearchProviders)
}

func TestSearchProvidersRejectsADuplicateInTheFile(t *testing.T) {
	_, err := LoadBytes([]byte("schema_version: 1\nsearch:\n  providers:\n    - searxng\n    - searxng\n"), "test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "repeats")
}

func TestSearchProvidersScalarInFileKeepsItsOrder(t *testing.T) {
	// The scalar spelling is accepted because the env var and the flag only
	// have that one, and an operator switching between them should not have
	// to re-spell the value.
	f, err := LoadBytes([]byte("schema_version: 1\nsearch:\n  providers: scrapping-service,searxng\n"), "test")
	require.NoError(t, err)

	got, source, err := New(f, "test").Resolve(SettingSearchProviders, Override{})
	require.NoError(t, err)
	assert.Equal(t, "scrapping-service,searxng", got)
	assert.Equal(t, "config", source)
}

func TestSearchProvidersNullInTheFileMeansUnset(t *testing.T) {
	f, err := LoadBytes([]byte("schema_version: 1\nsearch:\n  providers:\n"), "test")
	require.NoError(t, err)

	got, source, err := New(f, "test").Resolve(SettingSearchProviders, Override{})
	require.NoError(t, err)
	assert.Equal(t, "", got)
	assert.Equal(t, "unset", source)
}

func TestSearchProvidersTrimsWhitespaceInTheFile(t *testing.T) {
	f, err := LoadBytes([]byte("schema_version: 1\nsearch:\n  providers:\n    -  searxng \n    - scrapping-service\n"), "test")
	require.NoError(t, err)

	got, _, err := New(f, "test").Resolve(SettingSearchProviders, Override{})
	require.NoError(t, err)
	assert.Equal(t, search.ProviderSearxNG+","+search.ProviderScrappingService, got)
}

func TestSplitProvidersTrimsAndDropsBlanks(t *testing.T) {
	// The value has already been validated, but splitting must not hand the
	// factory a blank link because of a stray space.
	assert.Nil(t, SplitProviders("  "))
	assert.Nil(t, SplitProviders(""))
	assert.Equal(t, []string{"a", "b"}, SplitProviders(" a , b "))
	assert.Equal(t, []string{"a"}, SplitProviders("a"))
}

func TestSearchFallbackSettingsHaveSaneDefaults(t *testing.T) {
	// The breaker must be on by default. A chain with no breaker re-times-out
	// on a down backend for every query in a run.
	cfg := New(nil, "test")
	cfg.Env = fakeEnv(nil)

	try, source, err := cfg.Resolve(SettingSearchFallbackTry, Override{})
	require.NoError(t, err)
	assert.Equal(t, "2", try)
	assert.Equal(t, "default", source)

	coolDown, source, err := cfg.Resolve(SettingSearchFallbackCoolDown, Override{})
	require.NoError(t, err)
	assert.Equal(t, "30", coolDown)
	assert.Equal(t, "default", source)
}

func TestSearchFallbackSettingsValidation(t *testing.T) {
	tests := []struct {
		name    string
		setting string
		env     string
		wantErr bool
	}{
		{"threshold zero", SettingSearchFallbackTry, "0", true},
		{"threshold above the ceiling", SettingSearchFallbackTry, "21", true},
		{"threshold one", SettingSearchFallbackTry, "1", false},
		{"threshold not a number", SettingSearchFallbackTry, "abc", true},
		{"cool-down negative", SettingSearchFallbackCoolDown, "-1", true},
		{"cool-down positive", SettingSearchFallbackCoolDown, "45", false},
		{"cool-down not a number", SettingSearchFallbackCoolDown, "soon", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := New(nil, "test")
			cfg.Env = fakeEnv(map[string]string{envFor(t, tc.setting): tc.env})
			_, _, err := cfg.Resolve(tc.setting, Override{})
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

// envFor returns the environment variable that feeds a setting, so the test
// does not hard-code a name the registry might change.
func envFor(t *testing.T, setting string) string {
	t.Helper()
	for i := range Settings {
		if Settings[i].Name == setting {
			require.NotEmpty(t, Settings[i].EnvVar)
			return Settings[i].EnvVar
		}
	}
	t.Fatalf("setting %q is not registered", setting)
	return ""
}

func TestSearchChainIsVisibleInConfigShow(t *testing.T) {
	// "the configured order and attempted-provider list are visible in
	// `newsroom config show`": the order has to be reported by the same
	// surface that reports the rest of the search settings.
	f, err := LoadBytes([]byte(chainFile), "test")
	require.NoError(t, err)

	cfg := New(f, "test")
	cfg.Env = fakeEnv(nil)

	got, source, err := cfg.Resolve(SettingSearchProviders, Override{})
	require.NoError(t, err)
	assert.Equal(t, "scrapping-service,searxng", got)
	assert.Equal(t, "config", source)

	// Every entry of the chain is a known provider, so a diagnostics command
	// can render the order without re-validating it.
	for _, name := range SplitProviders(got) {
		assert.Contains(t, search.ProviderNames(), name)
	}
}

func TestSearchChainRecordsInRunSnapshot(t *testing.T) {
	// The run record has to carry the configured order (issue #186) and the
	// answering provider (issue #187 records the latter from the response).
	// The manifest key grammar is what constrains how the value is stored.
	snapshot := run.ConfigSnapshot{}
	require.NoError(t, snapshot.Set(SettingSearchProviders, "scrapping-service,searxng"))
	require.NoError(t, snapshot.Set(SettingSearchFallbackTry, "3"))

	order, ok := snapshot.Get(SettingSearchProviders)
	require.True(t, ok)
	assert.Equal(t, []string{search.ProviderScrappingService, search.ProviderSearxNG}, SplitProviders(order))

	try, ok := snapshot.Get(SettingSearchFallbackTry)
	require.True(t, ok)
	assert.Equal(t, "3", try)
}

// ---------------------------------------------------------------------------
// Paid backends (issue #191)
// ---------------------------------------------------------------------------

// paidFile selects Brave and configures both paid backends.
const paidFile = `
schema_version: 1
search:
  provider: brave
  brave:
    api_key:
      env: BRAVE_SEARCH_API_KEY
    country: GB
    safe_search: strict
    results_per_page: 15
    max_pages: 2
  mojeek:
    api_key:
      env: MOJEEK_API_KEY
    language: es
    restrict_language: false
    safe_search: true
    results_per_page: 40
    max_pages: 3
`

func TestBraveSectionResolution(t *testing.T) {
	f, err := LoadBytes([]byte(paidFile), "test")
	require.NoError(t, err)
	cfg := New(f, "test")
	cfg.Env = fakeEnv(map[string]string{
		"BRAVE_SEARCH_API_KEY": "bsk_live_secret",
	})

	tests := []struct {
		name   string
		key    string
		want   string
		source string
	}{
		{"country", SettingSearchBraveCountry, "GB", "config"},
		{"safe_search", SettingSearchBraveSafe, "strict", "config"},
		{"results_per_page", SettingSearchBraveResults, "15", "config"},
		{"max_pages", SettingSearchBraveMaxPages, "2", "config"},
		{"api_key", SettingSearchBraveAPIKey, "bsk_live_secret", "env:BRAVE_SEARCH_API_KEY"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, source, err := cfg.Resolve(tt.key, Override{})
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.source, source)
		})
	}

	// The subscription token is a secret like every other credential: it must
	// not reach a report, an effective table or a run snapshot.
	assert.NotContains(t, cfg.TextReport(nil), "bsk_live_secret")
	for _, e := range cfg.Effective(nil) {
		if e.Key == SettingSearchBraveAPIKey {
			assert.Equal(t, run.RedactedPlaceholder, e.Value)
		}
	}
	snap, err := cfg.Snapshot(nil)
	require.NoError(t, err)
	for _, v := range snap.Values {
		assert.NotContains(t, v, "bsk_live_secret")
	}
}

func TestMojeekSectionResolution(t *testing.T) {
	f, err := LoadBytes([]byte(paidFile), "test")
	require.NoError(t, err)
	cfg := New(f, "test")
	cfg.Env = fakeEnv(map[string]string{"MOJEEK_API_KEY": "mj_secret"})

	tests := []struct {
		name string
		key  string
		want string
	}{
		{"language", SettingSearchMojeekLanguage, "es"},
		{"restrict_language", SettingSearchMojeekRestrictLanguage, "false"},
		{"safe_search", SettingSearchMojeekSafe, "true"},
		{"results_per_page", SettingSearchMojeekResults, "40"},
		{"max_pages", SettingSearchMojeekMaxPages, "3"},
		{"api_key", SettingSearchMojeekAPIKey, "mj_secret"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := cfg.Resolve(tt.key, Override{})
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	assert.NotContains(t, cfg.TextReport(nil), "mj_secret")
	for _, e := range cfg.Effective(nil) {
		if e.Key == SettingSearchMojeekAPIKey {
			assert.Equal(t, run.RedactedPlaceholder, e.Value)
		}
	}
}

func TestPaidProviderEnvOverrides(t *testing.T) {
	cfg := New(nil, "test")
	cfg.Env = fakeEnv(map[string]string{
		"BRAVE_SEARCH_API_KEY":          "bsk_live_env",
		"BRAVE_SEARCH_BASE_URL":         "https://brave.example.test",
		"BRAVE_SEARCH_COUNTRY":          "FR",
		"BRAVE_SEARCH_SAFE_SEARCH":      "off",
		"BRAVE_SEARCH_RESULTS_PER_PAGE": "10",
		"BRAVE_SEARCH_MAX_PAGES":        "4",
		"BRAVE_SEARCH_TIMEOUT":          "12",
		"MOJEEK_API_KEY":                "mj_env",
		"MOJEEK_BASE_URL":               "https://mojeek.example.test",
		"MOJEEK_SEARCH_LANGUAGE":        "de",
		"MOJEEK_RESTRICT_LANGUAGE":      "false",
		"MOJEEK_SAFE_SEARCH":            "true",
		"MOJEEK_RESULTS_PER_PAGE":       "20",
		"MOJEEK_MAX_PAGES":              "1",
		"MOJEEK_TIMEOUT":                "9",
	})

	tests := []struct {
		key  string
		want string
	}{
		{SettingSearchBraveAPIKey, "bsk_live_env"},
		{SettingSearchBraveURL, "https://brave.example.test"},
		{SettingSearchBraveCountry, "FR"},
		{SettingSearchBraveSafe, "off"},
		{SettingSearchBraveResults, "10"},
		{SettingSearchBraveMaxPages, "4"},
		{SettingSearchBraveTimeout, "12"},
		{SettingSearchMojeekAPIKey, "mj_env"},
		{SettingSearchMojeekURL, "https://mojeek.example.test"},
		{SettingSearchMojeekLanguage, "de"},
		{SettingSearchMojeekRestrictLanguage, "false"},
		{SettingSearchMojeekSafe, "true"},
		{SettingSearchMojeekResults, "20"},
		{SettingSearchMojeekMaxPages, "1"},
		{SettingSearchMojeekTimeout, "9"},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			got, source, err := cfg.Resolve(tt.key, Override{})
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, "env:"+envNameOf(t, tt.key), source)
		})
	}
}

func TestPaidProviderDefaults(t *testing.T) {
	cfg := New(nil, "test")
	cfg.Env = fakeEnv(nil)

	// Both backends have a published host, so no base URL default is needed;
	// what does need a default is the timeout and the paging bounds, because
	// an unset page count would otherwise mean "fetch everything".
	defaults := map[string]string{
		SettingSearchBraveTimeout:   "30",
		SettingSearchBraveResults:   "20",
		SettingSearchBraveMaxPages:  "5",
		SettingSearchMojeekTimeout:  "30",
		SettingSearchMojeekResults:  "10",
		SettingSearchMojeekMaxPages: "5",
		// Mojeek's language is restricted rather than boosted unless the
		// operator says otherwise, so the default is on.
		SettingSearchMojeekRestrictLanguage: "true",
	}
	for key, want := range defaults {
		t.Run(key, func(t *testing.T) {
			got, source, err := cfg.Resolve(key, Override{})
			require.NoError(t, err)
			assert.Equal(t, want, got)
			assert.Equal(t, "default", source)
		})
	}

	// Neither paid backend is configured until an operator supplies a
	// credential: a hosted backend has a host whether or not it has an account.
	// The credential has no default at all, which is why it resolves to "unset"
	// rather than to an empty default.
	for _, key := range []string{SettingSearchBraveAPIKey, SettingSearchMojeekAPIKey} {
		got, source, err := cfg.Resolve(key, Override{})
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.Equal(t, "unset", source)
	}
}

func TestPaidProviderBoundsAreValidated(t *testing.T) {
	cfg := New(nil, "test")
	cfg.Env = fakeEnv(nil)

	// Brave rejects count above 20 and Mojeek's lowest plan serves 10; a value
	// outside the accepted range would fail every request rather than return
	// fewer results, so the configuration layer refuses it first.
	_, _, err := cfg.Resolve(SettingSearchBraveResults, FromFlag("500", true))
	require.Error(t, err)

	_, _, err = cfg.Resolve(SettingSearchMojeekResults, FromFlag("0", true))
	require.Error(t, err)

	_, _, err = cfg.Resolve(SettingSearchBraveSafe, FromFlag("maximum", true))
	require.Error(t, err)

	_, _, err = cfg.Resolve(SettingSearchBraveMaxPages, FromFlag("-1", true))
	require.Error(t, err)

	// Brave serves page indices 0-9 and no further, so an 11th page would be
	// refused rather than served. Refusing it here means the operator learns
	// that at `config validate` rather than part-way through a search that has
	// already spent money on its earlier pages.
	_, _, err = cfg.Resolve(SettingSearchBraveMaxPages, FromFlag("11", true))
	require.Error(t, err)

	_, _, err = cfg.Resolve(SettingSearchBraveMaxPages, FromFlag("10", true))
	require.NoError(t, err)
}

func TestPaidProviderSettingsAppearInReports(t *testing.T) {
	cfg := New(nil, "test")
	cfg.Env = fakeEnv(nil)

	names := make(map[string]bool, len(cfg.Names()))
	for _, n := range cfg.Names() {
		names[n] = true
	}
	report := cfg.TextReport(nil)

	for _, key := range []string{
		SettingSearchBraveAPIKey,
		SettingSearchBraveURL,
		SettingSearchBraveTimeout,
		SettingSearchBraveCountry,
		SettingSearchBraveSafe,
		SettingSearchBraveResults,
		SettingSearchBraveMaxPages,
		SettingSearchMojeekAPIKey,
		SettingSearchMojeekURL,
		SettingSearchMojeekTimeout,
		SettingSearchMojeekLanguage,
		SettingSearchMojeekRestrictLanguage,
		SettingSearchMojeekSafe,
		SettingSearchMojeekResults,
		SettingSearchMojeekMaxPages,
	} {
		assert.True(t, names[key], "%s must be a known setting", key)
		assert.Contains(t, report, key)
	}
}

func TestPaidProvidersAreSelectable(t *testing.T) {
	// #191 adds two names to the configuration vocabulary; a name the table
	// does not know would be rejected at validation time.
	f, err := LoadBytes([]byte(`
schema_version: 1
search:
  provider: mojeek
  providers: [searxng, mojeek]
`), "test")
	require.NoError(t, err)

	cfg := New(f, "test")
	cfg.Env = fakeEnv(nil)
	got, _, err := cfg.Resolve(SettingSearchProvider, Override{})
	require.NoError(t, err)
	assert.Equal(t, search.ProviderMojeek, got)

	chain, _, err := cfg.Resolve(SettingSearchProviders, Override{})
	require.NoError(t, err)
	assert.Equal(t, "searxng,mojeek", chain)
}
