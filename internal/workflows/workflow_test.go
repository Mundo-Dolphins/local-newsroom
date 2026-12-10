package workflows

import (
	"strings"
	"testing"
)

func validWorkflow() *Workflow {
	return &Workflow{
		Schema:  SchemaVersion,
		ID:      "postgame",
		Title:   "Postgame editorial workflow",
		Version: "1.0.0",
		Inputs: []Input{
			{Name: "game-date", Type: "date", Required: true},
			{Name: "team", Type: "string"},
		},
		Steps: []Step{
			{ID: "game-analysis", RecipeID: "postgame-analysis", RecipeVersion: "2.1.0", Required: true,
				Inputs: []StepInput{{Name: "date", From: "game-date"}}},
			{ID: "snap-thread", RecipeID: "snap-count", RecipeVersion: "1.4.2",
				Inputs:    []StepInput{{Name: "team", From: "team"}},
				DependsOn: []string{"game-analysis"}},
			{ID: "press-summary", RecipeID: "press-conference", RecipeVersion: "1.0.0", DependsOn: []string{"game-analysis"}},
			{ID: "injuries", RecipeID: "injury-report", RecipeVersion: "3.0.1"},
		},
		Outputs: []Output{
			{Name: "game-analysis", StepID: "game-analysis"},
			{Name: "snap-thread", StepID: "snap-thread"},
		},
	}
}

func TestValidWorkflowPasses(t *testing.T) {
	if err := validWorkflow().Validate(); err != nil {
		t.Fatalf("valid workflow rejected: %v", err)
	}
}

func TestParseWorkflowYAML(t *testing.T) {
	doc := `schema: "1"
id: postgame
title: Postgame editorial workflow
version: 1.0.0
inputs:
  - name: game-date
    type: date
    required: true
steps:
  - id: game-analysis
    recipe_id: postgame-analysis
    recipe_version: 2.1.0
    required: true
  - id: recap
    recipe_id: quick-recap
    recipe_version: 0.9.0
    depends_on: [game-analysis]
shared_research:
  mode: shared
outputs:
  - name: analysis
    step_id: game-analysis
combine:
  name: postgame-bundle
failure_policy:
  on_required_failure: halt
  on_optional_failure: continue
`
	w, err := ParseWorkflow([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	if w.SharedResearch.Mode != ResearchShared {
		t.Errorf("shared research mode = %q", w.SharedResearch.Mode)
	}
	if w.Combine == nil || w.Combine.Name != "postgame-bundle" {
		t.Errorf("combine policy not parsed: %+v", w.Combine)
	}
}

func TestParseWorkflowInvalidYAML(t *testing.T) {
	if _, err := ParseWorkflow([]byte(":\t- [")); err == nil {
		t.Error("invalid YAML accepted")
	}
}

func TestCycleRejected(t *testing.T) {
	w := validWorkflow()
	w.Steps = []Step{
		{ID: "a", RecipeID: "r-a", RecipeVersion: "1.0.0", DependsOn: []string{"b"}},
		{ID: "b", RecipeID: "r-b", RecipeVersion: "1.0.0", DependsOn: []string{"a"}},
	}
	w.Outputs = nil
	err := w.Validate()
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Errorf("cycle not rejected: %v", err)
	}
}

func TestSelfDependencyRejected(t *testing.T) {
	w := validWorkflow()
	w.Steps[0].DependsOn = []string{"game-analysis"}
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "itself") {
		t.Errorf("self dependency not rejected: %v", err)
	}
}

func TestUnknownDependencyRejected(t *testing.T) {
	w := validWorkflow()
	w.Steps[1].DependsOn = []string{"ghost-step"}
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "unknown step") {
		t.Errorf("unknown dependency not rejected: %v", err)
	}
}

func TestVersionPinningRequired(t *testing.T) {
	w := validWorkflow()
	w.Steps[0].RecipeVersion = ""
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "recipe_version") {
		t.Errorf("missing version pin accepted: %v", err)
	}
}

func TestInputMappingValidation(t *testing.T) {
	// Unknown workflow input.
	w := validWorkflow()
	w.Steps[0].Inputs = []StepInput{{Name: "date", From: "ghost"}}
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "unknown input") {
		t.Errorf("unknown from input accepted: %v", err)
	}
	// Both from and from_step set.
	w = validWorkflow()
	w.Steps[0].Inputs = []StepInput{{Name: "date", From: "game-date", FromStep: &StepOutputRef{StepID: "injuries", Output: "x"}}}
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Errorf("ambiguous mapping accepted: %v", err)
	}
	// Neither set.
	w = validWorkflow()
	w.Steps[0].Inputs = []StepInput{{Name: "date"}}
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Errorf("empty mapping accepted: %v", err)
	}
}

func TestFromStepValidation(t *testing.T) {
	// from_step to a step that is not a dependency.
	w := validWorkflow()
	w.Outputs = append(w.Outputs, Output{Name: "injury-report", StepID: "injuries"})
	w.Steps[1].Inputs = []StepInput{{Name: "data", FromStep: &StepOutputRef{StepID: "injuries", Output: "injury-report"}}}
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "depends_on") {
		t.Errorf("from_step without dependency accepted: %v", err)
	}
	// from_step to an undeclared output (dependency wired).
	w = validWorkflow()
	w.Steps[1].DependsOn = append(w.Steps[1].DependsOn, "injuries")
	w.Steps[1].Inputs = []StepInput{{Name: "data", FromStep: &StepOutputRef{StepID: "injuries", Output: "missing-output"}}}
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "undeclared output") {
		t.Errorf("from_step to undeclared output accepted: %v", err)
	}
	// Valid from_step wiring.
	w = validWorkflow()
	w.Steps[1].DependsOn = append(w.Steps[1].DependsOn, "injuries")
	w.Outputs = append(w.Outputs, Output{Name: "injury-report", StepID: "injuries"})
	w.Steps[1].Inputs = []StepInput{{Name: "data", FromStep: &StepOutputRef{StepID: "injuries", Output: "injury-report"}}}
	if err := w.Validate(); err != nil {
		t.Errorf("valid from_step rejected: %v", err)
	}
}

func TestOutputsReferenceKnownSteps(t *testing.T) {
	w := validWorkflow()
	w.Outputs[0].StepID = "ghost"
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "unknown step") {
		t.Errorf("output referencing unknown step accepted: %v", err)
	}
}

func TestStructuralValidation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Workflow)
		want   string
	}{
		{"nil", func(*Workflow) {}, "nil workflow"},
		{"schema", func(w *Workflow) { w.Schema = "0.9" }, "schema"},
		{"id", func(w *Workflow) { w.ID = "Post Game!" }, "kebab-case"},
		{"title", func(w *Workflow) { w.Title = " " }, "title"},
		{"version", func(w *Workflow) { w.Version = "" }, "version"},
		{"no steps", func(w *Workflow) { w.Steps = nil }, "at least one step"},
		{"duplicate step", func(w *Workflow) { w.Steps = append(w.Steps, w.Steps[0]) }, "duplicate step"},
		{"step recipe id", func(w *Workflow) { w.Steps[0].RecipeID = "Bad_ID" }, "recipe_id"},
		{"duplicate input", func(w *Workflow) { w.Inputs = append(w.Inputs, w.Inputs[0]) }, "duplicate input"},
		{"input type", func(w *Workflow) { w.Inputs[0].Type = "enum" }, "type"},
		{"duplicate output", func(w *Workflow) { w.Outputs = append(w.Outputs, w.Outputs[0]) }, "duplicate output"},
		{"combine name", func(w *Workflow) { w.Combine = &Combine{Name: "Bad Name"} }, "combine"},
		{"shared research mode", func(w *Workflow) { w.SharedResearch.Mode = "everything" }, "shared_research"},
		{"failure policy", func(w *Workflow) { w.FailurePolicy.OnRequiredFailure = "pray" }, "failure_policy"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var w *Workflow
			if tc.name == "nil" {
				w = nil
			} else {
				w = validWorkflow()
				tc.mutate(w)
			}
			err := w.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestBounds(t *testing.T) {
	w := validWorkflow()
	w.Inputs = make([]Input, MaxInputs+1)
	for i := range w.Inputs {
		w.Inputs[i] = Input{Name: "in-" + string(rune('a'+i%26)) + strings.Repeat("x", i), Type: "string"}
	}
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "inputs") {
		t.Errorf("input bound not enforced: %v", err)
	}
	w = validWorkflow()
	w.Steps = make([]Step, MaxSteps+1)
	for i := range w.Steps {
		w.Steps[i] = Step{ID: "step-x", RecipeID: "r", RecipeVersion: "1.0.0"}
	}
	if err := w.Validate(); err == nil {
		t.Error("step bound not enforced")
	}
}

func TestDeriveWorkflowID(t *testing.T) {
	w := validWorkflow()
	id := DeriveWorkflowID(w)
	if !strings.HasPrefix(id, "workflow-") || len(id) != len("workflow-")+16 {
		t.Fatalf("bad id %q", id)
	}
	// Deterministic and content-addressed.
	again := DeriveWorkflowID(validWorkflow())
	if id != again {
		t.Errorf("derivation not deterministic: %q vs %q", id, again)
	}
	// Stable across re-derivation of the same value (ID excluded from hash).
	w.StableID = id
	if got := DeriveWorkflowID(w); got != id {
		t.Errorf("derivation not stable with StableID set: %q vs %q", got, id)
	}
	// Different content yields a different ID.
	other := validWorkflow()
	other.Title = "Different"
	if DeriveWorkflowID(other) == id {
		t.Error("different content produced the same ID")
	}
	if DeriveWorkflowID(nil) != "" {
		t.Error("nil workflow produced an ID")
	}
}
