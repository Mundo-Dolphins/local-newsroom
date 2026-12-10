package recipeeval

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
)

var fixedNow = time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

func baseCase() Case {
	return Case{
		Schema:   CaseSchemaVersion,
		ID:       "baseline-pass",
		RecipeID: "player-workouts",
		Topic:    "Week 3 workouts",
		Sources: []CaseSource{
			{ID: "src-1", Title: "Practice report", URL: "https://example.com/r", Body: "Ada logged 30 bench reps."},
		},
		Claims: []CaseClaim{
			{ID: "claim-1", Statement: "Ada logged 30 bench reps.", SourceIDs: []string{"src-1"}},
		},
		Expect: Expect{
			Datasets: []DatasetExpect{{ID: "workouts", MinRows: 1, RequiredFields: []string{"player", "reps"}}},
			Units:    UnitExpect{Roles: []RoleExpect{{Role: "player-card", Min: 1}}},
			Forbidden: []string{
				BehaviorUncitedUnit,
				BehaviorFabricatedEntity,
				BehaviorDanglingCitation,
				BehaviorSpeculation,
			},
			ForbiddenStrings: []string{"will surely start"},
			Output:           OutputExpect{MinUnits: 1, MinTextLength: 10},
		},
	}
}

func goodDataset() *contracts.Dataset {
	d := &contracts.Dataset{
		SchemaID:      "workouts",
		SchemaVersion: contracts.SchemaVersion,
		Rows: []contracts.DatasetRow{
			{
				RowID:     "row-001",
				Values:    map[string]contracts.FieldValue{"player": {State: contracts.FieldValueStatePresent, Text: ptr("Ada")}, "reps": {State: contracts.FieldValueStatePresent, Number: ptr(30.0)}},
				SourceIDs: []string{"src-1"},
				ClaimIDs:  []string{"claim-1"},
			},
		},
	}
	d.StableID = contracts.DeriveDatasetID(d)
	return d
}

func goodResult() *ExecuteResult {
	return &ExecuteResult{
		Datasets: []*contracts.Dataset{goodDataset()},
		Plan: &contracts.ContentPlan{
			RecipeID: "player-workouts",
			Units: []contracts.PlanUnit{
				{ID: "unit-1", Role: "player-card", Entity: &contracts.PlanEntity{Kind: "entity", Name: "Ada"}, ClaimIDs: []string{"claim-1"}, Required: true},
			},
		},
		Rendered: "Ada logged 30 bench reps at practice.",
	}
}

func newEvaluator(exec Executor) *Evaluator {
	return &Evaluator{Executor: exec}
}

func TestCheckResultGood(t *testing.T) {
	findings := CheckResult(baseCase(), goodResult())
	if len(findings) != 0 {
		t.Fatalf("good result produced findings: %+v", findings)
	}
}

func TestCheckResultFindings(t *testing.T) {
	c := baseCase()
	// Missing dataset.
	res := goodResult()
	res.Datasets = nil
	findings := CheckResult(c, res)
	if !hasCode(findings, CodeDatasetMissing) {
		t.Errorf("dataset-missing missing: %+v", findings)
	}

	// Row count shortfall + required field + provenance.
	d := goodDataset()
	d.Rows[0].Values["reps"] = contracts.FieldValue{State: contracts.FieldValueStateUnknown}
	d.Rows[0].SourceIDs = nil
	d.Rows[0].ClaimIDs = nil
	c.Expect.Datasets[0].MinRows = 2
	res = goodResult()
	res.Datasets = []*contracts.Dataset{d}
	findings = CheckResult(c, res)
	if !hasCode(findings, CodeDatasetRowCount) || !hasCode(findings, CodeDatasetFieldMissing) || !hasCode(findings, CodeDatasetProvenance) {
		t.Errorf("dataset findings missing: %+v", findings)
	}

	// Unit role count + dangling citation + uncited + fabricated entity.
	res = goodResult()
	res.Plan.Units[0].Role = "other"
	res.Plan.Units[0].ClaimIDs = []string{"claim-9"}
	res.Plan.Units[0].Entity.Name = "Nobody"
	res.Plan.Units[0].Required = false
	c.Expect.Forbidden = nil // start clean, then add selectively
	findings = CheckResult(c, res)
	if !hasCode(findings, CodeUnitRoleCount) {
		t.Errorf("role/count findings missing: %+v", findings)
	}
	c2 := baseCase()
	c2.Expect.Output = OutputExpect{MaxUnits: 0}
	c2.Expect.Units.Roles = []RoleExpect{{Role: "player-card", Min: 2}}
	if f := CheckResult(c2, res); !hasCode(f, CodeUnitRoleCount) {
		t.Errorf("role minimum not flagged: %+v", f)
	}

	c.Expect.Forbidden = []string{BehaviorDanglingCitation}
	findings = CheckResult(c, res)
	if !hasCode(findings, CodeUnitDanglingCitation) {
		t.Errorf("dangling citation not flagged: %+v", findings)
	}

	c.Expect.Forbidden = []string{BehaviorUncitedUnit}
	res.Plan.Units[0].ClaimIDs = nil
	res.Plan.Units[0].Required = true
	findings = CheckResult(c, res)
	if !hasCode(findings, CodeUnitUncited) {
		t.Errorf("uncited unit not flagged: %+v", findings)
	}

	c.Expect.Forbidden = []string{BehaviorFabricatedEntity}
	findings = CheckResult(c, res)
	if !hasCode(findings, CodeUnitFabricatedEntity) {
		t.Errorf("fabricated entity not flagged: %+v", findings)
	}

	// Prohibited text + text length.
	c.Expect.Forbidden = []string{BehaviorSpeculation}
	c.Expect.ForbiddenStrings = []string{"surely start"}
	res.Rendered = "Ada will surely start week 4."
	res.Plan.Units[0].ClaimIDs = []string{"claim-1"}
	findings = CheckResult(c, res)
	if !hasCode(findings, CodeProhibitedText) {
		t.Errorf("prohibited text not flagged: %+v", findings)
	}
	c.Expect.Output = OutputExpect{MaxTextLength: 5}
	findings = CheckResult(c, res)
	if !hasCode(findings, CodeOutputTextLength) {
		t.Errorf("text length not flagged: %+v", findings)
	}

	// Nil result.
	if f := CheckResult(c, nil); !hasCode(f, CodeExecutorFailed) {
		t.Errorf("nil result not flagged: %+v", f)
	}
}

func hasCode(findings []Finding, code string) bool {
	for _, f := range findings {
		if f.Code == code {
			return true
		}
	}
	return false
}

func TestEvaluateReport(t *testing.T) {
	exec := &StaticExecutor{Results: map[string]*ExecuteResult{
		"baseline-pass": goodResult(),
		"broken":        nil,
	}}
	// "broken" has no canned result -> executor error -> failed case.
	broken := baseCase()
	broken.ID = "broken"

	e := newEvaluator(exec)
	e.TimeNow = func() time.Time { return fixedNow }
	report, err := e.Evaluate(context.Background(), []Case{baseCase(), broken})
	if err != nil {
		t.Fatal(err)
	}
	if report.Total != 2 || report.Passed != 1 || report.Failed != 1 {
		t.Errorf("tally drifted: %+v", report)
	}
	if report.PassRate != 0.5 {
		t.Errorf("pass rate drifted: %v", report.PassRate)
	}
	if !strings.HasPrefix(report.StableID(), "eval-") {
		t.Errorf("report ID drifted: %q", report.StableID())
	}
	if !report.Cases[1].Passed && report.Cases[1].Findings[0].Code != CodeExecutorFailed {
		t.Errorf("broken case drifted: %+v", report.Cases[1])
	}
	if report.GeneratedAt.IsZero() {
		t.Error("report not stamped")
	}
}

func TestEvaluateDeterministicReportID(t *testing.T) {
	c := baseCase()
	e1 := newEvaluator(&StaticExecutor{Results: map[string]*ExecuteResult{c.ID: goodResult()}})
	e1.TimeNow = func() time.Time { return fixedNow }
	r1, err := e1.Evaluate(context.Background(), []Case{c})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := e1.Evaluate(context.Background(), []Case{c})
	if err != nil {
		t.Fatal(err)
	}
	if r1.StableID() != r2.StableID() {
		t.Errorf("report IDs differ: %q vs %q", r1.StableID(), r2.StableID())
	}
	// Persist + reload round trip.
	dir := t.TempDir()
	path, err := PersistReport(r1, dir)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got Report
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Total != r1.Total || got.Passed != r1.Passed {
		t.Errorf("persisted report drifted: %+v", got)
	}
	if _, err := PersistReport(nil, dir); err == nil {
		t.Error("nil report persisted")
	}
	if _, err := PersistReport(r1, ""); err == nil {
		t.Error("empty dir accepted")
	}
}

func TestEvaluateRequiresExecutor(t *testing.T) {
	if _, err := (&Evaluator{}).Evaluate(context.Background(), nil); err == nil {
		t.Error("missing executor accepted")
	}
}

func TestParseCases(t *testing.T) {
	doc := []byte(`
- schema: "1"
  id: case-a
  recipe_id: player-workouts
  sources:
    - id: src-1
      title: Report
  claims:
    - id: claim-1
      statement: Ada lifted.
      source_ids: [src-1]
  expect:
    datasets:
      - id: workouts
        min_rows: 1
`)
	cases, err := ParseCases(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 1 || cases[0].ID != "case-a" || cases[0].Expect.Datasets[0].MinRows != 1 {
		t.Fatalf("parsed cases drifted: %+v", cases)
	}
	if _, err := ParseCases(nil); err == nil {
		t.Error("empty document accepted")
	}
	if _, err := ParseCases([]byte("{{{not yaml")); err == nil {
		t.Error("garbage accepted")
	}
}

func TestCaseValidation(t *testing.T) {
	bad := []func(*Case){
		func(c *Case) { c.Schema = "0" },
		func(c *Case) { c.ID = "Bad ID" },
		func(c *Case) { c.RecipeID = "" },
		func(c *Case) { c.Claims[0].ID = "not-a-claim" },
		func(c *Case) { c.Claims[0].Statement = "" },
		func(c *Case) { c.Claims[0].SourceIDs = []string{"ghost"} },
		func(c *Case) { c.Sources = append(c.Sources, CaseSource{ID: "src-1"}) },
		func(c *Case) { c.Expect.Datasets = append(c.Expect.Datasets, DatasetExpect{}) },
		func(c *Case) { c.Expect.Datasets[0].MinRows = 5; c.Expect.Datasets[0].MaxRows = 2 },
		func(c *Case) { c.Expect.Units.Roles = append(c.Expect.Units.Roles, RoleExpect{}) },
		func(c *Case) { c.Expect.Units.Roles[0].Min = 3; c.Expect.Units.Roles[0].Max = 1 },
		func(c *Case) { c.Expect.Forbidden = []string{"made-up-behavior"} },
		func(c *Case) { c.Expect.ForbiddenStrings = make([]string, MaxForbiddenStrings+1) },
	}
	for i, mutate := range bad {
		c := baseCase()
		mutate(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("bad case variant %d accepted", i)
		}
	}
	good := baseCase()
	if err := good.Validate(); err != nil {
		t.Errorf("good case rejected: %v", err)
	}
	if err := (*Case)(nil).Validate(); err == nil {
		t.Error("nil case accepted")
	}
}

func TestStaticExecutor(t *testing.T) {
	c := baseCase()
	s := &StaticExecutor{Results: map[string]*ExecuteResult{c.ID: goodResult()}}
	res, err := s.Execute(context.Background(), ExecuteInput{Case: c})
	if err != nil || res == nil {
		t.Fatalf("static execute failed: %v", err)
	}
	if _, err := (&StaticExecutor{}).Execute(context.Background(), ExecuteInput{Case: c}); err == nil {
		t.Error("missing canned result accepted")
	}
	if _, err := (*StaticExecutor)(nil).Execute(context.Background(), ExecuteInput{Case: c}); err == nil {
		t.Error("nil executor accepted")
	}
	u := NewPlanUnit("unit-1", "player-card", "Ada", "claim-1")
	if u.Entity == nil || u.Entity.Name != "Ada" {
		t.Errorf("plan unit helper drifted: %+v", u)
	}
}

func TestCaseMaxBounds(t *testing.T) {
	if MaxCases != 64 || MaxCaseSources != 32 || MaxCaseClaims != 64 {
		t.Errorf("bounds drifted")
	}
}
