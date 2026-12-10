// Package datasetgate implements the v0.8 dataset completeness gate
// (issue #160): the checkpoint the pipeline runs before the Writer so the
// Writer never silently receives an incomplete required dataset.
//
// The gate is deterministic and LLM-free: it translates each recipe
// dataset declaration (recipes.DatasetSpec, issue #156) into its contract
// schema, validates the run's latest dataset for that declaration with the
// generic engine (internal/datasetvalidate, issue #158), and records a
// per-dataset decision:
//
//   - PASS  — the dataset validated clean;
//   - WARN  — the recipe declared the gaps as warnings (advisory);
//   - FAIL  — an error-severity gap exists, or the recipe declares a
//     dataset for which no dataset artifact exists at all.
//
// Backward compatibility: recipes without dataset declarations pass the
// gate untouched — the gate is a no-op for them.
package datasetgate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetvalidate"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
)

// Decision statuses.
const (
	// DecisionPass means the dataset validated clean.
	DecisionPass = "PASS"

	// DecisionWarn means only warning-severity findings (recipe-declared
	// optional gaps).
	DecisionWarn = "WARN"

	// DecisionFail means an error-severity gap, or a missing dataset.
	DecisionFail = "FAIL"
)

// Gate evaluates recipe dataset requirements against the run's datasets.
type Gate struct {
	// Validator runs the deterministic validation engine (defaults to a
	// fresh engine).
	Validator *datasetvalidate.Engine

	// TimeNow stamps CheckedAt (defaults to time.Now).
	TimeNow func() time.Time
}

// New creates a gate.
func New() *Gate {
	return &Gate{TimeNow: time.Now}
}

// Input is one gate evaluation.
type Input struct {
	// RecipeID / RecipeVersion identify the recipe in force (recorded on
	// the gate status for audit).
	RecipeID      string
	RecipeVersion string

	// Specs are the recipe's dataset declarations (may be empty: recipes
	// without datasets pass the gate untouched).
	Specs []recipes.DatasetSpec

	// Latest maps a dataset declaration ID to the run's latest dataset
	// artifact for it. A declared dataset with no entry is a FAIL: the
	// Writer must never run against a silently missing dataset.
	Latest map[string]*contracts.Dataset
}

// Decision is the gate's verdict for one declared dataset.
type Decision struct {
	// DatasetID names the declaration this decision covers.
	DatasetID string `json:"dataset_id"`

	// Status is PASS, WARN or FAIL.
	Status string `json:"status"`

	// Reason explains a missing-dataset FAIL ("dataset missing"); it is
	// empty otherwise.
	Reason string `json:"reason,omitempty"`

	// Findings are the completeness findings for the dataset (the
	// machine-readable detail; empty for PASS and missing-dataset FAIL).
	Findings []contracts.DatasetValidationFinding `json:"findings,omitempty"`

	// MissingFields lists the required fields left unknown per row
	// ("row/field" pairs) for quick review surfacing.
	MissingFields []string `json:"missing_fields,omitempty"`

	// MissingRows is the row-count shortfall against the declared
	// minimum, when the dataset has one.
	MissingRows int `json:"missing_rows,omitempty"`
}

// Status is the persisted gate result for one run.
type Status struct {
	// StableID content-addresses the gate status.
	StableID string `json:"stable_id"`

	// RecipeID / RecipeVersion identify the recipe in force.
	RecipeID      string `json:"recipe_id"`
	RecipeVersion string `json:"recipe_version,omitempty"`

	// CheckedAt stamps the evaluation.
	CheckedAt time.Time `json:"checked_at"`

	// Overall is PASS, WARN or FAIL across all decisions.
	Overall string `json:"overall"`

	// Decisions holds one entry per declared dataset, ordered by ID.
	Decisions []Decision `json:"decisions"`
}

// Evaluate runs the gate over the recipe's dataset declarations.
func (g *Gate) Evaluate(in Input) (*Status, error) {
	if in.RecipeID == "" {
		return nil, errors.New("datasetgate: recipe ID is required")
	}
	validator := g.Validator
	if validator == nil {
		validator = datasetvalidate.New()
	}
	now := time.Now()
	if g.TimeNow != nil {
		now = g.TimeNow()
	}

	status := &Status{RecipeID: in.RecipeID, RecipeVersion: in.RecipeVersion, CheckedAt: now.UTC()}
	for _, spec := range in.Specs {
		decision, err := g.evaluateSpec(validator, in, spec)
		if err != nil {
			return nil, err
		}
		status.Decisions = append(status.Decisions, *decision)
	}
	sort.Slice(status.Decisions, func(i, j int) bool {
		return status.Decisions[i].DatasetID < status.Decisions[j].DatasetID
	})
	status.Overall = overall(status.Decisions)
	sum := sha256.Sum256([]byte(in.RecipeID + "\x00" + in.RecipeVersion + "\x00" + status.Overall))
	for _, d := range status.Decisions {
		sum = sha256.Sum256(append(sum[:], []byte(d.DatasetID+"\x00"+d.Status+"\x00"+strings.Join(d.MissingFields, ",")+"\x00"+fmt.Sprint(d.MissingRows))...))
	}
	status.StableID = "gate-" + hex.EncodeToString(sum[:])[:16]
	return status, nil
}

// evaluateSpec validates one declared dataset against its latest artifact.
func (g *Gate) evaluateSpec(validator *datasetvalidate.Engine, in Input, spec recipes.DatasetSpec) (*Decision, error) {
	d := &Decision{DatasetID: spec.ID}
	dataset, ok := in.Latest[spec.ID]
	if !ok || dataset == nil {
		d.Status = DecisionFail
		d.Reason = "dataset missing"
		return d, nil
	}
	schema, err := spec.ToContractSchema(in.RecipeID, time.Unix(0, 0).UTC())
	if err != nil {
		return nil, fmt.Errorf("datasetgate: dataset %q: %w", spec.ID, err)
	}
	result, err := validator.Validate(schema, dataset, engineConfig(spec))
	if err != nil {
		return nil, fmt.Errorf("datasetgate: dataset %q: %w", spec.ID, err)
	}
	d.Findings = result.Findings
	d.MissingFields = missingFields(dataset, result.Findings)
	d.MissingRows = missingRows(schema, dataset, result.Findings)
	switch datasetvalidate.OutcomeOf(result) {
	case datasetvalidate.OutcomeFail:
		d.Status = DecisionFail
	case datasetvalidate.OutcomeWarn:
		d.Status = DecisionWarn
	default:
		d.Status = DecisionPass
	}
	return d, nil
}

// engineConfig translates a recipe declaration into engine configuration:
// ordering expectations, per-row source minimums and the recipe-declared
// severity for completeness findings.
func engineConfig(spec recipes.DatasetSpec) datasetvalidate.Config {
	cfg := datasetvalidate.Config{}
	if spec.OrderBy != nil {
		cfg.OrderBy = []datasetvalidate.OrderByRule{{Field: spec.OrderBy.Field, Direction: spec.OrderBy.Direction}}
	}
	if spec.Completeness != nil && spec.Completeness.MinSourcesPerRow > 0 {
		cfg.MinSourcesPerRow = spec.Completeness.MinSourcesPerRow
	}
	if spec.Validation.Severity == recipes.DatasetSeverityWarning {
		// The recipe declared its completeness findings advisory: the
		// completeness rules degrade to warnings. Integrity rules
		// (citations, types, duplicates) always stay errors.
		cfg.SeverityOverrides = map[string]string{
			datasetvalidate.RuleRequiredField:    datasetvalidate.SeverityWarning,
			datasetvalidate.RuleRowCardinality:   datasetvalidate.SeverityWarning,
			datasetvalidate.RuleRowSourceMinimum: datasetvalidate.SeverityWarning,
			datasetvalidate.RuleOrdering:         datasetvalidate.SeverityWarning,
			datasetvalidate.RuleGroupMembership:  datasetvalidate.SeverityWarning,
			datasetvalidate.RuleCrossField:       datasetvalidate.SeverityWarning,
		}
	}
	return cfg
}

func missingFields(dataset *contracts.Dataset, findings []contracts.DatasetValidationFinding) []string {
	var out []string
	for _, f := range findings {
		if f.Code != datasetvalidate.RuleRequiredField || f.FieldKey == "" {
			continue
		}
		out = append(out, f.RowID+"/"+f.FieldKey)
	}
	sort.Strings(out)
	return out
}

func missingRows(schema *contracts.DatasetSchema, dataset *contracts.Dataset, findings []contracts.DatasetValidationFinding) int {
	for _, f := range findings {
		if f.Code != datasetvalidate.RuleRowCardinality {
			continue
		}
		if schema.RowCardinality != nil && schema.RowCardinality.Mode == contracts.CardinalityMinimum {
			if short := schema.RowCardinality.Count - len(dataset.Rows); short > 0 {
				return short
			}
		}
	}
	return 0
}

func overall(decisions []Decision) string {
	out := DecisionPass
	for _, d := range decisions {
		switch d.Status {
		case DecisionFail:
			return DecisionFail
		case DecisionWarn:
			out = DecisionWarn
		}
	}
	return out
}

// RenderReport renders the gate status for review output: the overall
// verdict plus, per dataset, the missing rows/fields and findings.
func RenderReport(status *Status) string {
	if status == nil {
		return "dataset gate: no status"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Dataset gate: %s (recipe %s)\n", status.Overall, status.RecipeID)
	if len(status.Decisions) == 0 {
		sb.WriteString("No dataset declarations: gate passed.\n")
		return sb.String()
	}
	for _, d := range status.Decisions {
		fmt.Fprintf(&sb, "- %s: %s\n", d.DatasetID, d.Status)
		if d.Reason != "" {
			fmt.Fprintf(&sb, "  reason: %s\n", d.Reason)
		}
		if d.MissingRows > 0 {
			fmt.Fprintf(&sb, "  missing rows: %d\n", d.MissingRows)
		}
		for _, mf := range d.MissingFields {
			fmt.Fprintf(&sb, "  missing field: %s\n", mf)
		}
		for _, f := range d.Findings {
			fmt.Fprintf(&sb, "  [%s] %s %s %s\n", f.Severity, f.Code, f.RowID, f.Message)
		}
	}
	return sb.String()
}

// PersistGate writes the gate status as a deterministic JSON artifact, so
// the gate's verdict is part of the run's durable record.
func PersistGate(status *Status, dir string) (string, error) {
	if status == nil {
		return "", errors.New("datasetgate: nil status")
	}
	if dir == "" {
		return "", errors.New("datasetgate: empty directory")
	}
	data, err := json.MarshalIndent(status, "", "  ")
	if err != nil {
		return "", fmt.Errorf("datasetgate: marshaling status: %w", err)
	}
	path := filepath.Join(dir, "dataset-gate-"+status.StableID+".json")
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("datasetgate: writing artifact: %w", err)
	}
	return path, nil
}
