package workflow

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/fallback"
)

// ---------------------------------------------------------------------------
// Issue #186: the ordered fallback chain reaches discovery.
// ---------------------------------------------------------------------------

// TestSearchSettingsCarriesTheChain pins the translation from the workflow
// config to the factory input. The order must survive: it is the operator's
// statement of which backend they prefer.
func TestSearchSettingsCarriesTheChain(t *testing.T) {
	w := New(Config{
		Topic:           "Miami Dolphins",
		AutoDiscover:    true,
		SearchProviders: []string{search.ProviderScrappingService, search.ProviderSearxNG},
		SearchBaseURL:   "http://searx.local:8080",
	})

	got := w.searchSettings().EffectiveProviders()
	want := []string{search.ProviderScrappingService, search.ProviderSearxNG}
	if len(got) != len(want) {
		t.Fatalf("chain = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("chain[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestSearchSettingsChainReadsTheEnvironment(t *testing.T) {
	// SEARCH_PROVIDERS is the only way to configure a chain from a shell, so
	// it has to be read the same way SEARCH_PROVIDER is.
	t.Setenv("SEARCH_PROVIDERS", search.ProviderSearxNG+","+search.ProviderScrappingService)

	w := New(Config{Topic: "Miami Dolphins", AutoDiscover: true})
	got := w.searchSettings().EffectiveProviders()
	want := []string{search.ProviderSearxNG, search.ProviderScrappingService}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("chain = %v, want %v", got, want)
	}
}

func TestSearchSettingsConvertsTheCoolDownToADuration(t *testing.T) {
	// The config spells the cool-down in seconds, like every other timeout
	// setting; the factory takes a time.Duration.
	w := New(Config{
		Topic:                   "Miami Dolphins",
		AutoDiscover:            true,
		SearchFallbackThreshold: 3,
		SearchFallbackCoolDown:  45,
	})
	settings := w.searchSettings()

	if settings.FallbackThreshold != 3 {
		t.Errorf("threshold = %d, want 3", settings.FallbackThreshold)
	}
	if settings.FallbackCoolDown != 45*time.Second {
		t.Errorf("cool-down = %v, want 45s", settings.FallbackCoolDown)
	}
}

func TestSearchSettingsWithoutAChainIsASingleLink(t *testing.T) {
	// No chain configured: the chain is the selected provider and nothing
	// else. The wrapper is still there, so provenance is recorded the same way
	// whichever shape the configuration has.
	w := New(Config{Topic: "Miami Dolphins", AutoDiscover: true, SearchBaseURL: "http://searx.local:8080"})
	provider, err := factory.Build(w.searchSettings())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	chain, ok := provider.(*fallback.Provider)
	if !ok {
		t.Fatalf("provider is %T, want a fallback.Provider", provider)
	}
	if got := chain.Backends(); len(got) != 1 || got[0] != search.ProviderSearxNG {
		t.Errorf("chain = %v, want [searxng]", got)
	}
}

func TestSettingsHintNamesEveryLinkOfAChain(t *testing.T) {
	// "Set SEARXNG_BASE_URL" is bad advice when the link that is missing is
	// scrapping-service, so the hint names the whole chain.
	hint := settingsHint(factory.Settings{
		Providers: []string{search.ProviderScrappingService, search.ProviderSearxNG},
		SearxNG:   factory.SearxNGSettings{BaseURL: "http://searx.local:8080"},
	})
	if !strings.Contains(hint, search.ProviderScrappingService) {
		t.Errorf("hint = %q, want it to name the unconfigured backend", hint)
	}

	single := settingsHint(factory.Settings{SearxNG: factory.SearxNGSettings{BaseURL: "http://searx.local"}})
	if single == hint {
		t.Error("the hint for a single backend must not read like a chain hint")
	}
}

func TestDiscoveryUsesTheChainWhenTheHeadBackendIsDown(t *testing.T) {
	// End-to-end at the workflow layer: discovery asks for sources through a
	// chain whose first backend is unreachable, and still gets an answer. This
	// is the "transparent to internal/discovery" requirement.
	var asked bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[],"metadata":{}}`))
	}))
	t.Cleanup(srv.Close)

	w := New(Config{
		Topic:           "Miami Dolphins",
		AutoDiscover:    true,
		SearchProviders: []string{search.ProviderSearxNG, search.ProviderScrappingService},
		// Nothing listens on port 1: the head backend cannot be reached.
		SearchScrappingURL: srv.URL,
	})
	settings := w.searchSettings()
	settings.SearxNG.BaseURL = "http://127.0.0.1:1"

	provider, err := factory.Build(settings)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	// Discovery only ever sees search.Provider; that it works here is the
	// transparency requirement.
	resp, err := provider.Search(t.Context(), search.Request{Query: "Miami Dolphins injury report", Limit: 5})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if !asked {
		t.Error("the fallback backend was never asked")
	}
	if resp.ProviderInfo[fallback.InfoProvider] != search.ProviderScrappingService {
		t.Errorf("answering provider = %q, want scrapping-service", resp.ProviderInfo[fallback.InfoProvider])
	}
}

// ---------------------------------------------------------------------------
// Issue #191: the hosted backends reach discovery with their cost bounds.
// ---------------------------------------------------------------------------

// TestSearchSettingsCarriesThePaidBounds pins that every setting which limits
// spend on a billable backend survives the trip from the workflow config to
// the factory. A setting dropped here is not a cosmetic loss: an operator who
// lowered max_pages to save money would silently pay the adapter default.
func TestSearchSettingsCarriesThePaidBounds(t *testing.T) {
	w := New(Config{
		Topic:                        "Miami Dolphins",
		AutoDiscover:                 true,
		SearchBraveAPIKey:            "bsk_live_test",
		SearchBraveCountry:           "ES",
		SearchBraveSafe:              "strict",
		SearchBraveTimeout:           7,
		SearchBraveResults:           3,
		SearchBraveMaxPages:          2,
		SearchMojeekAPIKey:           "mj_test",
		SearchMojeekLanguage:         "es",
		SearchMojeekRestrictLanguage: boolPtr(false),
		SearchMojeekSafe:             true,
		SearchMojeekTimeout:          9,
		SearchMojeekResults:          5,
		SearchMojeekMaxPages:         4,
	})

	s := w.searchSettings()
	if s.Brave.Country != "ES" || s.Brave.SafeSearch != "strict" {
		t.Errorf("brave country/safe = %q/%q, want ES/strict", s.Brave.Country, s.Brave.SafeSearch)
	}
	if s.Brave.HTTPTimeout != 7*time.Second {
		t.Errorf("brave timeout = %v, want 7s", s.Brave.HTTPTimeout)
	}
	if s.Brave.ResultsPerPage != 3 || s.Brave.MaxPages != 2 {
		t.Errorf("brave results/pages = %d/%d, want 3/2", s.Brave.ResultsPerPage, s.Brave.MaxPages)
	}
	if s.Mojeek.Language != "es" || !s.Mojeek.SafeSearch {
		t.Errorf("mojeek language/safe = %q/%v, want es/true", s.Mojeek.Language, s.Mojeek.SafeSearch)
	}
	if s.Mojeek.RestrictLanguage == nil || *s.Mojeek.RestrictLanguage {
		t.Errorf("mojeek restrict = %v, want a pointer to false", s.Mojeek.RestrictLanguage)
	}
	if s.Mojeek.HTTPTimeout != 9*time.Second {
		t.Errorf("mojeek timeout = %v, want 9s", s.Mojeek.HTTPTimeout)
	}
	if s.Mojeek.ResultsPerPage != 5 || s.Mojeek.MaxPages != 4 {
		t.Errorf("mojeek results/pages = %d/%d, want 5/4", s.Mojeek.ResultsPerPage, s.Mojeek.MaxPages)
	}
}

// TestSearchSettingsLeaveAnUnsetRestrictionUnset keeps "the operator said
// nothing" distinguishable from "the operator said no". The config setting
// defaults to true, so resolving it to false here would invert the documented
// behaviour of a paid backend.
func TestSearchSettingsLeaveAnUnsetRestrictionUnset(t *testing.T) {
	w := New(Config{Topic: "Miami Dolphins", AutoDiscover: true, SearchMojeekAPIKey: "mj_test"})
	if got := w.searchSettings().Mojeek.RestrictLanguage; got != nil {
		t.Errorf("restrict = %v, want nil", *got)
	}
}

// TestSearchSettingsPaidTimeoutsReadTheirOwnNames pins that each backend has
// its own timeout variable. Sharing one would couple a hosted vendor's latency
// to the operator's own deployment.
func TestSearchSettingsPaidTimeoutsReadTheirOwnNames(t *testing.T) {
	t.Setenv("BRAVE_SEARCH_TIMEOUT", "11")
	t.Setenv("MOJEEK_TIMEOUT", "13")

	w := New(Config{Topic: "Miami Dolphins", AutoDiscover: true})
	s := w.searchSettings()
	if s.Brave.HTTPTimeout != 11*time.Second {
		t.Errorf("brave timeout = %v, want 11s", s.Brave.HTTPTimeout)
	}
	if s.Mojeek.HTTPTimeout != 13*time.Second {
		t.Errorf("mojeek timeout = %v, want 13s", s.Mojeek.HTTPTimeout)
	}
}

func boolPtr(b bool) *bool { return &b }
