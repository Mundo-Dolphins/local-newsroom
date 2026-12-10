package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/correctionmemory"
)

// TestStoreMemoryServiceCorrectionPriorities proves the wiring for issue
// #150: a recorded factual correction raises the verification priority for
// its entity/field in future runs — the planner and researcher hint blocks
// carry an explicit re-check instruction, and the corrected value itself
// never leaks into the prompts.
func TestStoreMemoryServiceCorrectionPriorities(t *testing.T) {
	ctx := context.Background()
	svc, err := NewMemoryService(ctx, MemoryConfig{Enabled: true, DBPath: ":memory:"})
	if err != nil {
		t.Fatalf("NewMemoryService: %v", err)
	}
	if svc == nil {
		t.Fatal("expected a memory service for an enabled in-memory store")
	}
	defer func() { _ = svc.Close() }()

	stored, ok := svc.(*storeMemoryService)
	if !ok {
		t.Skip("memory service implementation changed; correction wiring no longer applies")
	}

	// Without corrections, no correction block is rendered.
	hints, _, err := stored.PlannerHints(ctx, "Malik Willis injury update")
	if err != nil {
		t.Fatalf("PlannerHints: %v", err)
	}
	if strings.Contains(hints, "VERIFICATION PRIORITIES") {
		t.Error("correction block rendered without any correction")
	}

	// Record a factual correction about the entity/field.
	corrections := correctionmemory.NewService(stored.store.Store(), nil)
	_, err = corrections.Record(ctx, correctionmemory.Correction{
		EntityKind:     "person",
		EntityName:     "Malik Willis",
		Field:          "position",
		OriginalClaim:  "Malik Willis is a wide receiver.",
		CorrectedClaim: "Malik Willis is a quarterback.",
		Reason:         "previous output mislabeled the position",
		CorrectedBy:    "editor-1",
		CorrectedAt:    time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("Record correction: %v", err)
	}

	// The planner block now targets the corrected field explicitly.
	hints, _, err = stored.PlannerHints(ctx, "Malik Willis injury update")
	if err != nil {
		t.Fatalf("PlannerHints: %v", err)
	}
	if !strings.Contains(hints, "VERIFICATION PRIORITIES") {
		t.Fatal("planner hints missing the verification-priority block")
	}
	if !strings.Contains(hints, "Malik Willis") || !strings.Contains(hints, "position") {
		t.Errorf("planner hints do not target the corrected entity/field: %q", hints)
	}
	if !strings.Contains(hints, "explicitly re-check") {
		t.Errorf("planner hints miss the re-check instruction: %q", hints)
	}
	// Safety: the corrected value never reaches the prompt.
	if strings.Contains(hints, "quarterback") {
		t.Error("planner hints leak the corrected value")
	}

	// The researcher block carries the same priority, values excluded.
	hints, _, err = stored.ResearcherHints(ctx, "Malik Willis injury update")
	if err != nil {
		t.Fatalf("ResearcherHints: %v", err)
	}
	if !strings.Contains(hints, "previous run got wrong") || !strings.Contains(hints, "position") {
		t.Errorf("researcher hints missing the correction priority: %q", hints)
	}
	if strings.Contains(hints, "quarterback") {
		t.Error("researcher hints leak the corrected value")
	}

	// An unrelated topic gets no correction block.
	hints, _, err = stored.PlannerHints(ctx, "Trades around the league")
	if err != nil {
		t.Fatalf("PlannerHints: %v", err)
	}
	if strings.Contains(hints, "Malik Willis") {
		t.Error("unrelated topic pulled in the correction block")
	}
}
