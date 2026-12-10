// Package datasetfollowup implements the v0.8 gap-driven follow-up research
// loop (issue #159): dataset validation findings drive bounded, targeted
// follow-up research, whose new evidence is merged into the dataset and
// revalidated.
//
// The loop is deliberately boring and safe:
//
//	dataset -> validate -> derive actionable gaps -> targeted follow-up
//	         queries -> new evidence -> dataset update -> revalidate
//
// Guarantees:
//
//   - Bounded: at most MaxAttempts extraction/update rounds, each with at
//     most MaxQueriesPerAttempt queries. There is no endless retry — the
//     loop stops on PASS, on a WARN-only result, on exhausted attempts, or
//     when every gap has already been pursued with a query.
//   - Only unresolved gaps are targeted: gaps are derived from the current
//     dataset + schema, and query fingerprints are remembered across
//     attempts so the same question is never asked twice.
//   - Provenance preserved: follow-up evidence joins the original evidence
//     set; the dataset is re-extracted through the strict extraction engine
//     (#157), so every value still cites real evidence — missing values are
//     never invented.
//   - Audit: the initial and final datasets are both persisted as artifacts
//     (PersistDataset), and the final validation result can be persisted
//     with datasetvalidate.Persist.
package datasetfollowup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetextract"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetvalidate"
)

// Limits.
const (
	// DefaultMaxAttempts bounds the follow-up rounds (extraction +
	// validation cycles after the initial dataset).
	DefaultMaxAttempts = 3

	// MaxQueriesPerAttempt caps the targeted queries in one round.
	MaxQueriesPerAttempt = 4
)

// Gap kinds the planner understands.
const (
	// GapField is a required field left unknown in a row.
	GapField = "missing-field"

	// GapRows is a row-count shortfall against the schema cardinality.
	GapRows = "missing-rows"

	// GapGroup is a group-membership shortfall.
	GapGroup = "group-coverage"
)

// Gap is one actionable completeness gap.
type Gap struct {
	// Kind is one of GapField, GapRows, GapGroup.
	Kind string

	// RowID names the row for GapField.
	RowID string

	// FieldKey names the field for GapField and GapGroup.
	FieldKey string

	// Value is the expected group value for GapGroup.
	Value string

	// Need is the number of missing items (1 for a field gap, the row or
	// group shortfall for the others).
	Need int

	// Fingerprint identifies the gap across attempts: the same gap never
	// triggers the same query twice.
	Fingerprint string
}

// FollowUpQuery is one targeted research request produced from a gap.
type FollowUpQuery struct {
	// Purpose is the gap kind the query targets.
	Purpose string

	// Query is the deterministic research request text.
	Query string

	// Fingerprint deduplicates queries across attempts.
	Fingerprint string
}

// GatheredEvidence is what one gathering round returned: new claims and
// sources that join the original evidence set.
type GatheredEvidence struct {
	// Claims appended to the evidence base (deduplicated by ID).
	Claims []datasetextract.EvidenceClaim

	// Sources appended to the evidence base (deduplicated by ID).
	Sources []datasetextract.EvidenceSource
}

// Gatherer fetches evidence for targeted follow-up queries. Implementations
// are injected (tests use fakes; production wires the research adapters).
type Gatherer interface {
	Gather(ctx context.Context, queries []FollowUpQuery) (GatheredEvidence, error)
}

// Extractor re-extracts a dataset from the merged evidence base. The
// production implementation is *datasetextract.Extracter.
type Extractor interface {
	Extract(ctx context.Context, in datasetextract.Input) (*datasetextract.Result, error)
}

// Engine runs the bounded follow-up loop.
type Engine struct {
	// Extractor re-extracts the dataset from merged evidence.
	Extractor Extractor

	// Gatherer fetches evidence for follow-up queries.
	Gatherer Gatherer

	// MaxAttempts bounds the rounds (default DefaultMaxAttempts).
	MaxAttempts int

	// Validator runs the deterministic validation engine.
	Validator *datasetvalidate.Engine
}

// Input starts one follow-up loop.
type Input struct {
	// Schema is the declared dataset schema.
	Schema *contracts.DatasetSchema

	// Topic of the run (recorded on the dataset and used in queries).
	Topic string

	// InputResearchID back-references the run's dossier.
	InputResearchID string

	// Dataset is the dataset to improve (must already be extracted).
	Dataset *contracts.Dataset

	// Claims is the evidence base the dataset was extracted from.
	Claims []datasetextract.EvidenceClaim

	// Sources is the evidence source set.
	Sources []datasetextract.EvidenceSource

	// Config carries the rule configuration the dataset is validated
	// with; declared group rules can also drive follow-up.
	Config datasetvalidate.Config
}

// Stop reasons recorded on the result.
const (
	// StopPassed means the dataset validated clean (no follow-up needed).
	StopPassed = "pass"

	// StopAdvisory means the dataset passed with warnings only; warnings
	// never trigger research.
	StopAdvisory = "warn"

	// StopAttempts means the attempt budget was exhausted.
	StopAttempts = "max-attempts"

	// StopNoNewQueries means every remaining gap was already pursued.
	StopNoNewQueries = "no-new-queries"

	// StopGatherFailed means evidence gathering failed; the loop degrades
	// gracefully and keeps the best dataset so far.
	StopGatherFailed = "gather-failed"

	// StopExtractFailed means re-extraction refused the merged evidence;
	// the loop degrades gracefully and keeps the best dataset so far.
	StopExtractFailed = "extract-failed"
)

// Result is one completed follow-up loop.
type Result struct {
	// Initial is the dataset the loop started from.
	Initial *contracts.Dataset

	// Final is the best dataset after the loop (Initial when no round ran
	// or a round failed).
	Final *contracts.Dataset

	// InitialValidation validates Initial.
	InitialValidation *contracts.DatasetValidationResult

	// FinalValidation validates Final.
	FinalValidation *contracts.DatasetValidationResult

	// Attempts counts the follow-up rounds actually run.
	Attempts int

	// Queries lists every follow-up query issued, in order.
	Queries []FollowUpQuery

	// Gaps lists the gaps derived from the initial dataset.
	Gaps []Gap

	// Stop explains why the loop ended.
	Stop string
}

// Run executes the bounded gap-driven follow-up loop.
func (e *Engine) Run(ctx context.Context, in Input) (*Result, error) {
	if e == nil || e.Extractor == nil {
		return nil, errors.New("datasetfollowup: extractor is required")
	}
	if e.Gatherer == nil {
		return nil, errors.New("datasetfollowup: gatherer is required")
	}
	if in.Schema == nil || in.Dataset == nil {
		return nil, errors.New("datasetfollowup: schema and dataset are required")
	}
	maxAttempts := e.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = DefaultMaxAttempts
	}
	validator := e.Validator
	if validator == nil {
		validator = datasetvalidate.New()
	}

	out := &Result{Initial: in.Dataset}
	var err error
	out.InitialValidation, err = validator.Validate(in.Schema, in.Dataset, in.Config)
	if err != nil {
		return nil, fmt.Errorf("datasetfollowup: initial validation: %w", err)
	}
	out.Final = in.Dataset
	out.FinalValidation = out.InitialValidation

	outcome := datasetvalidate.OutcomeOf(out.InitialValidation)
	if outcome == datasetvalidate.OutcomePass {
		out.Stop = StopPassed
		return out, nil
	}
	if outcome == datasetvalidate.OutcomeWarn {
		// Warnings are advisory: they never trigger more research.
		out.Stop = StopAdvisory
		return out, nil
	}

	claims := append([]datasetextract.EvidenceClaim{}, in.Claims...)
	sources := append([]datasetextract.EvidenceSource{}, in.Sources...)
	tried := map[string]bool{}

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		gaps := deriveGaps(in.Schema, out.Final, out.FinalValidation, in.Config)
		if attempt == 1 {
			out.Gaps = gaps
		}
		var fresh []Gap
		for _, g := range gaps {
			if !tried[g.Fingerprint] {
				fresh = append(fresh, g)
			}
		}
		if len(fresh) == 0 {
			out.Stop = StopNoNewQueries
			return out, nil
		}
		queries := planQueries(fresh, in.Topic)
		if len(queries) == 0 {
			out.Stop = StopNoNewQueries
			return out, nil
		}
		out.Queries = append(out.Queries, queries...)

		gathered, err := e.Gatherer.Gather(ctx, queries)
		if err != nil {
			out.Attempts = attempt
			out.Stop = StopGatherFailed
			return out, nil // degrade: keep the best dataset so far
		}
		claims = mergeClaims(claims, gathered.Claims)
		sources = mergeSources(sources, gathered.Sources)

		extracted, err := e.Extractor.Extract(ctx, datasetextract.Input{
			Schema:          in.Schema,
			Topic:           in.Topic,
			InputResearchID: in.InputResearchID,
			Claims:          claims,
			Sources:         sources,
		})
		if err != nil {
			out.Attempts = attempt
			out.Stop = StopExtractFailed
			return out, nil // degrade: keep the best dataset so far
		}
		out.Final = extracted.Dataset
		result, err := validator.Validate(in.Schema, out.Final, datasetvalidate.Config{})
		if err != nil {
			out.Attempts = attempt
			out.Stop = StopExtractFailed
			return out, nil
		}
		out.FinalValidation = result
		out.Attempts = attempt
		if datasetvalidate.OutcomeOf(result) != datasetvalidate.OutcomeFail {
			out.Stop = StopPassed
			if datasetvalidate.OutcomeOf(result) == datasetvalidate.OutcomeWarn {
				out.Stop = StopAdvisory
			}
			return out, nil
		}
		// Mark this round's gaps as pursued before the next attempt.
		for _, g := range gaps {
			tried[g.Fingerprint] = true
		}
	}
	out.Stop = StopAttempts
	return out, nil
}

// deriveGaps converts the failing validation into actionable gaps: unknown
// required fields, row-count shortfalls and group-membership shortfalls.
// Only error-severity findings are actionable; warnings never are.
func deriveGaps(schema *contracts.DatasetSchema, dataset *contracts.Dataset, validation *contracts.DatasetValidationResult, cfg datasetvalidate.Config) []Gap {
	var gaps []Gap
	for _, f := range validation.Findings {
		if f.Severity != contracts.ValidationSeverityError {
			continue
		}
		switch f.Code {
		case datasetvalidate.RuleRequiredField:
			gaps = append(gaps, Gap{
				Kind:        GapField,
				RowID:       f.RowID,
				FieldKey:    f.FieldKey,
				Need:        1,
				Fingerprint: "field|" + f.RowID + "|" + f.FieldKey,
			})
		case datasetvalidate.RuleRowCardinality:
			if schema.RowCardinality != nil && schema.RowCardinality.Mode == contracts.CardinalityMinimum {
				short := schema.RowCardinality.Count - len(dataset.Rows)
				if short > 0 {
					gaps = append(gaps, Gap{
						Kind:        GapRows,
						Need:        short,
						Fingerprint: fmt.Sprintf("rows|%d", short),
					})
				}
			}
		}
	}
	// Declared groups: a shortfall is a gap even when its finding is
	// advisory — it only drives research while the validation as a whole
	// is failing.
	for _, rule := range cfg.Groups {
		count := groupCount(dataset, rule.Field, rule.Value)
		if count < rule.MinRows {
			gaps = append(gaps, Gap{
				Kind:        GapGroup,
				FieldKey:    rule.Field,
				Value:       rule.Value,
				Need:        rule.MinRows - count,
				Fingerprint: fmt.Sprintf("group|%s|%s", rule.Field, rule.Value),
			})
		}
	}
	sort.Slice(gaps, func(i, j int) bool {
		return gaps[i].Fingerprint < gaps[j].Fingerprint
	})
	return dedupGaps(gaps)
}

func groupCount(dataset *contracts.Dataset, field, value string) int {
	count := 0
	for _, row := range dataset.Rows {
		val, ok := row.Values[field]
		if !ok || val.State != contracts.FieldValueStatePresent {
			continue
		}
		if val.Entity != nil && val.Entity.Name == value {
			count++
			continue
		}
		if val.Text != nil && *val.Text == value {
			count++
		}
	}
	return count
}

func dedupGaps(gaps []Gap) []Gap {
	out := gaps[:0:0]
	seen := map[string]bool{}
	for _, g := range gaps {
		if seen[g.Fingerprint] {
			continue
		}
		seen[g.Fingerprint] = true
		out = append(out, g)
	}
	return out
}

// planQueries turns gaps into bounded, deterministic research requests.
func planQueries(gaps []Gap, topic string) []FollowUpQuery {
	var queries []FollowUpQuery
	for _, g := range gaps {
		if len(queries) >= MaxQueriesPerAttempt {
			break
		}
		var text string
		switch g.Kind {
		case GapField:
			text = fmt.Sprintf("Find evidence for field %q of %q in %s; the current evidence does not establish this value", g.FieldKey, g.RowID, topic)
		case GapRows:
			text = fmt.Sprintf("Find additional entities for %s that belong in the dataset (need %d more rows)", topic, g.Need)
		case GapGroup:
			text = fmt.Sprintf("Find evidence establishing at least %d rows with %s=%q in %s", g.Need, g.FieldKey, g.Value, topic)
		default:
			continue
		}
		queries = append(queries, FollowUpQuery{
			Purpose:     g.Kind,
			Query:       text,
			Fingerprint: g.Fingerprint,
		})
	}
	return queries
}

func mergeClaims(base, extra []datasetextract.EvidenceClaim) []datasetextract.EvidenceClaim {
	out := append([]datasetextract.EvidenceClaim{}, base...)
	seen := make(map[string]bool, len(out))
	for _, c := range out {
		seen[c.ID] = true
	}
	for _, c := range extra {
		id := strings.TrimSpace(c.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, c)
	}
	return out
}

func mergeSources(base, extra []datasetextract.EvidenceSource) []datasetextract.EvidenceSource {
	out := append([]datasetextract.EvidenceSource{}, base...)
	seen := make(map[string]bool, len(out))
	for _, s := range out {
		seen[s.ID] = true
	}
	for _, s := range extra {
		id := strings.TrimSpace(s.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, s)
	}
	return out
}

// PersistDataset writes a dataset artifact with deterministic JSON bytes.
// The name distinguishes the loop's snapshots (e.g. "initial"/"final").
func PersistDataset(dataset *contracts.Dataset, dir, name string) (string, error) {
	if dataset == nil {
		return "", errors.New("datasetfollowup: nil dataset")
	}
	if err := dataset.Validate(); err != nil {
		return "", fmt.Errorf("datasetfollowup: invalid dataset: %w", err)
	}
	if dir == "" || name == "" {
		return "", errors.New("datasetfollowup: directory and name are required")
	}
	data, err := json.MarshalIndent(dataset, "", "  ")
	if err != nil {
		return "", fmt.Errorf("datasetfollowup: marshaling dataset: %w", err)
	}
	path := filepath.Join(dir, name+"-dataset-"+dataset.StableID+".json")
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("datasetfollowup: writing artifact: %w", err)
	}
	return path, nil
}
