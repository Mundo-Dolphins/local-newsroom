package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
	"github.com/spf13/cobra"
)

// fakeEmbeddingServer answers the embeddings endpoint with a deterministic
// vector, so an end-to-end test can run the whole archive pipeline without an
// embedding service.
//
// The vector is derived from the input text so two different chunks get
// different vectors: a fake that returned the same vector for everything would
// pass a test that a real embedder could not.
func fakeEmbeddingServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/embeddings") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Model  string   `json:"model"`
			Inputs []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data := make([]map[string]any, 0, len(req.Inputs))
		for i, in := range req.Inputs {
			vec := make([]float32, 8)
			for j := range vec {
				if j < len(in) {
					vec[j] = float32(in[j]) / 128
				}
			}
			data = append(data, map[string]any{
				"object":    "embedding",
				"index":     i,
				"embedding": vec,
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"model":  req.Model,
			"data":   data,
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// runArchive executes "newsroom archive …" against a throwaway database and
// returns its output.
func runArchive(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newArchiveRootCmd()
	cmd.SetContext(context.Background())
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)

	// The archive commands print through fmt.Printf rather than through the
	// command's writer, so the test has to capture the process's stdout too.
	stdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	execErr := cmd.Execute()
	_ = w.Close()
	os.Stdout = stdout

	captured, readErr := io.ReadAll(r)
	_ = r.Close()
	if readErr != nil {
		t.Fatalf("reading the captured output: %v", readErr)
	}
	return out.String() + string(captured), execErr
}

// newArchiveRootCmd builds a fresh command tree.
//
// The archive commands write into package-level flag variables, so a test that
// reused the tree built at init would inherit the previous test's database path
// and flags.
func newArchiveRootCmd() *cobra.Command {
	// The archive flags are package-level and persist between commands, so a
	// test that reused them would inherit the previous test's database path,
	// output format and embedding endpoint.
	aFlags.dbPath = getDefaultArchivePath()
	aFlags.embeddingBaseURL = getEnvOrDefault("EMBEDDING_BASE_URL", "http://localhost:8000/v1")
	aFlags.embeddingModel = getEnvOrDefault("EMBEDDING_MODEL", "all-MiniLM-L6-v2")
	aFlags.embeddingAPIKey = ""
	aFlags.embeddingTimeout = 30
	aFlags.topK = 10
	aFlags.rerankEnabled = false
	aFlags.rerankModel = ""
	aFlags.format = "text"
	aaFlags.targetChunkSize = 300
	aaFlags.maxChunkSize = 500
	aaFlags.overlapRatio = 0.1

	importCmdFlags.file = ""
	importCmdFlags.origin = ""
	importCmdFlags.recordFormat = "auto"
	importCmdFlags.dryRun = false
	importCmdFlags.noEmbed = false
	importCmdFlags.progress = false
	importCmdFlags.maxRejections = 20
	return rootCmd
}

func TestArchiveImport_ThenSearchFindsTheImportedMaterial(t *testing.T) {
	// The acceptance criterion of issue #248: material imported from another
	// service is reachable by the newsroom's own search.
	srv := fakeEmbeddingServer(t)
	db := filepath.Join(t.TempDir(), "imported.db")
	records := filepath.Join(t.TempDir(), "corpus.ndjson")

	body := "The Miami Dolphins traded their second round pick for a veteran linebacker on Tuesday."
	writeImportFile(t, records, `{"url":"https://example.com/trade","title":"Dolphins trade a pick",`+
		`"published_at":"2026-12-16T08:30:00Z","body":"`+body+`","source_type":"rss"}`+"\n")

	out, err := runArchive(t, "archive", "import",
		"--db-path", db,
		"--file", records,
		"--origin", "phins-news-bot",
		"--embedding-base-url", srv.URL,
		"--format", "json",
	)
	if err != nil {
		t.Fatalf("import failed: %v\n%s", err, out)
	}

	var res sourceimportResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("the import did not report JSON: %v\n%s", err, out)
	}
	if res.Imported != 1 || res.Rejections != nil && len(*res.Rejections) > 0 {
		t.Fatalf("import result = %+v", res)
	}

	// The article is in the archive under a URL-derived identity.
	store, err := archive.NewSQLiteStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close() //nolint:errcheck

	doc, err := store.GetDocument(context.Background(), archive.ImportedDocumentID("https://example.com/trade"))
	if err != nil {
		t.Fatalf("the imported document is not in the archive: %v", err)
	}
	if doc.SourceProvenance.Origin != "phins-news-bot" {
		t.Errorf("origin = %q, want the collecting service", doc.SourceProvenance.Origin)
	}
	if doc.ChunkCount == 0 {
		t.Error("the imported document produced no chunks")
	}

	// And newsroom archive search finds it.
	searchOut, err := runArchive(t, "archive", "search",
		"--db-path", db,
		"--query", "Dolphins trade a pick",
		"--embedding-base-url", srv.URL,
		"--format", "json",
	)
	if err != nil {
		t.Fatalf("search failed: %v\n%s", err, searchOut)
	}
	if !strings.Contains(searchOut, "example.com/trade") {
		t.Errorf("the search did not find the imported article:\n%s", searchOut)
	}
}

func TestArchiveImport_ReImportingTheSameURLUpdatesRatherThanDuplicates(t *testing.T) {
	db := filepath.Join(t.TempDir(), "imported.db")
	records := filepath.Join(t.TempDir(), "corpus.ndjson")

	for _, body := range []string{
		"The first version of the article, with one sentence.",
		"The corrected version of the article, with two sentences and more detail.",
	} {
		writeImportFile(t, records, `{"url":"https://example.com/a","title":"A","body":"`+body+`"}`+"\n")
		out, err := runArchive(t, "archive", "import",
			"--db-path", db,
			"--file", records,
			"--origin", "phins-news-bot",
			"--no-embed",
			"--format", "json",
		)
		if err != nil {
			t.Fatalf("import failed: %v\n%s", err, out)
		}
	}

	store, err := archive.NewSQLiteStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close() //nolint:errcheck

	docs, err := store.ListDocuments(context.Background(), 100)
	if err != nil {
		t.Fatalf("ListDocuments: %v", err)
	}
	if len(docs) != 1 {
		t.Fatalf("the archive holds %d documents for one URL, want 1", len(docs))
	}
	if !strings.Contains(docs[0].PlainText, "corrected") {
		t.Errorf("the document still holds the first version: %q", docs[0].PlainText)
	}
}

func TestArchiveImport_ReportsAMalformedRecordAndImportsTheRest(t *testing.T) {
	db := filepath.Join(t.TempDir(), "imported.db")
	records := filepath.Join(t.TempDir(), "corpus.ndjson")

	writeImportFile(t, records, strings.Join([]string{
		`{"url":"https://example.com/good","title":"Good","body":"A perfectly good article."}`,
		`{"title":"no url here","body":"Body"}`,
		`{"url":"https://example.com/empty","body":"   "}`,
	}, "\n")+"\n")

	out, err := runArchive(t, "archive", "import",
		"--db-path", db,
		"--file", records,
		"--origin", "phins-news-bot",
		"--no-embed",
	)
	if err != nil {
		t.Fatalf("a malformed record failed the import: %v\n%s", err, out)
	}

	for _, want := range []string{"1 record(s)", "1 new", "2 record(s) were not imported", "url_missing", "body_empty"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output does not mention %q:\n%s", want, out)
		}
	}

	store, err := archive.NewSQLiteStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close() //nolint:errcheck
	docs, err := store.ListDocuments(context.Background(), 100)
	if err != nil {
		t.Fatalf("ListDocuments: %v", err)
	}
	if len(docs) != 1 {
		t.Errorf("the archive holds %d documents, want the one good record", len(docs))
	}
}

func TestArchiveImport_WithoutAnOriginRefusesToWrite(t *testing.T) {
	// The origin may come from the payload — an envelope declares it once for
	// the batch — so the refusal happens after the file is read. What must not
	// happen is a document written with a blank provenance field.
	db := filepath.Join(t.TempDir(), "x.db")
	records := filepath.Join(t.TempDir(), "corpus.ndjson")
	writeImportFile(t, records, `{"url":"https://example.com/a","body":"Body"}`+"\n")

	_, err := runArchive(t, "archive", "import", "--db-path", db, "--file", records, "--no-embed")
	if err == nil {
		t.Fatal("an import with no origin service succeeded")
	}
	if !strings.Contains(err.Error(), "--origin") {
		t.Errorf("the error does not say what to do: %v", err)
	}
	if _, statErr := os.Stat(db); !os.IsNotExist(statErr) {
		t.Error("a refused import created the archive database")
	}
}

// TestArchiveImport_TakesTheOriginFromTheEnvelope keeps a collector that has
// already named itself in the file from having to repeat it on the command
// line: the same corpus imports the same way either way.
func TestArchiveImport_TakesTheOriginFromTheEnvelope(t *testing.T) {
	db := filepath.Join(t.TempDir(), "envelope.db")
	file := filepath.Join(t.TempDir(), "corpus.json")
	writeImportFile(t, file, `{"version":1,"origin":"phins-news-bot","records":[`+
		`{"url":"https://example.com/a","title":"A","body":"The body of the article."}]}`)

	out, err := runArchive(t, "archive", "import", "--db-path", db, "--file", file, "--no-embed")
	if err != nil {
		t.Fatalf("import failed: %v\n%s", err, out)
	}

	store, err := archive.NewSQLiteStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()
	doc, err := store.GetDocument(context.Background(), archive.ImportedDocumentID("https://example.com/a"))
	if err != nil {
		t.Fatalf("GetDocument: %v", err)
	}
	if doc.SourceProvenance.Origin != "phins-news-bot" {
		t.Errorf("origin = %q, want the origin the payload declared", doc.SourceProvenance.Origin)
	}
}

func TestArchiveImport_DryRunWritesNothing(t *testing.T) {
	db := filepath.Join(t.TempDir(), "imported.db")
	records := filepath.Join(t.TempDir(), "corpus.ndjson")
	writeImportFile(t, records, `{"url":"https://example.com/a","body":"Body"}`+"\n")

	out, err := runArchive(t, "archive", "import",
		"--db-path", db,
		"--file", records,
		"--origin", "phins-news-bot",
		"--no-embed",
		"--dry-run",
	)
	if err != nil {
		t.Fatalf("import failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Would import 1 record(s)") {
		t.Errorf("the dry run did not say what it would do:\n%s", out)
	}
	if _, err := os.Stat(db); err == nil {
		t.Error("a dry run created a database")
	}
}

func writeImportFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing the record file: %v", err)
	}
}

// sourceimportResult mirrors the import result for the test's assertions.
type sourceimportResult struct {
	Accepted   int `json:"accepted"`
	Imported   int `json:"imported"`
	Updated    int `json:"updated"`
	Unchanged  int `json:"unchanged"`
	Rejections *[]struct {
		Code string `json:"code"`
	} `json:"rejections"`
}
