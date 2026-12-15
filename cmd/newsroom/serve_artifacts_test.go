package main

// Issue #178: the artifact routes over a real run.
//
// The confinement rules are unit-tested in internal/app and the transport in
// internal/webapi; this test is the end-to-end proof that a run's outputs are
// reachable through the API the UI uses — and that nothing outside the run is.

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/webapi"
)

// TestServeArtifactsOfACompletedRun is the viewer's happy path: after an
// article run succeeds, the API serves the run's own documents and refuses the
// ones it never wrote.
func TestServeArtifactsOfACompletedRun(t *testing.T) {
	h := newRunHarness(t, "pass")
	base := runServeFixture(t, h, nil)
	id := startRunAPI(t, base, h.articleURLs)
	waitForRun(t, base, id, "succeeded")

	// The viewer's map of the run.
	var list webapi.ArtifactListResponse
	res := apiGet(t, base, webapi.APIVersion+"/runs/"+id+"/artifacts", &list)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET artifacts: status = %d", res.StatusCode)
	}
	present := map[string]webapi.ArtifactFileResponse{}
	for _, file := range list.Files {
		present[file.Kind] = file
		if file.Present && strings.HasPrefix(file.Path, "/") {
			t.Errorf("%s path = %q, want a run-relative path", file.Kind, file.Path)
		}
	}
	for _, kind := range []string{"article", "sources", "dossier", "review"} {
		file, ok := present[kind]
		if !ok {
			t.Fatalf("the artifact list has no %q kind", kind)
		}
		if !file.Present || file.Size <= 0 {
			t.Errorf("%s = %+v, want a present artifact with a size", kind, file)
		}
	}
	if thread := present["thread"]; thread.Present {
		t.Errorf("thread = %+v, an article run writes no thread", thread)
	}

	// The article itself: markdown, with the run's own text.
	var article webapi.ArtifactContentResponse
	res = apiGet(t, base, webapi.APIVersion+"/runs/"+id+"/artifacts/article", &article)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET article: status = %d", res.StatusCode)
	}
	if article.Path != run.ArtifactPathArticle || article.MediaType != "text/markdown" {
		t.Errorf("article = %+v", article)
	}
	if strings.TrimSpace(article.Content) == "" {
		t.Error("the article is empty")
	}
	if !strings.Contains(article.Content, "#") {
		t.Errorf("article content does not look like markdown: %.80q", article.Content)
	}

	// The review bundle is written for every terminal run.
	var review webapi.ArtifactContentResponse
	res = apiGet(t, base, webapi.APIVersion+"/runs/"+id+"/artifacts/review", &review)
	if res.StatusCode != http.StatusOK || review.MediaType != "text/markdown" {
		t.Fatalf("GET review: status = %d, media = %q", res.StatusCode, review.MediaType)
	}

	// An artifact the run never wrote is a 404, not an empty 200.
	res = apiGet(t, base, webapi.APIVersion+"/runs/"+id+"/artifacts/thread", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("GET thread of an article run: status = %d, want 404", res.StatusCode)
	}

	// Raw download: the bytes, as an attachment.
	dlRes, err := http.Get(base + webapi.APIVersion + "/runs/" + id + "/artifacts/article?download=1") //nolint:noctx // test client
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dlRes.Body.Close() })
	if got := dlRes.Header.Get("Content-Disposition"); !strings.Contains(got, `filename="article.md"`) {
		t.Errorf("Content-Disposition = %q", got)
	}
}

// TestServeArtifactsNeverEscapeTheRun is the acceptance criterion: a traversal
// attempt on the artifact endpoint is a 404, and a document symlinked into the
// run directory from outside it is refused.
func TestServeArtifactsNeverEscapeTheRun(t *testing.T) {
	h := newRunHarness(t, "pass")
	base := runServeFixture(t, h, nil)
	id := startRunAPI(t, base, h.articleURLs)
	waitForRun(t, base, id, "succeeded")

	for _, kind := range []string{
		"..%2f..%2fmanifest.json",
		"%2e%2e%2f%2e%2e%2fconfig.yaml",
		"manifest.json",
		"../../../etc/passwd",
	} {
		res, err := http.Get(base + webapi.APIVersion + "/runs/" + id + "/artifacts/" + kind) //nolint:noctx // test client
		if err != nil {
			t.Fatal(err)
		}
		body := readAll(t, res)
		if res.StatusCode == http.StatusOK {
			t.Errorf("GET %s: status 200, body %.120q", kind, body)
		}
	}

	// A symlink planted inside the run directory, pointing at a file outside
	// the workspace: the endpoint must refuse it even though it exists.
	dir := filepath.Join(h.workspace, "runs", id)
	outside := filepath.Join(t.TempDir(), "secret.md")
	if err := os.WriteFile(outside, []byte("not this run's business"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, run.ArtifactPathArticle)
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, target); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	got := apiGet(t, base, webapi.APIVersion+"/runs/"+id+"/artifacts/article", nil)
	if got.StatusCode != http.StatusNotFound {
		t.Errorf("GET article through a symlink: status = %d, want 404", got.StatusCode)
	}
}

// readAll drains a response body for assertions.
func readAll(t *testing.T, res *http.Response) string {
	t.Helper()
	defer func() { _ = res.Body.Close() }()
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(res.Body); err != nil {
		t.Fatalf("reading body: %v", err)
	}
	return buf.String()
}
