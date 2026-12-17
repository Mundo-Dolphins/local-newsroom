package sourceimport

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
	"github.com/Mundo-Dolphins/local-newsroom/internal/chunker"
	"github.com/Mundo-Dolphins/local-newsroom/internal/embedding"
)

// fakeEmbedder records the batches it was asked for, so a test can assert on
// what was embedded rather than only on that something was.
type fakeEmbedder struct {
	batches [][]string
	vectors map[int][]float32
	err     error
	calls   int
}

func (f *fakeEmbedder) Embed(_ context.Context, req embedding.Request) ([]embedding.Embedding, error) {
	f.calls++
	f.batches = append(f.batches, append([]string(nil), req.Inputs...))
	if f.err != nil {
		return nil, f.err
	}
	out := make([]embedding.Embedding, 0, len(req.Inputs))
	for i, in := range req.Inputs {
		vec := []float32{float32(len(in)), float32(f.calls)}
		if f.vectors != nil {
			if v, ok := f.vectors[i]; ok {
				vec = v
			}
		}
		out = append(out, embedding.Embedding{Index: i, Vector: vec, ModelUsed: "test-model"})
	}
	return out, nil
}

func testChunker(t *testing.T) *chunker.Chunker {
	t.Helper()
	c, err := chunker.New(chunker.DefaultConfig())
	if err != nil {
		t.Fatalf("chunker: %v", err)
	}
	return c
}

func newImporter(t *testing.T, store archive.Store, emb embedding.Embedder) *Importer {
	t.Helper()
	return &Importer{
		Store:          store,
		Chunker:        testChunker(t),
		Embedder:       emb,
		EmbeddingModel: "test-model",
		Clock:          func() time.Time { return time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) },
		EmbedBatchSize: 2,
	}
}

func TestImport_WritesADocumentWithTheImportedProvenance(t *testing.T) {
	store := archive.NewFakeStore()
	im := newImporter(t, store, &fakeEmbedder{})

	batch, err := Parse([]byte(`{"url":"https://e.com/a","title":"Dolphins trade a pick",`+
		`"body":"The body of the article.","published_at":"2026-12-16 08:30:00",`+
		`"source_type":"rss","tags":["mia","nfl"]}`), FormatAuto, "phins-news-bot")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	res, err := im.Import(context.Background(), batch, false)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.Imported != 1 || res.Updated != 0 || res.Unchanged != 0 {
		t.Fatalf("result = %+v, want one imported document", res)
	}

	docs := store.GetDocuments()
	if len(docs) != 1 {
		t.Fatalf("the archive holds %d documents, want 1", len(docs))
	}
	doc := docs[0]

	if doc.StableID != archive.ImportedDocumentID("https://e.com/a") {
		t.Errorf("stable id = %q, want the URL-derived id %q", doc.StableID, archive.ImportedDocumentID("https://e.com/a"))
	}
	prov := doc.SourceProvenance
	if prov.Origin != "phins-news-bot" {
		t.Errorf("origin = %q, want the collecting service", prov.Origin)
	}
	if prov.PublishedAt != "2026-12-16 08:30:00" {
		t.Errorf("published_at = %q, want the publisher's date", prov.PublishedAt)
	}
	if doc.ArchivedAt.IsZero() || !prov.RetrievedAt.Equal(doc.ArchivedAt) {
		t.Errorf("the import time was not recorded: retrieved %v archived %v", prov.RetrievedAt, doc.ArchivedAt)
	}
	if prov.SourceURL != "https://e.com/a" {
		t.Errorf("source_url = %q", prov.SourceURL)
	}
	// The title leads the body: retrieval that sees only the body cannot match
	// a query about who the article is about.
	if !strings.HasPrefix(doc.PlainText, "Dolphins trade a pick\n\n") {
		t.Errorf("plain text = %q, want the title first", doc.PlainText)
	}
	if doc.Metadata["imported"] != "true" || doc.Metadata["source_type"] != "rss" {
		t.Errorf("metadata = %v, want the import markers", doc.Metadata)
	}
	if doc.Metadata["tags"] != "mia,nfl" {
		t.Errorf("tags = %q", doc.Metadata["tags"])
	}
}

func TestImport_ReImportingTheSameURLUpdatesRatherThanDuplicates(t *testing.T) {
	store := archive.NewFakeStore()
	im := newImporter(t, store, &fakeEmbedder{})
	ctx := context.Background()

	first, err := Parse([]byte(`{"url":"https://e.com/a","body":"The first version."}`), FormatAuto, "origin")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if _, err := im.Import(ctx, first, false); err != nil {
		t.Fatalf("Import: %v", err)
	}
	after := store.DocumentCount()

	second, err := Parse([]byte(`{"url":"https://e.com/a","body":"The corrected version, longer."}`), FormatAuto, "origin")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	res, err := im.Import(ctx, second, false)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}

	if got := store.DocumentCount(); got != after {
		t.Fatalf("the archive holds %d documents after a re-import, want %d", got, after)
	}
	if res.Updated != 1 {
		t.Fatalf("result = %+v, want one updated document", res)
	}
	docs := store.GetDocuments()
	if !strings.Contains(docs[0].PlainText, "corrected") {
		t.Errorf("the document still holds the old text: %q", docs[0].PlainText)
	}
}

func TestImport_AReImportOfUnchangedTextChangesNothing(t *testing.T) {
	// A collector that re-sends its corpus nightly would otherwise re-chunk and
	// re-embed twenty thousand articles a night to write the same bytes.
	store := archive.NewFakeStore()
	emb := &fakeEmbedder{}
	im := newImporter(t, store, emb)
	ctx := context.Background()

	payload := []byte(`{"url":"https://e.com/a","body":"The same text both times."}`)
	for i := 0; i < 2; i++ {
		batch, err := Parse(payload, FormatAuto, "origin")
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if _, err := im.Import(ctx, batch, false); err != nil {
			t.Fatalf("Import: %v", err)
		}
	}

	if emb.calls != 1 {
		t.Errorf("the embedder was called %d times, want 1", emb.calls)
	}
}

func TestImport_ARejectedRecordDoesNotFailTheBatch(t *testing.T) {
	store := archive.NewFakeStore()
	im := newImporter(t, store, &fakeEmbedder{})

	batch, err := Parse([]byte(strings.Join([]string{
		`{"url":"https://e.com/good","body":"Good article."}`,
		`{"title":"no url","body":"Body"}`,
		`{"url":"https://e.com/empty","body":"  "}`,
		`{"url":"https://e.com/other","body":"Other article."}`,
	}, "\n")), FormatNDJSON, "origin")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	res, err := im.Import(context.Background(), batch, false)
	if err != nil {
		t.Fatalf("Import returned an error for a bad record: %v", err)
	}
	if res.Imported != 2 {
		t.Errorf("imported = %d, want the 2 good records", res.Imported)
	}
	if len(res.Rejections) != 2 {
		t.Errorf("got %d rejections, want 2: %v", len(res.Rejections), res.Rejections)
	}
	if store.DocumentCount() != 2 {
		t.Errorf("the archive holds %d documents, want 2", store.DocumentCount())
	}
}

func TestImport_AStoreFailureIsReportedPerRecord(t *testing.T) {
	store := archive.NewFakeStore()
	store.SetError("UpsertDocument", errors.New("disk on fire"))
	im := newImporter(t, store, nil)

	batch, err := Parse([]byte(`{"url":"https://e.com/a","body":"Body"}`), FormatAuto, "origin")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	res, err := im.Import(context.Background(), batch, false)
	if err != nil {
		t.Fatalf("a store failure on one record must not fail the import: %v", err)
	}
	if res.Skipped != 1 || res.Imported != 0 {
		t.Fatalf("result = %+v, want one skipped record", res)
	}
	if len(res.Rejections) != 1 || res.Rejections[0].Code != RejectStoreFailed {
		t.Fatalf("got %v, want one store_failed rejection", res.Rejections)
	}
	if !strings.Contains(res.Rejections[0].Reason, "disk on fire") {
		t.Errorf("the reason does not say why: %q", res.Rejections[0].Reason)
	}
}

func TestImport_AnEmbeddingFailureStillArchivesTheDocument(t *testing.T) {
	// Losing the article to a vector store being briefly unavailable is worse
	// than having text search until it is re-embedded.
	store := archive.NewFakeStore()
	im := newImporter(t, store, &fakeEmbedder{err: errors.New("embedder down")})

	batch, err := Parse([]byte(`{"url":"https://e.com/a","body":"Body of the article."}`), FormatAuto, "origin")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	res, err := im.Import(context.Background(), batch, false)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.Imported != 1 {
		t.Errorf("result = %+v, want the document imported", res)
	}
	if res.NotEmbedded != 1 || len(res.EmbeddingFailures) != 1 {
		t.Errorf("the embedding failure was not reported: %+v", res)
	}
	if res.EmbeddingFailures[0].Code != RejectEmbeddingFailed {
		t.Errorf("code = %q, want %q", res.EmbeddingFailures[0].Code, RejectEmbeddingFailed)
	}
	if store.DocumentCount() != 1 {
		t.Errorf("the document was lost: %d documents in the archive", store.DocumentCount())
	}
}

func TestImport_DryRunWritesNothing(t *testing.T) {
	store := archive.NewFakeStore()
	im := newImporter(t, store, &fakeEmbedder{})

	batch, err := Parse([]byte(`{"url":"https://e.com/a","body":"Body"}`), FormatAuto, "origin")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	res, err := im.Import(context.Background(), batch, true)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if !res.DryRun || res.Imported != 1 {
		t.Fatalf("result = %+v, want one counted and un-written record", res)
	}
	if store.DocumentCount() != 0 {
		t.Errorf("a dry run wrote %d documents", store.DocumentCount())
	}
}

func TestImport_RequiresAnOrigin(t *testing.T) {
	im := newImporter(t, archive.NewFakeStore(), nil)
	batch := Batch{seen: map[string]bool{}, Records: []Record{{URL: "https://e.com/a", Body: "b"}}}

	if _, err := im.Import(context.Background(), batch, false); err == nil {
		t.Fatal("an import with no origin service succeeded")
	}

	// A record that names its own origin does not need the batch to.
	batch2 := Batch{seen: map[string]bool{}, Records: []Record{{URL: "https://e.com/a", Body: "b", Origin: "bots"}}}
	if _, err := im.Import(context.Background(), batch2, false); err != nil {
		t.Fatalf("Import: %v", err)
	}
}

func TestImport_BatchesTheEmbeddingCalls(t *testing.T) {
	store := archive.NewFakeStore()
	emb := &fakeEmbedder{}
	im := newImporter(t, store, emb)

	long := strings.Repeat("Sentence one. ", 40)
	batch, err := Parse([]byte(`{"url":"https://e.com/a","body":"`+long+`"}`), FormatAuto, "origin")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if _, err := im.Import(context.Background(), batch, false); err != nil {
		t.Fatalf("Import: %v", err)
	}

	docs := store.GetDocuments()
	wantChunks := docs[0].ChunkCount
	if wantChunks == 0 {
		t.Fatal("the document produced no chunks")
	}
	// The embedder batches at 2; four chunks means two calls.
	if emb.calls != (wantChunks+1)/2 {
		t.Errorf("the embedder was called %d times for %d chunks at a batch size of 2", emb.calls, wantChunks)
	}
	total := 0
	for _, b := range emb.batches {
		if len(b) > 2 {
			t.Errorf("a batch carried %d inputs, want at most 2", len(b))
		}
		total += len(b)
	}
	if total != wantChunks {
		t.Errorf("%d inputs were embedded for %d chunks", total, wantChunks)
	}
}

func TestImport_UsesTheChunkOffsetsToPickTheTextToEmbed(t *testing.T) {
	// Embedding the wrong slice would put a vector against the wrong chunk and
	// retrieve the wrong passage; the offsets are the only thing that says
	// which slice belongs to which chunk.
	store := archive.NewFakeStore()
	emb := &fakeEmbedder{}
	im := newImporter(t, store, emb)

	body := "Alpha sentence. Beta sentence. Gamma sentence. Delta sentence."
	batch, err := Parse([]byte(`{"url":"https://e.com/a","body":"`+body+`"}`), FormatAuto, "origin")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if _, err := im.Import(context.Background(), batch, false); err != nil {
		t.Fatalf("Import: %v", err)
	}

	joined := strings.Join(emb.batches[0], "|")
	for _, want := range []string{"Alpha", "Beta", "Gamma", "Delta"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the embedded text is missing %q: %q", want, joined)
		}
	}
}

func TestImporter_WithoutAStoreOrChunkerSaysSo(t *testing.T) {
	batch := Batch{seen: map[string]bool{}, Origin: "o", Records: []Record{{URL: "https://e.com/a", Body: "b"}}}

	if _, err := (&Importer{Chunker: testChunker(t)}).Import(context.Background(), batch, false); err == nil {
		t.Error("an import with no store succeeded")
	}
	if _, err := (&Importer{Store: archive.NewFakeStore()}).Import(context.Background(), batch, false); err == nil {
		t.Error("an import with no chunker succeeded")
	}
}

func TestSourceIDFor_PrefixesTheURLTheWayTheFetcherDoes(t *testing.T) {
	// The archive links a document to its source by this identifier; changing
	// the prefix would orphan documents imported by an earlier build.
	if got := sourceIDFor(Record{URL: " https://e.com/a "}); got != "src:https://e.com/a" {
		t.Errorf("sourceIDFor = %q", got)
	}
}

func TestImportedMetadata_RecordsWhatTheArchiveCannotOtherwiseKnow(t *testing.T) {
	meta := importedMetadata(Record{SourceType: "youtube", Tags: []string{"a", "b"}}, "https://e.com/a")
	if meta["imported"] != "true" {
		t.Errorf("imported = %q", meta["imported"])
	}
	if meta["source_type"] != "youtube" {
		t.Errorf("source_type = %q", meta["source_type"])
	}
	if meta["tags"] != "a,b" {
		t.Errorf("tags = %q", meta["tags"])
	}
	if _, empty := importedMetadata(Record{}, "https://e.com/a")["source_type"]; empty {
		t.Error("an empty source type was recorded")
	}
}

func TestImporter_ProgressSeesEachOutcome(t *testing.T) {
	store := archive.NewFakeStore()
	im := newImporter(t, store, &fakeEmbedder{})
	var seen []string
	im.Progress = func(line string) { seen = append(seen, line) }

	batch, err := Parse([]byte(`{"url":"https://e.com/a","body":"Body of the article."}`), FormatAuto, "origin")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if _, err := im.Import(context.Background(), batch, false); err != nil {
		t.Fatalf("Import: %v", err)
	}
	if len(seen) != 1 || !strings.HasPrefix(seen[0], "imported: ") {
		t.Errorf("progress = %v, want one imported line", seen)
	}
}
