package correctionmemory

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

func newTestService(t *testing.T) (*Service, *memorystore.FakeStore, *time.Time) {
	t.Helper()
	store := memorystore.NewFakeStore()
	clock := testNow
	now := func() time.Time { return clock }
	return NewService(store, now), store, &clock
}

func positionCorrection() Correction {
	return Correction{
		EntityKind:     "person",
		EntityName:     "Malik Willis",
		Field:          "position",
		OriginalClaim:  "Malik Willis is a wide receiver.",
		CorrectedClaim: "Malik Willis is a quarterback.",
		Reason:         "factual_correction: the previous output mislabeled the position",
		CorrectedBy:    "editor-1",
		SourceMemoryID: "mem-fact-001",
		AffectedRunID:  "run-2025-06-01",
		CorrectedAt:    testNow,
	}
}

func TestRecordPersistsCorrectionWithProvenance(t *testing.T) {
	ctx := context.Background()
	svc, store, _ := newTestService(t)

	rec, err := svc.Record(ctx, positionCorrection())
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if rec.Kind != memory.KindCorrection {
		t.Errorf("kind = %q, want correction", rec.Kind)
	}
	if rec.Subject.Kind != "person" || rec.Subject.Name != "Malik Willis" {
		t.Errorf("subject = %+v, want person/Malik Willis", rec.Subject)
	}
	if rec.Field != "position" {
		t.Errorf("field = %q, want position", rec.Field)
	}
	// Provenance retained: correcting user, wrong memory record, affected run.
	if !rec.Provenance.UserCorrected || rec.Provenance.CorrectedBy != "editor-1" {
		t.Errorf("provenance user correction = %+v", rec.Provenance)
	}
	if len(rec.Provenance.DerivedFrom) != 1 || rec.Provenance.DerivedFrom[0] != "mem-fact-001" {
		t.Errorf("derived_from = %v, want [mem-fact-001]", rec.Provenance.DerivedFrom)
	}
	types := map[string]bool{}
	for _, src := range rec.Provenance.Sources {
		types[src.SourceType] = true
	}
	for _, want := range []string{"memory", "run", "user"} {
		if !types[want] {
			t.Errorf("provenance missing source type %q", want)
		}
	}
	// The corrected claim is retained in the payload (for provenance), even
	// though it is never rendered as truth.
	var payload memory.CorrectionRecord
	if err := json.Unmarshal(rec.Value, &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.CorrectedClaim != "Malik Willis is a quarterback." {
		t.Errorf("corrected claim lost: %q", payload.CorrectedClaim)
	}
	// Persisted and valid.
	stored, err := store.Get(ctx, rec.StableID)
	if err != nil || stored == nil {
		t.Fatalf("correction not persisted: %v", err)
	}
	if err := stored.Validate(); err != nil {
		t.Errorf("persisted correction invalid: %v", err)
	}
}

func TestRecordIdempotent(t *testing.T) {
	ctx := context.Background()
	svc, store, _ := newTestService(t)
	a, err := svc.Record(ctx, positionCorrection())
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	b, err := svc.Record(ctx, positionCorrection())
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
	svc, _, _ := newTestService(t)
	cases := []struct {
		name string
		mut  func(c *Correction)
	}{
		{"no entity", func(c *Correction) { c.EntityName = "" }},
		{"no original claim", func(c *Correction) { c.OriginalClaim = "" }},
		{"no corrected claim", func(c *Correction) { c.CorrectedClaim = "" }},
		{"no corrector", func(c *Correction) { c.CorrectedBy = "" }},
	}
	for _, tc := range cases {
		c := positionCorrection()
		tc.mut(&c)
		if _, err := svc.Record(ctx, c); err == nil {
			t.Errorf("%s: expected validation error", tc.name)
		}
	}
}

func TestHintsTargetedReCheck(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)
	if _, err := svc.Record(ctx, positionCorrection()); err != nil {
		t.Fatalf("Record: %v", err)
	}

	// A hint targets exactly the corrected entity/field.
	hints, err := svc.Hints(ctx, Filter{EntityName: "malik willis"})
	if err != nil {
		t.Fatalf("Hints: %v", err)
	}
	if len(hints) != 1 {
		t.Fatalf("hints = %d, want 1", len(hints))
	}
	h := hints[0]
	if h.EntityName != "Malik Willis" || h.Field != "position" {
		t.Errorf("hint targets = %q/%q, want Malik Willis/position", h.EntityName, h.Field)
	}
	if h.CorrectedBy != "editor-1" || !h.CorrectedAt.Equal(testNow) {
		t.Errorf("hint provenance = (%q, %v)", h.CorrectedBy, h.CorrectedAt)
	}

	// A different entity gets no hint.
	hints, err = svc.Hints(ctx, Filter{EntityName: "Tua Tagovailoa"})
	if err != nil {
		t.Fatalf("Hints: %v", err)
	}
	if len(hints) != 0 {
		t.Errorf("unrelated entity got %d hints, want 0", len(hints))
	}

	// Mention matching (what the pipeline uses for a run topic).
	hints, err = svc.Hints(ctx, Filter{Mentions: []string{"transfer news", "Malik Willis"}})
	if err != nil {
		t.Fatalf("Hints: %v", err)
	}
	if len(hints) != 1 {
		t.Errorf("mention-matched hints = %d, want 1", len(hints))
	}
}

func TestHintsExcludeSupersededAndInvalidated(t *testing.T) {
	ctx := context.Background()
	svc, store, clock := newTestService(t)
	old, err := svc.Record(ctx, positionCorrection())
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	// A current source supersedes the old correction (two days later).
	*clock = testNow.Add(48 * time.Hour)
	newer, err := svc.Record(ctx, Correction{
		EntityKind:     "person",
		EntityName:     "Malik Willis",
		Field:          "position",
		OriginalClaim:  "Malik Willis is a quarterback.",
		CorrectedClaim: "Malik Willis is a running back.",
		Reason:         "current source shows a new position",
		CorrectedBy:    "editor-2",
		CorrectedAt:    testNow.Add(48 * time.Hour),
	})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if _, err := svc.Supersede(ctx, old.StableID, newer.StableID, "superseded by current source"); err != nil {
		t.Fatalf("Supersede: %v", err)
	}

	hints, err := svc.Hints(ctx, Filter{EntityName: "Malik Willis"})
	if err != nil {
		t.Fatalf("Hints: %v", err)
	}
	if len(hints) != 1 {
		t.Fatalf("hints = %d, want 1 (only the superseding correction)", len(hints))
	}
	if hints[0].CorrectionID != newer.StableID {
		t.Errorf("active hint = %s, want the superseding correction %s", hints[0].CorrectionID, newer.StableID)
	}

	// Invalidating the remaining correction removes it too: stale/superseded
	// corrections never raise verification priority.
	if _, err := store.Invalidate(ctx, newer.StableID, "correction itself was wrong"); err != nil {
		t.Fatalf("Invalidate: %v", err)
	}
	hints, err = svc.Hints(ctx, Filter{})
	if err != nil {
		t.Fatalf("Hints: %v", err)
	}
	if len(hints) != 0 {
		t.Errorf("invalidated correction still hinted: %d hints", len(hints))
	}
}

func TestHintsOrderingAndLimit(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)
	older := positionCorrection()
	older.CorrectedAt = testNow.Add(-24 * time.Hour)
	older.EntityName = "Zed Adams"
	newer := positionCorrection()
	newer.EntityName = "Ann Beta"
	if _, err := svc.Record(ctx, older); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if _, err := svc.Record(ctx, newer); err != nil {
		t.Fatalf("Record: %v", err)
	}
	hints, err := svc.Hints(ctx, Filter{})
	if err != nil {
		t.Fatalf("Hints: %v", err)
	}
	if len(hints) != 2 || hints[0].EntityName != "Ann Beta" {
		t.Errorf("hints not most-recent-first: %+v", hints)
	}
	limited, err := svc.Hints(ctx, Filter{Limit: 1})
	if err != nil {
		t.Fatalf("Hints: %v", err)
	}
	if len(limited) != 1 {
		t.Errorf("limit not applied: %d hints", len(limited))
	}
}

func TestRenderBlocksNeverContainCorrectedValue(t *testing.T) {
	hints := []Hint{{
		CorrectionID: "mem-c1",
		EntityKind:   "person",
		EntityName:   "Malik Willis",
		Field:        "position",
		Reason:       "mislabeled the position",
		CorrectedBy:  "editor-1",
		CorrectedAt:  testNow,
	}}

	for name, block := range map[string]string{
		"planner":    RenderPlannerBlock(hints),
		"researcher": RenderResearcherBlock(hints),
	} {
		if block == "" {
			t.Fatalf("%s block is empty", name)
		}
		if !strings.Contains(block, "Malik Willis") || !strings.Contains(block, "position") {
			t.Errorf("%s block does not name the entity/field: %q", name, block)
		}
		// The safety invariant: the corrected value is never rendered.
		if strings.Contains(block, "quarterback") {
			t.Errorf("%s block leaks the corrected value", name)
		}
		if !strings.Contains(block, "RE-CHECK, NEVER COPY") {
			t.Errorf("%s block misses the invariant framing", name)
		}
	}

	if RenderPlannerBlock(nil) != "" || RenderResearcherBlock(nil) != "" {
		t.Error("empty hint set must render an empty block")
	}
}

func TestSupersedeErrors(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)
	rec, err := svc.Record(ctx, positionCorrection())
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if _, err := svc.Supersede(ctx, "mem-missing", rec.StableID, "x"); !memorystore.IsNotFound(err) {
		t.Errorf("err = %v, want NotFound", err)
	}
	if _, err := svc.Supersede(ctx, rec.StableID, "", "x"); err == nil {
		t.Error("expected error for empty new ID")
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
