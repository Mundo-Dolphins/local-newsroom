package archive

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testContentHash hashes text the way the chunker does, without importing the
// chunker: the chunker imports this package, so the test cannot.
func testContentHash(text string) ContentHash {
	return ContentHash(fmt.Sprintf("%x", sha256.Sum256([]byte(text)))[:16])
}

func TestImportedDocumentID_DerivesFromTheURL(t *testing.T) {
	// The identity of an imported document is its URL, not its content: a
	// collector edits an article and re-sends it, and a content-derived id
	// would leave a near-duplicate beside the original until retrieval returned
	// the stale one first.
	a := ImportedDocumentID("https://example.com/a")
	b := ImportedDocumentID("https://example.com/a")
	c := ImportedDocumentID("https://example.com/b")

	if a != b {
		t.Errorf("the same URL produced two ids: %q and %q", a, b)
	}
	if a == c {
		t.Errorf("different URLs produced the same id: %q", a)
	}
	// The id must not carry the URL: it lands in chunk ids and log lines, and
	// a URL can carry credentials.
	stable := string(a)
	if !strings.HasPrefix(stable, "arch:") || strings.Contains(stable, "example.com") {
		t.Errorf("stable id = %q, want an arch: hash that carries no URL", stable)
	}
}

func TestSourceProvenance_CarriesTheImportFields(t *testing.T) {
	// origin and published_at travel with the document into the metadata blob
	// the archive already writes; the columns are what make them selectable.
	prov := SourceProvenance{
		SourceURL:   "https://e.com/a",
		Origin:      "phins-news-bot",
		PublishedAt: "2026-12-16 08:30:00",
	}
	if prov.Origin != "phins-news-bot" || prov.PublishedAt != "2026-12-16 08:30:00" {
		t.Fatalf("provenance = %+v", prov)
	}
}

// sqliteImportedStore opens a throwaway database for the import tests.
func sqliteImportedStore(t *testing.T) *SQLiteStore {
	t.Helper()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "imported.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestSQLiteStore_MigratesToTheImportedColumns(t *testing.T) {
	store := sqliteImportedStore(t)
	ctx := context.Background()

	// The migration must have run: the store reads and writes origin and
	// published_at, and a database without those columns fails on the first
	// write with an error that looks like a storage bug.
	doc := importedTestDocument("https://e.com/a", "phins-news-bot", "2026-12-16 08:30:00")
	if err := store.CreateDocument(ctx, doc, []Chunk{}); err != nil {
		t.Fatalf("CreateDocument: %v", err)
	}
	got, err := store.GetDocument(ctx, doc.StableID)
	if err != nil {
		t.Fatalf("GetDocument: %v", err)
	}
	if got.SourceProvenance.Origin != "phins-news-bot" {
		t.Errorf("origin = %q after a round trip", got.SourceProvenance.Origin)
	}
	if got.SourceProvenance.PublishedAt != "2026-12-16 08:30:00" {
		t.Errorf("published_at = %q after a round trip", got.SourceProvenance.PublishedAt)
	}
}

func TestSQLiteStore_ListImportedSelectsByOriginAndDay(t *testing.T) {
	store := sqliteImportedStore(t)
	ctx := context.Background()

	seeds := []struct {
		url    string
		origin string
		pub    string
	}{
		{"https://e.com/dec16-bot", "phins-news-bot", "2026-12-16 08:30:00"},
		{"https://e.com/dec15-bot", "phins-news-bot", "2026-12-15 08:30:00"},
		{"https://e.com/dec16-other", "other-bot", "2026-12-16 09:00:00"},
		{"https://e.com/undated", "phins-news-bot", ""},
	}
	for _, seed := range seeds {
		if err := store.CreateDocument(ctx, importedTestDocument(seed.url, seed.origin, seed.pub), []Chunk{}); err != nil {
			t.Fatalf("CreateDocument(%s): %v", seed.url, err)
		}
	}

	t.Run("an origin selects only that service's material", func(t *testing.T) {
		docs, err := store.ListImported(ctx, ImportedFilter{Origin: "phins-news-bot"})
		if err != nil {
			t.Fatalf("ListImported: %v", err)
		}
		if len(docs) != 3 {
			t.Fatalf("got %d documents, want 3: %v", len(docs), urlsOf(docs))
		}
		for _, d := range docs {
			if d.SourceProvenance.Origin != "phins-news-bot" {
				t.Errorf("returned %s from origin %q", d.SourceProvenance.SourceURL, d.SourceProvenance.Origin)
			}
		}
	})

	t.Run("a day selects only that day", func(t *testing.T) {
		day := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
		docs, err := store.ListImported(ctx, ImportedFilter{
			Origin: "phins-news-bot",
			From:   day,
			To:     day.Add(24 * time.Hour),
		})
		if err != nil {
			t.Fatalf("ListImported: %v", err)
		}
		if len(docs) != 1 || docs[0].SourceProvenance.SourceURL != "https://e.com/dec16-bot" {
			t.Fatalf("got %v, want the one article of that day", urlsOf(docs))
		}
	})

	t.Run("a bounded selection never returns undated material", func(t *testing.T) {
		// Guessing a date would put the wrong day's news into an article, so
		// material with no publication date is left out of a day-bounded
		// selection rather than included by guesswork.
		day := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
		docs, err := store.ListImported(ctx, ImportedFilter{From: day, To: day.Add(48 * time.Hour)})
		if err != nil {
			t.Fatalf("ListImported: %v", err)
		}
		for _, d := range docs {
			if d.SourceProvenance.PublishedAt == "" {
				t.Errorf("undated material %s was returned by a bounded selection", d.SourceProvenance.SourceURL)
			}
		}
	})

	t.Run("newest first, then by URL so the order is stable", func(t *testing.T) {
		docs, err := store.ListImported(ctx, ImportedFilter{Origin: "phins-news-bot"})
		if err != nil {
			t.Fatalf("ListImported: %v", err)
		}
		var last string
		for i, d := range docs {
			pub := d.SourceProvenance.PublishedAt
			if i > 0 && pub > last {
				t.Fatalf("document %d (%s) is newer than the one before it (%s)", i, pub, last)
			}
			last = pub
		}
	})

	t.Run("a limit bounds the selection", func(t *testing.T) {
		docs, err := store.ListImported(ctx, ImportedFilter{Origin: "phins-news-bot", Limit: 2})
		if err != nil {
			t.Fatalf("ListImported: %v", err)
		}
		if len(docs) != 2 {
			t.Fatalf("got %d documents, want 2", len(docs))
		}
	})
}

func TestSQLiteStore_UpsertDocumentKeepsTheImportedProvenance(t *testing.T) {
	store := sqliteImportedStore(t)
	ctx := context.Background()

	doc := importedTestDocument("https://e.com/a", "phins-news-bot", "2026-12-16 08:30:00")
	if err := store.CreateDocument(ctx, doc, []Chunk{}); err != nil {
		t.Fatalf("CreateDocument: %v", err)
	}

	replaced := importedTestDocument("https://e.com/a", "phins-news-bot", "2026-12-16 08:30:00")
	replaced.PlainText = "The corrected body."
	replaced.PlainTextHash = replaced.PlainTextHash + "x"
	if err := store.UpsertDocument(ctx, replaced, []Chunk{}); err != nil {
		t.Fatalf("UpsertDocument: %v", err)
	}

	got, err := store.GetDocument(ctx, doc.StableID)
	if err != nil {
		t.Fatalf("GetDocument: %v", err)
	}
	if got.PlainText != "The corrected body." {
		t.Errorf("the upsert did not replace the body: %q", got.PlainText)
	}
	if got.SourceProvenance.Origin != "phins-news-bot" {
		t.Errorf("the upsert lost the origin: %+v", got.SourceProvenance)
	}
	if got.SourceProvenance.PublishedAt != "2026-12-16 08:30:00" {
		t.Errorf("the upsert lost the publication date: %+v", got.SourceProvenance)
	}
}

func TestFakeStore_ListImportedMatchesTheSQLStore(t *testing.T) {
	// The two stores must agree on the surprising rule — a bounded selection
	// leaves out undated material — or a test written against the fake would be
	// testing a different archive than the one that runs.
	store := NewFakeStore()
	ctx := context.Background()

	for _, seed := range []struct{ url, origin, pub string }{
		{"https://e.com/dated", "bot", "2026-12-16 08:30:00"},
		{"https://e.com/undated", "bot", ""},
		{"https://e.com/other", "other", "2026-12-16 08:30:00"},
	} {
		if err := store.CreateDocument(ctx, importedTestDocument(seed.url, seed.origin, seed.pub), []Chunk{}); err != nil {
			t.Fatalf("CreateDocument: %v", err)
		}
	}

	docs, err := store.ListImported(ctx, ImportedFilter{Origin: "bot"})
	if err != nil {
		t.Fatalf("ListImported: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("got %d documents, want 2", len(docs))
	}

	day := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	docs, err = store.ListImported(ctx, ImportedFilter{From: day, To: day.Add(24 * time.Hour)})
	if err != nil {
		t.Fatalf("ListImported: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("got %d documents, want the 2 dated ones", len(docs))
	}
	for _, d := range docs {
		if d.SourceProvenance.PublishedAt == "" {
			t.Errorf("undated material %s was returned", d.SourceProvenance.SourceURL)
		}
	}

	limited, err := store.ListImported(ctx, ImportedFilter{Limit: 1})
	if err != nil {
		t.Fatalf("ListImported: %v", err)
	}
	if len(limited) != 1 {
		t.Errorf("the limit was ignored: %d documents", len(limited))
	}
}

func TestImportedDaysGroupsTheCorpusByDay(t *testing.T) {
	// Both stores are driven with the same corpus and must agree, because the
	// day menu is built from whichever one the newsroom happens to have.
	seeds := []struct{ url, origin, pub string }{
		{"https://e.com/a", "bot", "2026-12-16 08:30:00"},
		{"https://e.com/b", "bot", "2026-12-16 22:10:00"},
		{"https://e.com/c", "other", "2026-12-16 09:00:00"},
		{"https://e.com/d", "bot", "2026-12-15 08:30:00"},
		{"https://e.com/undated", "bot", ""},
		{"https://e.com/originless", "", "2026-12-14 08:30:00"},
	}

	sqlite := sqliteImportedStore(t)
	ctx := context.Background()
	for _, seed := range seeds {
		if err := sqlite.CreateDocument(ctx, importedTestDocument(seed.url, seed.origin, seed.pub), []Chunk{}); err != nil {
			t.Fatalf("CreateDocument(%s): %v", seed.url, err)
		}
	}
	fromSQL, err := sqlite.ImportedDays(ctx, 0)
	if err != nil {
		t.Fatalf("ImportedDays: %v", err)
	}

	fake := NewFakeStore()
	for _, seed := range seeds {
		if err := fake.CreateDocument(ctx, importedTestDocument(seed.url, seed.origin, seed.pub), []Chunk{}); err != nil {
			t.Fatalf("CreateDocument(%s): %v", seed.url, err)
		}
	}
	fromFake, err := fake.ImportedDays(ctx, 0)
	if err != nil {
		t.Fatalf("ImportedDays: %v", err)
	}

	want := []ImportedDay{
		{Date: time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC), Count: 3},
		{Date: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC), Count: 1},
	}
	for name, got := range map[string][]ImportedDay{"sqlite": fromSQL, "fake": fromFake} {
		if len(got) != len(want) {
			t.Fatalf("%s returned %v, want %v", name, got, want)
		}
		for i := range want {
			if !got[i].Date.Equal(want[i].Date) || got[i].Count != want[i].Count {
				t.Errorf("%s day %d = %+v, want %+v", name, i, got[i], want[i])
			}
		}
	}

	// Material with no origin, or no date, is not a day the calendar offers:
	// a selection over that day would come back empty.
	for _, day := range fromSQL {
		if day.Date.Before(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)) {
			t.Errorf("the calendar offers %s, which holds no dated imported material", day.Date.Format(time.RFC3339))
		}
	}
}

func TestImportedDaysBoundsTheCalendar(t *testing.T) {
	store := sqliteImportedStore(t)
	ctx := context.Background()
	for _, day := range []string{"2026-12-16", "2026-12-15", "2026-12-14"} {
		doc := importedTestDocument("https://e.com/"+day, "bot", day+" 08:30:00")
		if err := store.CreateDocument(ctx, doc, []Chunk{}); err != nil {
			t.Fatalf("CreateDocument: %v", err)
		}
	}

	days, err := store.ImportedDays(ctx, 2)
	if err != nil {
		t.Fatalf("ImportedDays: %v", err)
	}
	if len(days) != 2 {
		t.Fatalf("got %d days, want 2: %v", len(days), days)
	}
	if !days[0].Date.Equal(time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("the newest day returned is %s", days[0].Date.Format(time.RFC3339))
	}
}

func TestImportedDaysOfAnEmptyArchive(t *testing.T) {
	store := sqliteImportedStore(t)
	days, err := store.ImportedDays(context.Background(), 0)
	if err != nil {
		t.Fatalf("ImportedDays: %v", err)
	}
	if len(days) != 0 {
		t.Fatalf("an empty archive offered %v", days)
	}

	// A calendar the store cannot fail on is not worth a test, so the fake's
	// own failure path is pinned here too: a newsroom whose archive is broken
	// has to be told rather than offered an empty menu.
	fake := NewFakeStore()
	fake.errors["ImportedDays"] = errors.New("disk on fire")
	if _, err := fake.ImportedDays(context.Background(), 0); err == nil {
		t.Error("ImportedDays swallowed the store's failure")
	}
}

func urlsOf(docs []*ArchiveDocument) []string {
	out := make([]string, 0, len(docs))
	for _, d := range docs {
		out = append(out, d.SourceProvenance.SourceURL)
	}
	return out
}

func importedTestDocument(url, origin, publishedAt string) *ArchiveDocument {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	return &ArchiveDocument{
		StableID:      ImportedDocumentID(url),
		PlainText:     "Body of " + url,
		PlainTextHash: testContentHash("Body of " + url),
		ChunkCount:    0,
		SourceProvenance: SourceProvenance{
			SourceID:    "src:" + url,
			SourceURL:   url,
			SourceType:  "web",
			RetrievedAt: now,
			ExtractedAt: now,
			Origin:      origin,
			PublishedAt: publishedAt,
		},
		ArchivedAt: now,
		Metadata:   map[string]string{"imported": "true"},
	}
}
