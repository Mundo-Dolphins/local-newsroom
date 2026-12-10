package main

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

// analyticsFixtureDB seeds a SQLite memory store with execution records and
// recipe-targeted feedback, and writes one evaluation report into evalDir.
func analyticsFixtureDB(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "memory.db")
	store, err := memorystore.NewSQLiteStoreAt(dbPath)
	if err != nil {
		t.Fatalf("seed store: %v", err)
	}
	day1 := time.Date(2025, 2, 1, 10, 0, 0, 0, time.UTC)
	day2 := time.Date(2025, 2, 8, 10, 0, 0, 0, time.UTC)

	exec := recipeexec.NewService(store, func() time.Time { return day2 })
	if _, err := exec.Record(context.Background(), recipeexec.Execution{
		RecipeID: "player-workouts", RunID: "run-1", Outcome: memory.RecipeOutcomeSuccess, ExecutedAt: day1,
		FollowUpRounds: 1,
		Sources: []memory.SourceOutcome{
			{SourceID: "https://a.test/x", Domain: "a.test", Useful: true, Parsed: true},
		},
	}); err != nil {
		t.Fatalf("record exec: %v", err)
	}
	if _, err := exec.Record(context.Background(), recipeexec.Execution{
		RecipeID: "player-workouts", RunID: "run-2", Outcome: memory.RecipeOutcomeFailure, ExecutedAt: day2,
		MissingFields: []string{"week"},
		Failures:      []memory.RecipeFailure{{Stage: "final_check", Message: "gaps"}},
	}); err != nil {
		t.Fatalf("record exec: %v", err)
	}

	rec := memory.NewMemoryRecord(day2)
	rec.Kind = memory.KindEditorialFeedback
	rec.Scope = memory.ScopeRecipe
	rec.Subject = memory.EntityRef{Kind: "recipe", Name: "player-workouts"}
	rec.Confidence = memory.ConfidenceHigh
	rec.Volatility = memory.VolatileStatic
	rec.Freshness = memory.Freshness{LastVerifiedAt: day2}
	rec.Expiration = memory.Expiration{InvalidationStatus: memory.InvalidationActive}
	rec.Provenance = memory.Provenance{UserCorrected: true, CorrectedBy: "editor", CorrectedAt: day2}
	if err := rec.EncodeValue(memory.FeedbackRecord{TargetKind: "recipe", TargetID: "player-workouts", GivenBy: "editor", GivenAt: day2}, day2); err != nil {
		t.Fatalf("encode feedback: %v", err)
	}
	rec.StableID = memorystore.DeriveStableID(rec)
	if err := store.Create(context.Background(), rec); err != nil {
		t.Fatalf("write feedback: %v", err)
	}

	evalDir := filepath.Join(dir, "evals")
	if err := os.MkdirAll(evalDir, 0o750); err != nil {
		t.Fatalf("mkdir evals: %v", err)
	}
	data, err := json.Marshal(map[string]int{"total": 4, "passed": 3, "failed": 1})
	if err != nil {
		t.Fatalf("marshal eval: %v", err)
	}
	if err := os.WriteFile(filepath.Join(evalDir, "recipe-eval-fixture.json"), data, 0o600); err != nil {
		t.Fatalf("write eval: %v", err)
	}
	return dbPath, evalDir
}

func TestAnalyticsTextOutput(t *testing.T) {
	setHermeticEnv(t)
	dbPath, evalDir := analyticsFixtureDB(t)
	out := captureStdout(t, func() {
		if err := runCommand(t, "analytics", "--db-path", dbPath, "--eval-dir", evalDir); err != nil {
			t.Fatalf("analytics: %v", err)
		}
	})
	for _, want := range []string{"Runs: 2", "player-workouts", "Final-check failure rate", "3/4 cases passed", "no telemetry"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestAnalyticsJSONOutput(t *testing.T) {
	setHermeticEnv(t)
	dbPath, evalDir := analyticsFixtureDB(t)
	out := captureStdout(t, func() {
		if err := runCommand(t, "analytics", "--db-path", dbPath, "--eval-dir", evalDir, "--format", "json"); err != nil {
			t.Fatalf("analytics json: %v", err)
		}
	})
	var rep map[string]any
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, out)
	}
	if rep["runs_total"] != float64(2) {
		t.Errorf("runs_total = %v", rep["runs_total"])
	}
	if rep["eval_cases_passed"] != float64(3) || rep["eval_cases_total"] != float64(4) {
		t.Errorf("eval metrics = %v", rep)
	}
}

func TestAnalyticsDateWindow(t *testing.T) {
	setHermeticEnv(t)
	dbPath, _ := analyticsFixtureDB(t)
	out := captureStdout(t, func() {
		if err := runCommand(t, "analytics", "--db-path", dbPath, "--from", "2025-02-08", "--to", "2025-02-08", "--format", "json"); err != nil {
			t.Fatalf("analytics window: %v", err)
		}
	})
	var rep map[string]any
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if rep["runs_total"] != float64(1) || rep["failure_rate"] != float64(1) {
		t.Errorf("window filter failed: %v", rep)
	}
}

func TestAnalyticsValidation(t *testing.T) {
	setHermeticEnv(t)
	dbPath, _ := analyticsFixtureDB(t)
	if err := runCommand(t, "analytics", "--db-path", dbPath, "--format", "yaml"); err == nil {
		t.Error("bad format accepted")
	}
	if err := runCommand(t, "analytics", "--db-path", dbPath, "--from", "not-a-date"); err == nil {
		t.Error("bad date accepted")
	}
	if err := runCommand(t, "analytics", "--db-path", dbPath, "--from", "2025-03-01", "--to", "2025-02-01"); err == nil {
		t.Error("inverted window accepted")
	}
}
