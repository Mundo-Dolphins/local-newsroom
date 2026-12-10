// Package analytics derives local operational and editorial metrics from
// persisted data (issue #168): recipe execution memory (v0.7), editorial
// feedback records, and persisted recipe evaluation reports.
//
// Hard rule: NO external telemetry. Analytics reads only local persisted
// data (the memory store and evaluation report directories) and never
// phones home, never uploads, never tracks.
package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
)

// Metric rounding keeps rates reproducible across platforms.
const ratePrecision = 6

// RecipeCount is one entry of the most-corrected-recipes leaderboard.
type RecipeCount struct {
	// RecipeID is the recipe the feedback targeted.
	RecipeID string `json:"recipe_id"`

	// Count is how many editorial feedback records targeted it.
	Count int `json:"count"`
}

// Report is the full analytics snapshot. Every rate is derived from local
// persisted records only; the numbers are reproducible for the same data
// and window.
type Report struct {
	// From / To bound the analysis window (inclusive). Zero times mean
	// unbounded on that side.
	From time.Time `json:"from,omitempty"`
	To   time.Time `json:"to,omitempty"`

	// GeneratedAt is when the report was built.
	GeneratedAt time.Time `json:"generated_at"`

	// RunsTotal counts recipe execution records in the window.
	RunsTotal int `json:"runs_total"`

	// RunsByRecipe counts executions per recipe ID.
	RunsByRecipe map[string]int `json:"runs_by_recipe,omitempty"`

	// SuccessRate / FailureRate / PartialRate are outcome shares of
	// RunsTotal (partial includes recoverable failures).
	SuccessRate float64 `json:"success_rate"`
	FailureRate float64 `json:"failure_rate"`
	PartialRate float64 `json:"partial_rate"`

	// FinalCheckFailureRate is the share of runs whose execution memory
	// records an unrecovered final_check stage failure.
	FinalCheckFailureRate float64 `json:"final_check_failure_rate"`

	// CompletenessFailureRate is the share of runs that ended with missing
	// recipe fields.
	CompletenessFailureRate float64 `json:"completeness_failure_rate"`

	// AvgSourcesPerRun averages the sources each run consulted.
	AvgSourcesPerRun float64 `json:"avg_sources_per_run"`

	// AvgFollowUpAttempts averages the follow-up rounds each run needed.
	AvgFollowUpAttempts float64 `json:"avg_followup_attempts"`

	// SourcesTotal / SourcesUseful count consulted vs useful sources.
	SourcesTotal  int `json:"sources_total"`
	SourcesUseful int `json:"sources_useful"`

	// SourceUsefulness is the share of consulted sources that were useful.
	SourceUsefulness float64 `json:"source_usefulness"`

	// SourceParseRate is the share of consulted sources that parsed.
	SourceParseRate float64 `json:"source_parse_rate"`

	// MostCorrected lists the top recipes by editorial feedback volume.
	MostCorrected []RecipeCount `json:"most_corrected,omitempty"`

	// EvalReportsTotal / EvalCasesTotal / EvalCasesPassed count the
	// persisted evaluation reports and their case outcomes.
	EvalReportsTotal int `json:"eval_reports_total"`
	EvalCasesTotal   int `json:"eval_cases_total"`
	EvalCasesPassed  int `json:"eval_cases_passed"`

	// EvalPassRate is the share of evaluated cases that passed.
	EvalPassRate float64 `json:"eval_pass_rate"`
}

// Input is one analytics request.
type Input struct {
	// Store provides recipe execution and feedback memory (required).
	Store memorystore.Store

	// EvalDirs are optional directories holding persisted recipe
	// evaluation reports (recipe-eval-*.json). Missing directories are
	// skipped.
	EvalDirs []string

	// From / To bound the window on record timestamps (UTC). Zero values
	// leave that side unbounded.
	From time.Time
	To   time.Time

	// TimeNow overrides the clock (defaults to time.Now).
	TimeNow func() time.Time
}

// Build derives the analytics report. It is deterministic for the same
// persisted data and window.
func Build(ctx context.Context, in Input) (*Report, error) {
	if in.Store == nil {
		return nil, errors.New("analytics: no memory store")
	}
	from, to := in.From.UTC(), in.To.UTC()
	if !from.IsZero() && !to.IsZero() && from.After(to) {
		return nil, errors.New("analytics: from is after to")
	}
	now := time.Now()
	if in.TimeNow != nil {
		now = in.TimeNow().UTC()
	}

	rep := &Report{From: in.From, To: in.To, GeneratedAt: now, RunsByRecipe: map[string]int{}}
	if err := rep.absorbExecutions(ctx, in.Store, from, to); err != nil {
		return nil, err
	}
	if err := rep.absorbFeedback(ctx, in.Store, from, to); err != nil {
		return nil, err
	}
	rep.absorbEvals(in.EvalDirs)
	rep.finalizeRates()
	return rep, nil
}

func (r *Report) absorbExecutions(ctx context.Context, store memorystore.Store, from, to time.Time) error {
	recs, err := store.Query(ctx, memorystore.Query{Kind: memory.KindRecipeExecution})
	if err != nil {
		return fmt.Errorf("analytics: reading execution memory: %w", err)
	}
	sourcesTotal, sourcesUseful, sourcesParsed := 0, 0, 0
	sumSources, sumFollowUps := 0, 0
	finalCheckFailures, incompleteRuns, successes, failures, partials := 0, 0, 0, 0, 0
	for _, rec := range recs {
		if rec == nil {
			continue
		}
		var v memory.RecipeExecutionRecord
		if err := json.Unmarshal(rec.Value, &v); err != nil {
			continue
		}
		if !inWindow(v.ExecutedAt, from, to) {
			continue
		}
		r.RunsTotal++
		if v.RecipeID != "" {
			r.RunsByRecipe[v.RecipeID]++
		}
		switch v.Outcome {
		case memory.RecipeOutcomeSuccess:
			successes++
		case memory.RecipeOutcomeFailure:
			failures++
		case memory.RecipeOutcomePartial:
			partials++
		}
		for _, f := range v.Failures {
			if f.Stage == "final_check" && !f.Recovered {
				finalCheckFailures++
				break
			}
		}
		if len(v.MissingFields) > 0 {
			incompleteRuns++
		}
		sumSources += len(v.Sources)
		sumFollowUps += v.FollowUpRounds
		for _, s := range v.Sources {
			sourcesTotal++
			if s.Useful {
				sourcesUseful++
			}
			if s.Parsed {
				sourcesParsed++
			}
		}
	}
	if r.RunsTotal > 0 {
		n := float64(r.RunsTotal)
		r.SuccessRate = round(float64(successes) / n)
		r.FailureRate = round(float64(failures) / n)
		r.PartialRate = round(float64(partials) / n)
		r.FinalCheckFailureRate = round(float64(finalCheckFailures) / n)
		r.CompletenessFailureRate = round(float64(incompleteRuns) / n)
		r.AvgSourcesPerRun = round(float64(sumSources) / n)
		r.AvgFollowUpAttempts = round(float64(sumFollowUps) / n)
	}
	r.SourcesTotal, r.SourcesUseful = sourcesTotal, sourcesUseful
	if sourcesTotal > 0 {
		r.SourceUsefulness = round(float64(sourcesUseful) / float64(sourcesTotal))
		r.SourceParseRate = round(float64(sourcesParsed) / float64(sourcesTotal))
	}
	return nil
}

func (r *Report) absorbFeedback(ctx context.Context, store memorystore.Store, from, to time.Time) error {
	recs, err := store.Query(ctx, memorystore.Query{Kind: memory.KindEditorialFeedback})
	if err != nil {
		return fmt.Errorf("analytics: reading feedback memory: %w", err)
	}
	counts := map[string]int{}
	for _, rec := range recs {
		if rec == nil {
			continue
		}
		var v memory.FeedbackRecord
		if err := json.Unmarshal(rec.Value, &v); err != nil {
			continue
		}
		if v.TargetKind != "recipe" || strings.TrimSpace(v.TargetID) == "" {
			continue
		}
		if !inWindow(v.GivenAt, from, to) {
			continue
		}
		counts[v.TargetID]++
	}
	for id, c := range counts {
		r.MostCorrected = append(r.MostCorrected, RecipeCount{RecipeID: id, Count: c})
	}
	sort.Slice(r.MostCorrected, func(i, j int) bool {
		if r.MostCorrected[i].Count != r.MostCorrected[j].Count {
			return r.MostCorrected[i].Count > r.MostCorrected[j].Count
		}
		return r.MostCorrected[i].RecipeID < r.MostCorrected[j].RecipeID
	})
	if len(r.MostCorrected) > 5 {
		r.MostCorrected = r.MostCorrected[:5]
	}
	return nil
}

// evalReport is the minimal view of a persisted recipe evaluation report.
type evalReport struct {
	Total  int `json:"total"`
	Failed int `json:"failed"`
	Passed int `json:"passed"`
}

func (r *Report) absorbEvals(dirs []string) {
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue // missing/unreadable dir: evaluation metrics stay zero
		}
		for _, e := range entries {
			name := e.Name()
			if !strings.HasPrefix(name, "recipe-eval-") || !strings.HasSuffix(name, ".json") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, name)) // #nosec G304 -- operator-supplied eval dir, fixed name pattern.
			if err != nil {
				continue
			}
			var rep evalReport
			if err := json.Unmarshal(data, &rep); err != nil {
				continue
			}
			r.EvalReportsTotal++
			r.EvalCasesTotal += rep.Total
			r.EvalCasesPassed += rep.Passed
		}
	}
	if r.EvalCasesTotal > 0 {
		r.EvalPassRate = round(float64(r.EvalCasesPassed) / float64(r.EvalCasesTotal))
	}
}

func (r *Report) finalizeRates() {
	r.SuccessRate = round(r.SuccessRate)
	r.FailureRate = round(r.FailureRate)
	r.PartialRate = round(r.PartialRate)
}

func inWindow(t time.Time, from, to time.Time) bool {
	if !from.IsZero() && t.Before(from) {
		return false
	}
	if !to.IsZero() && t.After(to) {
		return false
	}
	return true
}

// RenderText renders the operator-facing text summary.
func (r *Report) RenderText() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Analytics window: %s .. %s\n", windowTime(r.From), windowTime(r.To))
	fmt.Fprintf(&b, "Runs: %d", r.RunsTotal)
	if len(r.RunsByRecipe) > 0 {
		ids := make([]string, 0, len(r.RunsByRecipe))
		for id := range r.RunsByRecipe {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		parts := make([]string, 0, len(ids))
		for _, id := range ids {
			parts = append(parts, fmt.Sprintf("%s=%d", id, r.RunsByRecipe[id]))
		}
		fmt.Fprintf(&b, "  (by recipe: %s)", strings.Join(parts, ", "))
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "Outcomes: success %.2f%%  failure %.2f%%  partial %.2f%%\n", r.SuccessRate*100, r.FailureRate*100, r.PartialRate*100)
	fmt.Fprintf(&b, "Final-check failure rate: %.2f%%   Completeness failure rate: %.2f%%\n", r.FinalCheckFailureRate*100, r.CompletenessFailureRate*100)
	fmt.Fprintf(&b, "Sources: %.2f per run   Usefulness %.2f%%   Parse rate %.2f%% (%d/%d useful)\n", r.AvgSourcesPerRun, r.SourceUsefulness*100, r.SourceParseRate*100, r.SourcesUseful, r.SourcesTotal)
	fmt.Fprintf(&b, "Follow-up attempts: %.2f per run\n", r.AvgFollowUpAttempts)
	if len(r.MostCorrected) > 0 {
		fmt.Fprintf(&b, "Most corrected recipes:\n")
		for _, mc := range r.MostCorrected {
			fmt.Fprintf(&b, "  %s: %d\n", mc.RecipeID, mc.Count)
		}
	}
	if r.EvalReportsTotal > 0 {
		fmt.Fprintf(&b, "Evaluations: %d reports, %d/%d cases passed (%.2f%%)\n", r.EvalReportsTotal, r.EvalCasesPassed, r.EvalCasesTotal, r.EvalPassRate*100)
	}
	fmt.Fprintf(&b, "Local data only — no telemetry leaves this machine.\n")
	return b.String()
}

func windowTime(t time.Time) string {
	if t.IsZero() {
		return "start"
	}
	return t.Format("2006-01-02")
}

func round(f float64) float64 {
	p := 1
	for i := 0; i < ratePrecision; i++ {
		p *= 10
	}
	return float64(int64(f*float64(p)+0.5)) / float64(p)
}
