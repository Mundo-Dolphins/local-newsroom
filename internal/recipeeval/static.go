package recipeeval

import (
	"context"
	"errors"
	"fmt"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
)

// StaticExecutor is a deterministic offline executor: it replays a canned
// result per case (or one canned result for all cases). It exists so the
// framework, the CLI and tests can run fully offline without an LLM.
type StaticExecutor struct {
	// Results maps a case ID to its canned result.
	Results map[string]*ExecuteResult

	// Default is used when the case has no canned result.
	Default *ExecuteResult
}

// Execute replays the canned result for the case.
func (s *StaticExecutor) Execute(_ context.Context, in ExecuteInput) (*ExecuteResult, error) {
	if s == nil {
		return nil, errors.New("recipeeval: nil static executor")
	}
	if r, ok := s.Results[in.Case.ID]; ok {
		return r, nil
	}
	if s.Default != nil {
		return s.Default, nil
	}
	return nil, fmt.Errorf("recipeeval: no canned result for case %q", in.Case.ID)
}

// NewPlanUnit builds a plan unit for canned results (test/fixture helper).
func NewPlanUnit(id, role, name string, claims ...string) contracts.PlanUnit {
	u := contracts.PlanUnit{ID: id, Role: role, ClaimIDs: append([]string{}, claims...)}
	if name != "" {
		u.Entity = &contracts.PlanEntity{Kind: "entity", Name: name}
	}
	return u
}
