package factory_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/factory"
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
