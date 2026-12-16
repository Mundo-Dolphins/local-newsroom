package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/factory"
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
