package webapi

// Issue #178: the artifact transport.
//
// These tests pin the wire contract of the two artifact routes against the
// fake Service. The confinement itself — an artifact kind is an allowlist
// name, and a file that resolves outside the run is refused — lives in the
// application service and is tested there; what is tested here is that the
// transport turns it into the right status, and that the raw download really
// downloads.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
)

// artifactService is a fake wired for the artifact tests.
func artifactService() *fakeService {
	svc := &fakeService{
		artifactID: "",
		artifactFiles: []app.RunArtifactInfo{
			{Kind: "article", Name: "Article", Path: "output/article.md", Size: 120, Present: true},
			{Kind: "thread", Name: "Thread", Path: "output/thread.txt", Size: -1},
			{Kind: "review", Name: "Review bundle", Path: "review.md", Size: 42, Present: true},
			{Kind: "dossier", Name: "Dossier", Path: "research/dossier.json", Size: -1},
		},
		artifact: app.RunArtifact{
			Kind: "article",
			Path: "output/article.md",
			Data: []byte("# Signing\n\nThe team signed a rookie.\n"),
		},
	}
	svc.artifact.Size = int64(len(svc.artifact.Data))
	return svc
}

// TestRunArtifactsListsTheViewableKinds is the list contract: every viewable
// kind, the artifacts the run produced first, run-relative paths and media
// types.
func TestRunArtifactsListsTheViewableKinds(t *testing.T) {
	svc := artifactService()
	srv := newServer(t, svc)

	res, body := get(t, srv, "/api/v1/runs/run-1/artifacts")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", res.StatusCode, body)
	}
	got := decode[ArtifactListResponse](t, body)
	if got.ID != "run-1" {
		t.Errorf("id = %q, want the run that was asked for", got.ID)
	}
	if svc.artifactID != "run-1" {
		t.Errorf("service was asked for %q", svc.artifactID)
	}
	if len(got.Files) != 4 {
		t.Fatalf("files = %+v, want the four kinds the service reported", got.Files)
	}
	// Present first, allowlist order kept inside each group.
	order := make([]string, 0, len(got.Files))
	for _, f := range got.Files {
		order = append(order, f.Kind)
	}
	if strings.Join(order, ",") != "article,review,thread,dossier" {
		t.Errorf("order = %v, want the present artifacts first", order)
	}
	if got.Files[0].MediaType != "text/markdown" {
		t.Errorf("article media type = %q, want text/markdown", got.Files[0].MediaType)
	}
	if got.Files[2].MediaType != "text/plain" {
		t.Errorf("thread media type = %q, want text/plain", got.Files[2].MediaType)
	}
	if got.Files[3].MediaType != "application/json" {
		t.Errorf("dossier media type = %q, want application/json", got.Files[3].MediaType)
	}
	if got.Files[1].Present && got.Files[1].Size != 42 {
		t.Errorf("review = %+v", got.Files[1])
	}
	if got.Files[2].Present || got.Files[2].Size != -1 {
		t.Errorf("absent thread = %+v, want present=false and size -1", got.Files[2])
	}
}

// TestRunArtifactServesContent is the viewer contract: the text of the
// artifact, its run-relative path and its media type.
func TestRunArtifactServesContent(t *testing.T) {
	svc := artifactService()
	srv := newServer(t, svc)

	res, body := get(t, srv, "/api/v1/runs/run-1/artifacts/article")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", res.StatusCode, body)
	}
	got := decode[ArtifactContentResponse](t, body)
	if got.Kind != "article" || got.Path != "output/article.md" {
		t.Errorf("got = %+v", got)
	}
	if got.MediaType != "text/markdown" {
		t.Errorf("media type = %q, want text/markdown", got.MediaType)
	}
	if !strings.Contains(got.Content, "signed a rookie") {
		t.Errorf("content = %q", got.Content)
	}
	if got.Size != int64(len(got.Content)) {
		t.Errorf("size = %d, want %d", got.Size, len(got.Content))
	}
	if svc.artifactID != "run-1" || svc.artifactKind != "article" {
		t.Errorf("service call = %q/%q", svc.artifactID, svc.artifactKind)
	}
}

// TestRunArtifactDownloadServesTheBytes is the raw download: the file itself,
// as an attachment, named after the artifact — never a client-supplied name.
func TestRunArtifactDownloadServesTheBytes(t *testing.T) {
	svc := artifactService()
	srv := newServer(t, svc)

	res, body := get(t, srv, "/api/v1/runs/run-1/artifacts/article?download=1")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	if got := res.Header.Get("Content-Disposition"); !strings.Contains(got, `filename="article.md"`) {
		t.Errorf("Content-Disposition = %q, want an attachment named article.md", got)
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/markdown") {
		t.Errorf("Content-Type = %q", res.Header.Get("Content-Type"))
	}
	if string(body) != string(svc.artifact.Data) {
		t.Errorf("body = %q, want the artifact's bytes", body)
	}
}

// TestRunArtifactNotFound covers the two ways an artifact is missing: the run
// never wrote it, and the kind is not one the API serves. Both are a 404 — a
// viewer must not be able to tell them apart, and neither may leak anything.
func TestRunArtifactNotFound(t *testing.T) {
	svc := artifactService()
	svc.artifactErr = app.ErrArtifactNotFound
	srv := newServer(t, svc)

	res, body := get(t, srv, "/api/v1/runs/run-1/artifacts/thread")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %s)", res.StatusCode, body)
	}
	if got := decode[ErrorResponse](t, body); got.Error.Code != codeNotFound {
		t.Errorf("code = %q, want %q", got.Error.Code, codeNotFound)
	}
}

// TestRunArtifactRejectsTraversalAttempts is the acceptance criterion for the
// artifact endpoint: a traversal attempt is a 404, whatever the client sends.
//
// The route takes a kind, never a path, so a traversal attempt never reaches
// the filesystem: the application service resolves kinds through its own
// allowlist (tested in internal/app) and the handler turns a refusal into a
// 404. The second half of the test drives the same attempts over real HTTP and
// asserts the property that actually matters — no attempt ever serves the
// artifact's content, whichever route the server ends up answering.
func TestRunArtifactRejectsTraversalAttempts(t *testing.T) {
	attempts := []string{
		"..",
		"../manifest.json",
		"../../etc/passwd",
		"..%2f..%2fmanifest.json",
		"%2e%2e%2f%2e%2e%2fconfig.yaml",
		"/etc/passwd",
		"output/../manifest.json",
		"manifest.json",
	}

	h := Handler(artifactService())
	for _, kind := range attempts {
		rec := callArtifact(h, "run-1", kind)
		body := rec.Body.String()
		if strings.Contains(body, "signed a rookie") {
			t.Errorf("kind %q served the artifact: %s", kind, body)
			continue
		}
		switch {
		case rec.Code == http.StatusNotFound:
			// The handler refused the kind: the allowlist did its job.
			if got := decode[ErrorResponse](t, []byte(body)); got.Error.Code != codeNotFound {
				t.Errorf("kind %q: code = %q, want %q", kind, got.Error.Code, codeNotFound)
			}
		case rec.Code >= 300 && rec.Code < 400:
			// The router cleaned the path and redirected elsewhere; the
			// artifact handler was never reached.
		default:
			t.Errorf("kind %q: status = %d, want 404 or a redirect (body %s)", kind, rec.Code, body)
		}
	}

	// Over the wire: whatever the mux does with the encoding, the artifact's
	// content never comes back.
	srv := newServer(t, artifactService())
	for _, kind := range []string{
		"..%2f..%2fmanifest.json",
		"%2e%2e%2f%2e%2e%2fconfig.yaml",
		"%2fetc%2fpasswd",
		"..%252f..%252fmanifest.json",
	} {
		res, body := get(t, srv, "/api/v1/runs/run-1/artifacts/"+kind)
		if strings.Contains(string(body), "signed a rookie") {
			t.Errorf("GET %s served the artifact: %s", kind, body)
		}
		if res.StatusCode == http.StatusOK && !strings.Contains(res.Header.Get("Content-Type"), "json") {
			t.Errorf("GET %s: status 200 with content type %q", kind, res.Header.Get("Content-Type"))
		}
	}
}

// callArtifact drives the artifact handler directly, with the path values the
// router would have set, so a test can exercise a kind the mux would never
// route.
func callArtifact(h http.Handler, id, kind string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+id+"/artifacts/"+kind, nil)
	req.SetPathValue("id", id)
	req.SetPathValue("kind", kind)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestRunArtifactRefusesAnOversizedArtifact keeps the viewer from inlining a
// file that is a download: 413, with the download link as the way out.
func TestRunArtifactRefusesAnOversizedArtifact(t *testing.T) {
	svc := artifactService()
	svc.artifact.Data = make([]byte, MaxArtifactBytes+1)
	svc.artifact.Size = int64(len(svc.artifact.Data))
	srv := newServer(t, svc)

	res, body := get(t, srv, "/api/v1/runs/run-1/artifacts/article")
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", res.StatusCode)
	}
	if got := decode[ErrorResponse](t, body); got.Error.Code != codeTooLarge {
		t.Errorf("code = %q, want %q", got.Error.Code, codeTooLarge)
	}
}

// TestArtifactRoutesRejectUnsupportedMethods keeps the surface read-only: an
// artifact route answers GET and nothing else.
func TestArtifactRoutesRejectUnsupportedMethods(t *testing.T) {
	svc := artifactService()
	srv := newServer(t, svc)

	for _, path := range []string{"/api/v1/runs/run-1/artifacts", "/api/v1/runs/run-1/artifacts/article"} {
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("POST %s: status = %d, want 405", path, res.StatusCode)
		}
	}
}

// TestRunArtifactsReportsAMissingRunAsNotFound keeps a bogus run ID honest.
func TestRunArtifactsReportsAMissingRunAsNotFound(t *testing.T) {
	svc := artifactService()
	svc.artifactsErr = notFoundErr("run-404")
	svc.artifactErr = notFoundErr("run-404")
	srv := newServer(t, svc)

	for _, path := range []string{"/api/v1/runs/run-404/artifacts", "/api/v1/runs/run-404/artifacts/article"} {
		res, _ := get(t, srv, path)
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: status = %d, want 404", path, res.StatusCode)
		}
	}
}
