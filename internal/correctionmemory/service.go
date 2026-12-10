// Package correctionmemory turns factual corrections into verification
// priorities for future runs (issue #150).
//
// A correction records that a previous output got a specific entity/field
// wrong and what the corrected form is. The package persists corrections as
// KindCorrection memory records and projects them back as verification
// hints: when a future run touches the same entity/field, the correction
// raises the verification priority for exactly that field — the run must
// explicitly re-check it against live sources.
//
// Safety model (the ticket's invariants):
//
//   - a correction is never copied as truth: the corrected value never
//     appears in a rendered hint block, only the entity/field to re-check
//     and the instruction to verify it;
//   - a correction is a hint, not a bypass: no rendering instructs a
//     consumer to reuse the corrected value without sourcing it;
//   - a current source can supersede an old correction: superseded (or
//     invalidated) corrections drop out of the hint set, and the newer
//     correction takes over the priority;
//   - correction provenance is retained: who corrected, when, and which
//     record/run the correction traces to.
package correctionmemory

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
)

// HintLimit bounds the number of correction hints rendered into a prompt
// block, keeping the block bounded even after many corrections accumulate.
const HintLimit = 10

// Correction is the structured input for recording a factual correction.
type Correction struct {
	// EntityKind is the corrected entity's category ("person", "team", ...).
	// Empty defaults to "entity".
	EntityKind string

	// EntityName is the canonical name of the corrected entity. Required.
	EntityName string

	// Field names the corrected aspect of the entity (e.g. "position",
	// "jersey_number"). Empty means the correction is about the entity as a
	// whole.
	Field string

	// OriginalClaim is the claim as it was (verbatim where possible).
	// Required.
	OriginalClaim string

	// CorrectedClaim is the claim as it should read. It is retained for
	// provenance but is never rendered as truth: it is context for the
	// human, and the field itself is what future runs re-check. Required.
	CorrectedClaim string

	// Reason is why the correction was made.
	Reason string

	// CorrectedBy is the identifier of the person who issued the
	// correction. Required.
	CorrectedBy string

	// CorrectedAt is when the correction was issued (UTC). Zero defaults to
	// the service clock.
	CorrectedAt time.Time

	// SourceMemoryID is the stable ID of the memory record whose value was
	// wrong, when known. It is retained as provenance (derived_from) so the
	// correction traces back to the claim it fixes.
	SourceMemoryID string

	// AffectedRunID is the run that produced the original claim, if known.
	AffectedRunID string
}

// Validate checks the correction's required fields.
func (c Correction) Validate() error {
	if c.EntityName == "" {
		return fmt.Errorf("correction: entity_name is required")
	}
	if c.OriginalClaim == "" {
		return fmt.Errorf("correction: original_claim is required")
	}
	if c.CorrectedClaim == "" {
		return fmt.Errorf("correction: corrected_claim is required")
	}
	if c.CorrectedBy == "" {
		return fmt.Errorf("correction: corrected_by is required")
	}
	return nil
}

// Hint is one verification-priority hint derived from an active correction:
// the entity/field a future run must explicitly re-check, plus the
// correction's provenance. The corrected value is deliberately absent: a
// hint says what to re-verify, never what the answer is.
type Hint struct {
	// CorrectionID is the stable ID of the correction record.
	CorrectionID memory.MemoryStableID

	// EntityKind / EntityName / Field name what must be re-checked.
	EntityKind string
	EntityName string
	Field      string

	// Reason is why the correction was made (advisory context).
	Reason string

	// CorrectedBy / CorrectedAt are the correction's provenance.
	CorrectedBy string
	CorrectedAt time.Time
}

// Filter narrows the hint set. Every field is optional.
type Filter struct {
	// EntityName keeps only hints for that entity (case-insensitive exact
	// match on the folded name).
	EntityName string

	// Mentions keeps only hints whose entity name overlaps any of the mention
	// strings (folded containment: the pipeline's mentions are topic phrases
	// and their words, so a correction is relevant when a mention matches a
	// token of the entity name or vice versa). Used by the research pipeline
	// to match a run topic's mentions.
	Mentions []string

	// Limit bounds the result size (0 = HintLimit).
	Limit int
}

// Service records corrections and projects them as verification hints over a
// memorystore.Store.
//
// A Service is safe for concurrent use: it holds only an immutable store and
// clock.
type Service struct {
	store memorystore.Store
	now   func() time.Time
}

// NewService builds a Service over s. now (when non-nil) is the clock used
// for record timestamps; nil uses the real clock.
func NewService(s memorystore.Store, now func() time.Time) *Service {
	if s == nil {
		panic("correctionmemory: NewService with a nil memorystore.Store")
	}
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{store: s, now: now}
}

// Record persists a factual correction as a KindCorrection record and
// returns it.
//
// The record's subject is the corrected entity and its field the corrected
// field, so hints can target exactly what was wrong. Provenance retains the
// correction's origin: the correcting user, the wrong memory record (when
// known) and the affected run. Records are content-addressed
// (memorystore.DeriveStableID), so recording the same correction twice is
// idempotent.
func (s *Service) Record(ctx context.Context, c Correction) (*memory.MemoryRecord, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	now := s.now().UTC()
	if c.CorrectedAt.IsZero() {
		c.CorrectedAt = now
	}
	c.CorrectedAt = memory.TimeToUTC(c.CorrectedAt)

	entityKind := c.EntityKind
	if entityKind == "" {
		entityKind = "entity"
	}

	rec := memory.NewMemoryRecord(now)
	rec.Kind = memory.KindCorrection
	rec.Scope = memory.ScopeEntity
	rec.Subject = memory.EntityRef{Kind: entityKind, Name: c.EntityName}
	rec.Field = c.Field
	rec.Confidence = memory.ConfidenceHigh // a human correction is a direct human statement
	rec.Volatility = memory.VolatileStatic
	rec.Freshness = memory.Freshness{LastVerifiedAt: now}
	rec.Expiration = memory.Expiration{InvalidationStatus: memory.InvalidationActive}

	p := memory.Provenance{
		UserCorrected: true,
		CorrectedBy:   c.CorrectedBy,
		CorrectedAt:   c.CorrectedAt,
	}
	if c.SourceMemoryID != "" {
		p.DerivedFrom = append(p.DerivedFrom, c.SourceMemoryID)
		p.Sources = append(p.Sources, memory.MemorySource{
			SourceType:  "memory",
			SourceID:    c.SourceMemoryID,
			RetrievedAt: now,
		})
	}
	if c.AffectedRunID != "" {
		p.Sources = append(p.Sources, memory.MemorySource{
			SourceType:  "run",
			SourceID:    c.AffectedRunID,
			RetrievedAt: now,
		})
	}
	p.Sources = append(p.Sources, memory.MemorySource{
		SourceType:  "user",
		SourceID:    c.CorrectedBy,
		Title:       "factual correction",
		RetrievedAt: now,
	})
	rec.Provenance = p

	err := rec.EncodeValue(memory.CorrectionRecord{
		OriginalClaim:     c.OriginalClaim,
		CorrectedClaim:    c.CorrectedClaim,
		Reason:            c.Reason,
		CorrectedBy:       c.CorrectedBy,
		CorrectedAt:       c.CorrectedAt,
		AffectedRunID:     c.AffectedRunID,
		AffectedMemoryIDs: provenanceIDs(p),
	}, now)
	if err != nil {
		return nil, fmt.Errorf("correctionmemory: encode correction: %w", err)
	}
	rec.StableID = memorystore.DeriveStableID(rec)
	if err := rec.Validate(); err != nil {
		return nil, fmt.Errorf("correctionmemory: correction invalid: %w", err)
	}
	if err := s.store.Write(ctx, rec); err != nil {
		return nil, fmt.Errorf("correctionmemory: persist correction: %w", err)
	}
	return rec, nil
}

// Hints returns the active verification hints, most-recent correction first
// (ties broken by entity name then field, deterministic). Superseded and
// invalidated corrections never appear: only the currently authoritative
// correction for an entity/field raises the verification priority.
func (s *Service) Hints(ctx context.Context, f Filter) ([]Hint, error) {
	records, err := s.store.Query(ctx, memorystore.Query{Kind: memory.KindCorrection})
	if err != nil {
		return nil, fmt.Errorf("correctionmemory: query corrections: %w", err)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = HintLimit
	}
	var hints []Hint
	for _, rec := range records {
		h, ok := hintOf(rec)
		if !ok {
			continue
		}
		if !matches(h, f) {
			continue
		}
		hints = append(hints, h)
	}
	sort.Slice(hints, func(i, j int) bool {
		if !hints[i].CorrectedAt.Equal(hints[j].CorrectedAt) {
			return hints[i].CorrectedAt.After(hints[j].CorrectedAt)
		}
		if hints[i].EntityName != hints[j].EntityName {
			return hints[i].EntityName < hints[j].EntityName
		}
		return hints[i].Field < hints[j].Field
	})
	if len(hints) > limit {
		hints = hints[:limit]
	}
	return hints, nil
}

// Supersede marks an old correction as superseded by a newer record: a
// current source (or a newer correction) supersedes the old one, and the old
// correction drops out of the hint set. It delegates to the store's
// supersession lifecycle.
func (s *Service) Supersede(ctx context.Context, oldID, newID memory.MemoryStableID, reason string) (*memory.MemoryRecord, error) {
	rec, err := s.store.Supersede(ctx, string(oldID), string(newID), reason)
	if err != nil {
		return nil, fmt.Errorf("correctionmemory: supersede correction: %w", err)
	}
	return rec, nil
}

// RenderPlannerBlock renders the verification-priority block for the planner
// stage: the entity/fields to re-check explicitly, with their correction
// dates and reasons. Corrected values are never rendered — the block only
// raises verification priority.
//
// An empty hint set renders "".
func RenderPlannerBlock(hints []Hint) string {
	if len(hints) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(correctionFraming)
	b.WriteString("\nVerification priorities from previous factual corrections:\n")
	for _, h := range hints {
		fmt.Fprintf(&b, "- %s", h.EntityName)
		if h.Field != "" {
			fmt.Fprintf(&b, " %s", h.Field)
		}
		if !h.CorrectedAt.IsZero() {
			fmt.Fprintf(&b, " (corrected %s", h.CorrectedAt.UTC().Format("2006-01-02"))
			if h.Reason != "" {
				fmt.Fprintf(&b, ": %s", h.Reason)
			}
			b.WriteString(")")
		}
		b.WriteString(" — explicitly re-check against live sources before use\n")
	}
	return b.String()
}

// RenderResearcherBlock renders the verification-priority block for the
// researcher stage. Like the planner block it carries entity/field names
// only: the corrected value stays out of the prompt so a correction can
// never be laundered into a claim without live-source verification.
//
// An empty hint set renders "".
func RenderResearcherBlock(hints []Hint) string {
	if len(hints) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(correctionFraming)
	b.WriteString("\nFields a previous run got wrong — re-check each explicitly:\n")
	for _, h := range hints {
		fmt.Fprintf(&b, "- %s", h.EntityName)
		if h.Field != "" {
			fmt.Fprintf(&b, " %s", h.Field)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// correctionFraming is the mandatory invariant framing carried by every
// rendered block: corrections raise verification priority, they are not
// truth and never bypass sourcing.
const correctionFraming = `VERIFICATION PRIORITIES FROM EDITORIAL MEMORY — RE-CHECK, NEVER COPY.
- A previous output was corrected on these entity/field combinations.
- Explicitly re-check each listed field against current live sources; do not assume the previous value (corrected or not) is right.
- The corrected value is NOT shown here: it must come from a live source in this run, or the field stays unverified.`

// hintOf projects an active correction record into a Hint.
func hintOf(rec *memory.MemoryRecord) (Hint, bool) {
	if rec == nil || rec.Kind != memory.KindCorrection {
		return Hint{}, false
	}
	var payload memory.CorrectionRecord
	if err := json.Unmarshal(rec.Value, &payload); err != nil {
		return Hint{}, false
	}
	entityKind := rec.Subject.Kind
	if entityKind == "" {
		entityKind = "entity"
	}
	return Hint{
		CorrectionID: rec.StableID,
		EntityKind:   entityKind,
		EntityName:   rec.Subject.Name,
		Field:        rec.Field,
		Reason:       payload.Reason,
		CorrectedBy:  payload.CorrectedBy,
		CorrectedAt:  payload.CorrectedAt,
	}, true
}

// matches applies the filter to a hint.
func matches(h Hint, f Filter) bool {
	if f.EntityName != "" && !strings.EqualFold(fold(h.EntityName), fold(f.EntityName)) {
		return false
	}
	if len(f.Mentions) > 0 {
		matched := false
		fe := fold(h.EntityName)
		for _, m := range f.Mentions {
			fm := fold(m)
			if len(fm) < 3 || fe == "" {
				continue
			}
			if strings.Contains(fe, fm) || strings.Contains(fm, fe) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// fold normalizes a name for matching: trim, collapse whitespace, lowercase.
func fold(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// provenanceIDs extracts the derived-from IDs from a provenance block.
func provenanceIDs(p memory.Provenance) []string {
	return append([]string(nil), p.DerivedFrom...)
}
