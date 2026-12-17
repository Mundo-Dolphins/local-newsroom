package corpus

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
	"github.com/Mundo-Dolphins/local-newsroom/internal/embedding"
	"github.com/Mundo-Dolphins/local-newsroom/internal/retrieval"
	"github.com/Mundo-Dolphins/local-newsroom/internal/types"
)

var testCtx = context.Background()

// testDay is the publication instant every seeded document carries unless the
// case says otherwise.
var testDay = time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)

// seed adds one imported document with one embedded chunk whose vector is the
// given one, so a test can decide which passage wins.
func seed(t *testing.T, store *archive.FakeStore, id, origin, url, title, published string, vector []float32) {
	t.Helper()
	doc := &archive.ArchiveDocument{
		StableID:      archive.StableDocumentID(id),
		PlainText:     "body of " + title,
		PlainTextHash: archive.ContentHashFrom("hash-" + id),
		ChunkCount:    1,
		SourceProvenance: archive.SourceProvenance{
			SourceID:           "src:" + url,
			SourceURL:          url,
			SourceType:         "rss",
			Origin:             origin,
			PublishedAt:        published,
			RetrievedAt:        testDay,
			ExtractionMetadata: map[string]string{},
		},
		Metadata:   map[string]string{"title": title, "source_type": "rss"},
		ArchivedAt: testDay,
	}
	chunk := archive.Chunk{
		StableID:         archive.StableChunkID("arch_doc:" + id + ":hash-" + id + ":0:20"),
		DocumentStableID: archive.StableDocumentID(id),
		ContentHash:      archive.ContentHashFrom("chunk-" + id),
		Position:         0,
		Length:           20,
		HasEmbedding:     true,
	}
	if err := store.UpsertDocument(testCtx, doc, []archive.Chunk{chunk}); err != nil {
		t.Fatalf("upserting %s: %v", id, err)
	}
	meta := &archive.EmbeddingMetadata{ModelName: "test-model", Dimensions: archive.EmbeddingDimensions(len(vector)), GeneratedAt: testDay}
	if err := store.SetEmbeddingMetadata(testCtx, chunk.StableID, meta); err != nil {
		t.Fatalf("setting metadata for %s: %v", id, err)
	}
	if err := store.SetEmbeddingVector(testCtx, chunk.StableID, vector); err != nil {
		t.Fatalf("setting vector for %s: %v", id, err)
	}
}

// unitVector returns a vector that is 1 along one axis, so two documents are
// never similar to each other and a test can name the winner exactly.
func unitVector(dim, axis int) []float32 {
	v := make([]float32, dim)
	v[axis] = 1
	return v
}

// fakeEmbedderThatAnswers is a fake embedder bound to one query string.
func fakeEmbedderThatAnswers(t *testing.T, query string, vector []float32) *embedding.FakeEmbedder {
	t.Helper()
	fake := embedding.NewFakeEmbedder()
	fake.SetDefaultDimension(len(vector))
	fake.SetEmbedding(query, vector)
	return fake
}

func TestReader_NarrowsToTheOriginBeforeRanking(t *testing.T) {
	// Both articles are equally similar to the query on purpose. The scope is
	// the only thing that decides, which is what makes the test about the
	// narrowing rather than about the ranking: a store query that stopped
	// filtering would still return both, and a ranker that pulled in the wrong
	// origin would show up here as two hits instead of one.
	store := archive.NewFakeStore()
	vec := unitVector(4, 0)
	seed(t, store, "own", "phins-news-bot", "https://e.com/own", "Ours", archive.FormatStoredTime(testDay), vec)
	seed(t, store, "rival", "rival-bot", "https://e.com/rival", "Theirs", archive.FormatStoredTime(testDay), vec)

	fake := fakeEmbedderThatAnswers(t, "dolphins", vec)
	reader, err := NewReader(store, Options{TopK: 8, Embedder: fake})
	if err != nil {
		t.Fatalf("building the reader: %v", err)
	}

	unscoped, err := reader.Retrieve(testCtx, Query{Text: "dolphins"})
	if err != nil {
		t.Fatalf("unscoped retrieval: %v", err)
	}
	if len(unscoped.Hits) != 2 {
		t.Fatalf("expected both origins unscoped, got %d", len(unscoped.Hits))
	}

	scoped, err := reader.Retrieve(testCtx, Query{Text: "dolphins", Origin: "phins-news-bot"})
	if err != nil {
		t.Fatalf("scoped retrieval: %v", err)
	}
	if len(scoped.Hits) != 1 {
		t.Fatalf("the scope let %d passages through, want exactly the one it named", len(scoped.Hits))
	}
	if got := scoped.Hits[0].Origin; got != "phins-news-bot" {
		t.Errorf("origin = %q, want the one the query named", got)
	}
	if scoped.Hits[0].ChunkID == "" {
		t.Error("a hit carried no chunk ID; a citation has nothing to point at")
	}
}

func TestReader_NarrowsToTheDay(t *testing.T) {
	// A day's material, not the corpus's: the older article is in the same
	// origin and would be returned by an unbounded query.
	store := archive.NewFakeStore()
	vec := unitVector(4, 0)
	seed(t, store, "today", "phins-news-bot", "https://e.com/today", "Today", archive.FormatStoredTime(testDay), vec)
	seed(t, store, "week", "phins-news-bot", "https://e.com/week", "A week ago",
		archive.FormatStoredTime(testDay.AddDate(0, 0, -7)), vec)

	reader, err := NewReader(store, Options{Embedder: fakeEmbedderThatAnswers(t, "dolphins", vec)})
	if err != nil {
		t.Fatalf("building the reader: %v", err)
	}

	res, err := reader.Retrieve(testCtx, Query{Text: "dolphins", From: testDay, To: testDay.Add(23 * time.Hour)})
	if err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if len(res.Hits) != 1 || res.Hits[0].DocumentID != "today" {
		t.Fatalf("the day bound returned %v, want only the article of that day", hitIDs(res.Hits))
	}
}

func TestReader_HitsCarryWhatACitationNeeds(t *testing.T) {
	store := archive.NewFakeStore()
	vec := unitVector(4, 0)
	seed(t, store, "d1", "phins-news-bot", "https://e.com/d1", "Dolphins sign", archive.FormatStoredTime(testDay), vec)
	reader, err := NewReader(store, Options{Embedder: fakeEmbedderThatAnswers(t, "dolphins", vec)})
	if err != nil {
		t.Fatalf("building the reader: %v", err)
	}
	res, err := reader.Retrieve(testCtx, Query{Text: "dolphins"})
	if err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if len(res.Hits) != 1 {
		t.Fatalf("expected one hit, got %d", len(res.Hits))
	}
	h := res.Hits[0]
	for name, got := range map[string]string{
		"chunk":    h.ChunkID,
		"document": h.DocumentID,
		"url":      h.URL,
		"title":    h.Title,
		"origin":   h.Origin,
		"text":     h.Text,
	} {
		if strings.TrimSpace(got) == "" {
			t.Errorf("%s is empty; a citation can name neither the article nor the passage", name)
		}
	}
	if h.PublishedAt.IsZero() {
		t.Error("the publication instant was lost; a citation cannot say when it was published")
	}
	if res.Documents != 1 {
		t.Errorf("counted %d documents, want 1", res.Documents)
	}
	if res.Query.Text != "dolphins" {
		t.Errorf("the result does not carry the query that produced it: %q", res.Query.Text)
	}
}

func TestReader_CountsArticlesNotPassages(t *testing.T) {
	// Two passages from one article are one source, and a review counting
	// sources should count articles.
	store := archive.NewFakeStore()
	doc := &archive.ArchiveDocument{
		StableID:      archive.StableDocumentID("d1"),
		PlainText:     "body",
		PlainTextHash: archive.ContentHashFrom("hash-d1"),
		ChunkCount:    2,
		SourceProvenance: archive.SourceProvenance{
			SourceURL:   "https://e.com/d1",
			Origin:      "phins-news-bot",
			PublishedAt: archive.FormatStoredTime(testDay),
		},
		Metadata:   map[string]string{"title": "One article"},
		ArchivedAt: testDay,
	}
	vec := unitVector(4, 0)
	chunks := []archive.Chunk{
		{StableID: "c1", DocumentStableID: "d1", ContentHash: archive.ContentHashFrom("h1"), Position: 0, Length: 4, HasEmbedding: true},
		{StableID: "c2", DocumentStableID: "d1", ContentHash: archive.ContentHashFrom("h2"), Position: 1, Length: 4, HasEmbedding: true},
	}
	if err := store.UpsertDocument(testCtx, doc, chunks); err != nil {
		t.Fatalf("upserting: %v", err)
	}
	for _, c := range chunks {
		meta := &archive.EmbeddingMetadata{ModelName: "m", Dimensions: 4, GeneratedAt: testDay}
		if err := store.SetEmbeddingMetadata(testCtx, c.StableID, meta); err != nil {
			t.Fatalf("metadata: %v", err)
		}
		if err := store.SetEmbeddingVector(testCtx, c.StableID, vec); err != nil {
			t.Fatalf("vector: %v", err)
		}
	}

	reader, err := NewReader(store, Options{Embedder: fakeEmbedderThatAnswers(t, "q", vec)})
	if err != nil {
		t.Fatalf("building the reader: %v", err)
	}
	res, err := reader.Retrieve(testCtx, Query{Text: "q"})
	if err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if len(res.Hits) != 2 {
		t.Fatalf("expected both passages, got %d", len(res.Hits))
	}
	if res.Documents != 1 {
		t.Errorf("counted %d sources, want the one article both passages came from", res.Documents)
	}
}

func TestFromRetrieval_DropsWhatItCouldNotQuote(t *testing.T) {
	// A passage with no text is not evidence, and a chunk with no identifier
	// cannot be cited. Both must be dropped before the run sees them rather
	// than turned into an empty document the writer has to guess at.
	res := &retrieval.Result{Hits: []retrieval.Hit{
		{Chunk: archive.Chunk{StableID: "c1"}, ChunkContent: "real", RelevanceScore: 0.9},
		{Chunk: archive.Chunk{StableID: "c2"}, ChunkContent: "   ", RelevanceScore: 0.8},
		{Chunk: archive.Chunk{StableID: ""}, ChunkContent: "anonymous", RelevanceScore: 0.7},
		{Chunk: archive.Chunk{StableID: "c1"}, ChunkContent: "real again", RelevanceScore: 0.95},
	}}
	out := fromRetrieval(res, Query{Text: "q"})
	if len(out.Hits) != 1 {
		t.Fatalf("expected the one quotable passage, got %d: %v", len(out.Hits), out.Hits)
	}
	if out.Hits[0].ChunkID != "c1" {
		t.Errorf("kept chunk %q, want c1", out.Hits[0].ChunkID)
	}
	if out.Hits[0].Text != "real" {
		t.Errorf("text = %q, want the first sighting trimmed", out.Hits[0].Text)
	}
}

func TestFromRetrieval_OrdersBestFirstThenByID(t *testing.T) {
	// Ties are broken by chunk ID so two runs over the same corpus read the
	// same passages in the same order; a ranker that leaves ties in arrival
	// order would make a resumed run disagree with the original.
	res := &retrieval.Result{Hits: []retrieval.Hit{
		{Chunk: archive.Chunk{StableID: "c-b"}, ChunkContent: "b", RelevanceScore: 0.5},
		{Chunk: archive.Chunk{StableID: "c-a"}, ChunkContent: "a", RelevanceScore: 0.5},
		{Chunk: archive.Chunk{StableID: "c-z"}, ChunkContent: "z", RelevanceScore: 0.9},
	}}
	out := fromRetrieval(res, Query{Text: "q"})
	got := []string{out.Hits[0].ChunkID, out.Hits[1].ChunkID, out.Hits[2].ChunkID}
	if want := []string{"c-z", "c-a", "c-b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestReader_RespectsTheTopK(t *testing.T) {
	store := archive.NewFakeStore()
	vec := unitVector(4, 0)
	for i := 0; i < 5; i++ {
		id := string(rune('a' + i))
		seed(t, store, "d"+id, "phins-news-bot", "https://e.com/"+id, "Article "+id, archive.FormatStoredTime(testDay), vec)
	}
	reader, err := NewReader(store, Options{Embedder: fakeEmbedderThatAnswers(t, "q", vec)})
	if err != nil {
		t.Fatalf("building the reader: %v", err)
	}
	res, err := reader.Retrieve(testCtx, Query{Text: "q", TopK: 2})
	if err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if len(res.Hits) != 2 {
		t.Fatalf("the bound was ignored: got %d passages, want 2", len(res.Hits))
	}
	// The bound is on passages, not on documents: two passages of one article
	// are two of the eight, not one of them.
	for i := 1; i < len(res.Hits); i++ {
		if res.Hits[i].Score > res.Hits[i-1].Score {
			t.Fatalf("hits are not best-first: %v then %v", res.Hits[i-1].Score, res.Hits[i].Score)
		}
	}
}

func TestReader_ReportsAFailedSelection(t *testing.T) {
	store := archive.NewFakeStore()
	store.SetError("ListImported", context.DeadlineExceeded)
	reader, err := NewReader(store, Options{})
	if err != nil {
		t.Fatalf("building the reader: %v", err)
	}
	if _, err := reader.Retrieve(testCtx, Query{Text: "q"}); err == nil {
		t.Fatal("a store that failed reported success")
	}
}

func TestReader_SetEmbedderIsUsed(t *testing.T) {
	store := archive.NewFakeStore()
	vec := unitVector(4, 0)
	seed(t, store, "d1", "phins-news-bot", "https://e.com/d1", "A", archive.FormatStoredTime(testDay), vec)

	reader, err := NewReader(store, Options{})
	if err != nil {
		t.Fatalf("building the reader: %v", err)
	}
	reader.SetEmbedder(fakeEmbedderThatAnswers(t, "q", vec))
	res, err := reader.Retrieve(testCtx, Query{Text: "q"})
	if err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if len(res.Hits) != 1 {
		t.Fatalf("the embedder set after construction was ignored: %d hits", len(res.Hits))
	}
}

// hitIDs renders the document IDs of a set of hits, for a failure message.
func hitIDs(hits []Hit) []string {
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.DocumentID)
	}
	return out
}

func TestQuery_ValidateBounds(t *testing.T) {
	cases := []struct {
		name  string
		query Query
		want  error
	}{
		{"no text", Query{}, ErrNoText},
		{"blank text", Query{Text: "   "}, ErrNoText},
		// The documented ceilings are pinned as literals: a test written in terms
		// of the constants would keep passing when someone moves them.
		{"query too long", Query{Text: strings.Repeat("x", 4097)}, ErrQueryTooLong},
		{"top k above the ceiling", Query{Text: "q", TopK: 51}, ErrBadTopK},
		{"min score below the floor", Query{Text: "q", MinScore: -1.5, MinScoreSet: true}, ErrBadMinScore},
		{"min score above the ceiling", Query{Text: "q", MinScore: 1.5, MinScoreSet: true}, ErrBadMinScore},
		{"range the wrong way round", Query{Text: "q", From: testDay, To: testDay.AddDate(0, 0, -1)}, ErrBadRange},
		{"origin too long", Query{Text: "q", Origin: strings.Repeat("o", 129)}, ErrBadOrigin},
		{"a floor of zero is legal", Query{Text: "q", MinScore: 0, MinScoreSet: true}, nil},
		{"a range that ends where it starts is legal", Query{Text: "q", From: testDay, To: testDay}, nil},
		{"the ordinary query", Query{Text: "dolphins", Origin: "phins-news-bot", TopK: 4}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.query.Validate()
			if !errors.Is(err, tc.want) {
				t.Fatalf("Validate() = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestQuery_TopKOrDefault(t *testing.T) {
	// The documented defaults are pinned as literals so that moving them is a
	// change a test notices.
	if got := (Query{}).TopKOrDefault(); got != 8 {
		t.Errorf("an unset bound gave %d, want the documented default of 8", got)
	}
	if got := (Query{TopK: -3}).TopKOrDefault(); got != 8 {
		t.Errorf("a negative bound gave %d, want the documented default of 8", got)
	}
	if got := (Query{TopK: 3}).TopKOrDefault(); got != 3 {
		t.Errorf("a given bound gave %d, want 3", got)
	}
}

func TestQuery_FilterDoesNotBoundDocuments(t *testing.T) {
	// Bounding documents at TopK would mean a query for eight passages from a
	// day with thirty articles could only ever see eight articles — and might
	// see none that mention the query at all.
	q := Query{Text: "q", Origin: "phins-news-bot", TopK: 2, From: testDay}
	filter := q.Filter()
	if filter.Limit != 0 {
		t.Errorf("the document selection was bounded at %d, want unbounded", filter.Limit)
	}
	if filter.Origin != "phins-news-bot" {
		t.Errorf("origin = %q, want it trimmed and carried", filter.Origin)
	}
	if !filter.From.Equal(testDay) {
		t.Errorf("from = %v, want the query's own bound", filter.From)
	}
}

func TestReader_RequiresAStore(t *testing.T) {
	if _, err := NewReader(nil, Options{}); err != ErrNoStore {
		t.Errorf("a reader with no store gave %v, want %v", err, ErrNoStore)
	}
}

func TestReader_RejectsAnUnusableTopK(t *testing.T) {
	store := archive.NewFakeStore()
	if _, err := NewReader(store, Options{TopK: 51}); !errors.Is(err, ErrBadTopK) {
		t.Errorf("a reader over the documented ceiling gave %v, want %v", err, ErrBadTopK)
	}
}

func TestReader_AnEmptyArchiveIsAnEmptyResult(t *testing.T) {
	store := archive.NewFakeStore()
	reader, err := NewReader(store, Options{})
	if err != nil {
		t.Fatalf("building the reader: %v", err)
	}
	res, err := reader.Retrieve(testCtx, Query{Text: "dolphins"})
	if err != nil {
		t.Fatalf("retrieving: %v", err)
	}
	if len(res.Hits) != 0 {
		t.Fatalf("expected no hits, got %d", len(res.Hits))
	}
	if res.Documents != 0 {
		t.Errorf("counted %d documents from no hits", res.Documents)
	}
}

func TestReader_AQueryItRefusesNeverReachesTheStore(t *testing.T) {
	store := archive.NewFakeStore()
	store.SetError("ListImported", context.DeadlineExceeded)
	reader, err := NewReader(store, Options{})
	if err != nil {
		t.Fatalf("building the reader: %v", err)
	}
	// The store is wired to fail, so a query that got this far would report the
	// deadline rather than the bound. Reaching ErrNoText proves the refusal
	// happened before any archive was read.
	if _, err := reader.Retrieve(testCtx, Query{}); err != ErrNoText {
		t.Errorf("retrieving with no text gave %v, want %v", err, ErrNoText)
	}
}

func TestDocuments_OnePassageOneDocument(t *testing.T) {
	// One article split into three passages must become three documents, each
	// carrying its own chunk: a document holding the whole article would let a
	// claim cite text the writer never saw.
	hits := []Hit{
		{ChunkID: "c1", DocumentID: "d1", URL: "https://e.com/a", Title: "A", Origin: "phins-news-bot", Text: " first ", Score: 0.9},
		{ChunkID: "c2", DocumentID: "d1", URL: "https://e.com/a", Title: "A", Origin: "phins-news-bot", Text: " second ", Score: 0.8},
		{ChunkID: "c3", DocumentID: "d2", URL: "https://e.com/b", Text: "third", Score: 0.7},
	}
	docs := Documents(hits, testDay)
	if len(docs) != 3 {
		t.Fatalf("expected one document per passage, got %d", len(docs))
	}
	if docs[0].PlainText != "first" {
		t.Errorf("passage text = %q, want it trimmed", docs[0].PlainText)
	}
	if docs[0].SourceID != "c1" {
		t.Errorf("source ID = %q, want the chunk the passage came from", docs[0].SourceID)
	}
	if docs[0].DocumentType != types.SourceTypeArchive {
		t.Errorf("document type = %q, want %q", docs[0].DocumentType, types.SourceTypeArchive)
	}
	if docs[0].ExtractionMetadata["chunk_stable_id"] != "c1" {
		t.Errorf("chunk metadata = %q, want the chunk ID so the artifact can name what was used",
			docs[0].ExtractionMetadata["chunk_stable_id"])
	}
	if docs[0].ExtractionMetadata["corpus_origin"] != "phins-news-bot" {
		t.Errorf("origin metadata = %q, want the collecting service", docs[0].ExtractionMetadata["corpus_origin"])
	}
	if docs[0].CanonicalURL == nil || *docs[0].CanonicalURL != "https://e.com/a" {
		t.Errorf("canonical URL = %v, want the article's", docs[0].CanonicalURL)
	}
	if docs[0].Title == nil {
		t.Error("the title was dropped; a citation has to name the article, not just the passage")
	}
	if docs[2].Title != nil {
		t.Error("a passage with no title got one anyway")
	}
	if docs[0].RetrievedAt.UTC() != testDay.UTC() {
		t.Errorf("retrieved at = %v, want the stamped instant", docs[0].RetrievedAt)
	}
}

func TestDocuments_CarriesThePublicationWhenThereIsOne(t *testing.T) {
	docs := Documents([]Hit{
		{ChunkID: "c1", Text: "x", PublishedAt: testDay},
		{ChunkID: "c2", Text: "y"},
	}, testDay)
	if docs[0].PublishedAt == nil {
		t.Fatal("a dated passage lost its date")
	}
	if !docs[0].PublishedAt.Equal(testDay) {
		t.Errorf("published at = %v, want %v", *docs[0].PublishedAt, testDay)
	}
	if docs[1].PublishedAt != nil {
		t.Error("an undated passage was given a date; an undated citation must say so")
	}
}
