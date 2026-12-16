package factory_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/fallback"
)

func TestEffectiveProviderDefaultsToSearxNG(t *testing.T) {
	// A pre-v0.10 configuration never sets search.provider: an empty
	// selection must keep meaning "SearXNG" so base_url-only configs work.
	assert.Equal(t, search.ProviderSearxNG, factory.Settings{}.EffectiveProvider())
	assert.Equal(t, search.ProviderScrappingService,
		factory.Settings{Provider: search.ProviderScrappingService}.EffectiveProvider())
}

func TestConfiguredIsProviderAware(t *testing.T) {
	tests := []struct {
		name string
		set  factory.Settings
		want bool
	}{
		{
			name: "legacy searxng config with base_url only",
			set: factory.Settings{
				SearxNG: factory.SearxNGSettings{BaseURL: "http://searx:8080"},
			},
			want: true,
		},
		{
			name: "searxng selected without base_url",
			set:  factory.Settings{Provider: search.ProviderSearxNG},
			want: false,
		},
		{
			name: "scrapping-service selected with its base_url",
			set: factory.Settings{
				Provider:         search.ProviderScrappingService,
				ScrappingService: factory.ScrappingServiceSettings{BaseURL: "http://svc:8000"},
			},
			want: true,
		},
		{
			name: "scrapping-service selected without base_url",
			set:  factory.Settings{Provider: search.ProviderScrappingService},
			want: false,
		},
		{
			name: "searxng base_url does not configure scrapping-service",
			set: factory.Settings{
				Provider: search.ProviderScrappingService,
				SearxNG:  factory.SearxNGSettings{BaseURL: "http://searx:8080"},
			},
			want: false,
		},
		{
			name: "unknown provider is never configured",
			set: factory.Settings{
				Provider: "nope",
				SearxNG:  factory.SearxNGSettings{BaseURL: "http://searx:8080"},
			},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.set.Configured())
		})
	}
}

func TestBaseURLReportsSelectedProvider(t *testing.T) {
	set := factory.Settings{
		SearxNG:          factory.SearxNGSettings{BaseURL: "http://searx:8080"},
		ScrappingService: factory.ScrappingServiceSettings{BaseURL: "http://svc:8000"},
	}
	assert.Equal(t, "http://searx:8080", set.BaseURL())

	set.Provider = search.ProviderScrappingService
	assert.Equal(t, "http://svc:8000", set.BaseURL())

	assert.Equal(t, "", factory.Settings{Provider: "nope"}.BaseURL())
}

// writeSearchJSON answers with an empty result list in the shape the
// scrapping-service contract describes.
func writeSearchJSON(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"query":"q","results":[],"pagination":{},"metadata":{"provider":"auto","elapsed_ms":1}}`))
}

func TestBuildSearxNG(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(srv.Close)

	provider, err := factory.Build(factory.Settings{
		SearxNG: factory.SearxNGSettings{BaseURL: srv.URL},
	})
	require.NoError(t, err)
	require.NotNil(t, provider)

	resp, err := provider.Search(context.Background(), search.Request{Query: "dolphins", Limit: 5})
	require.NoError(t, err)
	assert.Equal(t, "/search", gotPath)
	assert.NotNil(t, resp.Results, "results must never be nil")
}

func TestBuildSearxNGInvalidConfig(t *testing.T) {
	_, err := factory.Build(factory.Settings{})
	require.Error(t, err)
	assert.True(t, factory.IsConfigError(err), "a missing base URL is a configuration error")
	assert.ErrorIs(t, err, factory.ErrInvalidConfig)
}

func TestBuildScrappingService(t *testing.T) {
	// #185 registers the adapter; selecting it now yields a working provider.
	var gotPath string
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		writeSearchJSON(w)
	}))
	t.Cleanup(srv.Close)

	provider, err := factory.Build(factory.Settings{
		Provider: search.ProviderScrappingService,
		ScrappingService: factory.ScrappingServiceSettings{
			BaseURL:   srv.URL,
			APIKey:    "s3cret",
			APIHeader: factory.DefaultScrappingServiceAPIHeader,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, provider)

	_, err = provider.Search(context.Background(), search.Request{Query: "dolphins", Limit: 5})
	require.NoError(t, err)
	assert.Equal(t, "/v1/search", gotPath)
	// The service authenticates with an HTTP bearer token, not a raw key.
	assert.Equal(t, "Bearer s3cret", gotAuth)
}

func TestBuildScrappingServiceCustomHeaderSendsTheRawKey(t *testing.T) {
	// A deployment that authenticates through its own header expects the key
	// verbatim; prefixing "Bearer" onto it would break that deployment.
	var gotCustom, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCustom = r.Header.Get("X-Api-Key")
		gotAuth = r.Header.Get("Authorization")
		writeSearchJSON(w)
	}))
	t.Cleanup(srv.Close)

	provider, err := factory.Build(factory.Settings{
		Provider: search.ProviderScrappingService,
		ScrappingService: factory.ScrappingServiceSettings{
			BaseURL:   srv.URL,
			APIKey:    "s3cret",
			APIHeader: "X-Api-Key",
		},
	})
	require.NoError(t, err)

	_, err = provider.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)
	assert.Equal(t, "s3cret", gotCustom)
	assert.Empty(t, gotAuth)
}

func TestBuildScrappingServiceInvalidConfig(t *testing.T) {
	_, err := factory.Build(factory.Settings{
		Provider: search.ProviderScrappingService,
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, factory.ErrInvalidConfig)
	assert.NotErrorIs(t, err, factory.ErrProviderNotRegistered)
}

func TestBuildUnknownProvider(t *testing.T) {
	_, err := factory.Build(factory.Settings{Provider: "elastic"})
	require.Error(t, err)
	assert.ErrorIs(t, err, factory.ErrInvalidConfig)
	assert.NotErrorIs(t, err, factory.ErrProviderNotRegistered)
}

func TestBuildSearxNGForwardsAuthAndTimeout(t *testing.T) {
	var gotHeader, gotAgent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Get("X-Custom-Key")
		gotAgent = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(srv.Close)

	provider, err := factory.Build(factory.Settings{
		SearxNG: factory.SearxNGSettings{
			BaseURL:     srv.URL,
			APIKey:      "s3cret",
			APIHeader:   "X-Custom-Key",
			UserAgent:   "test-agent",
			HTTPTimeout: 5 * time.Second,
		},
	})
	require.NoError(t, err)

	_, err = provider.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)
	assert.Equal(t, "s3cret", gotHeader)
	assert.Equal(t, "test-agent", gotAgent)
}

func TestProviderNamesIncludesEverySelectableBackend(t *testing.T) {
	// The configuration vocabulary and the factory registry share this list.
	names := search.ProviderNames()
	assert.Contains(t, names, search.ProviderSearxNG)
	assert.Contains(t, names, search.ProviderScrappingService)

	seen := make(map[string]bool, len(names))
	for _, n := range names {
		assert.False(t, seen[n], "duplicate provider name %q", n)
		seen[n] = true
	}
}

func TestErrInvalidConfigIsDistinct(t *testing.T) {
	// errors.Is must not confuse the two configuration failure classes.
	assert.False(t, errors.Is(factory.ErrProviderNotRegistered, factory.ErrInvalidConfig))
	assert.False(t, errors.Is(factory.ErrInvalidConfig, factory.ErrProviderNotRegistered))
}

// ---------------------------------------------------------------------------
// Ordered fallback chain (issue #186)
// ---------------------------------------------------------------------------

func TestEffectiveProvidersDefaultsToTheSingleSelectedProvider(t *testing.T) {
	// Pre-v0.10 and plain v0.10 single-provider configurations: no chain is
	// configured, so the chain is the selected provider and nothing else.
	assert.Equal(t, []string{search.ProviderSearxNG}, factory.Settings{}.EffectiveProviders())
	assert.Equal(t, []string{search.ProviderScrappingService},
		factory.Settings{Provider: search.ProviderScrappingService}.EffectiveProviders())
}

func TestEffectiveProvidersKeepsTheConfiguredOrder(t *testing.T) {
	// The order is the operator's intent: the first entry is the preferred
	// backend, not an arbitrary set member.
	s := factory.Settings{
		Provider:  search.ProviderSearxNG,
		Providers: []string{search.ProviderScrappingService, search.ProviderSearxNG},
	}
	assert.Equal(t, []string{search.ProviderScrappingService, search.ProviderSearxNG}, s.EffectiveProviders())
}

func TestEffectiveProvidersDropsEmptyEntriesAndDuplicates(t *testing.T) {
	// A stray separator in "searxng,,scrapping-service" and an accidental
	// repeat must not produce a chain with a blank or repeated link.
	s := factory.Settings{Providers: []string{" searxng ", "", search.ProviderSearxNG, search.ProviderScrappingService, ""}}
	assert.Equal(t, []string{search.ProviderSearxNG, search.ProviderScrappingService}, s.EffectiveProviders())
}

func TestConfiguredRequiresEveryLinkOfTheChain(t *testing.T) {
	// A chain is only usable when *all* of its backends are usable, because
	// Build refuses the chain outright otherwise. Reporting the chain as
	// configured would offer a run that fails at startup.
	s := factory.Settings{
		Providers: []string{search.ProviderSearxNG, search.ProviderScrappingService},
		SearxNG:   factory.SearxNGSettings{BaseURL: "http://searxng.local"},
	}
	assert.False(t, s.Configured(), "a chain with an unconfigured link must not count as configured")

	s.ScrappingService.BaseURL = "http://scrapping.local"
	assert.True(t, s.Configured())
}

func TestConfiguredIgnoresTheHeadProviderWhenAChainIsConfigured(t *testing.T) {
	// search.provider names the first preference; when a chain is configured
	// the chain is what matters, so a missing searxng URL is irrelevant.
	s := factory.Settings{
		Provider:         search.ProviderSearxNG,
		Providers:        []string{search.ProviderScrappingService},
		ScrappingService: factory.ScrappingServiceSettings{BaseURL: "http://scrapping.local"},
	}
	assert.True(t, s.Configured())
}

func TestBuildAlwaysWrapsSoProvenanceIsUniform(t *testing.T) {
	// "every search.Response records which provider answered" has to hold for
	// the default single-backend configuration too, or downstream consumers
	// need a special case per configuration shape.
	provider, err := factory.Build(factory.Settings{
		SearxNG: factory.SearxNGSettings{BaseURL: "http://searxng.local"},
	})
	require.NoError(t, err)

	chain, ok := provider.(*fallback.Provider)
	require.True(t, ok, "a single-backend build must still be a fallback.Provider, got %T", provider)
	assert.Equal(t, []string{search.ProviderSearxNG}, chain.Backends())
}

func TestBuildSingleBackendRecordsItsOwnProvenance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(srv.Close)

	provider, err := factory.Build(factory.Settings{
		SearxNG: factory.SearxNGSettings{BaseURL: srv.URL},
	})
	require.NoError(t, err)

	resp, err := provider.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err)
	assert.Equal(t, search.ProviderSearxNG, resp.ProviderInfo[fallback.InfoProvider])
	assert.Equal(t, search.ProviderSearxNG, resp.ProviderInfo[fallback.InfoAttempted])
	assert.Equal(t, "false", resp.ProviderInfo[fallback.InfoFallback])
}

func TestBuildChainReturnsAFallbackProvider(t *testing.T) {
	provider, err := factory.Build(factory.Settings{
		Providers: []string{search.ProviderSearxNG, search.ProviderScrappingService},
		SearxNG:   factory.SearxNGSettings{BaseURL: "http://searxng.local"},
		ScrappingService: factory.ScrappingServiceSettings{
			BaseURL: "http://scrapping.local",
			APIKey:  "k",
		},
	})
	require.NoError(t, err)

	chain, ok := provider.(*fallback.Provider)
	require.True(t, ok, "a multi-backend chain must be a fallback.Provider, got %T", provider)
	assert.Equal(t, []string{search.ProviderSearxNG, search.ProviderScrappingService}, chain.Backends())
}

func TestBuildChainRefusesWhenOneLinkCannotBeBuilt(t *testing.T) {
	// Dropping the unusable link would leave the operator believing they have
	// a fallback they do not. The failure names the link instead.
	_, err := factory.Build(factory.Settings{
		Providers: []string{search.ProviderSearxNG, search.ProviderScrappingService},
		SearxNG:   factory.SearxNGSettings{BaseURL: "http://searxng.local"},
		// scrapping-service deliberately has no base URL.
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), search.ProviderScrappingService)
}

func TestBuildChainRejectsAnUnknownName(t *testing.T) {
	_, err := factory.Build(factory.Settings{
		Providers: []string{search.ProviderSearxNG, "no-such-provider"},
		SearxNG:   factory.SearxNGSettings{BaseURL: "http://searxng.local"},
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, factory.ErrInvalidConfig)
}

func TestBuildChainFallbackFallsBackWhenTheHeadBackendIsDown(t *testing.T) {
	// End-to-end through the factory: the head backend points at a closed
	// port, so the chain has to land on the second backend.
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(srv.Close)

	provider, err := factory.Build(factory.Settings{
		Providers: []string{search.ProviderSearxNG, search.ProviderScrappingService},
		// Port 1 is not listening: the head backend fails to connect.
		SearxNG:          factory.SearxNGSettings{BaseURL: "http://127.0.0.1:1"},
		ScrappingService: factory.ScrappingServiceSettings{BaseURL: srv.URL},
	})
	require.NoError(t, err)

	resp, err := provider.Search(context.Background(), search.Request{Query: "q"})
	require.NoError(t, err, "a down head backend must not fail the whole chain")

	_, ok := provider.(*fallback.Provider)
	require.True(t, ok, "a two-backend chain must be a fallback.Provider, got %T", provider)
	info := resp.ProviderInfo
	assert.Equal(t, search.ProviderScrappingService, info[fallback.InfoProvider])
	assert.Equal(t, "true", info[fallback.InfoFallback])
	assert.Equal(t, search.ProviderSearxNG+", "+search.ProviderScrappingService, info[fallback.InfoAttempted])
	assert.Contains(t, info[fallback.InfoFailures], search.ProviderSearxNG)

	// The unreachable backend was never dialled (nothing listens on port 1);
	// the only HTTP traffic reached scrapping-service.
	mu.Lock()
	defer mu.Unlock()
	assert.Contains(t, paths, "/v1/search", "the fallback backend served the search")
}

func TestBuildChainForwardsTheBreakerConfiguration(t *testing.T) {
	// The chain honours the configured threshold and cool-down; a chain that
	// ignored them would silently fall back to hard-coded values.
	provider, err := factory.Build(factory.Settings{
		Providers:         []string{search.ProviderSearxNG, search.ProviderScrappingService},
		SearxNG:           factory.SearxNGSettings{BaseURL: "http://searxng.local"},
		ScrappingService:  factory.ScrappingServiceSettings{BaseURL: "http://scrapping.local"},
		FallbackThreshold: 5,
		FallbackCoolDown:  2 * time.Minute,
	})
	require.NoError(t, err)

	chain := provider.(*fallback.Provider)
	states := chain.Circuits()
	require.Len(t, states, 2)
	for _, s := range states {
		assert.Equal(t, "closed", s.State, "%s must start closed", s.Backend)
		assert.Equal(t, 5, s.Threshold)
		assert.Equal(t, 2*time.Minute, s.CoolDown)
	}
}

func TestBuildChainFallsBackToTheDefaultsForAnUnsetBreakerConfiguration(t *testing.T) {
	// A configuration that never mentions the breaker must not end up with a
	// zero threshold (opening on the first failure) or a zero cool-down.
	provider, err := factory.Build(factory.Settings{
		Providers:        []string{search.ProviderSearxNG, search.ProviderScrappingService},
		SearxNG:          factory.SearxNGSettings{BaseURL: "http://searxng.local"},
		ScrappingService: factory.ScrappingServiceSettings{BaseURL: "http://scrapping.local"},
	})
	require.NoError(t, err)

	for _, s := range provider.(*fallback.Provider).Circuits() {
		assert.Equal(t, fallback.DefaultThreshold, s.Threshold)
		assert.Equal(t, fallback.DefaultCoolDown, s.CoolDown)
	}
}

func TestBuildSingleKeepsTheAdapterUnwrapped(t *testing.T) {
	// The self-report a backend makes about itself is only reachable through
	// the adapter: the fallback wrapper is not a Diagnostician, so a check that
	// wrapped the backend would never see the report.
	provider, err := factory.BuildSingle(factory.Settings{
		SearxNG: factory.SearxNGSettings{BaseURL: "http://searxng.local"},
	}, search.ProviderSearxNG)
	require.NoError(t, err)

	_, wrapped := provider.(*fallback.Provider)
	assert.False(t, wrapped, "a single-backend build must not be wrapped, got %T", provider)
	assert.Implements(t, (*search.Provider)(nil), provider)
}

func TestBuildSingleRefusesAnUnknownName(t *testing.T) {
	_, err := factory.BuildSingle(factory.Settings{
		SearxNG: factory.SearxNGSettings{BaseURL: "http://searxng.local"},
	}, "no-such-backend")
	require.Error(t, err)
	assert.ErrorIs(t, err, factory.ErrInvalidConfig)
	assert.Contains(t, err.Error(), "no-such-backend")
}

func TestBuildSingleRefusesAnIncompleteBackend(t *testing.T) {
	// A backend the operator configured without the settings it needs must
	// report that, rather than build something that fails on first use.
	_, err := factory.BuildSingle(factory.Settings{}, search.ProviderSearxNG)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "base_url")
}

// ---------------------------------------------------------------------------
// Paid backends (issues #191, #260, #261)
// ---------------------------------------------------------------------------

// writeBraveJSON answers with an empty Brave web-search payload.
func writeBraveJSON(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"type":"search","query":{"more_results_available":false},"web":{"results":[]}}`))
}

// writeMojeekJSON answers with an empty Mojeek payload.
func writeMojeekJSON(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"response":{"status":"OK","head":{"results":0,"return":0},"results":[]}}`))
}

func TestBuildBrave(t *testing.T) {
	// #191 registers the adapter; selecting it now yields a working provider.
	var gotPath, gotToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotToken = r.Header.Get(factory.DefaultBraveAPIHeader)
		writeBraveJSON(w)
	}))
	t.Cleanup(srv.Close)

	provider, err := factory.Build(factory.Settings{
		Provider: search.ProviderBrave,
		Brave: factory.BraveSettings{
			BaseURL: srv.URL,
			APIKey:  "bsk_live_test",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, provider)

	_, err = provider.Search(context.Background(), search.Request{Query: "dolphins", Limit: 5})
	require.NoError(t, err)
	assert.Equal(t, "/res/v1/web/search", gotPath)
	// Brave authenticates with a header, so the key never travels in a URL a
	// proxy would log.
	assert.Equal(t, "bsk_live_test", gotToken)
}

func TestBuildMojeek(t *testing.T) {
	var gotPath, gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.URL.Query().Get(factory.DefaultMojeekAPIKeyParam)
		writeMojeekJSON(w)
	}))
	t.Cleanup(srv.Close)

	provider, err := factory.Build(factory.Settings{
		Provider: search.ProviderMojeek,
		Mojeek: factory.MojeekSettings{
			BaseURL: srv.URL,
			APIKey:  "mj_test",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, provider)

	_, err = provider.Search(context.Background(), search.Request{Query: "dolphins", Limit: 5})
	require.NoError(t, err)
	assert.Equal(t, "/search", gotPath)
	// Mojeek publishes no header alternative: the credential is a query
	// parameter, which is why the adapter redacts it from what it reports.
	assert.Equal(t, "mj_test", gotKey)
}

// TestBuildMojeekLanguageRestriction covers the one Mojeek setting whose
// zero value would mean the opposite of its documented default: leaving
// RestrictLanguage unset must restrict, and saying false must boost.
func TestBuildMojeekLanguageRestriction(t *testing.T) {
	tests := []struct {
		name     string
		restrict *bool
		// wantParam is the parameter Mojeek receives: `lr` restricts, `lb`
		// boosts. wantValue is what it must carry — Mojeek writes its language
		// codes upper-case in a boost and lower-case in a restriction, so the
		// adapter follows each form rather than one of its own.
		wantParam string
		wantValue string
	}{
		{"unset restricts", nil, "lr", "en"},
		{"restrict", boolPtrTrue(), "lr", "en"},
		{"boost", boolPtrFalse(), "lb", "EN"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got url.Values
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.URL.Query()
				writeMojeekJSON(w)
			}))
			t.Cleanup(srv.Close)

			provider, err := factory.Build(factory.Settings{
				Provider: search.ProviderMojeek,
				Mojeek: factory.MojeekSettings{
					BaseURL:          srv.URL,
					APIKey:           "mj_test",
					Language:         "en",
					RestrictLanguage: tt.restrict,
				},
			})
			require.NoError(t, err)

			_, err = provider.Search(context.Background(), search.Request{Query: "dolphins", Limit: 5})
			require.NoError(t, err)

			if got.Get(tt.wantParam) != tt.wantValue {
				t.Errorf("%s = %q, want %q; params = %v", tt.wantParam, got.Get(tt.wantParam), tt.wantValue, got)
			}
			// The other parameter must be absent: sending both would ask Mojeek
			// to both restrict and boost, and which one wins is not our call.
			other := "lb"
			if tt.wantParam == "lb" {
				other = "lr"
			}
			if got.Get(other) != "" {
				t.Errorf("%s = %q, want it absent alongside %s", other, got.Get(other), tt.wantParam)
			}
		})
	}
}

func boolPtrTrue() *bool  { v := true; return &v }
func boolPtrFalse() *bool { v := false; return &v }

func TestPaidProvidersAreConfiguredByTheirCredential(t *testing.T) {
	// A hosted backend has a published host, so requiring a base URL would
	// make a usable configuration look unusable. Requiring the credential is
	// what turns "the run fails at the first search" into "the wizard will not
	// offer it".
	assert.True(t, factory.Settings{
		Provider: search.ProviderBrave,
		Brave:    factory.BraveSettings{APIKey: "bsk_live_test"},
	}.Configured())
	assert.True(t, factory.Settings{
		Provider: search.ProviderMojeek,
		Mojeek:   factory.MojeekSettings{APIKey: "mj_test"},
	}.Configured())

	assert.False(t, factory.Settings{
		Provider: search.ProviderBrave,
		Brave:    factory.BraveSettings{BaseURL: "https://api.search.brave.com"},
	}.Configured())
	assert.False(t, factory.Settings{
		Provider: search.ProviderMojeek,
		Mojeek:   factory.MojeekSettings{BaseURL: "https://api.mojeek.com"},
	}.Configured())
}

func TestPaidProvidersAreRefusedWithoutACredential(t *testing.T) {
	_, err := factory.Build(factory.Settings{Provider: search.ProviderBrave})
	require.Error(t, err)
	assert.ErrorIs(t, err, factory.ErrInvalidConfig)

	_, err = factory.Build(factory.Settings{Provider: search.ProviderMojeek})
	require.Error(t, err)
	assert.ErrorIs(t, err, factory.ErrInvalidConfig)
}

func TestPaidProvidersJoinAFallbackChain(t *testing.T) {
	// The point of #191 is somewhere for the chain to go when the operator's
	// own backends are what is broken, so a paid backend must be usable as a
	// link and not only as a head.
	var braveCalls int
	braveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		braveCalls++
		writeBraveJSON(w)
	}))
	t.Cleanup(braveSrv.Close)

	svcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(svcSrv.Close)

	provider, err := factory.Build(factory.Settings{
		Providers: []string{search.ProviderScrappingService, search.ProviderBrave},
		ScrappingService: factory.ScrappingServiceSettings{
			BaseURL: svcSrv.URL,
		},
		Brave: factory.BraveSettings{
			BaseURL: braveSrv.URL,
			APIKey:  "bsk_live_test",
		},
	})
	require.NoError(t, err)

	resp, err := provider.Search(context.Background(), search.Request{Query: "dolphins"})
	require.NoError(t, err)
	assert.Equal(t, 1, braveCalls)
	assert.Equal(t, search.ProviderBrave, resp.ProviderInfo[search.InfoProvider])
}

func TestPaidBackendsAreNeverSelectedByDefault(t *testing.T) {
	// A backend that bills per request must only run because an operator asked
	// for it, never because nothing was configured. If a default ever grew a
	// paid backend, this is what fails.
	assert.False(t, search.IsPaid(factory.Settings{}.EffectiveProvider()),
		"the default backend bills per request")
	assert.False(t, search.IsPaid(factory.Settings{Providers: []string{}}.EffectiveProvider()),
		"an empty chain resolves to a backend that bills per request")

	// The selection vocabulary lists free backends first, so a caller that
	// offers "the first one" is offering a free one.
	assert.False(t, search.IsPaid(search.ProviderNames()[0]))
	assert.False(t, search.IsPaid(search.ProviderNames()[1]))
}

func TestBaseURLReportsPaidProviders(t *testing.T) {
	set := factory.Settings{
		Provider: search.ProviderBrave,
		Brave:    factory.BraveSettings{BaseURL: "https://brave.example.test"},
		Mojeek:   factory.MojeekSettings{BaseURL: "https://mojeek.example.test"},
	}
	assert.Equal(t, "https://brave.example.test", set.BaseURL())

	set.Provider = search.ProviderMojeek
	assert.Equal(t, "https://mojeek.example.test", set.BaseURL())
}
