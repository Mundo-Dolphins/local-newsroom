package main

import (
	"context"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
	"github.com/Mundo-Dolphins/local-newsroom/internal/patterns"
	"github.com/Mundo-Dolphins/local-newsroom/internal/suggestions"
)

// newTestTuiMemoryApp builds the TUI memory surface over the seeded store.
func newTestTuiMemoryApp(t *testing.T, path string) *tuiMemoryApp {
	t.Helper()
	store, err := memorystore.NewSQLiteStoreAt(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return &tuiMemoryApp{
		store:       store,
		suggestions: suggestions.NewService(store, nil),
		patterns:    patterns.NewStore(store, nil),
	}
}

func TestTuiMemoryStats(t *testing.T) {
	path, ids := seedMemoryStore(t)
	app := newTestTuiMemoryApp(t, path)

	stats, err := app.MemoryStats(context.Background())
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Total != 3 || stats.Stale != 3 {
		// All seeded records are stale: only the factual one declares a
		// freshness window; the rest have never been verified.
		t.Fatalf("stats = %+v", stats)
	}
	if stats.Active != 3 {
		t.Fatalf("active = %d, want 3", stats.Active)
	}
	kinds := map[string]int{}
	for _, k := range stats.ByKind {
		kinds[k.Kind] = k.Active
	}
	if kinds["factual"] != 1 || kinds["editorial_feedback"] != 1 || kinds["suggestion"] != 1 {
		t.Fatalf("ByKind = %+v", stats.ByKind)
	}
	_ = ids
}

func TestTuiMemoryQuery(t *testing.T) {
	path, _ := seedMemoryStore(t)
	app := newTestTuiMemoryApp(t, path)
	ctx := context.Background()

	// Browsing ("" query) returns records.
	all, err := app.MemoryQuery(ctx, "")
	if err != nil {
		t.Fatalf("browse: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("browse count = %d, want 3", len(all))
	}

	// Entity lookup finds the Malik Willis record (exact + folded fallback).
	hits, err := app.MemoryQuery(ctx, "malik willis")
	if err != nil {
		t.Fatalf("entity: %v", err)
	}
	if len(hits) != 1 || hits[0].Subject != "person Malik Willis" {
		t.Fatalf("hits = %+v", hits)
	}
	if !hits[0].Stale {
		t.Fatal("expected the seeded record to be stale")
	}
	if len(hits[0].Provenance) == 0 {
		t.Fatal("expected provenance hints")
	}

	// Free-text search matches payload content.
	found, err := app.MemoryQuery(ctx, "superlatives")
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(found) == 0 {
		t.Fatal("search found nothing")
	}
}

func TestTuiMemoryStaleAndCorrections(t *testing.T) {
	path, _ := seedMemoryStore(t)
	app := newTestTuiMemoryApp(t, path)
	ctx := context.Background()

	stale, err := app.MemoryStale(ctx)
	if err != nil {
		t.Fatalf("stale: %v", err)
	}
	kinds := map[string]bool{}
	for _, r := range stale {
		kinds[r.Kind] = true
	}
	if !kinds[string(memory.KindFactual)] {
		t.Fatalf("stale = %+v", stale)
	}

	// No correction records in the seed: the view degrades to empty, not error.
	corrs, err := app.RecentCorrections(ctx)
	if err != nil {
		t.Fatalf("corrections: %v", err)
	}
	if len(corrs) != 0 {
		t.Fatalf("corrections = %+v", corrs)
	}
}

func TestTuiMemoryFeedbackPatterns(t *testing.T) {
	path := t.TempDir() + "/memory.db"
	store, err := memorystore.NewSQLiteStoreAt(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()
	ctx := context.Background()

	// Two feedback records from the same author with the same feedback text
	// form a recurring pattern.
	for i, subject := range []string{"run-a", "run-b"} {
		rec := memory.NewMemoryRecord(memoryTestNow)
		rec.Kind = memory.KindEditorialFeedback
		rec.Scope = memory.ScopeNewsroom
		rec.Subject = memory.EntityRef{Kind: "run", Name: subject}
		rec.Confidence = memory.ConfidenceHigh
		rec.Volatility = memory.VolatileStatic
		if err := rec.EncodeValue(memory.FeedbackRecord{
			Feedback:   "Avoid unsupported superlatives in intros.",
			GivenBy:    "javi",
			GivenAt:    memoryTestNow.Add(time.Duration(i) * time.Minute),
			TargetKind: "artifact",
			TargetID:   "final-" + subject,
		}, memoryTestNow); err != nil {
			t.Fatalf("encode: %v", err)
		}
		rec.StableID = memorystore.DeriveStableID(rec)
		if err := store.Create(ctx, rec); err != nil {
			t.Fatalf("create: %v", err)
		}
	}

	app := newTestTuiMemoryApp(t, path)
	views, err := app.FeedbackPatterns(ctx)
	if err != nil {
		t.Fatalf("patterns: %v", err)
	}
	if len(views) == 0 {
		t.Fatal("no pattern detected from repeated feedback")
	}
	if views[0].Occurrences < 2 {
		t.Fatalf("pattern occurrences = %d, want >= 2", views[0].Occurrences)
	}
}

func TestTuiMemorySuggestionReviewAndForget(t *testing.T) {
	path, ids := seedMemoryStore(t)
	app := newTestTuiMemoryApp(t, path)
	ctx := context.Background()

	pending, err := app.PendingSuggestions(ctx)
	if err != nil {
		t.Fatalf("pending: %v", err)
	}
	if len(pending) != 1 || pending[0].Proposal == "" {
		t.Fatalf("pending = %+v", pending)
	}

	if err := app.ReviewSuggestion(ctx, string(ids["suggestion"]), "accept"); err != nil {
		t.Fatalf("review: %v", err)
	}
	after, err := app.PendingSuggestions(ctx)
	if err != nil {
		t.Fatalf("pending after review: %v", err)
	}
	if len(after) != 0 {
		t.Fatalf("suggestion still pending: %+v", after)
	}

	if err := app.InvalidateRecord(ctx, string(ids["stale"]), "superseded by re-verification"); err != nil {
		t.Fatalf("invalidate: %v", err)
	}
	if err := app.ForgetRecord(ctx, string(ids["feedback"])); err != nil {
		t.Fatalf("forget: %v", err)
	}
	stats, err := app.MemoryStats(ctx)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Invalidated != 1 {
		t.Fatalf("invalidated = %d, want 1", stats.Invalidated)
	}
	if stats.Total != 2 { // stale (now invalidated) + suggestion; feedback forgotten
		t.Fatalf("total = %d, want 2", stats.Total)
	}

	// Forgetting an unknown record fails cleanly.
	if err := app.ForgetRecord(ctx, "does-not-exist"); err == nil {
		t.Fatal("expected an error forgetting an unknown record")
	}
}
