package workflowrun

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/workflows"
)

var testNow = time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)

// fakeRunner records invocations and returns scripted results.
type fakeRunner struct {
	results map[string]*ChildResult
	fail    map[string]error
	// failTimes limits failures to the first N attempts per step.
	failTimes map[string]int
	calls     []Invocation
}

func (f *fakeRunner) Run(_ context.Context, inv Invocation) (*ChildResult, error) {
	f.calls = append(f.calls, inv)
	if n, ok := f.failTimes[inv.Step.ID]; ok && n > inv.Attempt-1 {
		return nil, f.fail[inv.Step.ID]
	}
	if err, ok := f.fail[inv.Step.ID]; ok && err != nil {
		return nil, err
	}
	if res, ok := f.results[inv.Step.ID]; ok {
		return res, nil
	}
	return &ChildResult{StepID: inv.Step.ID}, nil
}

func postgame() *workflows.Workflow {
	return &workflows.Workflow{
		Schema: workflows.SchemaVersion,
		ID:     "postgame", Title: "Postgame", Version: "1.0.0",
		Inputs: []workflows.Input{{Name: "game-date", Type: "date", Required: true}},
		Steps: []workflows.Step{
			{ID: "analysis", RecipeID: "postgame-analysis", RecipeVersion: "2.1.0", Required: true,
				Inputs: []workflows.StepInput{{Name: "date", From: "game-date"}}},
			{ID: "thread", RecipeID: "snap-count", RecipeVersion: "1.4.2",
				DependsOn: []string{"analysis"}},
		},
		Outputs: []workflows.Output{{Name: "analysis", StepID: "analysis"}},
	}
}

func TestRunExecutesDAGInOrderWithInputPassthrough(t *testing.T) {
	dir := t.TempDir()
	fr := &fakeRunner{results: map[string]*ChildResult{
		"analysis": {StepID: "analysis", Outputs: map[string]json.RawMessage{"analysis": json.RawMessage(`"game recap"`)}},
		"thread":   {StepID: "thread"},
	}}
	eng := &Engine{Runner: fr, TimeNow: func() time.Time { return testNow }}
	st, err := eng.Run(context.Background(), Input{
		Workflow: postgame(),
		Values:   map[string]string{"game-date": "2025-03-01"},
		StateDir: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if st.Overall != OverallCompleted {
		t.Fatalf("overall = %s", st.Overall)
	}
	if len(fr.calls) != 2 || fr.calls[0].Step.ID != "analysis" || fr.calls[1].Step.ID != "thread" {
		t.Fatalf("execution order wrong: %+v", fr.calls)
	}
	if fr.calls[0].Inputs["date"] != "2025-03-01" {
		t.Errorf("input passthrough failed: %+v", fr.calls[0].Inputs)
	}
}

func TestRunSharesRawSourcesOnly(t *testing.T) {
	w := postgame()
	w.SharedResearch.Mode = workflows.ResearchShared
	dir := t.TempDir()
	fr := &fakeRunner{results: map[string]*ChildResult{
		"analysis": {StepID: "analysis", Sources: []SharedSource{{URL: "https://a.test/game", Body: "game report"}}},
		"thread":   {StepID: "thread"},
	}}
	eng := &Engine{Runner: fr, TimeNow: func() time.Time { return testNow }}
	if _, err := eng.Run(context.Background(), Input{Workflow: w, StateDir: dir}); err != nil {
		t.Fatal(err)
	}
	shared := fr.calls[1].SharedSources
	if len(shared) != 1 || shared[0].URL != "https://a.test/game" {
		t.Fatalf("shared sources not passed: %+v", shared)
	}
	// Isolation: the shared document is raw content only — no datasets or
	// facts ride along.
	if len(fr.calls[1].Inputs) > 0 {
		t.Errorf("facts leaked between steps: %+v", fr.calls[1].Inputs)
	}
}

func TestRunIsolatedByDefault(t *testing.T) {
	dir := t.TempDir()
	fr := &fakeRunner{results: map[string]*ChildResult{
		"analysis": {StepID: "analysis", Sources: []SharedSource{{URL: "https://a.test/game"}}},
	}}
	eng := &Engine{Runner: fr, TimeNow: func() time.Time { return testNow }}
	if _, err := eng.Run(context.Background(), Input{Workflow: postgame(), StateDir: dir}); err != nil {
		t.Fatal(err)
	}
	if len(fr.calls[1].SharedSources) != 0 {
		t.Errorf("isolated workflow shared sources: %+v", fr.calls[1].SharedSources)
	}
}

func TestRunRetriesThenFailsRequiredHalts(t *testing.T) {
	w := postgame()
	dir := t.TempDir()
	fr := &fakeRunner{
		results:   map[string]*ChildResult{},
		fail:      map[string]error{"analysis": errors.New("llm down")},
		failTimes: map[string]int{"analysis": 2},
	}
	eng := &Engine{Runner: fr, TimeNow: func() time.Time { return testNow }, MaxRetries: 1}
	st, err := eng.Run(context.Background(), Input{Workflow: w, StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if st.Overall != OverallFailed {
		t.Errorf("overall = %s", st.Overall)
	}
	if st.Steps["analysis"].Status != StepFailed || st.Steps["analysis"].Attempt != 2 {
		t.Errorf("analysis state = %+v", st.Steps["analysis"])
	}
	if st.Steps["thread"].Status != StepSkipped {
		t.Errorf("dependent not skipped: %+v", st.Steps["thread"])
	}
	// Two attempts were made for the failing step.
	attempts := 0
	for _, c := range fr.calls {
		if c.Step.ID == "analysis" {
			attempts++
		}
	}
	if attempts != 2 {
		t.Errorf("analysis attempts = %d, want 2", attempts)
	}
}

func TestRunOptionalFailureContinues(t *testing.T) {
	w := postgame()
	w.Steps[1].Required = false
	dir := t.TempDir()
	fr := &fakeRunner{
		results: map[string]*ChildResult{"analysis": {StepID: "analysis"}},
		fail:    map[string]error{"thread": errors.New("no snaps")},
	}
	eng := &Engine{Runner: fr, TimeNow: func() time.Time { return testNow }}
	st, err := eng.Run(context.Background(), Input{Workflow: w, StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if st.Overall != OverallPartial {
		t.Errorf("overall = %s", st.Overall)
	}
	if st.Steps["thread"].Status != StepFailed || st.Steps["analysis"].Status != StepPassed {
		t.Errorf("states = %s / %s", st.Steps["analysis"].Status, st.Steps["thread"].Status)
	}
}

func TestRunResumeSkipsPassedSteps(t *testing.T) {
	dir := t.TempDir()
	w := postgame()
	w.Steps[1].Required = false
	fr := &fakeRunner{
		results: map[string]*ChildResult{"analysis": {StepID: "analysis"}},
		fail:    map[string]error{"thread": errors.New("flaky")},
	}
	eng := &Engine{Runner: fr, TimeNow: func() time.Time { return testNow }}
	st1, err := eng.Run(context.Background(), Input{Workflow: w, StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if st1.Steps["thread"].Status != StepFailed {
		t.Fatalf("thread = %s", st1.Steps["thread"].Status)
	}
	firstPasses := 0
	for _, c := range fr.calls {
		if c.Step.ID == "analysis" {
			firstPasses++
		}
	}
	// Resume: thread succeeds this time; analysis must NOT re-run.
	delete(fr.fail, "thread")
	fr.calls = nil
	st2, err := eng.Run(context.Background(), Input{Workflow: w, StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if st2.Overall != OverallCompleted {
		t.Errorf("resume overall = %s", st2.Overall)
	}
	if len(fr.calls) != 1 || fr.calls[0].Step.ID != "thread" {
		t.Errorf("resume re-ran passed steps: %+v", fr.calls)
	}
	_ = firstPasses
}

func TestRunPersistedStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	fr := &fakeRunner{results: map[string]*ChildResult{"analysis": {StepID: "analysis"}}}
	eng := &Engine{Runner: fr, TimeNow: func() time.Time { return testNow }}
	st, err := eng.Run(context.Background(), Input{Workflow: postgame(), StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, StateFileName(st.StableID))
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("state not persisted: %v", err)
	}
	// Isolated per-step artifacts exist for the passed step.
	resPath := filepath.Join(dir, "steps", "analysis", "result.json")
	data, err := os.ReadFile(resPath)
	if err != nil {
		t.Fatalf("child artifact missing: %v", err)
	}
	if !strings.Contains(string(data), "\"analysis\"") {
		t.Errorf("artifact content wrong: %s", data)
	}
	loaded, err := LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.StableID != st.StableID || loaded.Overall != OverallCompleted {
		t.Errorf("round trip mismatch: %+v", loaded)
	}
}

func TestRunResumeWrongWorkflowRejected(t *testing.T) {
	dir := t.TempDir()
	fr := &fakeRunner{results: map[string]*ChildResult{}}
	eng := &Engine{Runner: fr, TimeNow: func() time.Time { return testNow }}
	if _, err := eng.Run(context.Background(), Input{Workflow: postgame(), StateDir: dir}); err != nil {
		t.Fatal(err)
	}
	other := postgame()
	other.Title = "Different"
	if _, err := eng.Run(context.Background(), Input{Workflow: other, StateDir: dir}); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Errorf("mismatched resume accepted: %v", err)
	}
}

func TestRunFromStepMapping(t *testing.T) {
	w := postgame()
	w.Outputs = append(w.Outputs, workflows.Output{Name: "thread-post", StepID: "thread"})
	w.Steps[1].Inputs = []workflows.StepInput{{Name: "recap", FromStep: &workflows.StepOutputRef{StepID: "analysis", Output: "analysis"}}}
	dir := t.TempDir()
	fr := &fakeRunner{results: map[string]*ChildResult{
		"analysis": {StepID: "analysis", Outputs: map[string]json.RawMessage{"analysis": json.RawMessage(`"game recap"`)}},
	}}
	eng := &Engine{Runner: fr, TimeNow: func() time.Time { return testNow }}
	if _, err := eng.Run(context.Background(), Input{Workflow: w, StateDir: dir}); err != nil {
		t.Fatal(err)
	}
	if got := fr.calls[1].Inputs["recap"]; got != `"game recap"` {
		t.Errorf("from_step mapping = %q", got)
	}
}

func TestRunValidationAndGuards(t *testing.T) {
	dir := t.TempDir()
	eng := &Engine{Runner: &fakeRunner{}, TimeNow: func() time.Time { return testNow }}
	if _, err := (&Engine{}).Run(context.Background(), Input{Workflow: postgame(), StateDir: dir}); err == nil {
		t.Error("runner-less engine accepted")
	}
	if _, err := eng.Run(context.Background(), Input{StateDir: dir}); err == nil {
		t.Error("nil workflow accepted")
	}
	if _, err := eng.Run(context.Background(), Input{Workflow: postgame()}); err == nil {
		t.Error("empty state dir accepted")
	}
	bad := postgame()
	bad.Steps[0].RecipeVersion = ""
	if _, err := eng.Run(context.Background(), Input{Workflow: bad, StateDir: dir}); err == nil || !strings.Contains(err.Error(), "invalid workflow") {
		t.Errorf("invalid workflow accepted: %v", err)
	}
}

func TestLoadStateCorruptAndMissing(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadState(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing dir = %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow-state-workflow-0000000000000000.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadState(dir); err == nil {
		t.Error("corrupt state accepted")
	}
	if err := PersistState(nil, dir); err == nil {
		t.Error("nil state persisted")
	}
}
