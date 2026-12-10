package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetdiff"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipeeval"
	"github.com/Mundo-Dolphins/local-newsroom/internal/tui"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workflowrun"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workflows"
)

// v08FixtureRoot writes one persisted artifact of every v0.8 kind into a
// temp directory and returns the root.
func v08FixtureRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(name string, v any) {
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	str := "Ada"
	num := 12.0
	ds := contracts.Dataset{
		StableID:      contracts.DeriveDatasetID(&contracts.Dataset{SchemaID: "schema-x", Rows: []contracts.DatasetRow{{RowID: "r1"}}}),
		SchemaID:      "schema-x",
		SchemaVersion: contracts.SchemaVersion,
		Title:         "Weekly workouts",
		Topic:         "workouts",
		Rows: []contracts.DatasetRow{{
			RowID: "r1",
			Values: map[string]contracts.FieldValue{
				"player": {State: contracts.FieldValueStatePresent, Text: &str, SourceIDs: []string{"src-a"}},
				"reps":   {State: contracts.FieldValueStatePresent, Number: &num},
			},
			SourceIDs: []string{"src-a"},
		}},
		GeneratedAt: time.Date(2025, 3, 1, 10, 0, 0, 0, time.UTC),
	}
	write("unit-dataset-"+ds.StableID+".json", ds)

	write("dataset-validation-"+ds.StableID+".json", contracts.DatasetValidationResult{
		StableID:  "val-1",
		DatasetID: ds.StableID,
		SchemaID:  "schema-x",
		Findings: []contracts.DatasetValidationFinding{{
			FindingID: "f1", Code: "missing-required", Severity: contracts.ValidationSeverityError,
			RowID: "r1", FieldKey: "week", Message: "required field missing",
		}},
	})

	write("recipe-eval-eval1.json", recipeeval.Report{
		Total: 4, Passed: 3, Failed: 1,
		GeneratedAt: time.Date(2025, 3, 2, 10, 0, 0, 0, time.UTC),
	})

	write("dataset-diff-diff1.json", datasetdiff.Diff{
		StableID: "dataset-diff-diff1", SchemaID: "schema-x",
		KeyFields: []string{"player"},
		Added:     1, Changed: 2, Unchanged: 5,
		Rows:        []datasetdiff.RowChange{{Key: "Ada", Kind: datasetdiff.RowChanged}},
		GeneratedAt: time.Date(2025, 3, 3, 10, 0, 0, 0, time.UTC),
	})

	write(workflowrun.StateFileName("wf-state1"), workflowrun.State{
		StableID: "wf-state1", WorkflowID: "workflow-abc", Overall: workflowrun.OverallPartial,
		UpdatedAt: time.Date(2025, 3, 4, 10, 0, 0, 0, time.UTC),
		Steps: map[string]*workflowrun.StepState{
			"gather": {Status: workflowrun.StepPassed},
			"write":  {Status: workflowrun.StepFailed, Attempt: 2, Error: "gate"},
		},
	})
	_ = workflows.SchemaVersion
	return root
}

func newFixtureStructuredApp(t *testing.T, root string) *tuiStructuredApp {
	t.Helper()
	setHermeticEnv(t)
	app, err := newTuiStructuredApp(nil, root, nil, nil)
	if err != nil {
		t.Fatalf("newTuiStructuredApp: %v", err)
	}
	return app
}

func TestV08AppDatasetsAndPage(t *testing.T) {
	root := v08FixtureRoot(t)
	app := newFixtureStructuredApp(t, root)
	ctx := context.Background()

	datasets, err := app.Datasets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(datasets) != 1 || datasets[0].Title != "Weekly workouts" || datasets[0].RowCount != 1 {
		t.Fatalf("datasets = %+v", datasets)
	}
	page, err := app.DatasetPage(ctx, datasets[0].ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 1 || page.Rows[0].RowID != "r1" || page.PageCount != 1 {
		t.Fatalf("page = %+v", page)
	}
	fields := map[string]tui.DatasetFieldView{}
	for _, f := range page.Rows[0].Values {
		fields[f.Field] = f
	}
	if fields["player"].Value != "Ada" || fields["reps"].Value != "12" {
		t.Errorf("values = %+v", fields)
	}
	if len(fields["player"].SourceIDs) != 1 || fields["player"].SourceIDs[0] != "src-a" {
		t.Errorf("provenance lost: %+v", fields["player"])
	}
}

func TestV08AppFindingsEvalsWorkflowsComparison(t *testing.T) {
	root := v08FixtureRoot(t)
	app := newFixtureStructuredApp(t, root)
	ctx := context.Background()

	datasets, _ := app.Datasets(ctx)
	findings, err := app.CompletenessFindings(ctx, datasets[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || findings[0].Code != "missing-required" || findings[0].FieldKey != "week" {
		t.Errorf("findings = %+v", findings)
	}

	evals, err := app.Evaluations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(evals) != 1 || evals[0].Total != 4 || evals[0].Passed != 3 {
		t.Errorf("evals = %+v", evals)
	}

	wfs, err := app.Workflows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(wfs) != 1 || wfs[0].Overall != workflowrun.OverallPartial || len(wfs[0].Steps) != 2 {
		t.Fatalf("workflows = %+v", wfs)
	}
	if wfs[0].Steps[1].ID != "write" || wfs[0].Steps[1].Error != "gate" {
		t.Errorf("steps = %+v", wfs[0].Steps)
	}

	comp, err := app.Comparison(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !comp.Available || comp.Added != 1 || comp.Changed != 2 || len(comp.Rows) != 1 {
		t.Errorf("comparison = %+v", comp)
	}
}

func TestV08AppEmptyRootAndMissingDir(t *testing.T) {
	dir := t.TempDir()
	app := newFixtureStructuredApp(t, dir)
	ctx := context.Background()
	datasets, err := app.Datasets(ctx)
	if err != nil || len(datasets) != 0 {
		t.Errorf("empty root = %v, %v", datasets, err)
	}
	comp, err := app.Comparison(ctx)
	if err != nil || comp.Available {
		t.Errorf("empty comparison = %v, %v", comp, err)
	}
	// A missing root is not an error for the read paths.
	gone := filepath.Join(dir, "nope")
	app2, err := newTuiStructuredApp(nil, gone, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app2.Datasets(ctx); err != nil {
		t.Errorf("missing root failed: %v", err)
	}
}

func TestV08AppRecommendationsAndRun(t *testing.T) {
	root := v08FixtureRoot(t)
	app := newFixtureStructuredApp(t, root)
	ctx := context.Background()

	// No memory store: the advisory section stays empty (graceful).
	recs, err := app.Recommendations(ctx, "workouts")
	if err != nil || len(recs) != 0 {
		t.Errorf("recs = %v, %v", recs, err)
	}

	// Run without a startRun callback fails explicitly.
	if _, err := app.RunRecommendedRecipe(ctx, "player-workouts"); err == nil {
		t.Error("run without start callback accepted")
	}

	// With a callback, the confirmed run starts with the typed topic.
	var got tui.NewRunIntent
	app.startRun = func(_ context.Context, intent tui.NewRunIntent) (string, error) {
		got = intent
		return "run-7", nil
	}
	if _, err := app.Recommendations(ctx, "weekly workouts"); err != nil {
		t.Fatal(err)
	}
	runID, err := app.RunRecommendedRecipe(ctx, "player-workouts")
	if err != nil || runID != "run-7" {
		t.Fatalf("run = %q, %v", runID, err)
	}
	if got.Recipe != "player-workouts" || got.Topic != "weekly workouts" {
		t.Errorf("intent = %+v", got)
	}
}

func TestV08AppAnalyticsNilStore(t *testing.T) {
	root := v08FixtureRoot(t)
	app := newFixtureStructuredApp(t, root)
	view, err := app.AnalyticsSummary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if view.RunsTotal != 0 {
		t.Errorf("nil-store analytics = %+v", view)
	}
}

func TestV08AppValidation(t *testing.T) {
	setHermeticEnv(t)
	if _, err := newTuiStructuredApp(nil, "  ", nil, nil); err == nil || !strings.Contains(err.Error(), "--data-root") {
		t.Errorf("empty data root accepted: %v", err)
	}
}
