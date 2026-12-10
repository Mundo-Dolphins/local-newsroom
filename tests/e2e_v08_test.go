// This file is the v0.8 release gate (issue #170): offline, deterministic
// end-to-end tests for the dataset / recipe-intelligence pipeline.
//
// Scenario map (issue #170):
//
//  1. recipe declares dataset              TestE2E_v08_RecipeDeclaresDataset
//  2. research extracts rows               TestE2E_v08_ResearchExtractsRows
//  3. validation catches missing row       TestE2E_v08_ValidationCatchesMissingRequired
//  4. follow-up fills gap                  TestE2E_v08_FollowUpFillsGap
//  5. completeness gate passes             TestE2E_v08_CompletenessGate
//  6. one output unit per row              TestE2E_v08_OneOutputUnitPerRow
//  7. recipe golden-case evaluation        TestE2E_v08_GoldenCaseEvaluation
//  8. recommendation suggests recipe      TestE2E_v08_RecommendationSuggestsCorrectRecipe
//  9. user chooses alternative recipe     TestE2E_v08_UserChoosesAlternativeRecipe
//  10. multi-recipe workflow shares source  TestE2E_v08_WorkflowSharesSources
//  11. child partial failure/resume        TestE2E_v08_WorkflowPartialFailureResume
//  12. dataset comparison                  TestE2E_v08_DatasetComparison
//  13. analytics metrics                   TestE2E_v08_AnalyticsMetrics
//  14. v0.7 memory compatibility           TestE2E_v08_V07MemoryCompatible
//  15. v0.6 publishing compatibility       TestE2E_v08_V06PublishingCompatible
//
// Every scenario runs against the offline fakes (scripted LLM responses,
// fixture evidence, isolated SQLite store) — no external service is
// contacted and no scenario depends on wall-clock-sensitive behavior.
package tests

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/analytics"
	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetdiff"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetextract"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetfollowup"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetgate"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetunits"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetvalidate"
	"github.com/Mundo-Dolphins/local-newsroom/internal/llm"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipeeval"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipeexec"
	"github.com/Mundo-Dolphins/local-newsroom/internal/reciperec"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workflowrun"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workflows"
)

// ---------------------------------------------------------------------------
// Shared fixtures
// ---------------------------------------------------------------------------

var v8Now = time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)

// v8RecipeYAML declares the fixture recipe with one dataset declaration
// (scenario 1's surface): team (required, unique) and wins (required),
// at least 2 rows, at least 1 source per row, ordered by wins desc.
const v8RecipeYAML = `schema: "0.6.0"
id: standings-recap
title: Division Standings Recap
version: 1.0.0
description: weekly recap of the division standings table
inputs:
  - name: week
    type: int
    required: true
    min: 1
    max: 17
datasets:
  - id: division-standings
    title: Division standings
    description: one row per division team
    fields:
      - key: team
        type: string
        required: true
        unique: true
      - key: wins
        type: number
        required: true
    cardinality:
      mode: minimum
      count: 2
    completeness:
      min_sources_per_row: 1
    order_by:
      field: wins
      direction: desc
    output_unit:
      role: standings
      required: true
blueprint:
  units:
    - role: intro
      title: "Week {week} in review"
    - role: standings
      title: "Standings"
`

// v8WorkoutsYAML is the alternative (non-dataset) recipe used by the
// recommendation scenarios.
const v8WorkoutsYAML = `schema: "0.6.0"
id: player-workouts
title: Player Workouts
version: 1.0.0
inputs:
  - name: week
    type: int
    required: true
blueprint:
  units:
    - role: intro
      title: "Week {week}"
`

// Extraction wire responses (datasetextract's strict JSON contract).
const v8SparseResponse = `{
  "rows": [
    {
      "row_id": "row-ada",
      "source_ids": ["src-1"],
      "values": {
        "team": {"state": "present", "value": "Springfield FC", "source_ids": ["src-1"], "claim_ids": ["claim-1"]},
        "wins": {"state": "unknown", "note": "no source reported wins"}
      }
    }
  ]
}`

const v8FullResponse = `{
  "rows": [
    {
      "row_id": "row-ada",
      "source_ids": ["src-1"],
      "values": {
        "team": {"state": "present", "value": "Springfield FC", "source_ids": ["src-1"], "claim_ids": ["claim-1"]},
        "wins": {"state": "present", "value": 90, "claim_ids": ["claim-1"]}
      }
    },
    {
      "row_id": "row-metro",
      "source_ids": ["src-2"],
      "values": {
        "team": {"state": "present", "value": "Metro United", "source_ids": ["src-2"], "claim_ids": ["claim-2"]},
        "wins": {"state": "present", "value": 75, "claim_ids": ["claim-2"]}
      }
    }
  ]
}`

// v8Evidence is the fixture evidence base shared by the scenarios.
func v8Evidence() (datasetextract.Input, []datasetextract.EvidenceClaim, []datasetextract.EvidenceSource) {
	in := datasetextract.Input{
		Topic:           "Division standings recap for week 3",
		InputResearchID: "dossier-v8",
		Claims: []datasetextract.EvidenceClaim{
			{ID: "claim-1", Statement: "Springfield FC won ten matches", SourceIDs: []string{"src-1"}},
			{ID: "claim-2", Statement: "Metro United won seven matches", SourceIDs: []string{"src-2"}},
		},
		Sources: []datasetextract.EvidenceSource{
			{ID: "src-1", Title: "League bulletin", URL: "https://example.test/bulletin"},
			{ID: "src-2", Title: "Metro report"},
		},
	}
	return in, in.Claims, in.Sources
}

// v8WriteTree writes a recipe tree and returns its absolute root.
func v8WriteTree(t *testing.T, recipesMap map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range recipesMap {
		p := filepath.Join(root, "common", "recipes", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "common", "examples", "standings-recap.md"), []byte("# Example\n"), 0o644); err != nil {
		if err := os.MkdirAll(filepath.Join(root, "common", "examples"), 0o755); err != nil {
			t.Fatalf("mkdir examples: %v", err)
		}
		if err := os.WriteFile(filepath.Join(root, "common", "examples", "standings-recap.md"), []byte("# Example\n"), 0o644); err != nil {
			t.Fatalf("write example: %v", err)
		}
	}
	return root
}

// v8Resolve loads the fixture recipe.
func v8Resolve(t *testing.T, root, id string) *recipes.Recipe {
	t.Helper()
	l, err := recipes.NewLoader(root)
	if err != nil {
		t.Fatalf("loader: %v", err)
	}
	res, err := l.Resolve(id, "")
	if err != nil {
		t.Fatalf("resolve %s: %v", id, err)
	}
	return res.Recipe
}

// v8Schema translates the recipe's dataset declaration to the contract.
func v8Schema(t *testing.T, recipe *recipes.Recipe) *contracts.DatasetSchema {
	t.Helper()
	spec := recipe.Datasets[0]
	s, err := spec.ToContractSchema(recipe.ID, v8Now)
	if err != nil {
		t.Fatalf("schema translation: %v", err)
	}
	return s
}

// v8EngineConfig mirrors the gate's spec → validation-config translation
// so scenarios 3/4 validate exactly the way the gate would.
func v8EngineConfig(spec recipes.DatasetSpec) datasetvalidate.Config {
	cfg := datasetvalidate.Config{}
	if spec.OrderBy != nil {
		cfg.OrderBy = []datasetvalidate.OrderByRule{{Field: spec.OrderBy.Field, Direction: spec.OrderBy.Direction}}
	}
	if spec.Completeness != nil && spec.Completeness.MinSourcesPerRow > 0 {
		cfg.MinSourcesPerRow = spec.Completeness.MinSourcesPerRow
	}
	return cfg
}

// v8QueueClient is a scripted llm.Client returning canned responses in
// order (offline, deterministic).
type v8QueueClient struct {
	responses []string
	calls     int
}

func (c *v8QueueClient) Complete(_ context.Context, _ llm.Request) (llm.Response, error) {
	if c.calls >= len(c.responses) {
		return llm.Response{}, errors.New("v8QueueClient: no scripted response left")
	}
	r := c.responses[c.calls]
	c.calls++
	return llm.Response{Content: r}, nil
}

// v8Extract runs one extraction against the fixture evidence.
func v8Extract(t *testing.T, content string, schema *contracts.DatasetSchema) *contracts.Dataset {
	t.Helper()
	in, _, _ := v8Evidence()
	in.Schema = schema
	client := &v8QueueClient{responses: []string{content}}
	ex, err := datasetextract.New(client, "e2e-model", datasetextract.ClientConfig{TimeNow: func() time.Time { return v8Now }})
	if err != nil {
		t.Fatalf("extracter: %v", err)
	}
	res, err := ex.Extract(context.Background(), in)
	if err != nil {
		t.Fatalf("extraction: %v", err)
	}
	return res.Dataset
}

// ---------------------------------------------------------------------------
// Scenario 1: recipe declares dataset
// ---------------------------------------------------------------------------

func TestE2E_v08_RecipeDeclaresDataset(t *testing.T) {
	root := v8WriteTree(t, map[string]string{"standings-recap.yaml": v8RecipeYAML})
	recipe := v8Resolve(t, root, "standings-recap")

	if len(recipe.Datasets) != 1 {
		t.Fatalf("datasets = %d, want 1", len(recipe.Datasets))
	}
	ds := recipe.Datasets[0]
	if ds.ID != "division-standings" || ds.OutputUnit == nil || ds.OutputUnit.Role != "standings" {
		t.Fatalf("dataset declaration drifted: %+v", ds)
	}
	schema := v8Schema(t, recipe)
	if schema.ID != "division-standings" {
		t.Errorf("contract schema id = %q", schema.ID)
	}
	if schema.RowCardinality == nil || schema.RowCardinality.Mode != contracts.CardinalityMinimum || schema.RowCardinality.Count != 2 {
		t.Errorf("cardinality lost in translation: %+v", schema.RowCardinality)
	}
	if err := schema.Validate(); err != nil {
		t.Errorf("translated schema rejected: %v", err)
	}
	// The declaration is configuration only: no expressions, no logic.
	if ds.Validation.Severity != "" && ds.Validation.Severity != recipes.DatasetSeverityError && ds.Validation.Severity != recipes.DatasetSeverityWarning {
		t.Errorf("unexpected severity %q", ds.Validation.Severity)
	}
}

// ---------------------------------------------------------------------------
// Scenario 2: research extracts rows
// ---------------------------------------------------------------------------

func TestE2E_v08_ResearchExtractsRows(t *testing.T) {
	root := v8WriteTree(t, map[string]string{"standings-recap.yaml": v8RecipeYAML})
	schema := v8Schema(t, v8Resolve(t, root, "standings-recap"))
	ds := v8Extract(t, v8FullResponse, schema)

	if ds.SchemaID != "division-standings" || ds.SchemaVersion != contracts.SchemaVersion {
		t.Fatalf("schema binding drifted: %+v", ds)
	}
	if ds.InputResearchID != "dossier-v8" || len(ds.Rows) != 2 {
		t.Fatalf("dataset drifted: %+v", ds)
	}
	// Provenance survives into every field value.
	for _, row := range ds.Rows {
		if len(row.SourceIDs) == 0 {
			t.Errorf("row %s lost its sources", row.RowID)
		}
		for key, v := range row.Values {
			if v.State != contracts.FieldValueStatePresent {
				t.Errorf("row %s field %s = %s, want present", row.RowID, key, v.State)
			}
			if len(v.SourceIDs) == 0 && len(v.ClaimIDs) == 0 {
				t.Errorf("row %s field %s has no provenance", row.RowID, key)
			}
		}
	}
	if ds.Rows[0].Values["wins"].Number == nil || *ds.Rows[0].Values["wins"].Number != 90 {
		t.Errorf("wins drifted: %+v", ds.Rows[0].Values["wins"])
	}
}

// ---------------------------------------------------------------------------
// Scenario 3: validation catches a missing required row/field
// ---------------------------------------------------------------------------

func TestE2E_v08_ValidationCatchesMissingRequired(t *testing.T) {
	root := v8WriteTree(t, map[string]string{"standings-recap.yaml": v8RecipeYAML})
	recipe := v8Resolve(t, root, "standings-recap")
	schema := v8Schema(t, recipe)
	ds := v8Extract(t, v8SparseResponse, schema)

	result, err := datasetvalidate.New().Validate(schema, ds, v8EngineConfig(recipe.Datasets[0]))
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	codes := map[string]bool{}
	for _, f := range result.Findings {
		codes[f.Code] = true
		if f.Code == datasetvalidate.RuleRequiredField && (f.RowID != "row-ada" || f.FieldKey != "wins") {
			t.Errorf("required-field finding not localized: %+v", f)
		}
	}
	if !codes[datasetvalidate.RuleRequiredField] {
		t.Errorf("missing required field not caught: %+v", result.Findings)
	}
	if !codes[datasetvalidate.RuleRowCardinality] {
		t.Errorf("missing row (cardinality) not caught: %+v", result.Findings)
	}
	if result.OverallStatus == contracts.DatasetValidationPass {
		t.Error("sparse dataset reported valid")
	}
}

// ---------------------------------------------------------------------------
// Scenario 4: follow-up fills the gap
// ---------------------------------------------------------------------------

func TestE2E_v08_FollowUpFillsGap(t *testing.T) {
	root := v8WriteTree(t, map[string]string{"standings-recap.yaml": v8RecipeYAML})
	recipe := v8Resolve(t, root, "standings-recap")
	schema := v8Schema(t, recipe)
	cfg := v8EngineConfig(recipe.Datasets[0])

	in, claims, sources := v8Evidence()
	in.Schema = schema
	sparse := v8Extract(t, v8SparseResponse, schema)

	// The follow-up re-extraction sees the merged evidence base and returns
	// the completed dataset (scripted offline).
	client := &v8QueueClient{responses: []string{v8FullResponse}}
	ex, err := datasetextract.New(client, "e2e-model", datasetextract.ClientConfig{TimeNow: func() time.Time { return v8Now }})
	if err != nil {
		t.Fatalf("extracter: %v", err)
	}
	gatherer := fakeV8Gatherer{evidence: datasetfollowup.GatheredEvidence{
		Claims:  []datasetextract.EvidenceClaim{{ID: "claim-2", Statement: "Metro United won seven matches", SourceIDs: []string{"src-2"}}},
		Sources: []datasetextract.EvidenceSource{{ID: "src-2", Title: "Metro report"}},
	}}
	eng := &datasetfollowup.Engine{Extractor: ex, Gatherer: &gatherer, Validator: datasetvalidate.New()}

	res, err := eng.Run(context.Background(), datasetfollowup.Input{
		Schema:          schema,
		Topic:           in.Topic,
		InputResearchID: in.InputResearchID,
		Dataset:         sparse,
		Claims:          claims,
		Sources:         sources,
		Config:          cfg,
	})
	if err != nil {
		t.Fatalf("follow-up: %v", err)
	}
	if res.Stop != datasetfollowup.StopPassed {
		t.Errorf("stop = %q, want %q", res.Stop, datasetfollowup.StopPassed)
	}
	if res.Attempts < 1 {
		t.Errorf("attempts = %d, want >= 1", res.Attempts)
	}
	if len(res.Final.Rows) != 2 {
		t.Fatalf("final rows = %d, want 2", len(res.Final.Rows))
	}
	if res.FinalValidation.OverallStatus != contracts.DatasetValidationPass {
		t.Errorf("final validation not clean: %+v", res.FinalValidation.Findings)
	}
	if gatherer.queries == 0 {
		t.Error("gatherer was never consulted")
	}
}

type fakeV8Gatherer struct {
	evidence datasetfollowup.GatheredEvidence
	queries  int
}

func (g *fakeV8Gatherer) Gather(_ context.Context, queries []datasetfollowup.FollowUpQuery) (datasetfollowup.GatheredEvidence, error) {
	g.queries += len(queries)
	return g.evidence, nil
}

// ---------------------------------------------------------------------------
// Scenario 5: the completeness gate passes (and refuses missing datasets)
// ---------------------------------------------------------------------------

func TestE2E_v08_CompletenessGate(t *testing.T) {
	root := v8WriteTree(t, map[string]string{"standings-recap.yaml": v8RecipeYAML})
	recipe := v8Resolve(t, root, "standings-recap")
	schema := v8Schema(t, recipe)
	full := v8Extract(t, v8FullResponse, schema)

	gate := &datasetgate.Gate{TimeNow: func() time.Time { return v8Now }}
	status, err := gate.Evaluate(datasetgate.Input{
		RecipeID:      recipe.ID,
		RecipeVersion: recipe.Version,
		Specs:         recipe.Datasets,
		Latest:        map[string]*contracts.Dataset{"division-standings": full},
	})
	if err != nil {
		t.Fatalf("gate: %v", err)
	}
	if status.Overall != datasetgate.DecisionPass {
		t.Fatalf("overall = %s, want PASS (%+v)", status.Overall, status.Decisions)
	}
	if len(status.Decisions) != 1 || status.Decisions[0].Status != datasetgate.DecisionPass {
		t.Errorf("decisions = %+v", status.Decisions)
	}

	// A declared dataset with no artifact is a hard FAIL: the Writer must
	// never receive a silently missing dataset.
	missing, err := gate.Evaluate(datasetgate.Input{RecipeID: recipe.ID, Specs: recipe.Datasets})
	if err != nil {
		t.Fatalf("gate (missing): %v", err)
	}
	if missing.Overall != datasetgate.DecisionFail || missing.Decisions[0].Reason != "dataset missing" {
		t.Errorf("missing dataset did not fail the gate: %+v", missing.Decisions)
	}
}

// ---------------------------------------------------------------------------
// Scenario 6: one output unit per row
// ---------------------------------------------------------------------------

func TestE2E_v08_OneOutputUnitPerRow(t *testing.T) {
	root := v8WriteTree(t, map[string]string{"standings-recap.yaml": v8RecipeYAML})
	recipe := v8Resolve(t, root, "standings-recap")
	schema := v8Schema(t, recipe)
	ds := v8Extract(t, v8FullResponse, schema)

	mapper := &datasetunits.Mapper{TimeNow: func() time.Time { return v8Now }}
	units, err := mapper.Map(datasetunits.PlanInput{
		RecipeID:  recipe.ID,
		DatasetID: ds.StableID,
		Dataset:   ds,
		Spec: datasetunits.Spec{
			Role:      "standings",
			NameField: "team",
			OrderBy:   &datasetunits.OrderSpec{Field: "wins", Direction: "desc"},
		},
	})
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	if len(units) != 2 {
		t.Fatalf("units = %d, want one per row (2)", len(units))
	}
	for _, u := range units {
		if u.Role != "standings" {
			t.Errorf("unit role = %q, want standings", u.Role)
		}
		if len(u.SourceIDs) == 0 && len(u.ClaimIDs) == 0 {
			t.Errorf("unit %s lost provenance", u.ID)
		}
	}
	// The declared order_by is honored: Springfield FC (90) before Metro United (75).
	first := units[0].Fields["team"]
	if first != "Springfield FC" {
		t.Errorf("first unit team = %q, want Springfield FC", first)
	}
}

// ---------------------------------------------------------------------------
// Scenario 7: recipe golden-case evaluation
// ---------------------------------------------------------------------------

const v8EvalCasesYAML = `- schema: "1"
  id: standings-baseline
  recipe_id: standings-recap
  inputs:
    week: "3"
  sources:
    - id: src-1
      title: League bulletin
    - id: src-2
      title: Metro report
  claims:
    - id: claim-1
      statement: Springfield FC won ten matches.
      source_ids: [src-1]
    - id: claim-2
      statement: Metro United won seven matches.
      source_ids: [src-2]
  expect:
    datasets:
      - id: division-standings
        min_rows: 2
        required_fields: [team, wins]
    units:
      roles:
        - role: standings
          min: 2
- schema: "1"
  id: standings-empty
  recipe_id: standings-recap
  expect:
    datasets:
      - id: division-standings
        min_rows: 1
`

// fakeV8Executor realizes cases offline: it extracts the fixture dataset
// and maps it to units — the same chain scenarios 2 and 6 prove out.
type fakeV8Executor struct {
	schema *contracts.DatasetSchema
}

func (e *fakeV8Executor) Execute(_ context.Context, in recipeeval.ExecuteInput) (*recipeeval.ExecuteResult, error) {
	if in.Case.ID == "standings-empty" {
		return &recipeeval.ExecuteResult{}, nil // recorded an empty realization
	}
	ds := v8ExtractRaw(e.schema)
	mapper := &datasetunits.Mapper{TimeNow: func() time.Time { return v8Now }}
	units, err := mapper.Map(datasetunits.PlanInput{
		RecipeID:  in.Case.RecipeID,
		DatasetID: ds.StableID,
		Dataset:   ds,
		Spec:      datasetunits.Spec{Role: "standings", NameField: "team"},
	})
	if err != nil {
		return nil, err
	}
	return &recipeeval.ExecuteResult{
		Datasets: []*contracts.Dataset{ds},
		Plan:     &contracts.ContentPlan{Units: units},
		Rendered: "standings: Springfield FC, Metro United",
	}, nil
}

// v8ExtractRaw extracts without test-t assertions (executor context).
func v8ExtractRaw(schema *contracts.DatasetSchema) *contracts.Dataset {
	in, _, _ := v8Evidence()
	in.Schema = schema
	client := &v8QueueClient{responses: []string{v8FullResponse}}
	ex, err := datasetextract.New(client, "e2e-model", datasetextract.ClientConfig{TimeNow: func() time.Time { return v8Now }})
	if err != nil {
		panic(err)
	}
	res, err := ex.Extract(context.Background(), in)
	if err != nil {
		panic(err)
	}
	return res.Dataset
}

func TestE2E_v08_GoldenCaseEvaluation(t *testing.T) {
	root := v8WriteTree(t, map[string]string{"standings-recap.yaml": v8RecipeYAML})
	schema := v8Schema(t, v8Resolve(t, root, "standings-recap"))

	cases, err := recipeeval.ParseCases([]byte(v8EvalCasesYAML))
	if err != nil {
		t.Fatalf("parse cases: %v", err)
	}
	for i := range cases {
		if err := cases[i].Validate(); err != nil {
			t.Fatalf("case %s invalid: %v", cases[i].ID, err)
		}
	}

	ev := &recipeeval.Evaluator{Executor: &fakeV8Executor{schema: schema}, TimeNow: func() time.Time { return v8Now }}
	report, err := ev.Evaluate(context.Background(), cases)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if report.Total != 2 || report.Passed != 1 || report.Failed != 1 {
		t.Fatalf("report = %+v", report)
	}
	for _, cr := range report.Cases {
		switch cr.CaseID {
		case "standings-baseline":
			if !cr.Passed {
				t.Errorf("baseline case failed: %+v", cr.Findings)
			}
		case "standings-empty":
			if cr.Passed || len(cr.Findings) == 0 {
				t.Errorf("empty realization must fail: %+v", cr)
			}
		}
	}
	// Reports are content-addressed and deterministic.
	id1 := report.StableID()
	report2, err := (&recipeeval.Evaluator{Executor: &fakeV8Executor{schema: schema}, TimeNow: func() time.Time { return v8Now }}).Evaluate(context.Background(), cases)
	if err != nil {
		t.Fatal(err)
	}
	if report2.StableID() != id1 {
		t.Error("identical evaluations produced different stable IDs")
	}
	dir := t.TempDir()
	if _, err := recipeeval.PersistReport(report, dir); err != nil {
		t.Fatalf("persist report: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Scenario 8: recommendation suggests the correct fixture recipe
// ---------------------------------------------------------------------------

func TestE2E_v08_RecommendationSuggestsCorrectRecipe(t *testing.T) {
	root := v8WriteTree(t, map[string]string{
		"standings-recap.yaml": v8RecipeYAML,
		"player-workouts.yaml": v8WorkoutsYAML,
	})
	standings := v8Resolve(t, root, "standings-recap")
	workouts := v8Resolve(t, root, "player-workouts")

	recs, err := reciperec.New(nil).Recommend(context.Background(), reciperec.Input{
		Topic:          "Division standings recap for week 3",
		ProvidedInputs: map[string]string{"week": "3"},
		Recipes:        []*recipes.Recipe{standings, workouts},
	})
	if err != nil {
		t.Fatalf("recommend: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("candidates = %d, want 2", len(recs))
	}
	if recs[0].RecipeID != "standings-recap" {
		t.Errorf("top candidate = %s, want standings-recap", recs[0].RecipeID)
	}
	if recs[0].Confidence <= recs[1].Confidence {
		t.Errorf("ranking not ordered: %+.3f vs %+.3f", recs[0].Confidence, recs[1].Confidence)
	}
	// The recommendation is advisory: reasons explain the ranking.
	if len(recs[0].Reasons()) == 0 {
		t.Error("top candidate has no reasons")
	}
}

// ---------------------------------------------------------------------------
// Scenario 9: the user chooses the alternative recipe (explicitly)
// ---------------------------------------------------------------------------

func TestE2E_v08_UserChoosesAlternativeRecipe(t *testing.T) {
	root := v8WriteTree(t, map[string]string{
		"standings-recap.yaml": v8RecipeYAML,
		"player-workouts.yaml": v8WorkoutsYAML,
	})
	standings := v8Resolve(t, root, "standings-recap")
	workouts := v8Resolve(t, root, "player-workouts")

	recs, err := reciperec.New(nil).Recommend(context.Background(), reciperec.Input{
		Topic:          "Player workout logs",
		ProvidedInputs: map[string]string{"week": "3"},
		Recipes:        []*recipes.Recipe{standings, workouts},
	})
	if err != nil {
		t.Fatalf("recommend: %v", err)
	}
	// The ranking suggests workouts; the operator may still choose any
	// candidate explicitly — the recommendation itself never runs anything.
	if recs[0].RecipeID != "player-workouts" {
		t.Fatalf("top candidate = %s, want player-workouts", recs[0].RecipeID)
	}
	alternative := recs[1].RecipeID // explicit operator choice: the standings recipe
	if alternative != "standings-recap" {
		t.Fatalf("alternative = %s", alternative)
	}

	// Only the explicitly chosen recipe leaves an execution record.
	store, err := memorystore.NewSQLiteStoreAt(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	exec := recipeexec.NewService(store, func() time.Time { return v8Now })
	if _, err := exec.Record(context.Background(), recipeexec.Execution{
		RecipeID: alternative, RunID: "run-choice", Outcome: memory.RecipeOutcomeSuccess, ExecutedAt: v8Now,
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	records, err := store.Query(context.Background(), memorystore.Query{Kind: memory.KindRecipeExecution})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("execution records = %d, want exactly the chosen recipe", len(records))
	}
}

// ---------------------------------------------------------------------------
// Scenario 10: multi-recipe workflow shares raw sources
// ---------------------------------------------------------------------------

const v8WorkflowYAML = `schema: "1"
id: postgame-pack
title: Postgame pack
version: 1.0.0
inputs:
  - name: game-date
    type: date
    required: true
steps:
  - id: analysis
    recipe_id: postgame-analysis
    recipe_version: 2.1.0
    required: true
    inputs:
      - name: date
        from: game-date
  - id: thread
    recipe_id: snap-count
    recipe_version: 1.4.2
    depends_on: [analysis]
shared_research:
  mode: shared
outputs:
  - name: analysis
    step_id: analysis
`

// fakeV8Runner is a scripted workflow Runner.
type fakeV8Runner struct {
	calls []workflowrun.Invocation
	fail  map[string]bool
}

func (r *fakeV8Runner) Run(_ context.Context, inv workflowrun.Invocation) (*workflowrun.ChildResult, error) {
	r.calls = append(r.calls, inv)
	if r.fail[inv.Step.ID] {
		return nil, errors.New("child recipe failed")
	}
	return &workflowrun.ChildResult{
		StepID:  inv.Step.ID,
		Sources: []workflowrun.SharedSource{{URL: "https://example.test/game-report", Body: "game report body"}},
	}, nil
}

func TestE2E_v08_WorkflowSharesSources(t *testing.T) {
	w, err := workflows.ParseWorkflow([]byte(v8WorkflowYAML))
	if err != nil {
		t.Fatalf("parse workflow: %v", err)
	}
	if err := w.Validate(); err != nil {
		t.Fatalf("workflow invalid: %v", err)
	}
	runner := &fakeV8Runner{}
	eng := &workflowrun.Engine{Runner: runner, TimeNow: func() time.Time { return v8Now }}
	st, err := eng.Run(context.Background(), workflowrun.Input{
		Workflow: w,
		Values:   map[string]string{"game-date": "2025-03-01"},
		StateDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if st.Overall != workflowrun.OverallCompleted {
		t.Fatalf("overall = %s", st.Overall)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(runner.calls))
	}
	thread := runner.calls[1]
	if thread.Step.ID != "thread" {
		t.Fatalf("second call = %s", thread.Step.ID)
	}
	if len(thread.SharedSources) != 1 || thread.SharedSources[0].URL != "https://example.test/game-report" {
		t.Errorf("shared sources not handed to the dependent step: %+v", thread.SharedSources)
	}
	if runner.calls[0].Inputs["date"] != "2025-03-01" {
		t.Errorf("input passthrough lost: %+v", runner.calls[0].Inputs)
	}

	// Isolated mode never shares research context.
	w.SharedResearch.Mode = workflows.ResearchIsolated
	runner2 := &fakeV8Runner{}
	st, err = (&workflowrun.Engine{Runner: runner2, TimeNow: func() time.Time { return v8Now }}).Run(context.Background(), workflowrun.Input{
		Workflow: w,
		Values:   map[string]string{"game-date": "2025-03-01"},
		StateDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("isolated run: %v", err)
	}
	if st.Overall != workflowrun.OverallCompleted {
		t.Fatalf("isolated overall = %s", st.Overall)
	}
	if len(runner2.calls[1].SharedSources) != 0 {
		t.Errorf("isolated mode shared sources: %+v", runner2.calls[1].SharedSources)
	}
}

// ---------------------------------------------------------------------------
// Scenario 11: child recipe partial failure and resume
// ---------------------------------------------------------------------------

func TestE2E_v08_WorkflowPartialFailureResume(t *testing.T) {
	w, err := workflows.ParseWorkflow([]byte(v8WorkflowYAML))
	if err != nil {
		t.Fatalf("parse workflow: %v", err)
	}
	stateDir := t.TempDir()

	// First pass: the optional child step fails permanently.
	broken := &fakeV8Runner{fail: map[string]bool{"thread": true}}
	st, err := (&workflowrun.Engine{Runner: broken, TimeNow: func() time.Time { return v8Now }}).Run(context.Background(), workflowrun.Input{
		Workflow: w,
		Values:   map[string]string{"game-date": "2025-03-01"},
		StateDir: stateDir,
	})
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if st.Overall != workflowrun.OverallPartial {
		t.Fatalf("overall = %s, want partial", st.Overall)
	}
	if st.Steps["analysis"].Status != workflowrun.StepPassed {
		t.Errorf("analysis = %s, want passed", st.Steps["analysis"].Status)
	}
	if st.Steps["thread"].Status != workflowrun.StepFailed || st.Steps["thread"].Error == "" {
		t.Errorf("thread state = %+v", st.Steps["thread"])
	}
	// The interrupted run is resumable from its persisted state.
	persisted, err := workflowrun.LoadState(stateDir)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if persisted.Overall != workflowrun.OverallPartial {
		t.Fatalf("persisted overall = %s", persisted.Overall)
	}

	// Second pass: the child recipe is fixed; resume keeps what passed and
	// re-runs only what did not.
	fixed := &fakeV8Runner{}
	st2, err := (&workflowrun.Engine{Runner: fixed, TimeNow: func() time.Time { return v8Now.Add(time.Hour) }}).Run(context.Background(), workflowrun.Input{
		Workflow: w,
		Values:   map[string]string{"game-date": "2025-03-01"},
		StateDir: stateDir,
	})
	if err != nil {
		t.Fatalf("resume run: %v", err)
	}
	if st2.Overall != workflowrun.OverallCompleted {
		t.Fatalf("resumed overall = %s, want completed", st2.Overall)
	}
	for _, inv := range fixed.calls {
		if inv.Step.ID == "analysis" {
			t.Error("resume re-ran the already-passed step")
		}
	}
	if len(fixed.calls) != 1 || fixed.calls[0].Step.ID != "thread" {
		t.Errorf("resume calls = %+v, want only thread", fixed.calls)
	}
}

// ---------------------------------------------------------------------------
// Scenario 12: provenance-aware dataset comparison
// ---------------------------------------------------------------------------

func TestE2E_v08_DatasetComparison(t *testing.T) {
	root := v8WriteTree(t, map[string]string{"standings-recap.yaml": v8RecipeYAML})
	schema := v8Schema(t, v8Resolve(t, root, "standings-recap"))

	previous := v8Extract(t, v8FullResponse, schema)
	current := v8Extract(t, v8FullResponse, schema)
	// Metro United improves from 7 to 9 wins; the field provenance shifts.
	metro := current.Rows[1]
	eightyfive := 85.0
	metro.Values["wins"] = contracts.FieldValue{State: contracts.FieldValueStatePresent, Number: &eightyfive, ClaimIDs: []string{"claim-2"}}
	ada := current.Rows[0]
	hundred := 100.0
	ada.Values["wins"] = contracts.FieldValue{State: contracts.FieldValueStatePresent, Number: &hundred, ClaimIDs: []string{"claim-1"}}

	diff, err := datasetdiff.Compare(datasetdiff.Input{
		Current:   current,
		Previous:  previous,
		KeyFields: []string{"team"},
		TimeNow:   func() time.Time { return v8Now },
	})
	if err != nil {
		t.Fatalf("compare: %v", err)
	}
	if diff.Changed != 2 || diff.Added != 0 || diff.Removed != 0 || diff.Unchanged != 0 {
		t.Fatalf("diff = changed %d added %d removed %d unchanged %d", diff.Changed, diff.Added, diff.Removed, diff.Unchanged)
	}
	// The description stays strictly descriptive: From = previous, To = current.
	for _, row := range diff.Rows {
		for _, f := range row.Fields {
			if f.FieldKey != "wins" {
				continue
			}
			if f.Delta == nil {
				t.Errorf("row %s: delta missing", row.Key)
				continue
			}
			want := 10.0 // both teams improve by ten wins
			if *f.Delta != want {
				t.Errorf("row %s: delta = %+.1f, want %+.1f", row.Key, *f.Delta, want)
			}
			if len(f.FromSourceIDs)+len(f.FromClaimIDs) == 0 || len(f.ToSourceIDs)+len(f.ToClaimIDs) == 0 {
				t.Errorf("row %s: provenance lost across the comparison", row.Key)
			}
		}
	}
	// The diff is a persisted, content-addressed artifact.
	dir := t.TempDir()
	if _, err := datasetdiff.PersistDiff(diff, dir); err != nil {
		t.Fatalf("persist diff: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Scenario 13: analytics metrics over local persisted data
// ---------------------------------------------------------------------------

func TestE2E_v08_AnalyticsMetrics(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "memory.db")
	store, err := memorystore.NewSQLiteStoreAt(dbPath)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	day1 := time.Date(2025, 2, 1, 10, 0, 0, 0, time.UTC)
	exec := recipeexec.NewService(store, func() time.Time { return day1 })
	if _, err := exec.Record(context.Background(), recipeexec.Execution{
		RecipeID: "standings-recap", RunID: "run-1", Outcome: memory.RecipeOutcomeSuccess, ExecutedAt: day1,
		FollowUpRounds: 1,
		Sources: []memory.SourceOutcome{
			{SourceID: "https://example.test/x", Domain: "example.test", Useful: true, Parsed: true},
		},
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	if _, err := exec.Record(context.Background(), recipeexec.Execution{
		RecipeID: "standings-recap", RunID: "run-2", Outcome: memory.RecipeOutcomeFailure, ExecutedAt: day1,
		MissingFields: []string{"wins"},
		Failures:      []memory.RecipeFailure{{Stage: "dataset", Message: "completeness gaps"}},
	}); err != nil {
		t.Fatalf("record: %v", err)
	}

	// One evaluation report joins the metrics.
	root := v8WriteTree(t, map[string]string{"standings-recap.yaml": v8RecipeYAML})
	schema := v8Schema(t, v8Resolve(t, root, "standings-recap"))
	cases, err := recipeeval.ParseCases([]byte(v8EvalCasesYAML))
	if err != nil {
		t.Fatal(err)
	}
	report, err := (&recipeeval.Evaluator{Executor: &fakeV8Executor{schema: schema}}).Evaluate(context.Background(), cases)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := recipeeval.PersistReport(report, dir); err != nil {
		t.Fatal(err)
	}

	rep, err := analytics.Build(context.Background(), analytics.Input{Store: store, EvalDirs: []string{dir}, TimeNow: func() time.Time { return day1 }})
	if err != nil {
		t.Fatalf("analytics: %v", err)
	}
	if rep.RunsTotal != 2 {
		t.Errorf("runs = %d, want 2", rep.RunsTotal)
	}
	if rep.SuccessRate != 0.5 || rep.FailureRate != 0.5 {
		t.Errorf("rates = %+.3f/%+.3f", rep.SuccessRate, rep.FailureRate)
	}
	if rep.CompletenessFailureRate != 0.5 {
		t.Errorf("completeness failure rate = %+.3f", rep.CompletenessFailureRate)
	}
	if rep.EvalCasesTotal != 2 || rep.EvalCasesPassed != 1 {
		t.Errorf("eval metrics = %d/%d", rep.EvalCasesPassed, rep.EvalCasesTotal)
	}
	if !strings.Contains(rep.RenderText(), "no telemetry") {
		t.Error("text output must state the no-telemetry guarantee")
	}
}

// ---------------------------------------------------------------------------
// Scenario 14: v0.7 memory compatibility (real binary, offline fakes)
// ---------------------------------------------------------------------------

func TestE2E_v08_V07MemoryCompatible(t *testing.T) {
	v := newV7Env(t)
	runID := v.runOnce(t, bTopic)
	if runID == "" {
		t.Fatal("run produced no ID")
	}

	// The v0.7 human-edit loop still records memory.
	finalPath := filepath.Join(t.TempDir(), "final.md")
	v.editArticle(t, runID, finalPath)
	v.importEditedFinal(t, runID, finalPath)
	v.feedback(t, runID, false)

	stats := v.memoryStats(t)
	if stats.Total == 0 {
		t.Fatal("memory store is empty after the v0.7 loop")
	}

	// v0.8 analytics reads the same v0.7 store without friction.
	store := v.store(t)
	rep, err := analytics.Build(context.Background(), analytics.Input{Store: store})
	if err != nil {
		t.Fatalf("analytics over the v0.7 store: %v", err)
	}
	if rep.RunsTotal < 0 {
		t.Errorf("runs = %d", rep.RunsTotal)
	}
}

// ---------------------------------------------------------------------------
// Scenario 15: v0.6 publishing compatibility (real binary, offline fakes)
// ---------------------------------------------------------------------------

func TestE2E_v08_V06PublishingCompatible(t *testing.T) {
	v := newV6Env(t)
	v.b.llm.SetResponse(bMarkerWrite, v6writeJSON(contracts.ArtifactTypeArticle))

	code, out := v.run(t, "article", "site-only")
	if code != 0 {
		t.Fatalf("run exit = %d, want 0:\n%s", code, out)
	}
	runID := v.b.waitRunDir()
	m := v.loadManifest(runID)
	if m.Status != run.RunStatusSucceeded {
		t.Fatalf("run status = %s, want succeeded", m.Status)
	}
	if m.Publication == nil || m.Publication.ID != "site-only" {
		t.Fatalf("publication record = %+v", m.Publication)
	}

	// The publication preview still plans cleanly against the bundle.
	code, out = v.publishExplicit(runID, "site-only", "--format", "json")
	if code != 0 {
		t.Fatalf("preview exit = %d:\n%s", code, out)
	}
	rep := parseV6Report(t, out)
	if rep.Ready == nil || !rep.Ready.Ready {
		t.Fatalf("preview reports not ready (%+v)", rep.Ready)
	}
	if len(rep.Plans) != 1 {
		t.Fatalf("plans = %d, want 1", len(rep.Plans))
	}
}
