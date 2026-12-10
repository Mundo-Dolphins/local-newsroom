package suggestions

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
)

var testNow = time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)

func newTestService(t *testing.T) (*Service, *memorystore.FakeStore) {
	t.Helper()
	store := memorystore.NewFakeStore()
	svc := NewService(store, func() time.Time { return testNow })
	return svc, store
}

// putPattern stores one editorial pattern record with the given occurrences.
func putPattern(t *testing.T, store memorystore.Store, category, groupKey string, n int, author, subjectKind, subjectName string) *memory.MemoryRecord {
	t.Helper()
	rec := memory.NewMemoryRecord(testNow)
	rec.Kind = memory.KindEditorialPattern
	rec.Scope = memory.ScopeNewsroom
	rec.Subject = memory.EntityRef{Kind: "pattern", Name: "pattern-" + category + "-" + groupKey}
	rec.Volatility = memory.VolatileStatic
	rec.Freshness = memory.Freshness{LastVerifiedAt: testNow}
	rec.Confidence = memory.ConfidenceMedium

	var occs []memory.PatternOccurrence
	for i := 0; i < n; i++ {
		occs = append(occs, memory.PatternOccurrence{
			RecordID:    "mem-fb-" + category + "-" + itoa(i),
			Feedback:    "editor removed unsupported superlatives",
			Author:      author,
			GivenAt:     testNow.Add(time.Duration(i) * time.Hour),
			SubjectKind: subjectKind,
			SubjectName: subjectName,
			Category:    category,
			Field:       "summary",
		})
	}
	if err := rec.EncodeValue(memory.PatternRecord{
		Category:       category,
		GroupKey:       groupKey,
		MinOccurrences: n,
		Occurrences:    occs,
		SampleFeedback: occs[0].Feedback,
	}, testNow); err != nil {
		t.Fatalf("encode pattern: %v", err)
	}
	rec.StableID = memorystore.DeriveStableID(rec)
	if err := store.Write(context.Background(), rec); err != nil {
		t.Fatalf("write pattern: %v", err)
	}
	return rec
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func decode(t *testing.T, rec *memory.MemoryRecord) memory.SuggestionRecord {
	t.Helper()
	v, err := rec.DecodeValue()
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	sugg, ok := v.(memory.SuggestionRecord)
	if !ok {
		t.Fatalf("value is %T, want memory.SuggestionRecord", v)
	}
	return sugg
}

func TestGenerateCreatesSuggestionWithEvidence(t *testing.T) {
	ctx := context.Background()
	svc, store := newTestService(t)
	putPattern(t, store, "unsupported_certainty", "javi", 11, "javi", "document", "postgame-1.md")

	got, err := svc.Generate(ctx, Config{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 suggestion, got %d", len(got))
	}
	rec := got[0]
	if rec.Kind != memory.KindSuggestion {
		t.Errorf("kind = %q, want suggestion", rec.Kind)
	}
	val := decode(t, rec)

	// Suggestion target: facts policy for a fact-changing category.
	if val.TargetScope != TargetFactsPolicy {
		t.Errorf("target scope = %q, want %q", val.TargetScope, TargetFactsPolicy)
	}
	// Evidence count + supporting feedback IDs.
	if len(val.Evidence) != 11 {
		t.Errorf("evidence count = %d, want 11", len(val.Evidence))
	}
	for _, id := range val.Evidence {
		if !strings.HasPrefix(id, "mem-fb-unsupported_certainty-") {
			t.Errorf("evidence id %q does not trace to a feedback record", id)
		}
	}
	// Proposed wording + proposal text embed the evidence count.
	if val.Wording == "" {
		t.Error("wording is required")
	}
	if !strings.Contains(val.Proposal, "11") {
		t.Errorf("proposal %q does not state the evidence count", val.Proposal)
	}
	if !strings.Contains(val.Proposal, val.Wording) {
		t.Errorf("proposal %q does not embed the proposed wording", val.Proposal)
	}
	// Confidence is on the record and never above medium.
	if rec.Confidence != memory.ConfidenceMedium {
		t.Errorf("confidence = %q, want medium (11 >= 5)", rec.Confidence)
	}
	if rec.Confidence == memory.ConfidenceHigh {
		t.Error("generated suggestions must never reach high confidence")
	}
	// New suggestions start proposed: no automatic write anywhere.
	if val.Status != memory.SuggestionProposed {
		t.Errorf("status = %q, want proposed", val.Status)
	}
	// Provenance traces back to the source pattern.
	if len(rec.Provenance.DerivedFrom) != 1 {
		t.Errorf("derived_from = %v, want the source pattern ID", rec.Provenance.DerivedFrom)
	}
	// The record persisted and validates.
	stored, err := store.Get(ctx, rec.StableID)
	if err != nil || stored == nil {
		t.Fatalf("suggestion not persisted: %v", err)
	}
	if err := stored.Validate(); err != nil {
		t.Errorf("persisted suggestion invalid: %v", err)
	}
}

func TestGenerateConfidenceLadder(t *testing.T) {
	ctx := context.Background()
	svc, store := newTestService(t)
	putPattern(t, store, "tone_style", "all", 3, "", "document", "a.md")

	got, err := svc.Generate(ctx, Config{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 suggestion, got %d", len(got))
	}
	if got[0].Confidence != memory.ConfidenceLow {
		t.Errorf("confidence = %q, want low (3 < 5)", got[0].Confidence)
	}
}

func TestGenerateTargets(t *testing.T) {
	cases := []struct {
		category, author, subjectKind, subjectName string
		wantScope, wantID                          string
	}{
		{"recipe_instructions", "", "recipe", "postgame", TargetRecipeInstructions, "postgame"},
		{"factual_correction", "", "", "", TargetFactsPolicy, ""},
		{"attribution_correction", "", "", "", TargetFactsPolicy, ""},
		{"vocabulary_translation", "", "", "", TargetVocabulary, ""},
		{"tone_style", "javi", "", "", TargetAuthorStyle, "javi"},
		{"tone_style", "", "", "", TargetCommonStyle, ""},
		{"omission", "", "", "", TargetCommonStyle, ""},
	}
	for _, tc := range cases {
		ctx := context.Background()
		svc, store := newTestService(t)
		putPattern(t, store, tc.category, "g", 3, tc.author, tc.subjectKind, tc.subjectName)
		got, err := svc.Generate(ctx, Config{})
		if err != nil {
			t.Fatalf("%s: Generate: %v", tc.category, err)
		}
		if len(got) != 1 {
			t.Fatalf("%s: expected 1 suggestion, got %d", tc.category, len(got))
		}
		val := decode(t, got[0])
		if val.TargetScope != tc.wantScope || val.TargetID != tc.wantID {
			t.Errorf("%s: target = (%q,%q), want (%q,%q)", tc.category, val.TargetScope, val.TargetID, tc.wantScope, tc.wantID)
		}
	}
}

func TestGenerateThreshold(t *testing.T) {
	ctx := context.Background()
	svc, store := newTestService(t)
	putPattern(t, store, "tone_style", "g", 2, "", "", "")

	got, err := svc.Generate(ctx, Config{MinOccurrences: 3})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected no suggestion below the configured threshold, got %d", len(got))
	}

	got, err = svc.Generate(ctx, Config{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(got) != 1 {
		t.Errorf("expected the pattern's own threshold to allow the suggestion, got %d", len(got))
	}
}

func TestGenerateIdempotent(t *testing.T) {
	ctx := context.Background()
	svc, store := newTestService(t)
	putPattern(t, store, "unsupported_certainty", "g", 5, "", "", "")

	first, err := svc.Generate(ctx, Config{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	second, err := svc.Generate(ctx, Config{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if first[0].StableID != second[0].StableID {
		t.Errorf("regeneration changed the stable ID: %s vs %s", first[0].StableID, second[0].StableID)
	}
	n, err := store.Count(ctx)
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if n != 2 { // 1 pattern + 1 suggestion
		t.Errorf("store count = %d, want 2 (no duplicate suggestions)", n)
	}
}

func TestReviewAcceptRejectDefer(t *testing.T) {
	ctx := context.Background()
	svc, store := newTestService(t)
	putPattern(t, store, "unsupported_certainty", "g", 5, "", "", "")
	gen, err := svc.Generate(ctx, Config{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	id := gen[0].StableID

	// Defer first: a deferral keeps the suggestion reviewable.
	rec, err := svc.Review(ctx, id, DecisionDefer, "editor-1")
	if err != nil {
		t.Fatalf("Review defer: %v", err)
	}
	if val := decode(t, rec); val.Status != memory.SuggestionDeferred || val.ReviewedBy != "editor-1" {
		t.Fatalf("defer not persisted: %+v", val)
	}

	// Then accept: the decision is recorded with reviewer, timestamp and
	// provenance.
	rec, err = svc.Review(ctx, id, DecisionAccept, "editor-2")
	if err != nil {
		t.Fatalf("Review accept: %v", err)
	}
	val := decode(t, rec)
	if val.Status != memory.SuggestionApproved {
		t.Errorf("status = %q, want approved", val.Status)
	}
	if val.ReviewedBy != "editor-2" || !val.ReviewedAt.Equal(testNow) {
		t.Errorf("review stamp = (%q, %v), want (editor-2, testNow)", val.ReviewedBy, val.ReviewedAt)
	}
	found := false
	for _, src := range rec.Provenance.Sources {
		if src.SourceType == "user" && src.SourceID == "editor-2" {
			found = true
		}
	}
	if !found {
		t.Error("accepted suggestion does not record decision provenance")
	}
	// The decision persisted.
	stored, err := store.Get(ctx, id)
	if err != nil || stored == nil {
		t.Fatalf("reviewed suggestion not persisted: %v", err)
	}
	if val := decode(t, stored); val.Status != memory.SuggestionApproved {
		t.Errorf("persisted status = %q, want approved", val.Status)
	}

	// A final decision is immutable.
	if _, err := svc.Review(ctx, id, DecisionReject, "editor-3"); !errors.Is(err, ErrAlreadyDecided) {
		t.Errorf("re-deciding an accepted suggestion: err = %v, want ErrAlreadyDecided", err)
	}
}

func TestReviewErrors(t *testing.T) {
	ctx := context.Background()
	svc, store := newTestService(t)

	if _, err := svc.Review(ctx, "mem-nope", DecisionAccept, "editor"); !memorystore.IsNotFound(err) {
		t.Errorf("missing record: err = %v, want NotFound", err)
	}
	if _, err := svc.Review(ctx, "mem-x", DecisionAccept, ""); err == nil {
		t.Error("expected error for empty reviewer")
	}
	if _, err := svc.Review(ctx, "mem-x", Decision("maybe"), "editor"); err == nil {
		t.Error("expected error for unknown decision")
	}

	// A non-suggestion record is refused.
	rec := memory.NewMemoryRecord(testNow)
	rec.Kind = memory.KindEditorialFeedback
	rec.Scope = memory.ScopeNewsroom
	rec.Subject = memory.EntityRef{Kind: "document", Name: "d.md"}
	rec.Volatility = memory.VolatileStatic
	rec.Confidence = memory.ConfidenceMedium
	if err := rec.EncodeValue(memory.FeedbackRecord{Feedback: "f", GivenBy: "e", GivenAt: testNow}, testNow); err != nil {
		t.Fatalf("encode: %v", err)
	}
	rec.StableID = memorystore.DeriveStableID(rec)
	if err := store.Write(ctx, rec); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := svc.Review(ctx, rec.StableID, DecisionAccept, "editor"); !errors.Is(err, ErrNotSuggestion) {
		t.Errorf("err = %v, want ErrNotSuggestion", err)
	}
}

func TestRegenerationPreservesDecision(t *testing.T) {
	ctx := context.Background()
	svc, store := newTestService(t)
	putPattern(t, store, "unsupported_certainty", "g", 5, "", "", "")
	gen, err := svc.Generate(ctx, Config{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if _, err := svc.Review(ctx, gen[0].StableID, DecisionReject, "editor"); err != nil {
		t.Fatalf("Review: %v", err)
	}

	// Regenerate: the rejected suggestion must survive untouched.
	got, err := svc.Generate(ctx, Config{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("regeneration emitted %d records, want 0 (decision preserved)", len(got))
	}
	stored, err := store.Get(ctx, gen[0].StableID)
	if err != nil || stored == nil {
		t.Fatalf("suggestion lost: %v", err)
	}
	if val := decode(t, stored); val.Status != memory.SuggestionRejected {
		t.Errorf("status = %q, want rejected (decision must not be undone)", val.Status)
	}
}

func TestListFilters(t *testing.T) {
	ctx := context.Background()
	svc, store := newTestService(t)
	putPattern(t, store, "unsupported_certainty", "a", 5, "", "", "")
	putPattern(t, store, "vocabulary_translation", "b", 5, "", "", "")
	if _, err := svc.Generate(ctx, Config{}); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	list, err := svc.List(ctx, "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("List = %d, want 2", len(list))
	}
	if _, err := svc.Review(ctx, list[0].StableID, DecisionDefer, "editor"); err != nil {
		t.Fatalf("Review: %v", err)
	}
	deferred, err := svc.List(ctx, memory.SuggestionDeferred)
	if err != nil {
		t.Fatalf("List deferred: %v", err)
	}
	if len(deferred) != 1 {
		t.Errorf("deferred list = %d, want 1", len(deferred))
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

func TestParseDecision(t *testing.T) {
	for _, s := range []string{"accept", "reject", "defer", " ACCEPT "} {
		if _, err := ParseDecision(s); err != nil {
			t.Errorf("ParseDecision(%q): %v", s, err)
		}
	}
	if _, err := ParseDecision("apply"); err == nil {
		t.Error("expected error for unknown decision")
	}
}

func TestGenerateEmptyStore(t *testing.T) {
	svc, _ := newTestService(t)
	got, err := svc.Generate(context.Background(), Config{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected no suggestions, got %d", len(got))
	}
}

func TestGenerateNoPatternsForKind(t *testing.T) {
	// A feedback record alone must not produce suggestions: suggestions come
	// from repeated patterns, not single observations.
	ctx := context.Background()
	svc, store := newTestService(t)
	rec := memory.NewMemoryRecord(testNow)
	rec.Kind = memory.KindEditorialFeedback
	rec.Scope = memory.ScopeNewsroom
	rec.Subject = memory.EntityRef{Kind: "document", Name: "d.md"}
	rec.Volatility = memory.VolatileStatic
	rec.Confidence = memory.ConfidenceMedium
	if err := rec.EncodeValue(memory.FeedbackRecord{Feedback: "f", GivenBy: "e", GivenAt: testNow}, testNow); err != nil {
		t.Fatalf("encode: %v", err)
	}
	rec.StableID = memorystore.DeriveStableID(rec)
	if err := store.Write(ctx, rec); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := svc.Generate(ctx, Config{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected no suggestions from a single feedback record, got %d", len(got))
	}
}
