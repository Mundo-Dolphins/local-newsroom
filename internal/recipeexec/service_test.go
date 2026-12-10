package recipeexec

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
)

var testNow = time.Date(2025, 6, 15, 9, 0, 0, 0, time.UTC)

func newTestService(t *testing.T) (*Service, *memorystore.FakeStore) {
	t.Helper()
	store := memorystore.NewFakeStore()
	return NewService(store, func() time.Time { return testNow }), store
}

func goodRun() Execution {
	return Execution{
		RecipeID:       "transfer-news",
		RunID:          "run-1",
		Outcome:        memory.RecipeOutcomeSuccess,
		ExecutedAt:     testNow,
		FollowUpRounds: 1,
		Sources: []memory.SourceOutcome{
			{SourceID: "https://example.com/a", Domain: "example.com", Useful: true, Parsed: true, Fields: []string{"player", "club"}},
			{SourceID: "https://lowyield.test/x", Domain: "lowyield.test", Useful: false, Parsed: false, Ambiguous: true},
		},
	}
}

func TestRecordPersistsExecutionMetadata(t *testing.T) {
	ctx := context.Background()
	svc, store := newTestService(t)

	rec, err := svc.Record(ctx, goodRun())
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if rec.Kind != memory.KindRecipeExecution || rec.Scope != memory.ScopeRecipe {
		t.Errorf("rec = %s/%s, want recipe_execution/recipe", rec.Kind, rec.Scope)
	}
	if rec.Subject.Kind != "recipe" || rec.Subject.Name != "transfer-news" {
		t.Errorf("subject = %+v, want recipe/transfer-news", rec.Subject)
	}
	stored, err := store.Get(ctx, rec.StableID)
	if err != nil || stored == nil {
		t.Fatalf("execution not persisted: %v", err)
	}
	var payload memory.RecipeExecutionRecord
	if err := json.Unmarshal(stored.Value, &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.RecipeID != "transfer-news" || payload.RunID != "run-1" || payload.Outcome != memory.RecipeOutcomeSuccess {
		t.Errorf("payload = %+v", payload)
	}
	if len(payload.Sources) != 2 || payload.Sources[0].SourceID != "https://example.com/a" {
		t.Errorf("source outcomes not persisted: %+v", payload.Sources)
	}
	if payload.FollowUpRounds != 1 {
		t.Errorf("follow_up_rounds = %d, want 1", payload.FollowUpRounds)
	}
	// Run provenance is retained.
	types := map[string]bool{}
	for _, src := range stored.Provenance.Sources {
		types[src.SourceType] = true
	}
	if !types["run"] {
		t.Error("execution provenance missing the run source")
	}
}

func TestRecordIdempotent(t *testing.T) {
	ctx := context.Background()
	svc, store := newTestService(t)
	a, err := svc.Record(ctx, goodRun())
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	b, err := svc.Record(ctx, goodRun())
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if a.StableID != b.StableID {
		t.Errorf("re-recording derived a new ID: %s vs %s", a.StableID, b.StableID)
	}
	n, _ := store.Count(ctx)
	if n != 1 {
		t.Errorf("store count = %d, want 1 (idempotent)", n)
	}
}

func TestRecordValidation(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	cases := []struct {
		name string
		mut  func(e *Execution)
	}{
		{"no recipe", func(e *Execution) { e.RecipeID = "" }},
		{"bad outcome", func(e *Execution) { e.Outcome = "maybe" }},
		{"negative follow-ups", func(e *Execution) { e.FollowUpRounds = -1 }},
		{"source without ID", func(e *Execution) { e.Sources = []memory.SourceOutcome{{Domain: "x.com"}} }},
	}
	for _, tc := range cases {
		e := goodRun()
		tc.mut(&e)
		if _, err := svc.Record(ctx, e); err == nil {
			t.Errorf("%s: expected validation error", tc.name)
		}
	}
}

func TestUsefulnessAggregates(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)

	// Run 1: success with one useful source and one bad one.
	if _, err := svc.Record(ctx, goodRun()); err != nil {
		t.Fatalf("Record: %v", err)
	}
	// Run 2: failure, the low-yield source parsed but still useless, and a
	// new source historically resolves the missing fields.
	if _, err := svc.Record(ctx, Execution{
		RecipeID:       "transfer-news",
		RunID:          "run-2",
		Outcome:        memory.RecipeOutcomeFailure,
		ExecutedAt:     testNow.Add(48 * time.Hour),
		MissingFields:  []string{"deadline_date", "deadline_date"},
		FollowUpRounds: 3,
		Sources: []memory.SourceOutcome{
			{SourceID: "https://lowyield.test/x", Domain: "lowyield.test", Useful: false, Parsed: true},
			{SourceID: "https://good.test/b", Domain: "good.test", Useful: true, Parsed: true, Fields: []string{"deadline_date"}},
		},
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}

	rep, err := svc.Usefulness(ctx, "transfer-news")
	if err != nil {
		t.Fatalf("Usefulness: %v", err)
	}
	if rep.Runs != 2 || rep.Successes != 1 || rep.Failures != 1 {
		t.Errorf("outcomes = %+v, want 2 runs (1 success, 1 failure)", rep)
	}
	if rep.AvgSourceCount != 2 {
		t.Errorf("avg source count = %v, want 2", rep.AvgSourceCount)
	}
	if rep.FollowUpFrequency != 2 {
		t.Errorf("follow-up frequency = %v, want 2", rep.FollowUpFrequency)
	}
	if rep.MissingFieldCounts["deadline_date"] != 2 {
		t.Errorf("missing field counts = %v, want deadline_date:2", rep.MissingFieldCounts)
	}

	low := rep.Sources["https://lowyield.test/x"]
	if low.Observations != 2 || low.UsefulCount != 0 || low.ParseFailures != 1 || low.AmbiguityCount != 1 {
		t.Errorf("low-yield aggregate = %+v", low)
	}
	good := rep.Sources["https://good.test/b"]
	if good.UsefulnessScore() != 1 || len(good.FieldsResolved) != 1 || good.FieldsResolved[0] != "deadline_date" {
		t.Errorf("good aggregate = %+v", good)
	}
}

func TestUsefulnessUnknownRecipe(t *testing.T) {
	svc, _ := newTestService(t)
	rep, err := svc.Usefulness(context.Background(), "no-such-recipe")
	if err != nil {
		t.Fatalf("Usefulness: %v", err)
	}
	if rep.Runs != 0 {
		t.Errorf("unknown recipe returned %d runs, want 0", rep.Runs)
	}
}

func TestPlannerHintsRanksAndNeverBlacklists(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	if _, err := svc.Record(ctx, goodRun()); err != nil {
		t.Fatalf("Record: %v", err)
	}

	block, err := svc.PlannerHints(ctx, "transfer-news")
	if err != nil {
		t.Fatalf("PlannerHints: %v", err)
	}
	for _, want := range []string{
		"transfer-news",
		"https://example.com/a",
		"example.com",
		"https://lowyield.test/x",
		"ADVISORY RANKING, NEVER A BLACKLIST",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("hint block missing %q:\n%s", want, block)
		}
	}
	// Ranking: the useful source is listed before the low-yield one.
	if strings.Index(block, "example.com/a") > strings.Index(block, "lowyield.test/x") {
		t.Error("useful source not ranked before the low-yield source")
	}
	// No hidden hard block: the block never instructs skipping a source.
	if strings.Contains(block, "do not use") || strings.Contains(block, "exclude") {
		t.Error("hint block contains hard-blocking language")
	}

	// A recipe without history renders no hints.
	block, err = svc.PlannerHints(ctx, "fresh-recipe")
	if err != nil {
		t.Fatalf("PlannerHints: %v", err)
	}
	if block != "" {
		t.Errorf("expected no hints for an unknown recipe, got %q", block)
	}
}

func TestPlannerHintsMissingFieldsTargeting(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	if _, err := svc.Record(ctx, Execution{
		RecipeID:      "draft-preview",
		Outcome:       memory.RecipeOutcomePartial,
		MissingFields: []string{"kickoff_time"},
		Sources: []memory.SourceOutcome{
			{SourceID: "https://good.test/a", Useful: true, Parsed: true, Fields: []string{"kickoff_time"}},
		},
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	block, err := svc.PlannerHints(ctx, "draft-preview")
	if err != nil {
		t.Fatalf("PlannerHints: %v", err)
	}
	if !strings.Contains(block, "kickoff_time") || !strings.Contains(block, "resolved: kickoff_time") {
		t.Errorf("hint block missing the historically-resolving query target:\n%s", block)
	}
}

func TestNewServiceNilStore(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic for nil store")
		}
	}()
	NewService(nil, nil)
}
