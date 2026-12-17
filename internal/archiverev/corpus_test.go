package archiverev

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/corpus"
	"github.com/Mundo-Dolphins/local-newsroom/internal/types"
)

var testNow = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

// fakeCorpus records the query it was asked and answers with fixed hits.
type fakeCorpus struct {
	got   corpus.Query
	hits  []corpus.Hit
	err   error
	calls int
}

func (f *fakeCorpus) Retrieve(_ context.Context, q corpus.Query) (*corpus.Result, error) {
	f.calls++
	f.got = q
	if f.err != nil {
		return nil, f.err
	}
	return &corpus.Result{
		Hits:      f.hits,
		Query:     q,
		Documents: len(f.hits),
	}, nil
}

func corpusClient(t *testing.T, c CorpusReader, q corpus.Query, maxSources, maxChunks, maxSize int) *Client {
	t.Helper()
	return New(Config{
		ArchiveStore:       nil,
		Corpus:             c,
		CorpusQuery:        q,
		MaxArchivedSources: maxSources,
		MaxArchivedChunks:  maxChunks,
		MaxChunkSize:       maxSize,
		Clock:              func() time.Time { return testNow },
	})
}

func TestRetrieve_ReadsThroughTheCorpusWhenItIsConfigured(t *testing.T) {
	f := &fakeCorpus{hits: []corpus.Hit{
		{ChunkID: "c1", DocumentID: "d1", URL: "https://e.com/a", Title: "A", Origin: "phins-news-bot", Text: " passage one ", Score: 0.9, PublishedAt: testNow},
	}}
	client := corpusClient(t, f, corpus.Query{Origin: "phins-news-bot", TopK: 4}, 5, 20, 2000)

	res, err := client.Retrieve(context.Background(), "Dolphins", nil)
	if err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if f.calls != 1 {
		t.Fatalf("the corpus was consulted %d times, want once", f.calls)
	}
	if f.got.Text != "Dolphins" {
		t.Errorf("the topic was not carried into the query: %q", f.got.Text)
	}
	if f.got.Origin != "phins-news-bot" || f.got.TopK != 4 {
		t.Errorf("the configured scope was not carried into the query: %+v", f.got)
	}
	if !res.HasArchive || len(res.Documents) != 1 {
		t.Fatalf("expected one document, got %+v", res)
	}
	doc := res.Documents[0]
	if doc.SourceID != "c1" {
		t.Errorf("source ID = %q, want the chunk the passage came from", doc.SourceID)
	}
	if doc.PlainText != "passage one" {
		t.Errorf("text = %q, want it trimmed", doc.PlainText)
	}
	if doc.DocumentType != types.SourceTypeArchive {
		t.Errorf("document type = %q, want %q", doc.DocumentType, types.SourceTypeArchive)
	}
	if doc.ExtractionMetadata["chunk_stable_id"] != "c1" {
		t.Errorf("metadata = %v, want the chunk recorded so the artifact can name what was used",
			doc.ExtractionMetadata)
	}
	if doc.CanonicalURL == nil || *doc.CanonicalURL != "https://e.com/a" {
		t.Errorf("canonical URL = %v", doc.CanonicalURL)
	}
	if doc.PublishedAt == nil {
		t.Error("the publication instant was dropped")
	}
	if !doc.RetrievedAt.Equal(testNow) {
		t.Errorf("retrieved at = %v, want the injected clock", doc.RetrievedAt)
	}
	if len(res.SourceIDs) != 1 || res.SourceIDs[0] != "c1" {
		t.Errorf("source IDs = %v", res.SourceIDs)
	}
}

func TestRetrieve_TheCorpusReplacesTheKeywordSearch(t *testing.T) {
	// Both paths answer the same question with different ranking rules. Running
	// both would hand the writer two copies of the same article and a source
	// list nobody chose.
	f := &fakeCorpus{hits: []corpus.Hit{{ChunkID: "c1", Text: "x"}}}
	client := corpusClient(t, f, corpus.Query{}, 5, 20, 2000)
	if client.config.ArchiveStore != nil {
		t.Fatal("test setup: the store should be nil here")
	}
	if _, err := client.Retrieve(context.Background(), "q", nil); err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if f.calls != 1 {
		t.Errorf("the corpus path ran %d times, want once", f.calls)
	}
}

func TestRetrieve_TheCorpusScopeIsUsedWhenTheQueryDoesNotSay(t *testing.T) {
	f := &fakeCorpus{hits: []corpus.Hit{{ChunkID: "c1", Text: "x"}}}
	client := corpusClient(t, f, corpus.Query{}, 3, 20, 2000)
	if _, err := client.Retrieve(context.Background(), "q", nil); err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if f.got.TopK != 3 {
		t.Errorf("top_k = %d, want the run's source budget (%d) rather than the engine default",
			f.got.TopK, 3)
	}
}

func TestRetrieve_BoundsThePassagesItReturns(t *testing.T) {
	hits := make([]corpus.Hit, 0, 6)
	for i := 0; i < 6; i++ {
		hits = append(hits, corpus.Hit{ChunkID: string(rune('a' + i)), Text: "passage " + string(rune('0'+i))})
	}
	f := &fakeCorpus{hits: hits}
	client := corpusClient(t, f, corpus.Query{}, 2, 20, 2000)

	res, err := client.Retrieve(context.Background(), "q", nil)
	if err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if len(res.Documents) != 2 {
		t.Fatalf("the source budget was ignored: %d documents, want 2", len(res.Documents))
	}
	if res.TotalChunks != 6 {
		t.Errorf("total chunks = %d, want the %d the corpus returned: the record counts what was retrieved, not what was used",
			res.TotalChunks, 6)
	}
}

func TestRetrieve_TruncatesAnOverlongPassage(t *testing.T) {
	f := &fakeCorpus{hits: []corpus.Hit{{ChunkID: "c1", Text: strings.Repeat("x", 50)}}}
	client := corpusClient(t, f, corpus.Query{}, 5, 20, 10)
	res, err := client.Retrieve(context.Background(), "q", nil)
	if err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if len(res.Documents[0].PlainText) != 10 {
		t.Errorf("passage length = %d, want the ceiling of %d", len(res.Documents[0].PlainText), 10)
	}
}

func TestRetrieve_DeduplicatesAgainstTheLiveSources(t *testing.T) {
	// The same article imported twice under two URLs is still one article.
	f := &fakeCorpus{hits: []corpus.Hit{
		{ChunkID: "c1", URL: "https://e.com/a", Text: "x"},
		{ChunkID: "c2", URL: "HTTPS://e.com/a", Text: "y"},
		{ChunkID: "c3", URL: "https://e.com/b", Text: "z"},
	}}
	client := New(Config{
		Corpus:             f,
		CorpusQuery:        corpus.Query{},
		MaxArchivedSources: 5,
		MaxArchivedChunks:  20,
		MaxChunkSize:       2000,
		DeduplicateByURL:   true,
		Clock:              func() time.Time { return testNow },
	})
	res, err := client.Retrieve(context.Background(), "q", []string{"https://E.com/b"})
	if err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if len(res.Documents) != 1 {
		t.Fatalf("expected the live-fetched article and the repeat to be dropped, got %d", len(res.Documents))
	}
	if res.Documents[0].SourceID != "c1" {
		t.Errorf("kept %q, want the first sighting", res.Documents[0].SourceID)
	}
}

func TestRetrieve_AnEmptyCorpusIsNotAnArchive(t *testing.T) {
	f := &fakeCorpus{}
	client := corpusClient(t, f, corpus.Query{}, 5, 20, 2000)
	res, err := client.Retrieve(context.Background(), "q", nil)
	if err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if res.HasArchive {
		t.Error("an empty corpus reported an archive")
	}
	if len(res.Documents) != 0 {
		t.Errorf("documents = %v, want none", res.Documents)
	}
}

func TestRetrieve_AFailedCorpusFailsTheRetrieval(t *testing.T) {
	// The caller turns a failure into a warning, not a failed run, so it has to
	// be able to tell the failure from "nothing matched".
	f := &fakeCorpus{err: errors.New("embeddings unreachable")}
	client := corpusClient(t, f, corpus.Query{}, 5, 20, 2000)
	if _, err := client.Retrieve(context.Background(), "q", nil); err == nil {
		t.Fatal("a corpus that failed reported success")
	}
}

func TestRetrieve_DropsAPassageWithNoText(t *testing.T) {
	f := &fakeCorpus{hits: []corpus.Hit{
		{ChunkID: "c1", Text: "   "},
		{ChunkID: "c2", Text: "real"},
	}}
	client := corpusClient(t, f, corpus.Query{}, 5, 20, 2000)
	res, err := client.Retrieve(context.Background(), "q", nil)
	if err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if len(res.Documents) != 1 || res.Documents[0].SourceID != "c2" {
		t.Fatalf("expected the one quotable passage, got %v", res.SourceIDs)
	}
}
