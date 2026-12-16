package webui_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Mundo-Dolphins/local-newsroom/internal/webui"
)

// The URL of every asset the SPA serves, in the shape the browser sees it.
var hashedURL = regexp.MustCompile(`^/assets/.+\.[0-9a-f]{16}\.(js|css)$`)

// A reference to an asset without a content hash: a 404 on the wire.
// RE2 has no lookaheads, so "plain" is expressed positively: a base name
// without dots other than the extension. A hashed base name has one.
var plainRef = regexp.MustCompile(`/assets/(?:[A-Za-z0-9_-]+/)*[A-Za-z0-9_-]+\.(js|css)"`)

// Anything that would make the app ask for something off this origin.
var externalRef = regexp.MustCompile(`(?i)(https?:)//|//cdn\.|src\s*=\s*"//`)

func loadShell(t *testing.T) *webui.Shell {
	t.Helper()
	shell, err := webui.Load()
	require.NoError(t, err, "the embedded SPA must load")
	return shell
}

func get(t *testing.T, shell *webui.Shell, target, method string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	shell.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func assetBody(t *testing.T, shell *webui.Shell, url string) string {
	t.Helper()
	rec := get(t, shell, url, http.MethodGet)
	require.Equal(t, http.StatusOK, rec.Code, url)
	return rec.Body.String()
}

func assetURL(t *testing.T, shell *webui.Shell, plain string) string {
	t.Helper()
	hashed, ok := shell.AssetURL(plain)
	require.True(t, ok, "%s is an asset of the SPA", plain)
	return hashed
}

// The pipeline hashes every asset and rewrites the references between them, so
// the browser only ever asks for immutable URLs.
func TestLoadHashesAssetsAndRewritesReferences(t *testing.T) {
	shell := loadShell(t)

	assets := shell.Assets()
	require.NotEmpty(t, assets)
	for _, asset := range assets {
		assert.Regexp(t, hashedURL, asset, "every served asset URL carries a content hash")
		// No asset may keep a plain reference: the browser resolves those URLs,
		// and a plain one is a 404 on a working deployment.
		assert.NotRegexp(t, plainRef, string(assetBody(t, shell, asset)), "no asset keeps a plain reference: "+asset)
	}

	index := string(shell.Index())
	assert.Contains(t, index, `/assets/app.`, "the shell loads its module at a hashed URL")
	assert.Contains(t, index, `/assets/styles.`, "the shell loads its stylesheet at a hashed URL")
	assert.NotRegexp(t, plainRef, index, "the shell has no unhashed reference")

	app := assetBody(t, shell, assetURL(t, shell, "/assets/app.js"))
	assert.Contains(t, app, `from "/assets/core/router.`, "module specifiers are rewritten")
	assert.NotRegexp(t, plainRef, app, "no module keeps a plain specifier")
}

// Every route of the SPA is served the same document: deep links and browser
// refreshes render the app instead of 404ing.
func TestServeIndexForEveryRoute(t *testing.T) {
	shell := loadShell(t)
	for _, route := range []string{
		"/",
		"/runs",
		"/runs/new",
		"/runs/new?recipe=week-recap&profile=javi",
		"/runs/run-20261215T120000Z-aabbccddeeff",
		"/runs/run-20261215T120000Z-aabbccddeeff/review",
		"/runs/run-20261215T120000Z-aabbccddeeff/artifacts/dossier",
		"/no/such/route",
	} {
		rec := get(t, shell, route, http.MethodGet)
		require.Equal(t, http.StatusOK, rec.Code, route)
		assert.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"), route)
		assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"), "the shell is never cached: "+route)
		assert.Contains(t, rec.Body.String(), `<main id="main"`, route)
	}
}

// Assets are immutable: their URL carries the hash of their content.
func TestServeAssetsAreImmutable(t *testing.T) {
	shell := loadShell(t)
	for _, plain := range []string{"/assets/app.js", "/assets/styles.css", "/assets/core/router.js", "/assets/core/status.js"} {
		url := assetURL(t, shell, plain)
		rec := get(t, shell, url, http.MethodGet)
		require.Equal(t, http.StatusOK, rec.Code, url)
		assert.Equal(t, "public, max-age=31536000, immutable", rec.Header().Get("Cache-Control"), url)
		assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
		switch {
		case strings.HasSuffix(url, ".js"):
			assert.Equal(t, "text/javascript; charset=utf-8", rec.Header().Get("Content-Type"), url)
		case strings.HasSuffix(url, ".css"):
			assert.Equal(t, "text/css; charset=utf-8", rec.Header().Get("Content-Type"), url)
		}
		assert.NotEmpty(t, rec.Body.String(), url)
	}
}

// A missing asset — including a plain, unhashed one — is a real 404.
func TestMissingAssetsAreNotFound(t *testing.T) {
	shell := loadShell(t)
	for _, target := range []string{
		"/assets/app.js",
		"/assets/nope.0123456789abcdef.js",
		"/assets/core/router.ffffffffffffffff.js",
		"/assets/",
		"/assets/index.html",
	} {
		rec := get(t, shell, target, http.MethodGet)
		require.Equal(t, http.StatusNotFound, rec.Code, target)
		assert.Contains(t, rec.Body.String(), `"not_found"`, target)
		assert.NotContains(t, rec.Body.String(), "<main", "an asset 404 is not the app shell")
	}
	_, ok := shell.AssetURL("/assets/index.html")
	assert.False(t, ok, "the shell is a document, not an asset")
}

// A path the API does not own is a 404 in the API's envelope, never the shell:
// a client that misspells an endpoint must not be answered with HTML.
func TestAPIPathsAreNotFound(t *testing.T) {
	shell := loadShell(t)
	for _, target := range []string{"/api/v1/nope", "/api/"} {
		rec := get(t, shell, target, http.MethodGet)
		require.Equal(t, http.StatusNotFound, rec.Code, target)
		assert.Contains(t, rec.Body.String(), `"error"`, target)
		assert.NotContains(t, rec.Body.String(), "<main", target)
	}
}

func TestStaticErrorsAreEscapedJSON(t *testing.T) {
	// The message of a static error quotes the requested path, and the path is
	// caller-controlled: it must be escaped by the encoder, never by hand.
	shell := loadShell(t)
	for _, target := range []string{
		`/api/v1/a"b`,
		"/assets/\"onerror=alert(1)\".js",
		"/api/v1/a\\b",
	} {
		rec := get(t, shell, target, http.MethodGet)
		require.Equal(t, http.StatusNotFound, rec.Code, target)

		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		require.NoErrorf(t, json.Unmarshal(rec.Body.Bytes(), &envelope), "GET %s: %s", target, rec.Body.String())
		assert.Equal(t, "not_found", envelope.Error.Code)
		assert.Contains(t, envelope.Error.Message, "no such", target)
	}
}

func TestStaticPathsRejectWrites(t *testing.T) {
	shell := loadShell(t)
	rec := get(t, shell, "/runs/new", http.MethodPost)
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	assert.Equal(t, "GET, HEAD", rec.Header().Get("Allow"))

	head := get(t, shell, "/", http.MethodHead)
	assert.Equal(t, http.StatusOK, head.Code)
	assert.Empty(t, head.Body.String(), "HEAD answers with headers only")
}

// The app must work offline on a LAN: no asset may reference anything off this
// origin, and no document may load a third-party script or stylesheet.
func TestNoExternalReferences(t *testing.T) {
	shell := loadShell(t)
	bodies := map[string]string{"/": string(shell.Index())}
	for _, asset := range shell.Assets() {
		bodies[asset] = assetBody(t, shell, asset)
	}
	for target, body := range bodies {
		assert.NotRegexp(t, externalRef, body, target+" must not reference an external origin")
	}
}

func TestHandlerLoadsTheShell(t *testing.T) {
	handler, err := webui.Handler()
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/runs", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
}
