package sourceimport

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
	"github.com/Mundo-Dolphins/local-newsroom/internal/chunker"
)

// TestParseMaterialRef accepts the reference form and rejects the ones that
// would silently change what the run reads.
func TestParseMaterialRef(t *testing.T) {
	sel, err := ParseMaterialRef("origin=phins-news-bot,from=2026-12-15,to=2026-12-16,limit=25")
	if err != nil {
		t.Fatalf("ParseMaterialRef: %v", err)
	}
	if sel.Origin != "phins-news-bot" {
		t.Errorf("origin = %q", sel.Origin)
	}
	if sel.From.Format("2006-01-02") != "2026-12-15" || sel.To.Format("2006-01-02") != "2026-12-16" {
		t.Errorf("bounds = %v..%v", sel.From, sel.To)
	}
	if sel.Limit != 25 || sel.EffectiveLimit() != 25 {
		t.Errorf("limit = %d", sel.Limit)
	}
	if got := sel.Ref(); got != "origin=phins-news-bot,from=2026-12-15,to=2026-12-16,limit=25" {
		t.Errorf("Ref() = %q", got)
	}

	// An absent limit falls back to the documented default rather than to
	// "everything in the archive".
	sel, err = ParseMaterialRef("origin=bot")
	if err != nil {
		t.Fatalf("ParseMaterialRef: %v", err)
	}
	if sel.EffectiveLimit() != DefaultMaterialLimit {
		t.Errorf("effective limit = %d, want %d", sel.EffectiveLimit(), DefaultMaterialLimit)
	}
}

// TestParseMaterialRefRejects is the reason the reference is parsed at all:
// every one of these, if accepted silently, would hand the run a different
// selection than the operator asked for.
func TestParseMaterialRefRejects(t *testing.T) {
	for name, ref := range map[string]string{
		"empty":         "",
		"no_equals":     "origin",
		"unknown_key":   "origin=bot,day=2026-12-15",
		"bad_date":      "from=15-12-2026",
		"empty_bound":   "from=",
		"zero_limit":    "limit=0",
		"nonnumeric":    "limit=many",
		"from_after_to": "from=2026-12-16,to=2026-12-15",
	} {
		if _, err := ParseMaterialRef(ref); err == nil {
			t.Errorf("%s: %q was accepted", name, ref)
		}
	}
}

// TestParseMaterialRefFromAfterTo keeps an inverted range from reading as an
// empty selection that looks like "no material was imported".
func TestParseMaterialRefFromAfterTo(t *testing.T) {
	_, err := ParseMaterialRef("from=2026-12-16,to=2026-12-15")
	if err == nil {
		t.Fatal("an inverted range was accepted")
	}
}

// TestURLsDropsWhatARunMustNotFetch keeps credentials out of the run's source
// list: a URL is copied into queries, log lines and the manifest, and a URL
// that carries a password carries it to all three.
func TestURLsDropsWhatARunMustNotFetch(t *testing.T) {
	docs := []*archive.ArchiveDocument{
		{SourceProvenance: archive.SourceProvenance{SourceURL: "https://e.com/a"}},
		{SourceProvenance: archive.SourceProvenance{SourceURL: "https://e.com/a"}}, // duplicate
		{SourceProvenance: archive.SourceProvenance{SourceURL: ""}},                // no URL
		{SourceProvenance: archive.SourceProvenance{SourceURL: "https://user:pw@e.com/b"}},
		{SourceProvenance: archive.SourceProvenance{SourceURL: "https://e.com/c"}},
	}

	got := URLs(docs)
	want := []string{"https://e.com/a", "https://e.com/c"}
	if len(got) != len(want) {
		t.Fatalf("URLs() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("URLs()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestMaterialSelectionSelectsOnlyImportedMaterialInBounds pins the selection
// to imported material inside the day bounds, newest first.
func TestMaterialSelectionSelectsOnlyImportedMaterialInBounds(t *testing.T) {
	store := archive.NewFakeStore()
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)

	imported := []struct{ url, day string }{
		{"https://e.com/old", "2026-12-14 08:00:00"},
		{"https://e.com/day1", "2026-12-15 08:00:00"},
		{"https://e.com/day2", "2026-12-15 20:00:00"},
		{"https://e.com/next", "2026-12-17 08:00:00"},
	}
	for _, in := range imported {
		if err := store.CreateDocument(context.Background(), selectionTestDocument(in.url, "phins-news-bot", in.day, now), []archive.Chunk{}); err != nil {
			t.Fatalf("CreateDocument: %v", err)
		}
	}
	// A fetched document is in the same archive and must not be selected.
	fetched := selectionTestDocument("https://e.com/fetched", "", now.Format(time.RFC3339), now)
	if err := store.CreateDocument(context.Background(), fetched, []archive.Chunk{}); err != nil {
		t.Fatalf("CreateDocument: %v", err)
	}

	sel, err := ParseMaterialRef("origin=phins-news-bot,from=2026-12-15,to=2026-12-15")
	if err != nil {
		t.Fatalf("ParseMaterialRef: %v", err)
	}
	docs, err := sel.Select(context.Background(), store)
	if err != nil {
		t.Fatalf("Select: %v", err)
	}

	got := URLs(docs)
	want := []string{"https://e.com/day2", "https://e.com/day1"}
	if len(got) != len(want) {
		t.Fatalf("selection = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("selection[%d] = %q, want %q (newest first)", i, got[i], want[i])
		}
	}
}

// TestImportedMaterialIsSelectableOverHTTPBounds is the end-to-end guard for
// the date format: material written by the importer must be found by a
// day-bounded selection over a real SQLite store.
//
// The archive stores timestamps as text and compares them lexicographically. A
// writer that used RFC 3339 instead would put every article outside every
// day-bounded selection, and the failure would look like "the import did not
// work" rather than like a format mismatch.
func TestImportedMaterialIsSelectableOverSQLiteBounds(t *testing.T) {
	dir := t.TempDir()
	store, err := archive.NewSQLiteStore(filepath.Join(dir, "archive.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	chunkerClient, err := chunker.New(chunker.DefaultConfig())
	if err != nil {
		t.Fatalf("chunker: %v", err)
	}
	imp := &Importer{Store: store, Chunker: chunkerClient}

	ctx := context.Background()
	// Three articles: one in the morning of the selected day, one late that
	// evening (a bare-date upper bound has to include the whole day), one
	// before, and one after. Without the last two the selection would pass
	// whichever bound the query dropped.
	payload := `{"origin":"phins-news-bot","records":[` +
		`{"url":"https://e.com/day","title":"Day","body":"The body of the article.","published_at":"2026-12-15T08:30:00Z"},` +
		`{"url":"https://e.com/evening","title":"Evening","body":"The evening body.","published_at":"2026-12-15T23:30:00Z"},` +
		`{"url":"https://e.com/other","title":"Other","body":"Another body.","published_at":"2026-12-14T08:30:00Z"},` +
		`{"url":"https://e.com/next","title":"Next","body":"The next day's body.","published_at":"2026-12-16T08:30:00Z"}` +
		`]}`
	batch, err := Parse([]byte(payload), FormatJSON, "")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if _, err := imp.Import(ctx, batch, false); err != nil {
		t.Fatalf("Import: %v", err)
	}

	sel, err := ParseMaterialRef("origin=phins-news-bot,from=2026-12-15,to=2026-12-15")
	if err != nil {
		t.Fatalf("ParseMaterialRef: %v", err)
	}
	docs, err := sel.Select(ctx, store)
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	got := URLs(docs)
	want := []string{"https://e.com/evening", "https://e.com/day"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("day selection = %v, want %v (newest first)", got, want)
	}

	// An unbounded selection takes all four, newest first: the bounds are what
	// narrow it, and nothing else.
	all, err := ParseMaterialRef("origin=phins-news-bot")
	if err != nil {
		t.Fatalf("ParseMaterialRef: %v", err)
	}
	docs, err = all.Select(ctx, store)
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	if got := URLs(docs); len(got) != 4 {
		t.Errorf("unbounded selection = %v, want all four", got)
	}
}

// TestMaterialSelectionWithoutAnArchiveSaysSo keeps a missing archive from
// reading as an empty selection.
func TestMaterialSelectionWithoutAnArchiveSaysSo(t *testing.T) {
	sel, err := ParseMaterialRef("origin=bot")
	if err != nil {
		t.Fatalf("ParseMaterialRef: %v", err)
	}
	if _, err := sel.Select(context.Background(), nil); err == nil {
		t.Error("a nil store was accepted")
	}
}

// TestSortDocsOrdersByPublicationThenURL keeps documents collected from
// several places in the archive's own order.
func TestSortDocsOrdersByPublicationThenURL(t *testing.T) {
	docs := []*archive.ArchiveDocument{
		{SourceProvenance: archive.SourceProvenance{SourceURL: "https://e.com/b", PublishedAt: "2026-12-15 08:00:00"}},
		{SourceProvenance: archive.SourceProvenance{SourceURL: "https://e.com/a", PublishedAt: "2026-12-16 08:00:00"}},
		{SourceProvenance: archive.SourceProvenance{SourceURL: "https://e.com/c", PublishedAt: "2026-12-15 08:00:00"}},
	}
	SortDocs(docs)
	if docs[0].SourceProvenance.SourceURL != "https://e.com/a" {
		t.Errorf("first = %q, want the newest", docs[0].SourceProvenance.SourceURL)
	}
	if docs[1].SourceProvenance.SourceURL != "https://e.com/b" || docs[2].SourceProvenance.SourceURL != "https://e.com/c" {
		t.Errorf("ties are not ordered by URL: %q then %q",
			docs[1].SourceProvenance.SourceURL, docs[2].SourceProvenance.SourceURL)
	}
}

// selectionTestDocument builds an archived document the way the importer does.
func selectionTestDocument(url, origin, publishedAt string, at time.Time) *archive.ArchiveDocument {
	return &archive.ArchiveDocument{
		StableID:   archive.ImportedDocumentID(url),
		PlainText:  "Body of " + url,
		ChunkCount: 0,
		ArchivedAt: at,
		SourceProvenance: archive.SourceProvenance{
			SourceID:    "src:" + url,
			SourceURL:   url,
			SourceType:  "web",
			RetrievedAt: at,
			ExtractedAt: at,
			Origin:      origin,
			PublishedAt: publishedAt,
		},
	}
}
