package webapi

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/sourceimport"
)

// fakeSourceImporter records what the route handed it and answers with a
// canned result, so the tests exercise the route's contract rather than the
// archive.
type fakeSourceImporter struct {
	req   SourceImportRequest
	res   SourceImportResponse
	err   error
	calls int
	ctx   context.Context
}

func (f *fakeSourceImporter) ImportSources(_ context.Context, req SourceImportRequest) (SourceImportResponse, error) {
	f.calls++
	f.req = req
	f.ctx = context.Background()
	if f.err != nil {
		return SourceImportResponse{}, f.err
	}
	return f.res, nil
}

// sourcesServer returns a server with an import surface mounted.
func sourcesServer(t *testing.T, imp SourceImporter) (*httptest.Server, *fakeSourceImporter) {
	t.Helper()
	fake, _ := imp.(*fakeSourceImporter)
	mux := http.NewServeMux()
	MountSources(mux, baseService(), nil, imp)
	srv := httptest.NewServer(Security(SecurityPolicy{Hosts: NewHostPolicy("localhost", "127.0.0.1", "example.com")}, mux))
	t.Cleanup(srv.Close)
	return srv, fake
}

// postSources sends a batch to the import route.
func postSources(t *testing.T, srv *httptest.Server, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+APIVersion+"/sources", strings.NewReader(body))
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", APIVersion+"/sources", err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(res.Body); err != nil {
		t.Fatalf("reading the response: %v", err)
	}
	return res, buf.Bytes()
}

func TestSourceImport_ImportsABatchAndReportsTheCounts(t *testing.T) {
	imp := &fakeSourceImporter{res: SourceImportResponse{
		Origin:   "phins-news-bot",
		Accepted: 2,
		Imported: 2,
	}}
	srv, fake := sourcesServer(t, imp)

	res, body := postSources(t, srv, `{"origin":"phins-news-bot","records":[{"url":"https://e.com/a","body":"A"}]}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", res.StatusCode, body)
	}
	got := decode[SourceImportResponse](t, body)
	if got.Imported != 2 || got.Origin != "phins-news-bot" {
		t.Errorf("response = %+v", got)
	}
	if string(fake.req.Records) == "" {
		t.Error("the route did not hand the payload to the importer")
	}
	if fake.req.Origin != "phins-news-bot" {
		t.Errorf("origin = %q, want the sender's", fake.req.Origin)
	}
}

func TestSourceImport_ReportsEveryRejection(t *testing.T) {
	// A collector cannot fix its corpus without the reasons, so the rejections
	// travel back on the wire rather than being counted and dropped.
	imp := &fakeSourceImporter{res: SourceImportResponse{
		Accepted: 3,
		Imported: 1,
		Rejected: 2,
		Rejections: []RejectionResponse{
			{Position: 1, URL: "https://e.com/b", Code: "body_empty", Reason: "the record carries no body text"},
			{Position: 2, Code: "url_missing", Reason: "the record carries no url"},
		},
	}}
	srv, _ := sourcesServer(t, imp)

	res, body := postSources(t, srv, `{"origin":"bots","records":[]}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", res.StatusCode, body)
	}
	got := decode[SourceImportResponse](t, body)
	if got.Rejected != 2 || len(got.Rejections) != 2 {
		t.Fatalf("response = %+v", got)
	}
	if got.Rejections[0].Code != "body_empty" || got.Rejections[1].Code != "url_missing" {
		t.Errorf("the rejections did not survive: %+v", got.Rejections)
	}
}

func TestSourceImport_WithoutAnImportSurfaceAnswers501(t *testing.T) {
	// A newsroom with no archive configured should say so, rather than accept
	// a batch and refuse every record in it.
	mux := http.NewServeMux()
	MountWith(mux, baseService(), nil)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	res, body := post(t, srv, APIVersion+"/sources", `{"origin":"bots","records":[]}`)
	if res.StatusCode != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501 (%s)", res.StatusCode, body)
	}
}

func TestSourceImport_RefusesARequestWithNoRecords(t *testing.T) {
	imp := &fakeSourceImporter{}
	srv, fake := sourcesServer(t, imp)

	for _, body := range []string{
		`{"origin":"bots"}`,
		`{"origin":"bots","records":null}`,
		`{}`,
		``,
	} {
		res, resp := postSources(t, srv, body)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%q: status = %d, want 400 (%s)", body, res.StatusCode, resp)
		}
	}
	if fake.calls != 0 {
		t.Errorf("the importer was called %d times for a request with no records", fake.calls)
	}
}

func TestSourceImport_RefusesABodyOverTheBound(t *testing.T) {
	// A body over the bound is read one byte past it so the excess is seen: a
	// client is told how much was allowed rather than being handed a silently
	// truncated corpus.
	imp := &fakeSourceImporter{}
	srv, fake := sourcesServer(t, imp)

	req, err := http.NewRequest(http.MethodPost, srv.URL+APIVersion+"/sources",
		strings.NewReader(`{"origin":"bots","records":"`+strings.Repeat("x", MaxSourceBodyBytes+1)+`"}`))
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", res.StatusCode)
	}
	if fake.calls != 0 {
		t.Error("an over-sized body reached the importer")
	}
}

func TestSourceImport_RefusesABatchOfMoreThanOneJSONValue(t *testing.T) {
	imp := &fakeSourceImporter{}
	srv, _ := sourcesServer(t, imp)

	res, body := postSources(t, srv, `{"origin":"bots","records":[]}{"origin":"bots","records":[]}`)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", res.StatusCode, body)
	}
}

func TestSourceImport_ReportsAnImporterFailure(t *testing.T) {
	imp := &fakeSourceImporter{err: errors.New("no archive database is configured")}
	srv, _ := sourcesServer(t, imp)

	res, body := postSources(t, srv, `{"origin":"bots","records":[{"url":"https://e.com/a","body":"A"}]}`)
	if res.StatusCode == http.StatusOK {
		t.Fatalf("an importer failure was reported as a success: %s", body)
	}
	if !strings.Contains(string(body), "archive") {
		t.Errorf("the response does not carry the reason: %s", body)
	}
}

func TestSourceImport_BodyBoundIsWellAboveTheOrdinaryOne(t *testing.T) {
	// The ordinary bound is sized for recipe inputs. Article text needs far
	// more, and a route that refused the first article would be useless.
	if MaxSourceBodyBytes <= MaxBodyBytes {
		t.Errorf("the source bound (%d) is not above the ordinary bound (%d)", MaxSourceBodyBytes, MaxBodyBytes)
	}
	// The security middleware runs before the handler and refuses a body over
	// its own bound. Sized at the ordinary bound it would answer 413 for
	// every corpus, and this route's own bound would be unreachable — the
	// failure would look like a working route that rejects real material.
	if DefaultMaxBodyBytes < MaxSourceBodyBytes {
		t.Errorf("the middleware bound (%d) refuses a corpus before the handler runs (%d)",
			DefaultMaxBodyBytes, MaxSourceBodyBytes)
	}
}

// TestSourceImport_ACorpusSizedBodyReachesTheImporter is the end-to-end guard
// for the bound above: an ordinary article is far past the 64 KiB the rest of
// the API allows, and it has to arrive whole.
func TestSourceImport_ACorpusSizedBodyReachesTheImporter(t *testing.T) {
	imp := &fakeSourceImporter{}
	srv, fake := sourcesServer(t, imp)

	body := `{"origin":"bots","records":[{"url":"https://e.com/a","body":"` +
		strings.Repeat("word ", MaxBodyBytes) + `"}]}`
	if len(body) <= MaxBodyBytes {
		t.Fatalf("the fixture is only %d bytes; it must be past the ordinary bound", len(body))
	}

	res, respBody := postSources(t, srv, body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.StatusCode, respBody)
	}
	if fake.calls != 1 {
		t.Errorf("the importer was called %d times, want once", fake.calls)
	}
	if len(fake.req.Records) == 0 {
		t.Error("the importer received no records")
	}
}

// TestSourceImport_TheMiddlewareRefusesADeclaredOversizedBody keeps the coarse
// guard: the bound moved up to the largest a route accepts, it did not move
// away. The refusal comes from the middleware, and the two say different
// things, so the body of the answer is what tells them apart.
func TestSourceImport_TheMiddlewareRefusesADeclaredOversizedBody(t *testing.T) {
	imp := &fakeSourceImporter{}
	srv, fake := sourcesServer(t, imp)

	body := `{"origin":"bots","records":"` + strings.Repeat("x", MaxSourceBodyBytes+1) + `"}`
	res, respBody := postSources(t, srv, body)

	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413: %s", res.StatusCode, respBody)
	}
	if strings.Contains(string(respBody), "send the corpus in batches") {
		t.Error("the handler refused it; the middleware bound should have caught it first")
	}
	if fake.calls != 0 {
		t.Error("an unbounded body reached the importer")
	}
}

// TestSourceImport_TheHandlerRefusesAnUndeclaredOversizedBody covers the case
// the middleware cannot see: a chunked upload declares no length, so the only
// bound is the one the handler reads for itself.
func TestSourceImport_TheHandlerRefusesAnUndeclaredOversizedBody(t *testing.T) {
	imp := &fakeSourceImporter{}
	srv, fake := sourcesServer(t, imp)

	req, err := http.NewRequest(http.MethodPost, srv.URL+APIVersion+"/sources",
		strings.NewReader(`{"origin":"bots","records":"`+strings.Repeat("x", MaxSourceBodyBytes+1)+`"}`))
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	// Chunked: the transport sends no Content-Length, so the middleware has
	// nothing to compare and the handler is the only bound.
	req.TransferEncoding = []string{"chunked"}
	req.ContentLength = -1

	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	got := new(bytes.Buffer)
	if _, err := got.ReadFrom(res.Body); err != nil {
		t.Fatalf("reading the answer: %v", err)
	}

	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413: %s", res.StatusCode, got.String())
	}
	if !strings.Contains(got.String(), "send the corpus in batches") {
		t.Errorf("the refusal does not say what to do: %s", got.String())
	}
	if fake.calls != 0 {
		t.Error("an over-sized body reached the importer")
	}
}

var _ SourceImporter = (*fakeSourceImporter)(nil)

// guard keeps sourceimport referenced so the contract stays pinned to it.
var _ = sourceimport.RecordVersion
