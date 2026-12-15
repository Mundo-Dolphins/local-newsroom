package main

import (
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// Issue #176: the embedded single-page application served by `newsroom serve`.
//
// These tests drive the real command over real HTTP: what an operator's browser
// sees when it opens a deep link, refreshes a route, or asks for an asset that
// is not there.
// ---------------------------------------------------------------------------

// An asset URL as it appears in the served document: a base name carrying the
// content hash.
var servedAsset = regexp.MustCompile(`/assets/[A-Za-z0-9._/-]+`)

// getBody fetches a URL and returns its status, headers and body.
func getBody(t *testing.T, base, path string) (int, http.Header, string) {
	t.Helper()
	res, err := http.Get(base + path) //nolint:noctx // test
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = res.Body.Close() }()
	payload, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return res.StatusCode, res.Header, string(payload)
}

// TestServeServesTheWebUI covers the shell: every route answers with the app
// document, the document points at hashed assets, and the assets are served
// with immutable caching.
func TestServeServesTheWebUI(t *testing.T) {
	cfgPath, _ := serveAPIFixture(t)
	base, _ := startServe(t, cfgPath)

	// Every route of the SPA — including a deep link and a refresh — renders
	// the app document. The client-side router picks the view.
	for _, route := range []string{
		"/",
		"/runs",
		"/runs/new",
		"/runs/new?recipe=week-recap&profile=ana",
		"/runs/run-20261215T120000Z-aabbccddeeff",
		"/runs/run-20261215T120000Z-aabbccddeeff/review",
		"/runs/run-20261215T120000Z-aabbccddeeff/artifacts/dossier",
		"/no/such/route",
	} {
		status, header, body := getBody(t, base, route)
		require.Equalf(t, http.StatusOK, status, "GET %s", route)
		assert.Containsf(t, header.Get("Content-Type"), "text/html", "GET %s", route)
		assert.Equalf(t, "no-store", header.Get("Cache-Control"), "GET %s", route)
		assert.Containsf(t, body, `<main id="main"`, "GET %s must serve the app shell", route)
		assert.Containsf(t, body, `type="module"`, "GET %s must load the app module", route)
	}

	// The document references its assets at content-hashed URLs, and those
	// URLs are served with immutable caching.
	_, _, shell := getBody(t, base, "/")
	assets := servedAsset.FindAllString(shell, -1)
	require.NotEmpty(t, assets, "the shell must reference its assets")
	for _, asset := range assets {
		if !strings.HasSuffix(asset, ".js") && !strings.HasSuffix(asset, ".css") {
			continue
		}
		status, header, body := getBody(t, base, asset)
		require.Equalf(t, http.StatusOK, status, "GET %s", asset)
		assert.Equalf(t, "public, max-age=31536000, immutable", header.Get("Cache-Control"), "GET %s", asset)
		assert.NotEmptyf(t, body, "GET %s must return the asset", asset)
	}
}

// TestServeWebUIOfflineAndFallbacks covers what keeps the app usable on a LAN
// and what a client that asks for something missing gets.
func TestServeWebUIOfflineAndFallbacks(t *testing.T) {
	cfgPath, _ := serveAPIFixture(t)
	base, _ := startServe(t, cfgPath)

	_, _, shell := getBody(t, base, "/runs")
	// No external origin anywhere in the document: the app must work with no
	// internet access.
	assert.NotRegexp(t, regexp.MustCompile(`(?i)(https?:)//`), shell, "the shell must not reference an external origin")
	assert.NotContains(t, shell, "cdn.", "the shell must not load anything from a CDN")

	// A missing asset is a real 404, not the app shell.
	status, _, body := getBody(t, base, "/assets/nope.0123456789abcdef.js")
	assert.Equal(t, http.StatusNotFound, status)
	assert.Contains(t, body, `"not_found"`)
	assert.NotContains(t, body, "<main")

	// The unhashed URL of an asset is not served either: only the URLs the
	// shell points at exist.
	status, _, _ = getBody(t, base, "/assets/app.js")
	assert.Equal(t, http.StatusNotFound, status)

	// A misspelled API path answers like the API, never like a web page.
	status, _, body = getBody(t, base, "/api/v1/nope")
	assert.Equal(t, http.StatusNotFound, status)
	assert.Contains(t, body, `"error"`)
	assert.NotContains(t, body, "<main")

	// The health probe is untouched by the fallback.
	status, _, body = getBody(t, base, "/healthz")
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, `"ok"`)
}

// TestServeWebUIBehindTokenGate covers the interaction of the bearer token
// with the SPA: the probe stays open, and the app needs credentials like the
// API does.
func TestServeWebUIBehindTokenGate(t *testing.T) {
	cfgPath, _ := serveAPIFixture(t)
	t.Setenv("NEWSROOM_WEB_TOKEN", "s3cr3t-token")

	base, _ := startServe(t, cfgPath)

	res, err := http.Get(base + "/") //nolint:noctx // test
	require.NoError(t, err)
	_ = res.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, res.StatusCode, "the app needs the token like the API does")

	req, err := http.NewRequest(http.MethodGet, base+"/runs/new", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer s3cr3t-token")
	res, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	payload, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(payload), `<main id="main"`)
}
