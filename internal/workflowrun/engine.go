// Package workflowrun orchestrates composable editorial workflows
// (issue #166): it executes the child recipe invocations of a validated
// workflow contract (internal/workflows, issue #165) in DAG order,
// shares fetched source documents between steps when the workflow opts
// in to shared research, and keeps every child recipe's datasets,
// verification and outputs isolated.
//
// Design rules:
//
//   - The engine owns CONTROL FLOW only. Executing a child recipe is the
//     Runner's job (the real engine wires it to the recipe pipeline;
//     tests and offline use wire a fake).
//   - Shared research shares RAW SOURCE DOCUMENTS, never facts: each
//     child still extracts, validates and verifies on its own, so
//     recipe-specific facts can never leak between recipes.
//   - The engine is resumable: state is persisted after every step
//     transition, and a resume re-runs only the steps that did not pass.
package workflowrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/workflows"
)

// Step execution statuses.
const (
	// StepPending: not started yet.
	StepPending = "pending"

	// StepPassed: the child run completed successfully.
	StepPassed = "passed"

	// StepFailed: the child run failed (after bounded retries).
	StepFailed = "failed"

	// StepSkipped: a dependency did not pass, so the step cannot run.
	StepSkipped = "skipped"
)

// Overall workflow states.
const (
	// OverallCompleted: every step passed.
	OverallCompleted = "completed"

	// OverallPartial: the workflow finished with failed or skipped steps
	// recorded (optional failures under a continue policy).
	OverallPartial = "partial"

	// OverallFailed: a required step failed under the halt policy and the
	// workflow stopped early.
	OverallFailed = "failed"
)

// DefaultMaxRetries bounds per-step retries within one execution pass.
const DefaultMaxRetries = 1

// SharedSource is a fetched source document that may be reused by
// dependent steps when the workflow enables shared research. Sharing is
// deliberately limited to raw sources — extracted facts are NEVER shared.
type SharedSource struct {
	// URL is the source address.
	URL string `json:"url"`

	// Title is the document title, if known.
	Title string `json:"title,omitempty"`

	// Body is the fetched document content.
	Body string `json:"body,omitempty"`
}

// Invocation is one child recipe run handed to the Runner.
type Invocation struct {
	// WorkflowID is the content-addressed workflow ID (workflows workflow StableID).
	WorkflowID string

	// Step is the contract step being executed (a copy).
	Step workflows.Step

	// Inputs are the resolved child recipe input values: workflow input
	// passthroughs plus explicit from_step outputs.
	Inputs map[string]string

	// SharedSources are the raw source documents gathered by the step's
	// dependencies (empty when the workflow is isolated, or the step has
	// no dependencies). Shared sources are raw acquisition only: the child
	// still runs its own extraction and verification.
	SharedSources []SharedSource

	// Attempt is the 1-based attempt number within this execution.
	Attempt int
}

// ChildResult is what a child run reports back.
type ChildResult struct {
	// StepID must match the invocation's step ID.
	StepID string

	// Datasets are the child recipe's dataset artifacts (isolated per run).
	Datasets []json.RawMessage

	// Verification is the child recipe's verification summary (isolated).
	Verification json.RawMessage

	// Outputs are the named outputs this step contributes to the workflow,
	// keyed by the workflow output names it produces.
	Outputs map[string]json.RawMessage

	// Sources are source documents the child fetched and that may be
	// shared with dependents under the shared-research policy.
	Sources []SharedSource
}

// Runner executes one child recipe invocation.
type Runner interface {
	Run(ctx context.Context, inv Invocation) (*ChildResult, error)
}

// StepState is the persisted state of one step.
type StepState struct {
	// Status is StepPending / StepPassed / StepFailed / StepSkipped.
	Status string `json:"status"`

	// Attempt is how many attempts the step took (0 = not attempted).
	Attempt int `json:"attempt,omitempty"`

	// Error is the last failure message, when the step failed.
	Error string `json:"error,omitempty"`

	// Result is the last child result, when the step passed.
	Result *ChildResult `json:"result,omitempty"`
}

// State is the persisted workflow execution state.
type State struct {
	// StableID is the content-addressed workflow ID.
	StableID string `json:"stable_id"`

	// WorkflowID is the workflow's kebab-case ID.
	WorkflowID string `json:"workflow_id"`

	// WorkflowVersion is the pinned workflow version.
	WorkflowVersion string `json:"workflow_version"`

	// StartedAt is when the first execution pass began.
	StartedAt time.Time `json:"started_at"`

	// UpdatedAt is the last state transition.
	UpdatedAt time.Time `json:"updated_at"`

	// Steps maps step ID to its state.
	Steps map[string]*StepState `json:"steps"`

	// Overall is OverallCompleted / OverallPartial / OverallFailed.
	Overall string `json:"overall"`
}

// timeNow returns the engine clock.
func (e *Engine) timeNow() time.Time {
	if e.TimeNow != nil {
		return e.TimeNow()
	}
	return time.Now()
}

// Engine orchestrates workflow executions.
type Engine struct {
	// Runner executes child recipe invocations (required).
	Runner Runner

	// TimeNow overrides the clock (defaults to time.Now).
	TimeNow func() time.Time

	// MaxRetries bounds per-step retries within one pass (<=0 = DefaultMaxRetries).
	MaxRetries int
}

// Input is one workflow execution request.
type Input struct {
	// Workflow is the (validated) workflow contract.
	Workflow *workflows.Workflow

	// Values provides the workflow input values.
	Values map[string]string

	// StateDir is the directory where execution state and per-step
	// artifacts are persisted. A persisted state with a matching StableID
	// is RESUMED: steps that already passed are kept and only the rest
	// run again.
	StateDir string
}

// Run executes the workflow, persisting partial state as it goes.
func (e *Engine) Run(ctx context.Context, in Input) (*State, error) {
	if e == nil || e.Runner == nil {
		return nil, errors.New("workflowrun: engine has no runner")
	}
	if in.Workflow == nil {
		return nil, errors.New("workflowrun: no workflow provided")
	}
	if err := in.Workflow.Validate(); err != nil {
		return nil, fmt.Errorf("workflowrun: invalid workflow: %w", err)
	}
	dir := strings.TrimSpace(in.StateDir)
	if dir == "" {
		return nil, errors.New("workflowrun: empty state directory")
	}
	w := in.Workflow
	stableID := workflows.DeriveWorkflowID(w)
	now := e.timeNow()

	// Resume or start fresh.
	st, err := LoadState(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if st != nil && st.StableID != stableID {
		return nil, fmt.Errorf("workflowrun: persisted state %s does not match workflow %s", st.StableID, stableID)
	}
	if st == nil {
		st = &State{
			StableID:        stableID,
			WorkflowID:      w.ID,
			WorkflowVersion: w.Version,
			StartedAt:       now,
			Steps:           map[string]*StepState{},
		}
	}
	for _, s := range w.Steps {
		if _, ok := st.Steps[s.ID]; !ok {
			st.Steps[s.ID] = &StepState{Status: StepPending}
		}
	}
	st.UpdatedAt = now

	order, err := topoOrder(w)
	if err != nil {
		return nil, err
	}
	maxRetries := e.MaxRetries
	if maxRetries <= 0 {
		maxRetries = DefaultMaxRetries
	}
	halted := false
	for _, stepID := range order {
		if halted {
			st.Steps[stepID] = &StepState{Status: StepSkipped, Error: "workflow halted before this step"}
			continue
		}
		step := stepByID(w, stepID)
		ss := st.Steps[stepID]
		if ss.Status == StepPassed {
			continue // resume: keep the finished step
		}
		// A step can only run when every dependency passed.
		if blockedBy, dep := unmetDependency(w, st, step); blockedBy {
			ss.Status = StepSkipped
			ss.Error = "dependency did not pass: " + dep
			continue
		}
		inv := Invocation{
			WorkflowID:    stableID,
			Step:          *step,
			Inputs:        resolveInputs(w, in.Values, st, step),
			SharedSources: sharedSources(w, st, step),
		}
		var result *ChildResult
		var runErr error
		for attempt := 1; attempt <= maxRetries+1; attempt++ {
			inv.Attempt = attempt
			ss.Attempt = attempt
			result, runErr = e.Runner.Run(ctx, inv)
			if runErr == nil && result != nil && result.StepID == step.ID {
				break
			}
			if runErr == nil {
				runErr = fmt.Errorf("child result step mismatch: got %q want %q", result.StepID, step.ID)
				result = nil
			}
			if attempt < maxRetries+1 {
				ss.Status = StepPending
			}
		}
		ss.Result = nil
		if runErr != nil {
			ss.Status = StepFailed
			ss.Error = runErr.Error()
			ss.Result = nil
			if step.Required && !continueOnRequired(w.FailurePolicy) {
				halted = true
			}
		} else {
			ss.Status = StepPassed
			ss.Error = ""
			ss.Result = result
			// Child artifacts (datasets/verification/outputs) are stored
			// per step: every recipe keeps its own isolated dossier.
			if err := persistResult(dir, step.ID, result); err != nil {
				return nil, err
			}
		}
		st.UpdatedAt = e.timeNow()
		if err := PersistState(st, dir); err != nil {
			return nil, err
		}
	}
	st.Overall = overallOf(w, st, halted)
	st.UpdatedAt = e.timeNow()
	if err := PersistState(st, dir); err != nil {
		return nil, err
	}
	return st, nil
}

func continueOnRequired(fp workflows.FailurePolicy) bool {
	return fp.OnRequiredFailure == workflows.FailureContinue
}

func overallOf(w *workflows.Workflow, st *State, halted bool) string {
	hadFailed, hadSkipped := false, false
	for _, s := range w.Steps {
		switch st.Steps[s.ID].Status {
		case StepFailed:
			hadFailed = true
		case StepSkipped:
			hadSkipped = true
		}
	}
	if !hadFailed && !hadSkipped {
		return OverallCompleted
	}
	if halted {
		return OverallFailed
	}
	return OverallPartial
}

func stepByID(w *workflows.Workflow, id string) *workflows.Step {
	for i := range w.Steps {
		if w.Steps[i].ID == id {
			return &w.Steps[i]
		}
	}
	return nil
}

// unmetDependency reports whether any dependency of the step is not passed.
func unmetDependency(w *workflows.Workflow, st *State, step *workflows.Step) (bool, string) {
	for _, dep := range step.DependsOn {
		if st.Steps[dep] == nil || st.Steps[dep].Status != StepPassed {
			return true, dep
		}
	}
	return false, ""
}

// resolveInputs maps workflow inputs and from_step outputs onto child
// recipe input values.
func resolveInputs(w *workflows.Workflow, values map[string]string, st *State, step *workflows.Step) map[string]string {
	out := map[string]string{}
	for _, m := range step.Inputs {
		switch {
		case m.From != "":
			out[m.Name] = values[m.From]
		case m.FromStep != nil:
			if prev := st.Steps[m.FromStep.StepID]; prev != nil && prev.Result != nil {
				if raw, ok := prev.Result.Outputs[m.FromStep.Output]; ok {
					out[m.Name] = strings.TrimSpace(string(raw))
				}
			}
		}
	}
	return out
}

// sharedSources collects the raw sources of the step's dependencies when
// the workflow enables shared research. Dependency order is deterministic;
// duplicate URLs keep the first-seen document.
func sharedSources(w *workflows.Workflow, st *State, step *workflows.Step) []SharedSource {
	if w.SharedResearch.Mode != workflows.ResearchShared {
		return nil
	}
	var out []SharedSource
	seen := map[string]bool{}
	for _, dep := range step.DependsOn {
		prev := st.Steps[dep]
		if prev == nil || prev.Result == nil {
			continue
		}
		for _, src := range prev.Result.Sources {
			if src.URL == "" || seen[src.URL] {
				continue
			}
			seen[src.URL] = true
			out = append(out, src)
		}
	}
	return out
}

// topoOrder returns the deterministic execution order (Kahn, ties by
// declaration order).
func topoOrder(w *workflows.Workflow) ([]string, error) {
	indeg := map[string]int{}
	deps := map[string][]string{}
	for _, s := range w.Steps {
		indeg[s.ID] = 0
	}
	for _, s := range w.Steps {
		for _, d := range s.DependsOn {
			indeg[s.ID]++
			deps[d] = append(deps[d], s.ID)
		}
	}
	queue := make([]string, 0, len(w.Steps))
	for _, s := range w.Steps {
		if indeg[s.ID] == 0 {
			queue = append(queue, s.ID)
		}
	}
	out := make([]string, 0, len(w.Steps))
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		out = append(out, id)
		for _, next := range deps[id] {
			indeg[next]--
			if indeg[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	if len(out) != len(w.Steps) {
		return nil, errors.New("workflowrun: dependency cycle in workflow")
	}
	return out, nil
}

// persistResult writes one step's child result to its isolated artifact
// directory: <dir>/steps/<step-id>/result.json.
func persistResult(dir, stepID string, result *ChildResult) error {
	sub := filepath.Join(dir, "steps", stepID)
	if err := os.MkdirAll(sub, 0o750); err != nil {
		return err
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(sub, "result.json"), append(data, '\n'), 0o600)
}

// StateFileName returns the state file name for a workflow stable ID.
func StateFileName(stableID string) string {
	return "workflow-state-" + stableID + ".json"
}

// LoadState reads a persisted workflow state from dir (os.ErrNotExist when
// absent).
func LoadState(dir string) (*State, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "workflow-state-") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name())) // #nosec G304 -- operator-supplied state dir, fixed file name pattern.
		if err != nil {
			return nil, err
		}
		st := &State{}
		if err := json.Unmarshal(data, st); err != nil {
			return nil, fmt.Errorf("workflowrun: corrupt state %s: %w", e.Name(), err)
		}
		if st.Steps == nil {
			st.Steps = map[string]*StepState{}
		}
		return st, nil
	}
	return nil, os.ErrNotExist
}

// PersistState atomically writes the state into dir.
func PersistState(st *State, dir string) error {
	if st == nil {
		return errors.New("workflowrun: nil state")
	}
	if strings.TrimSpace(dir) == "" {
		return errors.New("workflowrun: empty state directory")
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, StateFileName(st.StableID)+".tmp")
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, StateFileName(st.StableID)))
}
