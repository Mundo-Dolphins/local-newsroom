// Package workflows defines the composable editorial workflow contract
// (issue #165): a higher-level document that composes multiple
// independent recipes around one event or topic — e.g. a postgame
// workflow producing game analysis, a snap-count thread, a press-
// conference summary and an injury/availability follow-up.
//
// This package is CONTRACT ONLY: it parses, validates and content-addresses
// workflow documents. It does not orchestrate anything (orchestration is
// issue #166).
//
// Safety rules baked into the contract:
//
//   - Child recipes keep their own completeness and factual rules. A
//     workflow step references a recipe by ID and a PINNED version; the
//     workflow can neither relax nor strengthen what that recipe enforces.
//   - Outputs are never combined into one artifact unless the workflow
//     explicitly configures it via Combine.
package workflows

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// SchemaVersion is the workflow document schema version.
const SchemaVersion = "1"

// Document bounds.
const (
	// MaxInputs bounds the declared workflow inputs.
	MaxInputs = 16

	// MaxSteps bounds the child recipe invocations (DAG nodes).
	MaxSteps = 16

	// MaxOutputs bounds the declared outputs.
	MaxOutputs = 16

	// MaxMappings bounds the input mappings of one step.
	MaxMappings = 16
)

// Shared-research policies.
const (
	// ResearchIsolated: every step runs its own research; no context is
	// shared between steps (the default).
	ResearchIsolated = "isolated"

	// ResearchShared: research context gathered for one step may be reused
	// by its dependents (advisory context, never evidence).
	ResearchShared = "shared"
)

// Failure policies for child runs.
const (
	// FailureHalt stops the workflow when the step fails.
	FailureHalt = "halt"

	// FailureContinue records the failure and keeps going.
	FailureContinue = "continue"
)

// Input types a workflow input may declare.
var AllInputTypes = []string{"string", "int", "number", "bool", "date"}

var (
	idRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	versionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// Input is one declared workflow input.
type Input struct {
	// Name is the kebab-case input name.
	Name string `yaml:"name" json:"name"`

	// Type is one of AllInputTypes.
	Type string `yaml:"type" json:"type"`

	// Required marks inputs the run must provide.
	Required bool `yaml:"required,omitempty" json:"required,omitempty"`

	// Default is the fallback value when not provided.
	Default string `yaml:"default,omitempty" json:"default,omitempty"`

	// Description is operator-facing documentation.
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// StepInput maps one child-recipe input to a workflow value.
type StepInput struct {
	// Name is the child recipe's input name.
	Name string `yaml:"name" json:"name"`

	// From references a workflow input name. Mutually exclusive with FromStep.
	From string `yaml:"from,omitempty" json:"from,omitempty"`

	// FromStep references a declared output of a dependency step. The step
	// must appear in the step's DependsOn list. Mutually exclusive with From.
	FromStep *StepOutputRef `yaml:"from_step,omitempty" json:"from_step,omitempty"`
}

// StepOutputRef points at a named output of another step.
type StepOutputRef struct {
	// StepID is the producing step.
	StepID string `yaml:"step_id" json:"step_id"`

	// Output is the output name that step declares.
	Output string `yaml:"output" json:"output"`
}

// Step is one child recipe invocation in the workflow DAG.
type Step struct {
	// ID is the kebab-case node name, unique within the workflow.
	ID string `yaml:"id" json:"id"`

	// RecipeID is the child recipe to run.
	RecipeID string `yaml:"recipe_id" json:"recipe_id"`

	// RecipeVersion pins the child recipe version. Pinning is REQUIRED: a
	// workflow must not silently follow a moving recipe definition.
	RecipeVersion string `yaml:"recipe_version" json:"recipe_version"`

	// Inputs maps child recipe inputs to workflow values.
	Inputs []StepInput `yaml:"inputs,omitempty" json:"inputs,omitempty"`

	// DependsOn lists the steps that must complete before this one.
	DependsOn []string `yaml:"depends_on,omitempty" json:"depends_on,omitempty"`

	// Required marks a child run whose failure fails the workflow (subject
	// to FailurePolicy.OnRequiredFailure). Optional steps may fail without
	// failing the workflow (subject to FailurePolicy.OnOptionalFailure).
	Required bool `yaml:"required,omitempty" json:"required,omitempty"`

	// Description is operator-facing documentation.
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// Output is one named artifact the workflow produces.
type Output struct {
	// Name is the kebab-case output name, unique within the workflow.
	Name string `yaml:"name" json:"name"`

	// StepID is the step that produces the output.
	StepID string `yaml:"step_id" json:"step_id"`

	// Description is operator-facing documentation.
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// Combine explicitly opts in to merging all outputs into ONE artifact.
// Absent means outputs stay separate — combining is never implicit.
type Combine struct {
	// Name is the combined artifact name (kebab-case, required).
	Name string `yaml:"name" json:"name"`

	// Description is operator-facing documentation.
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// SharedResearch is the shared-research context policy.
type SharedResearch struct {
	// Mode is ResearchIsolated (default) or ResearchShared.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
}

// FailurePolicy governs what a failing child run means for the workflow.
type FailurePolicy struct {
	// OnRequiredFailure is FailureHalt (default) or FailureContinue.
	OnRequiredFailure string `yaml:"on_required_failure,omitempty" json:"on_required_failure,omitempty"`

	// OnOptionalFailure is FailureContinue (default) or FailureHalt.
	OnOptionalFailure string `yaml:"on_optional_failure,omitempty" json:"on_optional_failure,omitempty"`
}

// Workflow is a composable editorial workflow document.
type Workflow struct {
	// Schema is the document schema version; must equal SchemaVersion.
	Schema string `yaml:"schema" json:"schema"`

	// StableID is the content-addressed workflow identifier
	// (workflow-<16 hex>), derived by DeriveWorkflowID.
	StableID string `yaml:"stable_id,omitempty" json:"stable_id,omitempty"`

	// ID is the kebab-case workflow identifier.
	ID string `yaml:"id" json:"id"`

	// Title is required, operator-facing.
	Title string `yaml:"title" json:"title"`

	// Version is a bounded identifier (required — the workflow itself is
	// pinned like every child recipe).
	Version string `yaml:"version" json:"version"`

	// Description is operator-facing documentation.
	Description string `yaml:"description,omitempty" json:"description,omitempty"`

	// Inputs are the declared workflow inputs.
	Inputs []Input `yaml:"inputs,omitempty" json:"inputs,omitempty"`

	// Steps are the child recipe invocations (DAG nodes).
	Steps []Step `yaml:"steps" json:"steps"`

	// SharedResearch is the shared-research policy.
	SharedResearch SharedResearch `yaml:"shared_research,omitempty" json:"shared_research,omitempty"`

	// Outputs are the named artifacts the workflow produces.
	Outputs []Output `yaml:"outputs,omitempty" json:"outputs,omitempty"`

	// Combine explicitly opts in to merging outputs into one artifact;
	// nil keeps every output separate.
	Combine *Combine `yaml:"combine,omitempty" json:"combine,omitempty"`

	// FailurePolicy governs failing child runs.
	FailurePolicy FailurePolicy `yaml:"failure_policy,omitempty" json:"failure_policy,omitempty"`
}

// ParseWorkflow decodes one workflow document (YAML).
func ParseWorkflow(data []byte) (*Workflow, error) {
	w := &Workflow{}
	if err := yaml.Unmarshal(data, w); err != nil {
		return nil, fmt.Errorf("workflows: parse: %w", err)
	}
	return w, nil
}

// Validate checks the whole document: structure, bounds, input mapping
// references, and DAG properties (including cycle rejection).
func (w *Workflow) Validate() error {
	if w == nil {
		return errors.New("workflows: nil workflow")
	}
	if w.Schema != SchemaVersion {
		return fmt.Errorf("workflows: unsupported schema %q (want %q)", w.Schema, SchemaVersion)
	}
	if !idRe.MatchString(w.ID) {
		return fmt.Errorf("workflows: id %q must be kebab-case", w.ID)
	}
	if strings.TrimSpace(w.Title) == "" {
		return errors.New("workflows: title is required")
	}
	if !versionRe.MatchString(w.Version) {
		return fmt.Errorf("workflows: version %q must be a bounded identifier", w.Version)
	}
	if err := validateInputs(w.Inputs); err != nil {
		return err
	}
	if err := validateSteps(w); err != nil {
		return err
	}
	if err := validateOutputs(w); err != nil {
		return err
	}
	if err := validateSharedResearch(w.SharedResearch); err != nil {
		return err
	}
	if err := validateFailurePolicy(w.FailurePolicy); err != nil {
		return err
	}
	if w.Combine != nil {
		if !idRe.MatchString(w.Combine.Name) {
			return fmt.Errorf("workflows: combine.name %q must be kebab-case", w.Combine.Name)
		}
	}
	// DAG validation last so structural errors surface first.
	return validateDAG(w)
}

func validateInputs(inputs []Input) error {
	if len(inputs) > MaxInputs {
		return fmt.Errorf("workflows: at most %d inputs", MaxInputs)
	}
	seen := map[string]bool{}
	for i, in := range inputs {
		if !idRe.MatchString(in.Name) {
			return fmt.Errorf("workflows: inputs[%d].name %q must be kebab-case", i, in.Name)
		}
		if seen[in.Name] {
			return fmt.Errorf("workflows: duplicate input %q", in.Name)
		}
		seen[in.Name] = true
		if !validType(in.Type) {
			return fmt.Errorf("workflows: inputs[%d].type %q must be one of %v", i, in.Type, AllInputTypes)
		}
	}
	return nil
}

func validType(t string) bool {
	for _, v := range AllInputTypes {
		if t == v {
			return true
		}
	}
	return false
}

func validateSteps(w *Workflow) error {
	if len(w.Steps) == 0 {
		return errors.New("workflows: at least one step is required")
	}
	if len(w.Steps) > MaxSteps {
		return fmt.Errorf("workflows: at most %d steps", MaxSteps)
	}
	inputNames := map[string]bool{}
	for _, in := range w.Inputs {
		inputNames[in.Name] = true
	}
	stepIDs := map[string]bool{}
	for i, s := range w.Steps {
		if !idRe.MatchString(s.ID) {
			return fmt.Errorf("workflows: steps[%d].id %q must be kebab-case", i, s.ID)
		}
		if stepIDs[s.ID] {
			return fmt.Errorf("workflows: duplicate step %q", s.ID)
		}
		stepIDs[s.ID] = true
		if !idRe.MatchString(s.RecipeID) {
			return fmt.Errorf("workflows: steps[%d].recipe_id %q must be kebab-case", i, s.RecipeID)
		}
		// Version pinning is mandatory: a workflow must not follow a
		// moving recipe definition.
		if !versionRe.MatchString(s.RecipeVersion) {
			return fmt.Errorf("workflows: steps[%d] (%s): recipe_version pin is required", i, s.ID)
		}
		if len(s.Inputs) > MaxMappings {
			return fmt.Errorf("workflows: steps[%d] (%s): at most %d input mappings", i, s.ID, MaxMappings)
		}
		for _, m := range s.Inputs {
			if !idRe.MatchString(m.Name) {
				return fmt.Errorf("workflows: steps[%d] (%s): mapping name %q must be kebab-case", i, s.ID, m.Name)
			}
			if (m.From == "") == (m.FromStep == nil) {
				return fmt.Errorf("workflows: steps[%d] (%s): mapping %q must set exactly one of from / from_step", i, s.ID, m.Name)
			}
			if m.From != "" && !inputNames[m.From] {
				return fmt.Errorf("workflows: steps[%d] (%s): mapping %q references unknown input %q", i, s.ID, m.Name, m.From)
			}
		}
		for _, dep := range s.DependsOn {
			if !idRe.MatchString(dep) {
				return fmt.Errorf("workflows: steps[%d] (%s): dependency %q must be kebab-case", i, s.ID, dep)
			}
			if dep == s.ID {
				return fmt.Errorf("workflows: steps[%d] (%s): step cannot depend on itself", i, s.ID)
			}
		}
	}
	return nil
}

func validateOutputs(w *Workflow) error {
	if len(w.Outputs) > MaxOutputs {
		return fmt.Errorf("workflows: at most %d outputs", MaxOutputs)
	}
	stepIDs := map[string]bool{}
	for _, s := range w.Steps {
		stepIDs[s.ID] = true
	}
	seen := map[string]bool{}
	declared := map[string]bool{}
	for _, o := range w.Outputs {
		if !idRe.MatchString(o.Name) {
			return fmt.Errorf("workflows: output name %q must be kebab-case", o.Name)
		}
		if seen[o.Name] {
			return fmt.Errorf("workflows: duplicate output %q", o.Name)
		}
		seen[o.Name] = true
		if !stepIDs[o.StepID] {
			return fmt.Errorf("workflows: output %q references unknown step %q", o.Name, o.StepID)
		}
		declared[o.StepID+"/"+o.Name] = true
	}
	// from_step mappings must point at outputs the producing step declares.
	for _, s := range w.Steps {
		for _, m := range s.Inputs {
			if m.FromStep == nil {
				continue
			}
			if !stepIDs[m.FromStep.StepID] {
				return fmt.Errorf("workflows: step %q: mapping %q references unknown step %q", s.ID, m.Name, m.FromStep.StepID)
			}
			dep := map[string]bool{}
			for _, d := range s.DependsOn {
				dep[d] = true
			}
			if !dep[m.FromStep.StepID] {
				return fmt.Errorf("workflows: step %q: mapping %q consumes from_step %q but that step is not in depends_on", s.ID, m.Name, m.FromStep.StepID)
			}
			if !declared[m.FromStep.StepID+"/"+m.FromStep.Output] {
				return fmt.Errorf("workflows: step %q: mapping %q consumes undeclared output %q of step %q", s.ID, m.Name, m.FromStep.Output, m.FromStep.StepID)
			}
		}
	}
	return nil
}

func validateSharedResearch(sr SharedResearch) error {
	switch sr.Mode {
	case "", ResearchIsolated, ResearchShared:
		return nil
	default:
		return fmt.Errorf("workflows: shared_research.mode %q must be %q or %q", sr.Mode, ResearchIsolated, ResearchShared)
	}
}

func validateFailurePolicy(fp FailurePolicy) error {
	switch fp.OnRequiredFailure {
	case "", FailureHalt:
	default:
		return fmt.Errorf("workflows: failure_policy.on_required_failure %q must be %q or %q", fp.OnRequiredFailure, FailureHalt, FailureContinue)
	}
	switch fp.OnOptionalFailure {
	case "", FailureContinue:
	default:
		return fmt.Errorf("workflows: failure_policy.on_optional_failure %q must be %q or %q", fp.OnOptionalFailure, FailureHalt, FailureContinue)
	}
	return nil
}

// validateDAG checks the dependency graph: every dependency exists and
// the graph is acyclic (Kahn's algorithm; deterministic ordering).
func validateDAG(w *Workflow) error {
	stepIDs := map[string]bool{}
	for _, s := range w.Steps {
		stepIDs[s.ID] = true
	}
	indeg := map[string]int{}
	deps := map[string][]string{}
	for _, s := range w.Steps {
		indeg[s.ID] = 0
	}
	for _, s := range w.Steps {
		for _, d := range s.DependsOn {
			if !stepIDs[d] {
				return fmt.Errorf("workflows: step %q: depends_on references unknown step %q", s.ID, d)
			}
			indeg[s.ID]++
			deps[d] = append(deps[d], s.ID)
		}
	}
	// Deterministic Kahn: process zero-indegree nodes in step order.
	queue := make([]string, 0, len(w.Steps))
	for _, s := range w.Steps {
		if indeg[s.ID] == 0 {
			queue = append(queue, s.ID)
		}
	}
	visited := 0
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		visited++
		for _, next := range deps[id] {
			indeg[next]--
			if indeg[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	if visited != len(w.Steps) {
		return errors.New("workflows: dependency cycle detected")
	}
	return nil
}

// DeriveWorkflowID derives the deterministic, content-addressed workflow
// identifier. The hash excludes the derived ID field itself so re-deriving
// is stable and identical content always yields the same ID.
func DeriveWorkflowID(w *Workflow) string {
	if w == nil {
		return ""
	}
	c := *w
	c.StableID = ""
	data, err := json.Marshal(&c)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return "workflow-" + hex.EncodeToString(sum[:])[:16]
}
