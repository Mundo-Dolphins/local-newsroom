package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipeeval"
)

// evalFixtureTree writes a recipe plus evaluation cases under root and
// returns the absolute root.
func evalFixtureTree(t *testing.T, root string) string {
	t.Helper()
	writeFile := func(rel, content string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	writeFile("common/recipes/player-workouts.yaml", `schema: "0.6.0"
id: player-workouts
title: Player Workouts
version: "1.0.0"
inputs:
  - name: week
    type: int
    required: true
    min: 1
    max: 17
datasets:
  - id: workouts
    title: Workout log
    fields:
      - key: player
        type: string
        required: true
      - key: reps
        type: number
blueprint:
  units:
    - role: intro
      title: "Week {week}"
    - role: player-card
      title: "{entity.player}"
`)
	writeFile("common/evals/cases.yaml", `- schema: "1"
  id: baseline-pass
  recipe_id: player-workouts
  inputs:
    week: "3"
  sources:
    - id: src-1
      title: Practice report
  claims:
    - id: claim-1
      statement: Ada logged 30 bench reps.
      source_ids: [src-1]
  expect:
    datasets:
      - id: workouts
        min_rows: 1
        required_fields: [player, reps]
    units:
      roles:
        - role: player-card
          min: 1
`)
	writeFile("authors/javi/evals/author-cases.yaml", `- schema: "1"
  id: author-case
  recipe_id: player-workouts
  inputs:
    week: "4"
`)
	abs, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func TestRecipesTestAllCasesPass(t *testing.T) {
	setHermeticEnv(t)
	root := t.TempDir()
	root = evalFixtureTree(t, root)
	if err := runCommand(t, "recipes", "test", "--profile-root", root); err != nil {
		t.Fatalf("recipes test: %v", err)
	}
}

func TestRecipesTestSingleRecipeFilter(t *testing.T) {
	setHermeticEnv(t)
	root := t.TempDir()
	root = evalFixtureTree(t, root)
	if err := runCommand(t, "recipes", "test", "player-workouts", "--profile-root", root); err != nil {
		t.Fatalf("recipes test: %v", err)
	}
	if err := runCommand(t, "recipes", "test", "unknown-recipe", "--profile-root", root); err != nil {
		t.Errorf("unknown recipe filter must pass with zero cases: %v", err)
	}
}

func TestRecipesTestNoCases(t *testing.T) {
	setHermeticEnv(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "common", "recipes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runCommand(t, "recipes", "test", "--profile-root", root); err != nil {
		t.Fatalf("recipes test without cases: %v", err)
	}
}

func TestRecipesTestJSONFormat(t *testing.T) {
	setHermeticEnv(t)
	root := t.TempDir()
	root = evalFixtureTree(t, root)
	out := captureStdout(t, func() {
		_ = runCommand(t, "recipes", "test", "--profile-root", root, "--author", "javi", "--format", "json")
	})
	var report recipeeval.Report
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("json output not a report: %v\n%s", err, out)
	}
	if report.Total != 2 || report.Passed != 2 {
		t.Errorf("report drifted: %+v", report)
	}
	if err := runCommand(t, "recipes", "test", "--profile-root", root, "--format", "yaml"); err == nil {
		t.Error("invalid format accepted")
	}
}

func TestRecipesTestConsistencyFailuresExitNonZero(t *testing.T) {
	setHermeticEnv(t)
	root := t.TempDir()
	root = evalFixtureTree(t, root)
	// Append a case whose fixtures contradict the recipe.
	p := filepath.Join(root, "common", "evals", "bad.yaml")
	doc := `- schema: "1"
  id: bad-case
  recipe_id: player-workouts
  inputs:
    week: "3"
    ghost: "x"
  expect:
    datasets:
      - id: ghostset
        required_fields: [ghostfield]
      - id: workouts
        required_fields: [ghostfield]
    units:
      roles:
        - role: ghost-role
          min: 1
`
	if err := os.WriteFile(p, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		_ = runCommand(t, "recipes", "test", "--profile-root", root, "--author", "javi", "--format", "json")
	})
	var report recipeeval.Report
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	if report.Failed != 1 || report.Passed != 2 {
		t.Fatalf("tally drifted: %+v", report)
	}
	codes := map[string]bool{}
	for _, f := range report.Cases {
		for _, f := range f.Findings {
			codes[f.Code] = true
		}
	}
	for _, want := range []string{"case-input-unknown", "case-dataset-unknown", "case-field-unknown", "case-role-unknown"} {
		if !codes[want] {
			t.Errorf("missing finding code %q in %v", want, codes)
		}
	}

	// Text mode must exit non-zero on failure.
	err := runCommand(t, "recipes", "test", "--profile-root", root, "--author", "javi")
	if err == nil || !strings.Contains(err.Error(), "failed") {
		t.Errorf("text mode did not fail: %v", err)
	}
}

func TestRecipesTestReplayAndBaseline(t *testing.T) {
	setHermeticEnv(t)
	root := t.TempDir()
	root = evalFixtureTree(t, root)
	replay := t.TempDir()

	// Recorded result for baseline-pass: a complete, provenance-clean run.
	ds := &contracts.Dataset{SchemaID: "workouts", SchemaVersion: contracts.SchemaVersion}
	ds.Rows = append(ds.Rows, contracts.DatasetRow{RowID: "row-001", SourceIDs: []string{"src-1"}, ClaimIDs: []string{"claim-1"}})
	ds.StableID = contracts.DeriveDatasetID(ds)
	res := recipeeval.ExecuteResult{
		Datasets: []*contracts.Dataset{ds},
		Plan: &contracts.ContentPlan{RecipeID: "player-workouts", Units: []contracts.PlanUnit{
			{ID: "unit-1", Role: "player-card", Entity: &contracts.PlanEntity{Kind: "entity", Name: "Ada"}, ClaimIDs: []string{"claim-1"}, Required: true},
		}},
		Rendered: "Ada logged 30 bench reps.",
	}
	data, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(replay, "baseline-pass.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	// No recording for author-case -> fails (no recorded result).
	if err := runCommand(t, "recipes", "test", "--profile-root", root, "--author", "javi", "--replay", replay); err == nil {
		t.Error("missing recording did not fail")
	}

	// Baseline regression detection: build a baseline where author-case
	// passed, then the current run fails it -> regression reported.
	baseline := filepath.Join(t.TempDir(), "baseline.json")
	prev := recipeeval.Report{Cases: []recipeeval.CaseResult{
		{CaseID: "author-case", RecipeID: "player-workouts", Passed: true},
		{CaseID: "baseline-pass", RecipeID: "player-workouts", Passed: true},
	}}
	bdata, err := json.MarshalIndent(prev, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(baseline, bdata, 0o644); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		_ = runCommand(t, "recipes", "test", "--profile-root", root, "--author", "javi", "--replay", replay, "--baseline", baseline)
	})
	if !strings.Contains(out, "regressions vs baseline: author-case") {
		t.Errorf("regression not reported:\n%s", out)
	}

	// Output-dir persistence.
	outDir := t.TempDir()
	if err := runCommand(t, "recipes", "test", "player-workouts", "--profile-root", root, "--author", "javi", "--output-dir", outDir, "--baseline", "/nonexistent.json"); err != nil {
		t.Fatalf("persist run failed: %v", err)
	}
	entries, err := os.ReadDir(outDir)
	if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "recipe-eval-") {
		t.Errorf("report not persisted: %v %v", entries, err)
	}
}
