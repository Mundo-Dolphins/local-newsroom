package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/fallback"
)

// ---------------------------------------------------------------------------
// Issue #184: provider-aware search configuration.
// ---------------------------------------------------------------------------

// newSearchApp builds an App over an in-memory configuration with the given
// overrides and an environment that never supplies anything, so the test only
// observes what the configuration itself says.
func newSearchApp(t *testing.T, fileBody string, overrides map[string]config.Override) *App {
	t.Helper()

	var cfg *config.Config
	if fileBody == "" {
		cfg = config.New(nil, "")
	} else {
		f, err := config.LoadBytes([]byte(fileBody), "test")
		if err != nil {
			t.Fatalf("LoadBytes: %v", err)
		}
		cfg = config.New(f, "test")
	}
	cfg.Env = func(string) (string, bool) { return "", false }

	a, err := New(Options{
		Config:        cfg,
		WorkspaceRoot: filepath.Join(t.TempDir(), "runs"),
		Overrides:     overrides,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return a
}

// TestInfoSearchConfiguredIsProviderAware is the acceptance test for #184's
// "search configured is derived from the selected provider's configuration":
// the TUI, the run wizard and the web UI all read this one field.
func TestInfoSearchConfiguredIsProviderAware(t *testing.T) {
	tests := []struct {
		name           string
		file           string
		overrides      map[string]config.Override
		wantProvider   string
		wantBaseURL    string
		wantConfigured bool
	}{
		{
			name: "legacy base_url only still means searxng is configured",
			file: "search:\n  base_url: http://searx.example:8080\n",
			// A pre-v0.10 configuration must behave exactly as before.
			wantProvider:   search.ProviderSearxNG,
			wantBaseURL:    "http://searx.example:8080",
			wantConfigured: true,
		},
		{
			name:           "nothing configured",
			file:           "",
			wantProvider:   search.ProviderSearxNG,
			wantBaseURL:    "",
			wantConfigured: false,
		},
		{
			name: "scrapping-service selected with its base_url",
			file: "search:\n  provider: scrapping-service\n  scrapping_service:\n    base_url: http://scraper.example:8000\n",
			// The searxng base_url is irrelevant once another backend is picked.
			wantProvider:   search.ProviderScrappingService,
			wantBaseURL:    "http://scraper.example:8000",
			wantConfigured: true,
		},
		{
			name:           "scrapping-service selected without its base_url is not configured",
			file:           "search:\n  provider: scrapping-service\n  base_url: http://searx.example:8080\n",
			wantProvider:   search.ProviderScrappingService,
			wantBaseURL:    "",
			wantConfigured: false,
		},
		{
			name:           "searxng selected without a base_url is not configured",
			file:           "search:\n  provider: searxng\n",
			wantProvider:   search.ProviderSearxNG,
			wantBaseURL:    "",
			wantConfigured: false,
		},
		{
			name:         "flag overrides the selection",
			file:         "search:\n  base_url: http://searx.example:8080\n",
			overrides:    map[string]config.Override{config.SettingSearchProvider: {Value: search.ProviderScrappingService, Changed: true}},
			wantProvider: search.ProviderScrappingService,
			wantBaseURL:  "",
			// --search-base-url keeps applying to the selected provider, so
			// selecting scrapping-service through a flag does not hand over
			// the SearXNG URL.
			wantConfigured: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info, err := newSearchApp(t, tt.file, tt.overrides).Info()
			if err != nil {
				t.Fatalf("Info: %v", err)
			}
			if info.SearchProvider != tt.wantProvider {
				t.Errorf("SearchProvider = %q, want %q", info.SearchProvider, tt.wantProvider)
			}
			if info.SearchBaseURL != tt.wantBaseURL {
				t.Errorf("SearchBaseURL = %q, want %q", info.SearchBaseURL, tt.wantBaseURL)
			}
			if info.SearchConfigured != tt.wantConfigured {
				t.Errorf("SearchConfigured = %v, want %v", info.SearchConfigured, tt.wantConfigured)
			}
		})
	}
}

// TestSearchSettingsMapResolvedConfig pins the translation from resolved
// settings to the factory input, including the scrapping-service timeout unit
// (the setting is seconds, the factory takes a time.Duration).
func TestSearchSettingsMapResolvedConfig(t *testing.T) {
	r := &runResolved{
		searchProvider:         search.ProviderScrappingService,
		searchBaseURL:          "http://searx.example:8080",
		searchScrappingURL:     "http://scraper.example:8000",
		searchScrappingTimeout: 45,
		searchScrappingHeader:  "Authorization",
	}
	settings := r.searchSettings()

	if settings.EffectiveProvider() != search.ProviderScrappingService {
		t.Errorf("provider = %q", settings.EffectiveProvider())
	}
	if settings.BaseURL() != "http://scraper.example:8000" {
		t.Errorf("base URL = %q, want the scrapping-service endpoint", settings.BaseURL())
	}
	if settings.ScrappingService.HTTPTimeout.Seconds() != 45 {
		t.Errorf("timeout = %v, want 45s", settings.ScrappingService.HTTPTimeout)
	}
	if !settings.Configured() {
		t.Error("Configured = false, want true")
	}
}

// ---------------------------------------------------------------------------
// Issue #185: the scrapping-service adapter is reachable from configuration.
// ---------------------------------------------------------------------------

// TestScrappingServiceConfigBuildsAWorkingProvider walks the whole chain a
// real run takes: a configuration file selects the provider, the resolved
// settings feed the factory, and the factory hands back a provider that can
// actually talk to the service. Selecting a provider that cannot be built is
// the failure mode this rules out.
func TestScrappingServiceConfigBuildsAWorkingProvider(t *testing.T) {
	var gotPath, gotQuery, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		switch r.URL.Path {
		case "/v1/search/capabilities":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"verticals":["web","news"],"time_ranges":["day","week","month","year"]}`)
			return
		case "/v1/search":
			body, _ := io.ReadAll(r.Body)
			var req map[string]any
			_ = json.Unmarshal(body, &req)
			query, _ := req["query"].(string)
			gotQuery = query
			gotAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"query":"`+query+`","results":[{"title":"Dolphins","url":"https://example.com/d","rank":1,"vertical":"news","provider":"searxng"}],"pagination":{"page":1,"has_more":false},"metadata":{"provider":"searxng"}}`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	file := "search:\n  provider: scrapping-service\n  scrapping_service:\n    base_url: " + srv.URL + "\n"
	app := newSearchApp(t, file, nil)

	resolved, err := resolveRunConfigOverrides(app.Config(), nil)
	if err != nil {
		t.Fatalf("resolveRunConfigOverrides: %v", err)
	}

	settings := resolved.searchSettings()
	if !settings.Configured() {
		t.Fatal("Configured = false, want the configured scrapping-service endpoint")
	}
	provider, err := factory.Build(settings)
	if err != nil {
		t.Fatalf("factory.Build: %v", err)
	}

	resp, err := provider.Search(context.Background(), search.Request{
		Query:     "Dolphins roster",
		TimeRange: "last_week",
		Limit:     5,
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	if gotPath != "/v1/search" {
		t.Errorf("path = %q, want /v1/search", gotPath)
	}
	if gotQuery != "Dolphins roster" {
		t.Errorf("query = %q", gotQuery)
	}
	if len(resp.Results) != 1 {
		t.Fatalf("results = %d, want 1", len(resp.Results))
	}
	if resp.Results[0].URL != "https://example.com/d" {
		t.Errorf("url = %q", resp.Results[0].URL)
	}
	// No credential is configured, so nothing may be sent.
	if gotAuth != "" {
		t.Errorf("Authorization = %q, want empty without a configured key", gotAuth)
	}
}

// TestScrappingServiceNotConfiguredIsAConfigError pins the operator-facing
// message: selecting the provider without its base URL must fail as a
// configuration problem that names the right keys, not as a crash.
func TestScrappingServiceNotConfiguredIsAConfigError(t *testing.T) {
	app := newSearchApp(t, "search:\n  provider: scrapping-service\n", nil)

	resolved, err := resolveRunConfigOverrides(app.Config(), nil)
	if err != nil {
		t.Fatalf("resolveRunConfigOverrides: %v", err)
	}

	settings := resolved.searchSettings()
	if settings.Configured() {
		t.Fatal("Configured = true, want false without a base URL")
	}
	_, err = factory.Build(settings)
	if err == nil {
		t.Fatal("Build succeeded, want a configuration error")
	}
	if !factory.IsConfigError(err) {
		t.Errorf("err = %v, want a configuration error", err)
	}
	hint := searchConfigHint(settings)
	if !strings.Contains(hint, "scrapping_service.base_url") {
		t.Errorf("hint = %q, want it to name the scrapping-service keys", hint)
	}
}

// ---------------------------------------------------------------------------
// Issue #186: the ordered fallback chain reaches the factory.
// ---------------------------------------------------------------------------

const chainConfigFile = `
schema_version: 1
search:
  providers:
    - scrapping-service
    - searxng
  base_url: http://searx.example:8080
  fallback_threshold: 4
  fallback_cool_down: 12
  scrapping_service:
    base_url: http://scraper.example:8000
`

// TestSearchSettingsMapsTheResolvedChain pins the translation from resolved
// settings to the factory input: the order, and the breaker settings whose
// units change on the way (the config is in seconds, the factory takes a
// time.Duration).
func TestSearchSettingsMapsTheResolvedChain(t *testing.T) {
	r := &runResolved{
		searchProviderChain:    search.ProviderScrappingService + "," + search.ProviderSearxNG,
		searchFallbackTry:      4,
		searchFallbackCoolDown: 12,
		searchBaseURL:          "http://searx.example:8080",
		searchScrappingURL:     "http://scraper.example:8000",
	}
	settings := r.searchSettings()

	got := settings.EffectiveProviders()
	want := []string{search.ProviderScrappingService, search.ProviderSearxNG}
	if len(got) != len(want) {
		t.Fatalf("chain = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("chain[%d] = %q, want %q (the order is the operator's intent)", i, got[i], want[i])
		}
	}
	if settings.FallbackThreshold != 4 {
		t.Errorf("threshold = %d, want 4", settings.FallbackThreshold)
	}
	if settings.FallbackCoolDown.Seconds() != 12 {
		t.Errorf("cool-down = %v, want 12s", settings.FallbackCoolDown)
	}
}

// TestResolvedChainBuildsAFallbackProvider is the acceptance test for #186's
// "the fallback is transparent to internal/discovery": whatever the app hands
// out satisfies search.Provider, and discovery cannot tell a chain from a
// single backend.
func TestResolvedChainBuildsAFallbackProvider(t *testing.T) {
	a := newSearchApp(t, chainConfigFile, nil)

	r, err := resolveRunConfigOverrides(a.Config(), nil)
	if err != nil {
		t.Fatalf("resolveRunConfigOverrides: %v", err)
	}
	settings := r.searchSettings()

	provider, err := factory.Build(settings)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	chain, ok := provider.(*fallback.Provider)
	if !ok {
		t.Fatalf("provider is %T, want a fallback chain", provider)
	}
	if got, want := chain.Backends(), []string{search.ProviderScrappingService, search.ProviderSearxNG}; !reflect.DeepEqual(got, want) {
		t.Errorf("backends = %v, want %v", got, want)
	}

	// The chain is a search.Provider, which is what discovery depends on.
	_ = search.Provider(chain)
}

// TestInfoSearchProvidersReportsTheConfiguredOrder covers "the configured
// order ... visible": every front end reads Info.SearchProviders.
func TestInfoSearchProvidersReportsTheConfiguredOrder(t *testing.T) {
	a := newSearchApp(t, chainConfigFile, nil)
	info, err := a.Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}

	if !info.SearchConfigured {
		t.Fatal("SearchConfigured = false, want true: every link of the chain is configured")
	}
	want := []string{search.ProviderScrappingService, search.ProviderSearxNG}
	if !reflect.DeepEqual(info.SearchProviders, want) {
		t.Errorf("SearchProviders = %v, want %v", info.SearchProviders, want)
	}
}

func TestInfoSearchProvidersIsTheSelectedProviderWithoutAChain(t *testing.T) {
	// Pre-v0.10 and single-provider configurations must not gain a chain.
	a := newSearchApp(t, `
schema_version: 1
search:
  base_url: http://searx.example:8080
`, nil)
	info, err := a.Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}

	if want := []string{search.ProviderSearxNG}; !reflect.DeepEqual(info.SearchProviders, want) {
		t.Errorf("SearchProviders = %v, want %v", info.SearchProviders, want)
	}
}

// TestSearchConfiguredRequiresEveryLinkOfTheChain pins the rule that a chain
// is only usable when all of it is: Build refuses the whole chain otherwise,
// so reporting it as configured would offer a run that fails at startup.
func TestSearchConfiguredRequiresEveryLinkOfTheChain(t *testing.T) {
	a := newSearchApp(t, `
schema_version: 1
search:
  providers:
    - scrapping-service
    - searxng
  base_url: http://searx.example:8080
`, nil)
	info, err := a.Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.SearchConfigured {
		t.Error("SearchConfigured = true with an unconfigured scrapping-service link")
	}
}

// TestSearchConfigHintNamesTheWholeChain keeps the operator-facing hint
// honest: with a chain configured, "set SEARXNG_BASE_URL" would be bad advice
// for the link that is actually missing.
func TestSearchConfigHintNamesTheWholeChain(t *testing.T) {
	hint := searchConfigHint(factory.Settings{
		Providers: []string{search.ProviderScrappingService, search.ProviderSearxNG},
	})
	if !strings.Contains(hint, search.ProviderScrappingService) || !strings.Contains(hint, search.ProviderSearxNG) {
		t.Errorf("hint = %q, want it to name both backends", hint)
	}

	single := searchConfigHint(factory.Settings{SearxNG: factory.SearxNGSettings{BaseURL: "http://x"}})
	if strings.Contains(single, search.ProviderScrappingService) {
		t.Errorf("hint for a single backend mentions the chain: %q", single)
	}
}

// TestChainIsRecordedInConfigShow is the acceptance test for #186's "the
// configured order ... visible in `newsroom config show`": the order has to be
// reported by the surface that reports every other setting.
func TestChainIsRecordedInConfigShow(t *testing.T) {
	a := newSearchApp(t, chainConfigFile, nil)

	found := map[string]string{}
	for _, entry := range a.Config().Effective(nil) {
		found[entry.Key] = entry.Value
	}

	order, ok := found[config.SettingSearchProviders]
	if !ok {
		t.Fatalf("%s is missing from the effective configuration; keys: %d", config.SettingSearchProviders, len(found))
	}
	if want := search.ProviderScrappingService + "," + search.ProviderSearxNG; order != want {
		t.Errorf("%s = %q, want %q", config.SettingSearchProviders, order, want)
	}
	if found[config.SettingSearchFallbackTry] != "4" {
		t.Errorf("%s = %q, want 4", config.SettingSearchFallbackTry, found[config.SettingSearchFallbackTry])
	}
	if found[config.SettingSearchFallbackCoolDown] != "12" {
		t.Errorf("%s = %q, want 12", config.SettingSearchFallbackCoolDown, found[config.SettingSearchFallbackCoolDown])
	}
}

// TestChainIsRecordedInTheRunSnapshot is the acceptance test for #186's "the
// configured order ... visible in the run record".
func TestChainIsRecordedInTheRunSnapshot(t *testing.T) {
	a := newSearchApp(t, chainConfigFile, nil)

	snapshot, err := a.Config().Snapshot(nil)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	order, ok := snapshot.Get(config.SettingSearchProviders)
	if !ok {
		t.Fatal("the run snapshot does not record the configured chain")
	}
	if got := config.SplitProviders(order); !reflect.DeepEqual(got, []string{search.ProviderScrappingService, search.ProviderSearxNG}) {
		t.Errorf("recorded chain = %v, want the configured order", got)
	}
}

// TestChainServesADiscoveryShapedRequest exercises the chain the way discovery
// does: a plain search.Request through a search.Provider, with the first
// backend down.
func TestChainServesADiscoveryShapedRequest(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[],"metadata":{}}`)
	}))
	t.Cleanup(srv.Close)

	a := newSearchApp(t, `
schema_version: 1
search:
  providers:
    - searxng
    - scrapping-service
  scrapping_service:
    base_url: `+srv.URL+`
`, nil)

	// The SearXNG link points at a port nothing listens on.
	r, err := resolveRunConfigOverrides(a.Config(), nil)
	if err != nil {
		t.Fatalf("resolveRunConfigOverrides: %v", err)
	}
	settings := r.searchSettings()
	settings.SearxNG.BaseURL = "http://127.0.0.1:1"

	provider, err := factory.Build(settings)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	resp, err := provider.Search(context.Background(), search.Request{Query: "dolphins", Limit: 5})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if got := resp.ProviderInfo[fallback.InfoProvider]; got != search.ProviderScrappingService {
		t.Errorf("answering provider = %q, want scrapping-service", got)
	}
	if got := resp.ProviderInfo[fallback.InfoAttempted]; !strings.Contains(got, search.ProviderSearxNG) {
		t.Errorf("attempted list = %q, want it to include the backend that failed", got)
	}

	mu.Lock()
	defer mu.Unlock()
	if !containsPath(paths, "/v1/search") {
		t.Errorf("the fallback backend was never asked: %v", paths)
	}
}

func containsPath(paths []string, want string) bool {
	for _, p := range paths {
		if p == want {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Paid backends (issue #191)
// ---------------------------------------------------------------------------

// TestInfoSearchPaidNamesABillableChain covers the one question a front end
// needs answered about a chain it did not build: does this run cost anything?
func TestInfoSearchPaidNamesABillableChain(t *testing.T) {
	tests := []struct {
		name     string
		file     string
		wantPaid bool
	}{
		{
			name: "a free chain is free",
			file: `
schema_version: 1
search:
  providers: [searxng, scrapping-service]
  base_url: http://searx.example:8080
  scrapping_service:
    base_url: http://scraper.example:8000
`,
			wantPaid: false,
		},
		{
			name: "brave as the head bills per request",
			file: `
schema_version: 1
search:
  provider: brave
  brave:
    api_key: {env: BRAVE_SEARCH_API_KEY}
`,
			wantPaid: true,
		},
		{
			name: "mojeek underneath a free head still bills",
			file: `
schema_version: 1
search:
  providers: [searxng, mojeek]
  base_url: http://searx.example:8080
  mojeek:
    api_key: {env: MOJEEK_API_KEY}
`,
			wantPaid: true,
		},
		{
			// A paid backend without a credential is not configured, so it is
			// not part of the chain the run would use — and saying the run
			// costs money would be wrong twice over.
			name: "an unconfigured paid backend is not part of the chain",
			file: `
schema_version: 1
search:
  provider: searxng
  base_url: http://searx.example:8080
  brave:
    api_key: {env: BRAVE_SEARCH_API_KEY}
`,
			wantPaid: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info, err := newSearchApp(t, tt.file, nil).Info()
			if err != nil {
				t.Fatalf("Info: %v", err)
			}
			if info.SearchPaid != tt.wantPaid {
				t.Errorf("SearchPaid = %v, want %v", info.SearchPaid, tt.wantPaid)
			}
		})
	}
}

// TestSearchSettingsMapPaidBackendSettings pins the translation from resolved
// settings to the factory input for the hosted backends.
func TestSearchSettingsMapPaidBackendSettings(t *testing.T) {
	r := &runResolved{
		searchProvider:       search.ProviderBrave,
		searchBraveAPIKey:    "bsk_live_test",
		searchBraveURL:       "https://brave.example.test",
		searchBraveTimeout:   12,
		searchBraveCountry:   "GB",
		searchBraveSafe:      "strict",
		searchBraveResults:   15,
		searchBraveMaxPages:  2,
		searchMojeekAPIKey:   "mj_test",
		searchMojeekURL:      "https://mojeek.example.test",
		searchMojeekTimeout:  9,
		searchMojeekLanguage: "es",
		searchMojeekSafe:     true,
		searchMojeekResults:  40,
		searchMojeekMaxPages: 3,
	}

	settings := r.searchSettings()
	if settings.Brave.APIKey != "bsk_live_test" {
		t.Errorf("Brave.APIKey = %q", settings.Brave.APIKey)
	}
	if settings.Brave.BaseURL != "https://brave.example.test" {
		t.Errorf("Brave.BaseURL = %q", settings.Brave.BaseURL)
	}
	// The setting is seconds and the factory takes a duration; a unit slip
	// here would turn a 30-second timeout into 30 nanoseconds.
	if settings.Brave.HTTPTimeout != 12*time.Second {
		t.Errorf("Brave.HTTPTimeout = %v, want 12s", settings.Brave.HTTPTimeout)
	}
	if settings.Brave.Country != "GB" || settings.Brave.SafeSearch != "strict" {
		t.Errorf("Brave country/safe = %q/%q", settings.Brave.Country, settings.Brave.SafeSearch)
	}
	if settings.Brave.ResultsPerPage != 15 || settings.Brave.MaxPages != 2 {
		t.Errorf("Brave paging = %d/%d, want 15/2", settings.Brave.ResultsPerPage, settings.Brave.MaxPages)
	}

	if settings.Mojeek.APIKey != "mj_test" {
		t.Errorf("Mojeek.APIKey = %q", settings.Mojeek.APIKey)
	}
	if settings.Mojeek.BaseURL != "https://mojeek.example.test" {
		t.Errorf("Mojeek.BaseURL = %q", settings.Mojeek.BaseURL)
	}
	if settings.Mojeek.HTTPTimeout != 9*time.Second {
		t.Errorf("Mojeek.HTTPTimeout = %v, want 9s", settings.Mojeek.HTTPTimeout)
	}
	if settings.Mojeek.Language != "es" || !settings.Mojeek.SafeSearch {
		t.Errorf("Mojeek language/safe = %q/%v", settings.Mojeek.Language, settings.Mojeek.SafeSearch)
	}
	// The restriction is a pointer, so an explicit false must arrive as a
	// pointer to false and not as a nil that the adapter reads as "restrict".
	if settings.Mojeek.RestrictLanguage == nil {
		t.Fatal("Mojeek.RestrictLanguage = nil, want an explicit false")
	}
	if *settings.Mojeek.RestrictLanguage {
		t.Error("Mojeek.RestrictLanguage = true, want false")
	}

	// With nothing resolved the resolved-settings struct still hands over an
	// explicit value, because the config table resolves this setting for every
	// run (its default is "true"). The nil that means "use the adapter's own
	// default" belongs to callers that build factory.Settings directly, which
	// is what TestBuildMojeekRestrictsLanguage covers.
	if got := (&runResolved{}).searchSettings().Mojeek; got.RestrictLanguage == nil || *got.RestrictLanguage {
		t.Error("an unresolved run still resolves restrict_language to true, its documented default")
	}
	if settings.Mojeek.ResultsPerPage != 40 || settings.Mojeek.MaxPages != 3 {
		t.Errorf("Mojeek paging = %d/%d, want 40/3", settings.Mojeek.ResultsPerPage, settings.Mojeek.MaxPages)
	}

	// A hosted backend is configured by credential, not by endpoint: both
	// publish a default host, and requiring one would make a usable
	// configuration look unusable.
	if !settings.Configured() {
		t.Error("Configured = false, want true: both credentials are present")
	}
}

// TestSearchConfigHintNamesPaidBackends keeps the "configure this" message
// pointed at a key that actually makes the backend usable, and says so when
// the backend bills per request.
func TestSearchConfigHintNamesPaidBackends(t *testing.T) {
	brave := searchConfigHint(factory.Settings{
		Provider: search.ProviderBrave,
		Brave:    factory.BraveSettings{APIKey: "bsk_live_test"},
	})
	if !strings.Contains(brave, "BRAVE_SEARCH_API_KEY") {
		t.Errorf("hint = %q, want it to name the credential", brave)
	}
	if !strings.Contains(brave, "bills") {
		t.Errorf("hint = %q, want it to say the backend bills per request", brave)
	}

	mojeek := searchConfigHint(factory.Settings{
		Provider: search.ProviderMojeek,
		Mojeek:   factory.MojeekSettings{APIKey: "mj_test"},
	})
	if !strings.Contains(mojeek, "MOJEEK_API_KEY") {
		t.Errorf("hint = %q, want it to name the credential", mojeek)
	}
	if !strings.Contains(mojeek, "bills") {
		t.Errorf("hint = %q, want it to say the backend bills per request", mojeek)
	}
}
