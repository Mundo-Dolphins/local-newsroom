// Package suggestions turns repeated editorial feedback patterns into
// explicit, reviewable improvement suggestions for author profiles and
// recipes (issue #149).
//
// The service consumes the pattern records produced by internal/patterns
// (repeated feedback groups) and distills each qualifying pattern into one
// KindSuggestion memory record carrying:
//
//   - the suggestion target (author style, common style, vocabulary, facts
//     policy, or specific recipe instructions);
//   - the evidence: the count and the stable IDs of the supporting feedback
//     records, so the suggestion is traceable to its exact sources;
//   - the target scope and the proposed wording a reviewer would approve;
//   - a confidence level derived from how often the pattern recurred.
//
// Suggestions are proposals, never applications: the package holds no
// dependency on internal/profiles and never mutates a profile or recipe.
// Reviewing a suggestion (accept/reject/defer) is an explicit, recorded act:
// the decision, its reviewer and its timestamp are persisted on the
// suggestion record, and an accepted suggestion retains the provenance of
// the evidence it was generated from.
package suggestions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
)

// Suggestion targets: the aspects of a profile or recipe a suggestion may
// refine.
const (
	// TargetAuthorStyle targets one author's writing style.
	TargetAuthorStyle = "author_style"
	// TargetCommonStyle targets the newsroom's shared writing style.
	TargetCommonStyle = "common_style"
	// TargetVocabulary targets the preferred vocabulary/terminology.
	TargetVocabulary = "vocabulary"
	// TargetFactsPolicy targets the facts-handling policy.
	TargetFactsPolicy = "facts_policy"
	// TargetRecipeInstructions targets specific recipe instructions.
	TargetRecipeInstructions = "recipe_instructions"
)

// Config controls suggestion generation.
type Config struct {
	// MinOccurrences is the minimum number of pattern occurrences required
	// before a suggestion is generated. Zero means use the pattern record's
	// own recorded threshold; a positive value raises it.
	MinOccurrences int

	// MediumConfidenceAt is the occurrence count at which a generated
	// suggestion earns medium confidence (below it, suggestions are low
	// confidence). Zero defaults to 5. Generated suggestions never reach
	// high confidence: the high rung is reserved for verified facts and
	// human-asserted corrections, and a suggestion is a hypothesis until a
	// human approves it.
	MediumConfidenceAt int
}

// Decision is a human review outcome for a suggestion.
type Decision string

const (
	// DecisionAccept records that a human accepted the suggestion.
	DecisionAccept Decision = "accept"
	// DecisionReject records that a human declined the suggestion.
	DecisionReject Decision = "reject"
	// DecisionDefer records that a human postponed the decision.
	DecisionDefer Decision = "defer"
)

// ParseDecision converts a string into a Decision.
func ParseDecision(s string) (Decision, error) {
	d := Decision(strings.ToLower(strings.TrimSpace(s)))
	switch d {
	case DecisionAccept, DecisionReject, DecisionDefer:
		return d, nil
	default:
		return "", fmt.Errorf("unknown suggestion decision %q (expected accept, reject or defer)", s)
	}
}

// ErrNotSuggestion is returned when a record is not a suggestion record.
var ErrNotSuggestion = errors.New("record is not a suggestion")

// ErrAlreadyDecided is returned when a suggestion already carries a final
// decision (accepted, rejected or applied) and can no longer be re-decided.
var ErrAlreadyDecided = errors.New("suggestion already carries a final decision")

// Service generates and reviews improvement suggestions over a
// memorystore.Store.
//
// A Service is safe for concurrent use: it holds only an immutable store and
// clock.
type Service struct {
	store memorystore.Store
	now   func() time.Time
}

// NewService builds a Service over s. now (when non-nil) is the clock used
// for record timestamps and review stamps; nil uses the real clock.
func NewService(s memorystore.Store, now func() time.Time) *Service {
	if s == nil {
		panic("suggestions: NewService with a nil memorystore.Store")
	}
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{store: s, now: now}
}

// Generate distills the stored editorial pattern records into improvement
// suggestions and persists one KindSuggestion record per qualifying pattern.
//
// Suggestion records are addressed by a stable ID derived from their source
// pattern, so regenerating suggestions is idempotent: the same patterns yield
// the same suggestion IDs and upserting refreshes the record in place.
// Records already carrying a human decision are never overwritten by
// regeneration — a decision is final history.
//
// It returns the persisted suggestion records.
func (s *Service) Generate(ctx context.Context, cfg Config) ([]*memory.MemoryRecord, error) {
	patterns, err := s.store.Query(ctx, memorystore.Query{Kind: memory.KindEditorialPattern})
	if err != nil {
		return nil, fmt.Errorf("querying editorial patterns: %w", err)
	}

	now := s.now().UTC()
	var out []*memory.MemoryRecord
	for _, rec := range patterns {
		pat, ok := decodePattern(rec)
		if !ok {
			continue
		}
		if !meetsThreshold(pat, cfg) {
			continue
		}
		sugg, err := s.suggestionRecord(ctx, rec, pat, cfg, now)
		if err != nil {
			return nil, err
		}
		if sugg == nil {
			continue // an existing decision was preserved; nothing new to persist
		}
		out = append(out, sugg)
	}
	return out, nil
}

// meetsThreshold applies the configured minimum-occurrences gate on top of
// the threshold the pattern itself recorded.
func meetsThreshold(pat memory.PatternRecord, cfg Config) bool {
	min := pat.MinOccurrences
	if cfg.MinOccurrences > min {
		min = cfg.MinOccurrences
	}
	return len(pat.Occurrences) >= min && min > 0
}

// suggestionRecord builds (or refreshes) the suggestion record for one
// pattern and persists it. Its StableID is derived from the source pattern's
// identity, so it is stable across regenerations and review updates.
//
// It returns (nil, nil) when the stored suggestion already carries a human
// decision: the decision is preserved untouched.
func (s *Service) suggestionRecord(ctx context.Context, pattern *memory.MemoryRecord, pat memory.PatternRecord, cfg Config, now time.Time) (*memory.MemoryRecord, error) {
	t := targetFor(pat)
	rec := memory.NewMemoryRecord(now)
	rec.Kind = memory.KindSuggestion
	rec.Scope = scopeFor(t)
	rec.Subject = memory.EntityRef{Kind: "suggestion", Name: t.TargetScope}
	rec.Field = pattern.Subject.Name // the source pattern ID
	rec.Confidence = confidenceFor(len(pat.Occurrences), cfg)
	rec.Volatility = memory.VolatileStatic
	rec.Freshness = memory.Freshness{LastVerifiedAt: now}
	rec.Expiration = memory.Expiration{InvalidationStatus: memory.InvalidationActive}
	rec.Provenance = memory.Provenance{
		DerivedFrom: []string{string(pattern.StableID)},
		Sources: []memory.MemorySource{{
			SourceType:  "editorial_pattern",
			SourceID:    pattern.Subject.Name,
			RetrievedAt: now,
		}},
	}
	rec.StableID = suggestionID(pattern.StableID, rec)

	// Preserve an existing human decision: regeneration must never undo a
	// recorded review.
	existing, err := s.store.Get(ctx, rec.StableID)
	if err != nil {
		return nil, fmt.Errorf("suggestions: look up existing suggestion: %w", err)
	}
	if existing != nil {
		if val, ok := decodeSuggestion(existing); ok && val.Status != memory.SuggestionProposed {
			return nil, nil
		}
	}

	wording := wordingFor(pat.Category)
	err = rec.EncodeValue(memory.SuggestionRecord{
		SuggestionKind: suggestionKindFor(t.TargetScope),
		TargetID:       t.TargetID,
		TargetScope:    t.TargetScope,
		Proposal:       proposalText(pat, wording),
		Wording:        wording,
		Evidence:       evidenceIDs(pat),
		Status:         memory.SuggestionProposed,
	}, now)
	if err != nil {
		return nil, fmt.Errorf("suggestions: encode suggestion: %w", err)
	}
	if err := rec.Validate(); err != nil {
		return nil, fmt.Errorf("suggestions: suggestion invalid: %w", err)
	}
	if err := s.store.Write(ctx, rec); err != nil {
		return nil, fmt.Errorf("persist suggestion for pattern %s: %w", rec.Subject.Name, err)
	}
	return rec, nil
}

// Review records a human decision (accept, reject or defer) on a suggestion.
//
// The decision, the reviewer and the timestamp are persisted on the
// suggestion record. Accepting records provenance for the decision: the
// reviewer is added to the record's provenance sources so an accepted
// suggestion stays traceable to both its evidence and its approval.
//
// Only suggestions in "proposed" or "deferred" state can be decided; a
// final decision (accepted, rejected, applied) is immutable and returns
// ErrAlreadyDecided. Returns the updated record.
func (s *Service) Review(ctx context.Context, id memory.MemoryStableID, decision Decision, by string) (*memory.MemoryRecord, error) {
	if strings.TrimSpace(by) == "" {
		return nil, fmt.Errorf("suggestions: reviewer identity is required")
	}
	if _, err := ParseDecision(string(decision)); err != nil {
		return nil, err
	}
	rec, err := s.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, memorystore.NotFoundError{ID: id}
	}
	val, ok := decodeSuggestion(rec)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotSuggestion, id)
	}
	switch val.Status {
	case memory.SuggestionApproved, memory.SuggestionRejected, memory.SuggestionApplied:
		return nil, fmt.Errorf("%w: %s is %s", ErrAlreadyDecided, id, val.Status)
	}

	now := s.now().UTC()
	status, err := statusFor(decision)
	if err != nil {
		return nil, err
	}
	val.Status = status
	val.ReviewedBy = by
	val.ReviewedAt = now

	if decision == DecisionAccept {
		// Accepted suggestions record provenance for the decision itself.
		rec.Provenance.Sources = append(rec.Provenance.Sources, memory.MemorySource{
			SourceType:  "user",
			SourceID:    by,
			Title:       "suggestion accepted",
			RetrievedAt: now,
		})
	}
	rec.UpdatedAt = now
	if err := rec.EncodeValue(val, now); err != nil {
		return nil, fmt.Errorf("suggestions: encode reviewed suggestion: %w", err)
	}
	if err := rec.Validate(); err != nil {
		return nil, fmt.Errorf("suggestions: reviewed suggestion invalid: %w", err)
	}
	if err := s.store.Write(ctx, rec); err != nil {
		return nil, fmt.Errorf("suggestions: persist review: %w", err)
	}
	return rec, nil
}

// List returns the stored suggestion records, optionally filtered by status
// (empty status returns every suggestion). Results are ordered by creation
// time, then stable ID.
func (s *Service) List(ctx context.Context, status memory.SuggestionStatus) ([]*memory.MemoryRecord, error) {
	records, err := s.store.Query(ctx, memorystore.Query{Kind: memory.KindSuggestion})
	if err != nil {
		return nil, fmt.Errorf("querying suggestions: %w", err)
	}
	var out []*memory.MemoryRecord
	for _, rec := range records {
		val, ok := decodeSuggestion(rec)
		if !ok {
			continue
		}
		if status != "" && val.Status != status {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].StableID < out[j].StableID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// target is the resolved suggestion target of a pattern.
type target struct {
	// TargetScope is the target constant (author_style, ...).
	TargetScope string
	// TargetID is the concrete target identity (author name, recipe name),
	// when the pattern pins one.
	TargetID string
}

// targetFor resolves a pattern into its suggestion target.
//
// Resolution is deterministic:
//   - a pattern observed on recipe subjects refines recipe instructions;
//   - fact-changing categories refine the facts policy;
//   - vocabulary changes refine the vocabulary;
//   - a tone/style pattern confined to a single author refines that author's
//     style, otherwise the newsroom's common style.
func targetFor(pat memory.PatternRecord) target {
	var authors map[string]bool
	var recipe string
	for _, occ := range pat.Occurrences {
		if occ.Author != "" {
			if authors == nil {
				authors = map[string]bool{}
			}
			authors[occ.Author] = true
		}
		if occ.SubjectKind == "recipe" && occ.SubjectName != "" {
			recipe = occ.SubjectName
		}
	}
	switch {
	case recipe != "":
		return target{TargetScope: TargetRecipeInstructions, TargetID: recipe}
	case pat.Category == "factual_correction" || pat.Category == "attribution_correction" || pat.Category == "unsupported_certainty":
		return target{TargetScope: TargetFactsPolicy}
	case pat.Category == "vocabulary_translation":
		return target{TargetScope: TargetVocabulary}
	case pat.Category == "tone_style" && len(authors) == 1:
		for a := range authors {
			return target{TargetScope: TargetAuthorStyle, TargetID: a}
		}
		return target{TargetScope: TargetCommonStyle}
	default:
		return target{TargetScope: TargetCommonStyle}
	}
}

// scopeFor picks the record scope matching the target: recipe targets are
// recipe-scoped, author targets profile-scoped, the rest newsroom-wide.
func scopeFor(t target) memory.MemoryScope {
	switch t.TargetScope {
	case TargetRecipeInstructions:
		return memory.ScopeRecipe
	case TargetAuthorStyle:
		return memory.ScopeProfile
	default:
		return memory.ScopeNewsroom
	}
}

// suggestionKindFor maps a target scope to the payload's SuggestionKind.
func suggestionKindFor(scope string) string {
	if scope == TargetRecipeInstructions {
		return "recipe"
	}
	return "profile"
}

// confidenceFor maps recurrence onto the memory confidence ladder. A
// suggestion is a hypothesis: it tops out at medium confidence no matter how
// often the pattern recurred (the high rung is reserved for verified facts
// and human-asserted corrections).
func confidenceFor(count int, cfg Config) memory.ConfidenceLevel {
	medium := cfg.MediumConfidenceAt
	if medium <= 0 {
		medium = 5
	}
	if count >= medium {
		return memory.ConfidenceMedium
	}
	return memory.ConfidenceLow
}

// evidenceIDs collects the stable IDs of the pattern's supporting feedback
// records, sorted for determinism.
func evidenceIDs(pat memory.PatternRecord) []string {
	ids := make([]string, 0, len(pat.Occurrences))
	seen := map[string]bool{}
	for _, occ := range pat.Occurrences {
		if occ.RecordID == "" || seen[occ.RecordID] {
			continue
		}
		seen[occ.RecordID] = true
		ids = append(ids, occ.RecordID)
	}
	sort.Strings(ids)
	return ids
}

// proposalText renders the human-readable proposal: the evidence summary and
// the suggested wording (issue #149's example form: "Across 11 postgame
// articles, ... Suggest adding: ...").
func proposalText(pat memory.PatternRecord, wording string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Across %d recorded editorial change(s) in category %q", len(pat.Occurrences), pat.Category)
	if pat.GroupKey != "" {
		fmt.Fprintf(&b, " (group %q)", pat.GroupKey)
	}
	b.WriteString(", the same feedback recurred. Suggest adding: ")
	b.WriteString(wording)
	return b.String()
}

// wordingFor returns the proposed wording for an editorial change category.
// The wording is a deterministic template per category: suggestions propose
// text for a human to approve, never apply it.
func wordingFor(category string) string {
	switch category {
	case "factual_correction":
		return "Verify every factual claim against a current source before publication; re-check fields a previous run got wrong instead of reusing old values."
	case "attribution_correction":
		return "Attribute every non-obvious claim to a named source; fix misattributions before publication."
	case "unsupported_certainty":
		return "Avoid categorical intensity unless directly supported by data."
	case "tone_style":
		return "Prefer the editor's measured tone: state facts plainly and avoid editorializing."
	case "vocabulary_translation":
		return "Use the newsroom's preferred vocabulary; keep terminology consistent across articles."
	case "structure_order":
		return "Lead with the most newsworthy fact and follow the standard article structure."
	case "omission":
		return "Include all standard context sections the editor expects; do not omit them."
	case "addition":
		return "Include the added context the editor required in future drafts."
	case "length_verbosity":
		return "Keep articles within the editor's preferred length; trim redundancy."
	case "headline_title":
		return "Follow the editor's headline conventions: concise, informative titles."
	case "formatting":
		return "Follow house formatting rules for links, lists and punctuation."
	case "thread_split_merge":
		return "Respect the editor's thread structure preferences when publishing."
	default:
		return "Address this recurring editorial feedback pattern before publication."
	}
}

// statusFor maps a Decision to its persisted SuggestionStatus.
func statusFor(d Decision) (memory.SuggestionStatus, error) {
	switch d {
	case DecisionAccept:
		return memory.SuggestionApproved, nil
	case DecisionReject:
		return memory.SuggestionRejected, nil
	case DecisionDefer:
		return memory.SuggestionDeferred, nil
	default:
		return "", fmt.Errorf("unknown suggestion decision %q", d)
	}
}

// decodePattern decodes a record's value as a PatternRecord.
func decodePattern(rec *memory.MemoryRecord) (memory.PatternRecord, bool) {
	if rec == nil || rec.Kind != memory.KindEditorialPattern {
		return memory.PatternRecord{}, false
	}
	var pat memory.PatternRecord
	if err := json.Unmarshal(rec.Value, &pat); err != nil {
		return memory.PatternRecord{}, false
	}
	return pat, true
}

// decodeSuggestion decodes a record's value as a SuggestionRecord.
func decodeSuggestion(rec *memory.MemoryRecord) (memory.SuggestionRecord, bool) {
	if rec == nil || rec.Kind != memory.KindSuggestion {
		return memory.SuggestionRecord{}, false
	}
	var val memory.SuggestionRecord
	if err := json.Unmarshal(rec.Value, &val); err != nil {
		return memory.SuggestionRecord{}, false
	}
	return val, true
}

// suggestionID derives the deterministic stable ID for a suggestion about a
// pattern: stable across regenerations and review updates, distinct per
// target. The mem- prefix convention holds (memory.MemoryStableIDPrefix).
func suggestionID(patternStableID memory.MemoryStableID, rec *memory.MemoryRecord) memory.MemoryStableID {
	h := sha256.Sum256([]byte(string(patternStableID) + "|" + rec.Subject.Name + "|" + string(rec.Scope)))
	return memory.MemoryStableID(memory.MemoryStableIDPrefix + "sugg-" + hex.EncodeToString(h[:16]))
}
