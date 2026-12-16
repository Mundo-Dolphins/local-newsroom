package config

import (
	"os"
	"path/filepath"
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
