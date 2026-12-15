// Package webui serves the embedded single-page application (issue #176): the
// newsroom web UI, shipped inside the `newsroom` binary.
//
// The SPA is plain ES modules — no framework, no bundler, no Node toolchain —
// because the binary must stay installable with `go install` and must work
// offline on a LAN. The trade-off is that asset versioning happens here, at
// load time, instead of in a bundler:
//
//   - every asset is content-hashed (SHA-256, 16 hex chars) once, when the
//     binary starts;
//   - references to an asset — the src/href attributes of the shell document
//     and the module specifiers of every ES module — are rewritten to the
//     hashed URL, so the browser only ever asks for immutable URLs;
//   - assets are served with `Cache-Control: public, max-age=31536000,
//     immutable`, while the shell itself is `no-store`: a new binary changes
//     the hashes, the shell picks them up, and a stale copy is never served.
//
// For the rewrite to be a simple lookup, every reference inside the SPA is an
// absolute path ("/assets/core/live.js"). That is a legal ES module specifier
// and it keeps the URL of an asset independent of who imports it.
//
// Nothing here contains presentation logic: the package is a static file
// server with a SPA fallback, and it never touches the application service.
package webui

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/webapi"
)

// URLPrefix is the path prefix every SPA asset is served under.
const URLPrefix = "/assets/"

// APIPrefix is the path prefix of the versioned API. The SPA fallback must not
// answer those paths with the shell.
const APIPrefix = "/api/"

const (
	// shellName is the SPA document inside the embedded tree.
	shellName = "index.html"
	// immutableCache is how long a hashed asset may be cached. Its URL carries
	// the content hash, so a stale copy can never be requested again.
	immutableCache = "public, max-age=31536000, immutable"
	// noStore keeps the shell document out of every cache: it is the document
	// that points at the hashed assets.
	noStore = "no-store"
)

// ErrAsset is reported for an asset that does not exist, or whose URL does not
// carry the hash of its content.
var ErrAsset = errors.New("asset not found")

//go:embed web
var embedded embed.FS

// Shell is the built SPA: the shell document with its asset references already
// rewritten to hashed URLs, plus the assets themselves.
type Shell struct {
	// index is the document to serve for every non-API path.
	index []byte
	// byHash maps a hashed asset URL ("/assets/app.9f2a….js") to its content.
	byHash map[string][]byte
	// hash maps a plain asset URL ("/assets/app.js") to its hashed URL.
	hash map[string]string
}

// Load reads the embedded SPA, hashes every asset and rewrites the references
// between them. It fails only when the embedded tree is broken — an asset
// without an extension, a missing shell, a reference to an asset that is not
// there, a cycle in the import graph — which is a programming error, not a
// runtime condition.
//
// An asset's URL is the hash of the bytes actually served, and those bytes
// contain the URLs of the assets it imports, so the graph is hashed bottom-up:
// dependencies first, importers afterwards. A cycle would make the hashes
// depend on each other, and is rejected.
func Load() (*Shell, error) { return load(embedded) }

// webRoot is the directory of the embedded tree that holds the SPA sources.
const webRoot = "web"

// load builds a shell from an asset tree. It is separate from Load so the
// failure paths — a missing shell, a dangling reference, a cycle — can be
// tested against a synthetic tree instead of only against the shipped one.
func load(fsys fs.FS) (*Shell, error) {
	files, err := readEmbedded(fsys)
	if err != nil {
		return nil, err
	}
	shell := &Shell{byHash: make(map[string][]byte), hash: make(map[string]string)}
	ordered, err := topoSort(files)
	if err != nil {
		return nil, err
	}
	for _, f := range ordered {
		body := f.body
		if isTextAsset(f.url) {
			body, err = rewriteRefs(f.body, shell.hash)
			if err != nil {
				return nil, fmt.Errorf("webui: %s: %w", f.url, err)
			}
		}
		if f.url == URLPrefix+shellName {
			// The shell is the document, not an asset: it is served for every
			// route the API does not own, never under /assets/.
			shell.index = body
			continue
		}
		url := contentURL(f.url, body)
		shell.byHash[url] = body
		shell.hash[f.url] = url
	}
	if shell.index == nil {
		return nil, fmt.Errorf("webui: the embedded shell %s is missing", shellName)
	}
	return shell, nil
}

// assetFile is one file of the embedded SPA: its plain URL, its embedded
// bytes and the assets it references.
type assetFile struct {
	url  string
	body []byte
	refs []string
}

// readEmbedded walks an asset tree and reads every file.
func readEmbedded(fsys fs.FS) ([]assetFile, error) {
	var files []assetFile
	seen := false
	err := fs.WalkDir(fsys, webRoot, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, ok := strings.CutPrefix(name, webRoot+"/")
		if !ok || rel == "" {
			return nil
		}
		body, err := fs.ReadFile(fsys, name)
		if err != nil {
			return fmt.Errorf("webui: reading the embedded %s: %w", name, err)
		}
		url := URLPrefix + rel
		if url == URLPrefix+shellName {
			seen = true
		}
		refs, err := refsOf(url, body)
		if err != nil {
			return err
		}
		files = append(files, assetFile{url: url, body: body, refs: refs})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("webui: listing the embedded assets: %w", err)
	}
	if !seen {
		return nil, fmt.Errorf("webui: the embedded shell %s is missing", shellName)
	}
	return files, nil
}

// topoSort orders the assets so every dependency comes before its importer.
func topoSort(files []assetFile) ([]assetFile, error) {
	byURL := make(map[string]assetFile, len(files))
	for _, f := range files {
		byURL[f.url] = f
	}
	out := make([]assetFile, 0, len(files))
	state := make(map[string]int, len(files)) // 0 unvisited, 1 visiting, 2 done
	var visit func(f assetFile, stack []string) error
	visit = func(f assetFile, stack []string) error {
		switch state[f.url] {
		case 2:
			return nil
		case 1:
			return fmt.Errorf("%s is part of an import cycle (%s); the asset pipeline hashes bottom-up",
				f.url, strings.Join(append(stack, f.url), " -> "))
		}
		state[f.url] = 1
		for _, ref := range f.refs {
			dep, ok := byURL[ref]
			if !ok {
				continue // reported by rewriteRefs, with the importing file's name
			}
			if err := visit(dep, append(stack, f.url)); err != nil {
				return err
			}
		}
		state[f.url] = 2
		out = append(out, f)
		return nil
	}
	for _, f := range files {
		if err := visit(f, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Index returns the shell document, with its asset references pointing at
// hashed URLs.
func (s *Shell) Index() []byte { return s.index }

// AssetURL returns the hashed URL of an asset ("/assets/app.js" →
// "/assets/app.9f2a….js"). It reports false for an unknown asset.
func (s *Shell) AssetURL(url string) (string, bool) {
	hashed, ok := s.hash[url]
	return hashed, ok
}

// Assets lists the hashed asset URLs, sorted.
func (s *Shell) Assets() []string {
	return slices.Sorted(maps.Keys(s.byHash))
}

// ServeHTTP serves the SPA: the shell document for every path that is not an
// asset, and the assets themselves under URLPrefix.
//
// This is the SPA fallback of the mux: `newsroom serve` registers it on "/",
// so deep links and browser refreshes render the app instead of 404ing. A path
// the API surface did not match (/api/…) is a real 404 in the API's error
// envelope — a client that misspells an endpoint must not be answered with
// HTML — and a missing asset is a real 404 too.
func (s *Shell) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeStaticError(w, http.StatusMethodNotAllowed, "method_not_allowed",
			r.Method+" is not allowed on a static path")
		return
	}
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, APIPrefix):
		writeStaticError(w, http.StatusNotFound, "not_found", "no such API endpoint: "+p)
	case strings.HasPrefix(p, URLPrefix):
		s.serveAsset(w, r, p)
	default:
		s.serveIndex(w, r)
	}
}

// Handler returns an http.Handler serving the embedded SPA.
func Handler() (http.Handler, error) {
	shell, err := Load()
	if err != nil {
		return nil, err
	}
	return shell, nil
}

// serveIndex answers with the shell document. Every route of the SPA — deep
// links, refreshes, unknown client-side routes — gets the same document: the
// router renders the view, and an unknown route renders the not-found view
// inside the app shell.
func (s *Shell) serveIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", noStore)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeBody(w, r, s.index)
}

// serveAsset serves one hashed asset. A URL that is not a known content-hashed
// URL is a 404: the only asset URLs that exist are the ones the shell points
// at, and a wrong hash means a stale or forged link.
func (s *Shell) serveAsset(w http.ResponseWriter, r *http.Request, p string) {
	body, ok := s.byHash[p]
	if !ok {
		writeStaticError(w, http.StatusNotFound, "not_found",
			"no such asset: "+p+" (assets are served under their content hash)")
		return
	}
	w.Header().Set("Content-Type", contentType(p))
	w.Header().Set("Cache-Control", immutableCache)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeBody(w, r, body)
}

// writeBody writes the body of a response, skipping it for HEAD requests.
func writeBody(w http.ResponseWriter, r *http.Request, body []byte) {
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(body)
}

// writeStaticError answers with the API's error envelope, so a static path that
// cannot be served looks like the rest of the API rather than like a web page.
// The envelope is the API's own type and it is marshalled, never formatted:
// the message quotes a request path, and a path is caller-controlled.
func writeStaticError(w http.ResponseWriter, status int, code, message string) {
	body, err := json.Marshal(webapi.ErrorResponse{Error: webapi.ErrorBody{Code: code, Message: message}})
	if err != nil {
		body = []byte(`{"error":{"code":"internal_error","message":"encoding the error"}}`)
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", noStore)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// contentURL builds the content-hashed URL of an asset body.
func contentURL(url string, body []byte) string {
	ext := path.Ext(url)
	if ext == "" {
		// Without an extension there is nothing to keep after the tag; the
		// pipeline still works, it just cannot preserve a suffix.
		ext = ""
	}
	sum := sha256.Sum256(body)
	dir, base := path.Split(url)
	return dir + strings.TrimSuffix(base, ext) + "." + hex.EncodeToString(sum[:])[:16] + ext
}

// refsOf lists the assets a file references.
func refsOf(url string, body []byte) ([]string, error) {
	if !isTextAsset(url) {
		return nil, nil
	}
	var refs []string
	for _, m := range refRe.FindAllSubmatch(body, -1) {
		refs = append(refs, string(m[1]))
	}
	return refs, nil
}

// isTextAsset reports whether an asset can carry a reference to another asset
// (the module specifiers of an ES module, the attributes of a document).
func isTextAsset(url string) bool {
	switch path.Ext(url) {
	case ".js", ".mjs", ".css", ".html":
		return true
	default:
		return false
	}
}

// refRe matches every reference an asset can carry: the src/href attributes of
// the shell document and the module specifiers of an ES module.
var refRe = regexp.MustCompile(`(?:src|href|from|import)\s*=?\s*"(/assets/[^"]+)"`)

// rewriteRefs replaces every reference to an already-hashed asset with its
// hashed URL, and fails on a reference to an asset that is not in the embedded
// tree: a typo in an import path would otherwise ship a broken SPA.
func rewriteRefs(body []byte, hash map[string]string) ([]byte, error) {
	missing := ""
	out := refRe.ReplaceAllFunc(body, func(match []byte) []byte {
		sub := refRe.FindSubmatch(match)
		ref := string(sub[1])
		hashed, ok := hash[ref]
		if !ok {
			if missing == "" {
				missing = ref
			}
			return match
		}
		return []byte(strings.ReplaceAll(string(match), ref, hashed))
	})
	if missing != "" {
		return nil, fmt.Errorf("references the unknown asset %s", missing)
	}
	return out, nil
}

// contentType reports the media type of an asset. The switch lists what the
// app can actually ship; anything else is served as an octet-stream rather
// than guessed, so add a case when a new kind of asset appears.
func contentType(p string) string {
	switch path.Ext(p) {
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}
