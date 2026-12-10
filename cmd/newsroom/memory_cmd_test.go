package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
)

// memoryTestNow is the fixed clock used to seed the CLI test fixtures.
var memoryTestNow = time.Date(2025, 6, 15, 9, 0, 0, 0, time.UTC)

// seedMemoryStore opens a temp SQLite memory store, seeds it with records
// and returns the path plus the seeded stable IDs.
func seedMemoryStore(t *testing.T) (string, map[string]memory.MemoryStableID) {
	t.Helper()
	path := t.TempDir() + "/memory.db"
	store, err := memorystore.NewSQLiteStoreAt(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()
	ctx := context.Background()

	ids := map[string]memory.MemoryStableID{}
	mk := func(name string, f func(*memory.MemoryRecord)) memory.MemoryStableID {
		rec := memory.NewMemoryRecord(memoryTestNow)
		f(rec)
		rec.StableID = memorystore.DeriveStableID(rec)
		if err := store.Create(ctx, rec); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return rec.StableID
	}

	// A stale factual record about Malik Willis.
	ids["stale"] = mk("stale", func(rec *memory.MemoryRecord) {
		rec.Kind = memory.KindFactual
		rec.Scope = memory.ScopeNewsroom
		rec.Subject = memory.EntityRef{Kind: "person", Name: "Malik Willis"}
		rec.Field = "position"
		rec.Confidence = memory.ConfidenceMedium
		rec.Volatility = memory.VolatileMedium
		rec.Freshness = memory.Freshness{
			LastVerifiedAt: memoryTestNow.Add(-90 * 24 * time.Hour),
			StaleAfter:     24 * time.Hour,
		}
		rec.Provenance = memory.Provenance{Sources: []memory.MemorySource{{
			SourceType: "web", SourceID: "https://example.com/willis", RetrievedAt: memoryTestNow,
		}}}
		if err := rec.EncodeValue(memory.FactualValue{Statement: "Malik Willis is a wide receiver."}, memoryTestNow); err != nil {
			t.Fatalf("encode stale: %v", err)
		}
	})

	// An editorial feedback record.
	ids["feedback"] = mk("feedback", func(rec *memory.MemoryRecord) {
		rec.Kind = memory.KindEditorialFeedback
		rec.Scope = memory.ScopeNewsroom
		rec.Subject = memory.EntityRef{Kind: "run", Name: "run-1"}
		rec.Confidence = memory.ConfidenceHigh
		rec.Volatility = memory.VolatileStatic
		if err := rec.EncodeValue(memory.FeedbackRecord{
			Feedback:   "Avoid unsupported superlatives in intros.",
			GivenBy:    "javi",
			GivenAt:    memoryTestNow,
			TargetKind: "artifact",
			TargetID:   "final-1",
		}, memoryTestNow); err != nil {
			t.Fatalf("encode feedback: %v", err)
		}
	})

	// A pending suggestion.
	ids["suggestion"] = mk("suggestion", func(rec *memory.MemoryRecord) {
		rec.Kind = memory.KindSuggestion
		rec.Scope = memory.ScopeNewsroom
		rec.Confidence = memory.ConfidenceMedium
		rec.Volatility = memory.VolatileStatic
		if err := rec.EncodeValue(memory.SuggestionRecord{
			SuggestionKind: "author_style",
			Proposal:       "Keep intros free of unsupported superlatives.",
			Wording:        "Standard preference: concise intros without superlatives.",
			Evidence:       []string{"feedback: avoid superlatives (2 occurrences)"},
			Status:         memory.SuggestionProposed,
		}, memoryTestNow); err != nil {
			t.Fatalf("encode suggestion: %v", err)
		}
	})

	return path, ids
}

// runMemoryCommand drives the memory command group and captures its output.
func runMemoryCommand(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	full := append([]string{"memory"}, args...)
	rootCmd.SetOut(&buf)
	rootCmd.SetErr(&buf)
	rootCmd.SetIn(strings.NewReader(stdin))
	t.Cleanup(func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SetIn(nil)
	})
	err := runCommand(t, full...)
	return buf.String(), err
}

func requireExitCode(t *testing.T, err error, code int) {
	t.Helper()
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != code {
		t.Fatalf("err = %v (exitError %+v), want exit code %d", err, ee, code)
	}
}

func TestMemoryStatsCommand(t *testing.T) {
	path, _ := seedMemoryStore(t)

	out, err := runMemoryCommand(t, "", "stats", "--db-path", path)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	for _, want := range []string{"Memory records: 3", "factual", "editorial_feedback", "suggestion"} {
		if !strings.Contains(out, want) {
			t.Errorf("stats output missing %q:\n%s", want, out)
		}
	}

	out, err = runMemoryCommand(t, "", "stats", "--db-path", path, "--format", "json")
	if err != nil {
		t.Fatalf("stats json: %v", err)
	}
	var rep statsReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("parse stats json: %v\n%s", err, out)
	}
	if rep.Total != 3 || rep.Status["active"] != 3 {
		t.Errorf("stats = %+v, want 3 active records", rep)
	}
	if rep.Stale == 0 {
		t.Error("stats should count the stale factual record")
	}
}

func TestMemoryEntityCommand(t *testing.T) {
	path, ids := seedMemoryStore(t)

	// Exact subject match.
	out, err := runMemoryCommand(t, "", "entity", "Malik Willis", "--db-path", path)
	if err != nil {
		t.Fatalf("entity: %v", err)
	}
	for _, want := range []string{"Malik Willis", "position", "provenance sources", string(ids["stale"])} {
		if !strings.Contains(out, want) {
			t.Errorf("entity output missing %q:\n%s", want, out)
		}
	}

	// Folded containment fallback (lowercase query, different casing).
	out, err = runMemoryCommand(t, "", "entity", "malik willis", "--db-path", path, "--format", "json")
	if err != nil {
		t.Fatalf("entity json: %v", err)
	}
	var rep struct {
		Entity  string             `json:"entity"`
		Count   int                `json:"count"`
		Records []memoryRecordView `json:"records"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	if rep.Count != 1 || rep.Records[0].ID != string(ids["stale"]) {
		t.Errorf("entity fallback = %+v", rep)
	}

	// Unknown entity renders a clean message, not an error.
	out, err = runMemoryCommand(t, "", "entity", "Nobody At All", "--db-path", path)
	if err != nil {
		t.Fatalf("entity unknown: %v", err)
	}
	if !strings.Contains(out, "No memory records") {
		t.Errorf("unexpected output: %s", out)
	}
}

func TestMemorySearchCommand(t *testing.T) {
	path, _ := seedMemoryStore(t)

	out, err := runMemoryCommand(t, "", "search", "waiver", "--db-path", path)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if !strings.Contains(out, "No records matching") {
		t.Errorf("unexpected output: %s", out)
	}

	out, err = runMemoryCommand(t, "", "search", "superlative", "--db-path", path)
	if err != nil {
		t.Fatalf("search hit: %v", err)
	}
	if !strings.Contains(out, "record(s) matching") || !strings.Contains(out, "Avoid unsupported superlatives") {
		t.Errorf("search output missing the feedback record:\n%s", out)
	}
}

func TestMemoryStaleCommand(t *testing.T) {
	path, ids := seedMemoryStore(t)

	out, err := runMemoryCommand(t, "", "stale", "--db-path", path)
	if err != nil {
		t.Fatalf("stale: %v", err)
	}
	if !strings.Contains(out, "stale record") || !strings.Contains(out, string(ids["stale"])) {
		t.Errorf("stale output missing the stale record:\n%s", out)
	}
	if !strings.Contains(out, "STALE") {
		t.Errorf("stale output missing the STALE marker:\n%s", out)
	}
}

func TestMemoryFeedbackCommand(t *testing.T) {
	path, _ := seedMemoryStore(t)

	out, err := runMemoryCommand(t, "", "feedback", "--author", "javi", "--db-path", path)
	if err != nil {
		t.Fatalf("feedback: %v", err)
	}
	if !strings.Contains(out, "Avoid unsupported superlatives") || !strings.Contains(out, "javi") {
		t.Errorf("feedback output missing the record:\n%s", out)
	}

	out, err = runMemoryCommand(t, "", "feedback", "--author", "someone-else", "--db-path", path)
	if err != nil {
		t.Fatalf("feedback filter: %v", err)
	}
	if !strings.Contains(out, "No feedback records") {
		t.Errorf("unexpected output: %s", out)
	}
}

func TestMemorySuggestionsAndReview(t *testing.T) {
	path, ids := seedMemoryStore(t)

	out, err := runMemoryCommand(t, "", "suggestions", "--db-path", path)
	if err != nil {
		t.Fatalf("suggestions: %v", err)
	}
	for _, want := range []string{"author_style", "Keep intros free", string(ids["suggestion"])} {
		if !strings.Contains(out, want) {
			t.Errorf("suggestions output missing %q:\n%s", want, out)
		}
	}

	// A bad status filter is a usage error (exit 2).
	_, err = runMemoryCommand(t, "", "suggestions", "--status", "bogus", "--db-path", path)
	requireExitCode(t, err, 2)

	// Reviewing without required flags is a usage error.
	_, err = runMemoryCommand(t, "", "review", string(ids["suggestion"]), "--db-path", path)
	requireExitCode(t, err, 2)

	// An unknown suggestion is a not-found error (exit 4).
	_, err = runMemoryCommand(t, "", "review", "mem-missing", "--decision", "accept", "--by", "javi", "--db-path", path)
	requireExitCode(t, err, 4)

	// Accepting works and the decision shows up in the listing.
	out, err = runMemoryCommand(t, "", "review", string(ids["suggestion"]), "--decision", "accept", "--by", "javi", "--db-path", path)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	if !strings.Contains(out, "approved") || !strings.Contains(out, "javi") {
		t.Errorf("review output = %q", out)
	}
	out, err = runMemoryCommand(t, "", "suggestions", "--status", "approved", "--db-path", path)
	if err != nil {
		t.Fatalf("suggestions approved: %v", err)
	}
	if !strings.Contains(out, string(ids["suggestion"])) {
		t.Errorf("approved listing missing the suggestion:\n%s", out)
	}

	// Reviewing twice is a usage error.
	_, err = runMemoryCommand(t, "", "review", string(ids["suggestion"]), "--decision", "reject", "--by", "javi", "--db-path", path)
	requireExitCode(t, err, 2)
}

func TestMemoryInvalidateCommand(t *testing.T) {
	path, ids := seedMemoryStore(t)

	// A reason is required.
	_, err := runMemoryCommand(t, "", "invalidate", string(ids["stale"]), "--db-path", path)
	requireExitCode(t, err, 2)

	out, err := runMemoryCommand(t, "", "invalidate", string(ids["stale"]), "--reason", "position is wrong", "--db-path", path)
	if err != nil {
		t.Fatalf("invalidate: %v", err)
	}
	if !strings.Contains(out, "invalidated") || !strings.Contains(out, "position is wrong") {
		t.Errorf("invalidate output = %q", out)
	}
	// Invalidating keeps the record (soft, auditable): it still shows up.
	out, err = runMemoryCommand(t, "", "entity", "Malik Willis", "--db-path", path)
	if err != nil {
		t.Fatalf("entity after invalidate: %v", err)
	}
	if !strings.Contains(out, "invalidated") {
		t.Errorf("record not retained after invalidation:\n%s", out)
	}

	// Unknown record: exit 4.
	_, err = runMemoryCommand(t, "", "invalidate", "mem-missing", "--reason", "x", "--db-path", path)
	requireExitCode(t, err, 4)

	// Invalidating twice is a store error (exit 5).
	_, err = runMemoryCommand(t, "", "invalidate", string(ids["stale"]), "--reason", "again", "--db-path", path)
	requireExitCode(t, err, 5)
}

func TestMemoryForgetCommand(t *testing.T) {
	path, ids := seedMemoryStore(t)

	// No --yes and no input: confirmation required, nothing deleted (exit 2).
	_, err := runMemoryCommand(t, "", "forget", string(ids["feedback"]), "--db-path", path)
	requireExitCode(t, err, 2)

	// Wrong confirmation: nothing deleted (exit 2).
	out, err := runMemoryCommand(t, "wrong-input\n", "forget", string(ids["feedback"]), "--db-path", path)
	requireExitCode(t, err, 2)
	if !strings.Contains(out, "nothing was deleted") {
		t.Errorf("confirmation output = %q", out)
	}

	// Correct typed confirmation deletes the record.
	out, err = runMemoryCommand(t, string(ids["feedback"])+"\n", "forget", string(ids["feedback"]), "--db-path", path)
	if err != nil {
		t.Fatalf("forget: %v", err)
	}
	if !strings.Contains(out, "forgotten") {
		t.Errorf("forget output = %q", out)
	}
	out, err = runMemoryCommand(t, "", "feedback", "--db-path", path)
	if err != nil {
		t.Fatalf("feedback after forget: %v", err)
	}
	if !strings.Contains(out, "No feedback records") {
		t.Errorf("record still present after forget:\n%s", out)
	}

	// --yes skips the prompt.
	out, err = runMemoryCommand(t, "", "forget", string(ids["suggestion"]), "--yes", "--db-path", path)
	if err != nil {
		t.Fatalf("forget --yes: %v", err)
	}
	if !strings.Contains(out, "forgotten") {
		t.Errorf("forget --yes output = %q", out)
	}

	// Unknown record: exit 4.
	_, err = runMemoryCommand(t, "", "forget", "mem-missing", "--yes", "--db-path", path)
	requireExitCode(t, err, 4)
}

func TestMemoryCommandFormatValidation(t *testing.T) {
	path, _ := seedMemoryStore(t)
	_, err := runMemoryCommand(t, "", "stats", "--db-path", path, "--format", "yaml")
	requireExitCode(t, err, 2)
}
