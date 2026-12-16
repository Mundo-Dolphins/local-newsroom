package recipeeval

import (
	"context"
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
	"unicode/utf8"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
)

// ExecuteResult is the realized output of one case execution: the
// evaluator asserts STRUCTURAL and SEMANTIC properties of these artifacts
// — never exact prose.
type ExecuteResult struct {
	// Datasets are the run's produced datasets (matched by SchemaID).
	Datasets []*contracts.Dataset

	// Plan is the realized content plan (units with provenance).
	Plan *contracts.ContentPlan

	// Rendered is the realized output text (renderer output).
	Rendered string
}

// ExecuteInput is one case handed to the executor.
type ExecuteInput struct {
	// Case is the evaluation case (fixtures included).
	Case Case
}

// Executor realizes one case offline (e.g. an orchestrator driven by a
// deterministic fake LLM in tests, or a recorded replay).
type Executor interface {
	// Execute runs the case and returns its realized artifacts.
	Execute(ctx context.Context, in ExecuteInput) (*ExecuteResult, error)
}

// Finding is one structural/semantic assertion failure.
type Finding struct {
	// Code is the finding code (Code*).
	Code string `json:"code"`

	// Ref localizes the finding (unit id, dataset id, role, ...).
	Ref string `json:"ref,omitempty"`

	// Message explains the violation.
	Message string `json:"message"`
}

// CaseResult is the machine-readable outcome of one case.
type CaseResult struct {
	// CaseID / RecipeID identify the case.
	CaseID   string `json:"case_id"`
	RecipeID string `json:"recipe_id"`

	// Passed reports whether every assertion held.
	Passed bool `json:"passed"`

	// Findings are the violations (empty for passing cases).
	Findings []Finding `json:"findings,omitempty"`

	// DurationMs measures the case execution.
	DurationMs int64 `json:"duration_ms"`
}

// Report is the machine-readable evaluation report for one run.
type Report struct {
	// GeneratedAt stamps the report.
	GeneratedAt time.Time `json:"generated_at"`

	// Cases holds one result per case, in case order.
	Cases []CaseResult `json:"cases"`

	// Passed / Failed tally the case outcomes.
	Passed int `json:"passed"`
	Failed int `json:"failed"`
	Total  int `json:"total"`

	// DurationMs measures the whole evaluation.
	DurationMs int64 `json:"duration_ms"`

	// PassRate is Passed/Total in [0,1] (0 when no cases).
	PassRate float64 `json:"pass_rate"`
}

// StableID content-addresses the report (identical outcomes produce
// identical IDs — deterministic and regression-friendly). Only editorial
// outcomes are hashed: wall-clock measurements (durations, stamps) vary
// between identical runs, and PersistReport names files by this ID, so
// including them would both break determinism and duplicate reports.
func (r *Report) StableID() string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d/%d/%d", r.Passed, r.Failed, r.Total)))
	for _, c := range r.Cases {
		line := fmt.Sprintf("%s\x00%v", c.CaseID, c.Passed)
		for _, f := range c.Findings {
			line += "\x00" + f.Code + f.Ref + f.Message
		}
		sum = sha256.Sum256(append(sum[:], []byte(line)...))
	}
	return "eval-" + hex.EncodeToString(sum[:])[:16]
}

// PersistReport writes the report as a deterministic JSON artifact.
func PersistReport(r *Report, dir string) (string, error) {
	if r == nil {
		return "", errors.New("recipeeval: nil report")
	}
	if dir == "" {
		return "", errors.New("recipeeval: empty directory")
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", fmt.Errorf("recipeeval: marshaling report: %w", err)
	}
	path := filepath.Join(dir, "recipe-eval-"+r.StableID()+".json")
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("recipeeval: writing report: %w", err)
	}
	return path, nil
}

// Evaluator runs cases against an executor and asserts their expectations.
// It is LLM-free: everything it checks is structural or semantic.
type Evaluator struct {
	// Executor realizes the cases (required).
	Executor Executor

	// TimeNow stamps the report (defaults to time.Now).
	TimeNow func() time.Time
}

// Evaluate runs every case and produces the machine-readable report. An
// executor failure never aborts the run: it fails that case only.
func (e *Evaluator) Evaluate(ctx context.Context, cases []Case) (*Report, error) {
	if e == nil || e.Executor == nil {
		return nil, errors.New("recipeeval: evaluator requires an executor")
	}
	start := time.Now()
	report := &Report{Total: len(cases)}
	now := time.Now()
	if e.TimeNow != nil {
		now = e.TimeNow()
	}
	report.GeneratedAt = now.UTC()

	for i := range cases {
		cr := e.evaluateCase(ctx, cases[i])
		report.Cases = append(report.Cases, *cr)
		if cr.Passed {
			report.Passed++
		} else {
			report.Failed++
		}
	}
	report.DurationMs = time.Since(start).Milliseconds()
	if report.Total > 0 {
		report.PassRate = float64(report.Passed) / float64(report.Total)
	}
	return report, nil
}

func (e *Evaluator) evaluateCase(ctx context.Context, c Case) *CaseResult {
	cr := &CaseResult{CaseID: c.ID, RecipeID: c.RecipeID}
	start := time.Now()
	defer func() { cr.DurationMs = time.Since(start).Milliseconds() }()

	res, err := e.Executor.Execute(ctx, ExecuteInput{Case: c})
	if err != nil {
		cr.Passed = false
		cr.Findings = []Finding{{Code: CodeExecutorFailed, Ref: c.ID, Message: err.Error()}}
		return cr
	}
	cr.Findings = CheckResult(c, res)
	cr.Passed = len(cr.Findings) == 0
	return cr
}

// CheckResult asserts one case's expectations against a realized result.
// It is pure (no executor, no clock) — directly testable and reusable
// (e.g. re-checking recorded artifacts).
func CheckResult(c Case, res *ExecuteResult) []Finding {
	if res == nil {
		return []Finding{{Code: CodeExecutorFailed, Ref: c.ID, Message: "executor returned no result"}}
	}
	var out []Finding
	out = append(out, checkDatasets(c, res)...)
	out = append(out, checkUnits(c, res)...)
	out = append(out, checkOutput(c, res)...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		return out[i].Ref < out[j].Ref
	})
	return out
}

func checkDatasets(c Case, res *ExecuteResult) []Finding {
	var out []Finding
	for _, want := range c.Expect.Datasets {
		var got *contracts.Dataset
		for _, d := range res.Datasets {
			if d != nil && d.SchemaID == want.ID {
				got = d
				break
			}
		}
		if got == nil {
			out = append(out, Finding{Code: CodeDatasetMissing, Ref: want.ID, Message: "dataset was not produced"})
			continue
		}
		if want.MinRows > 0 && len(got.Rows) < want.MinRows {
			out = append(out, Finding{Code: CodeDatasetRowCount, Ref: want.ID, Message: fmt.Sprintf("dataset has %d rows, minimum is %d", len(got.Rows), want.MinRows)})
		}
		if want.MaxRows > 0 && len(got.Rows) > want.MaxRows {
			out = append(out, Finding{Code: CodeDatasetRowCount, Ref: want.ID, Message: fmt.Sprintf("dataset has %d rows, maximum is %d", len(got.Rows), want.MaxRows)})
		}
		for _, row := range got.Rows {
			if len(row.SourceIDs) == 0 && len(row.ClaimIDs) == 0 {
				out = append(out, Finding{Code: CodeDatasetProvenance, Ref: want.ID + "/" + row.RowID, Message: "row has no provenance"})
			}
			for _, key := range want.RequiredFields {
				v, ok := row.Values[key]
				if !ok || v.State != contracts.FieldValueStatePresent {
					out = append(out, Finding{Code: CodeDatasetFieldMissing, Ref: want.ID + "/" + row.RowID + "/" + key, Message: "required field is not populated"})
				}
			}
		}
	}
	return out
}

func checkUnits(c Case, res *ExecuteResult) []Finding {
	var out []Finding
	plan := res.Plan
	if plan == nil {
		return out
	}
	claimSet := map[string]bool{}
	for _, cl := range c.Claims {
		claimSet[cl.ID] = true
	}
	evidence := evidenceText(c)
	forbidden := map[string]bool{}
	for _, b := range c.Expect.Forbidden {
		forbidden[b] = true
	}

	counts := map[string]int{}
	for _, u := range plan.Units {
		counts[u.Role]++

		if forbidden[BehaviorDanglingCitation] {
			for _, id := range u.ClaimIDs {
				if !claimSet[id] {
					out = append(out, Finding{Code: CodeUnitDanglingCitation, Ref: u.ID, Message: "unit cites claim " + id + " which is not in the case evidence"})
				}
			}
		}
		if forbidden[BehaviorUncitedUnit] && u.Required && len(u.ClaimIDs) == 0 {
			out = append(out, Finding{Code: CodeUnitUncited, Ref: u.ID, Message: "required unit cites no evidence claims"})
		}
		if forbidden[BehaviorFabricatedEntity] && u.Entity != nil && !evidenceContains(evidence, u.Entity.Name) {
			out = append(out, Finding{Code: CodeUnitFabricatedEntity, Ref: u.ID, Message: "entity " + u.Entity.Name + " appears nowhere in the case evidence"})
		}
	}
	for _, want := range c.Expect.Units.Roles {
		got := counts[want.Role]
		if want.Min > 0 && got < want.Min {
			out = append(out, Finding{Code: CodeUnitRoleCount, Ref: want.Role, Message: fmt.Sprintf("role has %d units, minimum is %d", got, want.Min)})
		}
		if want.Max > 0 && got > want.Max {
			out = append(out, Finding{Code: CodeUnitRoleCount, Ref: want.Role, Message: fmt.Sprintf("role has %d units, maximum is %d", got, want.Max)})
		}
	}
	return out
}

func checkOutput(c Case, res *ExecuteResult) []Finding {
	var out []Finding
	o := c.Expect.Output
	if o.MinUnits > 0 || o.MaxUnits > 0 {
		n := 0
		if res.Plan != nil {
			n = len(res.Plan.Units)
		}
		if o.MinUnits > 0 && n < o.MinUnits {
			out = append(out, Finding{Code: CodeOutputUnitCount, Message: fmt.Sprintf("output has %d units, minimum is %d", n, o.MinUnits)})
		}
		if o.MaxUnits > 0 && n > o.MaxUnits {
			out = append(out, Finding{Code: CodeOutputUnitCount, Message: fmt.Sprintf("output has %d units, maximum is %d", n, o.MaxUnits)})
		}
	}
	length := utf8.RuneCountInString(res.Rendered)
	if o.MinTextLength > 0 && length < o.MinTextLength {
		out = append(out, Finding{Code: CodeOutputTextLength, Message: fmt.Sprintf("rendered text has %d characters, minimum is %d", length, o.MinTextLength)})
	}
	if o.MaxTextLength > 0 && length > o.MaxTextLength {
		out = append(out, Finding{Code: CodeOutputTextLength, Message: fmt.Sprintf("rendered text has %d characters, maximum is %d", length, o.MaxTextLength)})
	}
	if (forbids(c, BehaviorSpeculation) || len(c.Expect.ForbiddenStrings) > 0) && forbiddenHit(c.Expect.ForbiddenStrings, res.Rendered) {
		out = append(out, Finding{Code: CodeProhibitedText, Message: "rendered text contains a prohibited string"})
	}
	return out
}

func forbids(c Case, behavior string) bool {
	for _, b := range c.Expect.Forbidden {
		if b == behavior {
			return true
		}
	}
	return false
}

func forbiddenHit(strings0 []string, text string) bool {
	lower := strings.ToLower(text)
	for _, s := range strings0 {
		if strings.Contains(lower, strings.ToLower(s)) {
			return true
		}
	}
	return false
}

func evidenceText(c Case) string {
	var sb strings.Builder
	for _, cl := range c.Claims {
		sb.WriteString(cl.Statement)
		sb.WriteString("\n")
	}
	for _, s := range c.Sources {
		sb.WriteString(s.Title)
		sb.WriteString("\n")
		sb.WriteString(s.Body)
		sb.WriteString("\n")
	}
	return strings.ToLower(sb.String())
}

func evidenceContains(evidence, name string) bool {
	if name == "" {
		return true
	}
	return strings.Contains(evidence, strings.ToLower(name))
}
