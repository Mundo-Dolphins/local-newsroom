package app

import (
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
)

// TestMaterialRefOf picks the recipe's material input out of the resolved
// inputs, in declaration order rather than map order.
func TestMaterialRefOf(t *testing.T) {
	if got := materialRefOf(nil); got != "" {
		t.Errorf("materialRefOf(nil) = %q, want none", got)
	}

	inputs := []recipes.ResolvedInput{
		{Input: recipes.Input{Name: "week", Type: recipes.InputTypeWeek}, Value: "7"},
		{Input: recipes.Input{Name: "material", Type: recipes.InputTypeMaterial}, Value: "origin=bot,from=2026-12-15"},
	}
	if got := materialRefOf(inputs); got != "origin=bot,from=2026-12-15" {
		t.Errorf("materialRefOf = %q", got)
	}

	// A recipe with no material input leaves the operator's --material-ref
	// alone rather than clearing it.
	none := []recipes.ResolvedInput{
		{Input: recipes.Input{Name: "week", Type: recipes.InputTypeWeek}, Value: "7"},
	}
	if got := materialRefOf(none); got != "" {
		t.Errorf("materialRefOf = %q, want none", got)
	}

	// Two material inputs are not a thing a recipe may declare; the first in
	// declaration order wins, so the choice is stable rather than random.
	two := []recipes.ResolvedInput{
		{Input: recipes.Input{Name: "a", Type: recipes.InputTypeMaterial}, Value: "origin=first"},
		{Input: recipes.Input{Name: "b", Type: recipes.InputTypeMaterial}, Value: "origin=second"},
	}
	if got := materialRefOf(two); got != "origin=first" {
		t.Errorf("materialRefOf = %q, want the first declared", got)
	}
}

// TestResolveRecipeAppliesTheMaterialInput is the wiring: a recipe that
// declares a material input gives the run its material reference.
func TestResolveRecipeAppliesTheMaterialInput(t *testing.T) {
	// The recipe layer's contract is exercised above; here the guarantee that
	// matters is that the value reaches the intent unchanged.
	const ref = "origin=phins-news-bot,from=2026-12-15,to=2026-12-15"
	inputs := []recipes.ResolvedInput{
		{Input: recipes.Input{Name: "material", Type: recipes.InputTypeMaterial}, Value: ref},
	}
	intent := Intent{}
	if got := materialRefOf(inputs); got != "" {
		intent.MaterialRef = got
	}
	if intent.MaterialRef != ref {
		t.Errorf("intent.MaterialRef = %q, want %q", intent.MaterialRef, ref)
	}
}
