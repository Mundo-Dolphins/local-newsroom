// Package recipeexec implements recipe execution memory and source
// usefulness tracking (issue #151).
//
// It persists the operational experience of recipe runs as KindRecipeExecution
// memory records (outcome, source outcomes, missing fields, follow-up
// frequency) and aggregates that history into per-recipe usefulness reports:
// success/failure record, per-source and per-domain usefulness, commonly
// missing fields, follow-up frequency, parse/extraction reliability,
// recurring ambiguity and the average source count.
//
// The aggregate feeds a planner hint projection: sources that repeatedly
// provide useful evidence rank first, sources that historically resolved
// missing fields are worth querying again, and known low-yield sources get
// extra scrutiny. The influence is advisory and auditable: the hint block
// never hard-blocks a source (there is no hidden blacklist) — historical
// failure lowers priority and raises caution, but every source still goes
// through the normal sourcing and verification pipeline.
package recipeexec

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

// SourceLimit bounds the per-source lines rendered into a planner hint
// block.
const SourceLimit = 8

// Execution is the structured input for recording one recipe execution.
type Execution struct {
	// RecipeID is the stable ID of the recipe that ran. Required.
	RecipeID string

	// RunID is the run that executed the recipe, if known.
	RunID string

	// Outcome is the execution result: success, partial or failure.
	// Required.
	Outcome memory.RecipeOutcome

	// ExecutedAt is when the execution finished (UTC). Zero defaults to the
	// service clock.
	ExecutedAt time.Time

	// Lessons is a distilled list of durable takeaways.
	Lessons []string

	// Failures lists stage-level failures observed during the run.
	Failures []memory.RecipeFailure

	// Sources records the per-source outcomes of the run.
	Sources []memory.SourceOutcome

	// MissingFields lists the recipe fields still missing at the end of the
	// run.
	MissingFields []string

	// FollowUpRounds is how many follow-up research rounds the run needed.
	FollowUpRounds int
}

// Validate checks the execution's required fields.
func (e Execution) Validate() error {
	if e.RecipeID == "" {
		return fmt.Errorf("recipe execution: recipe_id is required")
	}
	if _, err := memory.ParseRecipeOutcome(string(e.Outcome)); err != nil {
		return err
	}
	if e.FollowUpRounds < 0 {
		return fmt.Errorf("recipe execution: follow_up_rounds must not be negative")
	}
	for _, src := range e.Sources {
		if src.SourceID == "" {
			return fmt.Errorf("recipe execution: source_id is required")
		}
	}
	return nil
}

// Service records recipe executions and answers usefulness queries over a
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
		panic("recipeexec: NewService with a nil memorystore.Store")
	}
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{store: s, now: now}
}

// Record persists one recipe execution as a KindRecipeExecution record and
// returns it. Records are content-addressed
// (memorystore.DeriveStableID): recording the same execution twice is
// idempotent.
func (s *Service) Record(ctx context.Context, e Execution) (*memory.MemoryRecord, error) {
	if err := e.Validate(); err != nil {
		return nil, err
	}
	now := s.now().UTC()
	if e.ExecutedAt.IsZero() {
		e.ExecutedAt = now
	}
	e.ExecutedAt = memory.TimeToUTC(e.ExecutedAt)

	rec := memory.NewMemoryRecord(now)
	rec.Kind = memory.KindRecipeExecution
	rec.Scope = memory.ScopeRecipe
	rec.Subject = memory.EntityRef{Kind: "recipe", Name: e.RecipeID}
	rec.Field = e.RunID
	rec.Confidence = memory.ConfidenceHigh // a deterministic observation of what happened
	rec.Volatility = memory.VolatileStatic
	rec.Freshness = memory.Freshness{LastVerifiedAt: now}
	rec.Expiration = memory.Expiration{InvalidationStatus: memory.InvalidationActive}
	rec.Provenance = memory.Provenance{}
	if e.RunID != "" {
		rec.Provenance.Sources = append(rec.Provenance.Sources, memory.MemorySource{
			SourceType:  "run",
			SourceID:    e.RunID,
			RetrievedAt: now,
		})
	}

	err := rec.EncodeValue(memory.RecipeExecutionRecord{
		RecipeID:       e.RecipeID,
		RunID:          e.RunID,
		Outcome:        e.Outcome,
		ExecutedAt:     e.ExecutedAt,
		Lessons:        e.Lessons,
		Failures:       e.Failures,
		Sources:        e.Sources,
		MissingFields:  e.MissingFields,
		FollowUpRounds: e.FollowUpRounds,
	}, now)
	if err != nil {
		return nil, fmt.Errorf("recipeexec: encode execution: %w", err)
	}
	rec.StableID = memorystore.DeriveStableID(rec)
	if err := rec.Validate(); err != nil {
		return nil, fmt.Errorf("recipeexec: execution invalid: %w", err)
	}
	if err := s.store.Write(ctx, rec); err != nil {
		return nil, fmt.Errorf("recipeexec: persist execution: %w", err)
	}
	return rec, nil
}

// RecipeUsefulness is the aggregated execution history of one recipe.
type RecipeUsefulness struct {
	// RecipeID is the recipe the aggregates describe.
	RecipeID string

	// Runs is the number of recorded executions.
	Runs int

	// Successes / Partials / Failures count the outcomes.
	Successes int
	Partials  int
	Failures  int

	// AvgSourceCount is the mean number of sources consulted per run.
	AvgSourceCount float64

	// FollowUpFrequency is the mean number of follow-up rounds per run.
	FollowUpFrequency float64

	// MissingFieldCounts maps each commonly missing field to how often it
	// was missing across runs.
	MissingFieldCounts map[string]int

	// Sources maps each source ID to its aggregated usefulness.
	Sources map[string]SourceUsefulness
}

// SourceUsefulness aggregates one source's history across a recipe's runs.
type SourceUsefulness struct {
	// SourceID / Domain identify the source.
	SourceID string
	Domain   string

	// Observations is how many runs consulted this source.
	Observations int

	// UsefulCount is how many of those runs actually used its evidence.
	UsefulCount int

	// ParseFailures counts runs where parsing/extraction failed.
	ParseFailures int

	// AmbiguityCount counts runs where the source produced recurring
	// ambiguity.
	AmbiguityCount int

	// FieldsResolved lists the recipe fields this source resolved at least
	// once (sorted).
	FieldsResolved []string
}

// UsefulnessScore rates the source in [0,1]: the share of consultations
// whose evidence the run used. A source never consulted usefully scores 0;
// a source always useful scores 1.
func (s SourceUsefulness) UsefulnessScore() float64 {
	if s.Observations == 0 {
		return 0
	}
	return float64(s.UsefulCount) / float64(s.Observations)
}

// Usefulness aggregates the recipe's recorded executions. An unknown recipe
// (no recorded executions) returns a zero-value report with Runs == 0.
func (s *Service) Usefulness(ctx context.Context, recipeID string) (*RecipeUsefulness, error) {
	records, err := s.store.Query(ctx, memorystore.Query{
		Kind:        memory.KindRecipeExecution,
		SubjectKind: "recipe",
		SubjectName: recipeID,
	})
	if err != nil {
		return nil, fmt.Errorf("recipeexec: query executions: %w", err)
	}
	rep := &RecipeUsefulness{
		RecipeID:           recipeID,
		MissingFieldCounts: map[string]int{},
		Sources:            map[string]SourceUsefulness{},
	}
	totalSources, totalFollowUps := 0, 0
	for _, rec := range records {
		var payload memory.RecipeExecutionRecord
		if err := json.Unmarshal(rec.Value, &payload); err != nil {
			continue
		}
		rep.Runs++
		switch payload.Outcome {
		case memory.RecipeOutcomeSuccess:
			rep.Successes++
		case memory.RecipeOutcomePartial:
			rep.Partials++
		case memory.RecipeOutcomeFailure:
			rep.Failures++
		}
		totalSources += len(payload.Sources)
		totalFollowUps += payload.FollowUpRounds
		for _, f := range payload.MissingFields {
			rep.MissingFieldCounts[f]++
		}
		for _, src := range payload.Sources {
			agg := rep.Sources[src.SourceID]
			agg.SourceID = src.SourceID
			if src.Domain != "" {
				agg.Domain = src.Domain
			}
			agg.Observations++
			if src.Useful {
				agg.UsefulCount++
			}
			if !src.Parsed {
				agg.ParseFailures++
			}
			if src.Ambiguous {
				agg.AmbiguityCount++
			}
			seen := map[string]bool{}
			for _, f := range agg.FieldsResolved {
				seen[f] = true
			}
			for _, f := range src.Fields {
				if !seen[f] {
					seen[f] = true
					agg.FieldsResolved = append(agg.FieldsResolved, f)
				}
			}
			sort.Strings(agg.FieldsResolved)
			rep.Sources[src.SourceID] = agg
		}
	}
	if rep.Runs > 0 {
		rep.AvgSourceCount = float64(totalSources) / float64(rep.Runs)
		rep.FollowUpFrequency = float64(totalFollowUps) / float64(rep.Runs)
	}
	return rep, nil
}

// PlannerHints renders the advisory planner hint block for a recipe from
// its execution history: sources that repeatedly provide useful evidence
// rank first, sources that historically resolved missing fields are worth
// querying again, and known problematic sources get extra scrutiny.
//
// The block is a hint, never a rule: it never hard-blocks or blacklists a
// source. A recipe with no recorded history renders "".
func (s *Service) PlannerHints(ctx context.Context, recipeID string) (string, error) {
	rep, err := s.Usefulness(ctx, recipeID)
	if err != nil {
		return "", err
	}
	if rep.Runs == 0 {
		return "", nil
	}

	// Rank sources by usefulness score, then by observations (deterministic).
	sources := make([]SourceUsefulness, 0, len(rep.Sources))
	for _, agg := range rep.Sources {
		sources = append(sources, agg)
	}
	sort.Slice(sources, func(i, j int) bool {
		si, sj := sources[i], sources[j]
		if si.UsefulnessScore() != sj.UsefulnessScore() {
			return si.UsefulnessScore() > sj.UsefulnessScore()
		}
		if si.Observations != sj.Observations {
			return si.Observations > sj.Observations
		}
		return si.SourceID < sj.SourceID
	})
	if len(sources) > SourceLimit {
		sources = sources[:SourceLimit]
	}

	var b strings.Builder
	b.WriteString(executionFraming)
	fmt.Fprintf(&b, "\nExecution history for recipe %q: %d run(s) — %d success, %d partial, %d failure; average %.1f source(s) and %.1f follow-up round(s) per run.\n",
		recipeID, rep.Runs, rep.Successes, rep.Partials, rep.Failures, rep.AvgSourceCount, rep.FollowUpFrequency)

	if len(sources) > 0 {
		b.WriteString("\nSource usefulness (rank order — prioritize the top, scrutinize the bottom):\n")
		for _, src := range sources {
			fmt.Fprintf(&b, "- %s", src.SourceID)
			if src.Domain != "" {
				fmt.Fprintf(&b, " (%s)", src.Domain)
			}
			fmt.Fprintf(&b, ": useful in %d/%d run(s)", src.UsefulCount, src.Observations)
			if len(src.FieldsResolved) > 0 {
				fmt.Fprintf(&b, "; resolved: %s", strings.Join(src.FieldsResolved, ", "))
			}
			if src.ParseFailures > 0 {
				fmt.Fprintf(&b, "; parse failed %d time(s)", src.ParseFailures)
			}
			if src.AmbiguityCount > 0 {
				fmt.Fprintf(&b, "; recurring ambiguity %d time(s)", src.AmbiguityCount)
			}
			b.WriteString("\n")
		}
	}

	if len(rep.MissingFieldCounts) > 0 {
		missing := make([]string, 0, len(rep.MissingFieldCounts))
		for f := range rep.MissingFieldCounts {
			missing = append(missing, f)
		}
		sort.Slice(missing, func(i, j int) bool {
			if rep.MissingFieldCounts[missing[i]] != rep.MissingFieldCounts[missing[j]] {
				return rep.MissingFieldCounts[missing[i]] > rep.MissingFieldCounts[missing[j]]
			}
			return missing[i] < missing[j]
		})
		b.WriteString("\nFields commonly missing across runs (target queries at them):\n")
		for _, f := range missing {
			fmt.Fprintf(&b, "- %s (missing in %d of %d run(s))\n", f, rep.MissingFieldCounts[f], rep.Runs)
		}
	}
	return b.String(), nil
}

// executionFraming is the mandatory invariant framing: execution memory
// informs ranking, it never substitutes for sourcing or verification, and
// it never hard-blocks a source.
const executionFraming = `HINTS FROM RECIPE EXECUTION MEMORY — ADVISORY RANKING, NEVER A BLACKLIST.
- These lines rank sources and queries from previous runs of this recipe.
- Prioritize sources with a history of useful evidence; give low-yield sources extra scrutiny, but do NOT skip or block any source solely from history.
- Every source still must be fetched, parsed and verified through the normal pipeline; a historically useful source is not evidence by itself.`
