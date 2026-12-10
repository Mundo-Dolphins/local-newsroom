package analytics

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipeexec"
)

var (
	day1 = time.Date(2025, 2, 1, 10, 0, 0, 0, time.UTC)
	day2 = time.Date(2025, 2, 8, 10, 0, 0, 0, time.UTC)
)

func buildStore(t *testing.T) *memorystore.FakeStore {
	t.Helper()
	return memorystore.NewFakeStore()
}

func execRecord(t *testing.T, store memorystore.Store, recipeID string, when time.Time, outcome memory.RecipeOutcome, mut func(*recipeexec.Execution)) {
	t.Helper()
	e := recipeexec.Execution{RecipeID: recipeID, RunID: recipeID + "-" + when.Format("0102"), Outcome: outcome, ExecutedAt: when}
	if mut != nil {
		mut(&e)
	}
	svc := recipeexec.NewService(store, func() time.Time { return when })
	if _, err := svc.Record(context.Background(), e); err != nil {
		t.Fatal(err)
	}
}

func feedbackRecord(t *testing.T, store memorystore.Store, recipeID string, when time.Time) {
	t.Helper()
	rec := memory.NewMemoryRecord(when)
	rec.Kind = memory.KindEditorialFeedback
	rec.Scope = memory.ScopeRecipe
	rec.Subject = memory.EntityRef{Kind: "recipe", Name: recipeID}
	rec.Confidence = memory.ConfidenceHigh
	rec.Volatility = memory.VolatileStatic
	rec.Freshness = memory.Freshness{LastVerifiedAt: when}
	rec.Expiration = memory.Expiration{InvalidationStatus: memory.InvalidationActive}
	rec.Provenance = memory.Provenance{UserCorrected: true, CorrectedBy: "editor", CorrectedAt: when}
	if err := rec.EncodeValue(memory.FeedbackRecord{TargetKind: "recipe", TargetID: recipeID, GivenBy: "editor", GivenAt: when}, when); err != nil {
		t.Fatal(err)
	}
	rec.StableID = memorystore.DeriveStableID(rec)
	if err := store.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
}

func TestBuildFullMetrics(t *testing.T) {
	store := buildStore(t)
	execRecord(t, store, "player-workouts", day1, memory.RecipeOutcomeSuccess, func(e *recipeexec.Execution) {
		e.FollowUpRounds = 2
		e.Sources = []memory.SourceOutcome{
			{SourceID: "https://a.test/x", Domain: "a.test", Useful: true, Parsed: true},
			{SourceID: "https://b.test/y", Domain: "b.test", Useful: false, Parsed: false},
		}
	})
	execRecord(t, store, "player-workouts", day2, memory.RecipeOutcomePartial, func(e *recipeexec.Execution) {
		e.FollowUpRounds = 0
		e.MissingFields = []string{"week"}
		e.Failures = []memory.RecipeFailure{{Stage: "final_check", Message: "gaps"}}
		e.Sources = []memory.SourceOutcome{{SourceID: "https://c.test/z", Useful: true, Parsed: true}}
	})
	execRecord(t, store, "postgame-analysis", day1, memory.RecipeOutcomeFailure, func(e *recipeexec.Execution) {
		e.Failures = []memory.RecipeFailure{{Stage: "final_check", Message: "fabricated", Recovered: true}}
	})
	feedbackRecord(t, store, "player-workouts", day1)
	feedbackRecord(t, store, "player-workouts", day2)
	feedbackRecord(t, store, "postgame-analysis", day1)

	// Eval reports fixture.
	evalDir := t.TempDir()
	writeEval := func(name string, total, passed int) {
		data, err := json.Marshal(map[string]int{"total": total, "passed": passed, "failed": total - passed})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(evalDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeEval("recipe-eval-aaa.json", 4, 3)
	writeEval("recipe-eval-bbb.json", 2, 1)

	rep, err := Build(context.Background(), Input{Store: store, EvalDirs: []string{evalDir, "/nonexistent"}, TimeNow: func() time.Time { return day2 }})
	if err != nil {
		t.Fatal(err)
	}
	if rep.RunsTotal != 3 {
		t.Errorf("runs = %d", rep.RunsTotal)
	}
	if rep.RunsByRecipe["player-workouts"] != 2 || rep.RunsByRecipe["postgame-analysis"] != 1 {
		t.Errorf("by recipe = %+v", rep.RunsByRecipe)
	}
	if rep.SuccessRate != round(1.0/3.0) || rep.FailureRate != round(1.0/3.0) || rep.PartialRate != round(1.0/3.0) {
		t.Errorf("rates = %v/%v/%v", rep.SuccessRate, rep.FailureRate, rep.PartialRate)
	}
	// One unrecovered final_check failure (the recovered one does not count).
	if rep.FinalCheckFailureRate != round(1.0/3.0) {
		t.Errorf("final check rate = %v", rep.FinalCheckFailureRate)
	}
	if rep.CompletenessFailureRate != round(1.0/3.0) {
		t.Errorf("completeness rate = %v", rep.CompletenessFailureRate)
	}
	if rep.AvgSourcesPerRun != 1 {
		t.Errorf("avg sources = %v", rep.AvgSourcesPerRun)
	}
	if rep.AvgFollowUpAttempts != round(2.0/3.0) {
		t.Errorf("avg follow-ups = %v", rep.AvgFollowUpAttempts)
	}
	if rep.SourcesTotal != 3 || rep.SourcesUseful != 2 || rep.SourceUsefulness != round(2.0/3.0) {
		t.Errorf("source metrics = %d/%d %v", rep.SourcesUseful, rep.SourcesTotal, rep.SourceUsefulness)
	}
	if rep.SourceParseRate != round(2.0/3.0) {
		t.Errorf("parse rate = %v", rep.SourceParseRate)
	}
	if len(rep.MostCorrected) != 2 || rep.MostCorrected[0].RecipeID != "player-workouts" || rep.MostCorrected[0].Count != 2 {
		t.Errorf("most corrected = %+v", rep.MostCorrected)
	}
	if rep.EvalReportsTotal != 2 || rep.EvalCasesTotal != 6 || rep.EvalCasesPassed != 4 || rep.EvalPassRate != round(4.0/6.0) {
		t.Errorf("eval metrics = %+v", rep)
	}
}

func TestBuildWindowFilter(t *testing.T) {
	store := buildStore(t)
	execRecord(t, store, "r", day1, memory.RecipeOutcomeSuccess, nil)
	execRecord(t, store, "r", day2, memory.RecipeOutcomeFailure, nil)
	rep, err := Build(context.Background(), Input{Store: store, From: day2, To: day2, TimeNow: func() time.Time { return day2 }})
	if err != nil {
		t.Fatal(err)
	}
	if rep.RunsTotal != 1 || rep.FailureRate != 1 {
		t.Errorf("window filter failed: %+v", rep)
	}
	if _, err := Build(context.Background(), Input{Store: store, From: day2, To: day1}); err == nil {
		t.Error("inverted window accepted")
	}
}

func TestBuildNoStoreAndEmpty(t *testing.T) {
	if _, err := Build(context.Background(), Input{}); err == nil {
		t.Error("nil store accepted")
	}
	rep, err := Build(context.Background(), Input{Store: buildStore(t)})
	if err != nil {
		t.Fatal(err)
	}
	if rep.RunsTotal != 0 || rep.EvalPassRate != 0 {
		t.Errorf("empty report not zeroed: %+v", rep)
	}
	if !strings.Contains(rep.RenderText(), "no telemetry") {
		t.Error("text render missing telemetry note")
	}
}

func TestBuildReproducible(t *testing.T) {
	store := buildStore(t)
	execRecord(t, store, "r", day1, memory.RecipeOutcomeSuccess, nil)
	in := Input{Store: store, TimeNow: func() time.Time { return day2 }}
	r1, err := Build(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := Build(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(r1)
	b, _ := json.Marshal(r2)
	if string(a) != string(b) {
		t.Error("report not reproducible")
	}
}

func TestRenderText(t *testing.T) {
	store := buildStore(t)
	execRecord(t, store, "player-workouts", day1, memory.RecipeOutcomeSuccess, nil)
	feedbackRecord(t, store, "player-workouts", day1)
	rep, err := Build(context.Background(), Input{Store: store, TimeNow: func() time.Time { return day2 }})
	if err != nil {
		t.Fatal(err)
	}
	text := rep.RenderText()
	for _, want := range []string{"player-workouts", "Outcomes:", "Most corrected recipes:", "Local data only"} {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q:\n%s", want, text)
		}
	}
}
