package reciperec

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipeexec"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
)

var testNow = time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)

func TestRecommendRanksByTopicAndSignals(t *testing.T) {
	game := &recipes.Recipe{
		Schema: "0.6.0", ID: "postgame-analysis", Title: "Postgame Analysis",
		Description: "Deep dive into the game results and play-by-play.",
	}
	workouts := &recipes.Recipe{
		Schema:      "0.6.0",
		ID:          "player-workouts",
		Title:       "Player Workouts",
		Description: "Weekly workout log recap for the training facility.",
		Inputs: []recipes.Input{
			{Name: "week", Type: "int", Required: true},
		},
		Source: &recipes.SourcePolicy{PreferredDomains: []string{"teamwebsite.com"}},
	}
	cands, err := New(nil).Recommend(context.Background(), Input{
		Topic:          "player workout logs this week",
		URLs:           []string{"https://www.teamwebsite.com/practice"},
		Entities:       []string{"Ada"},
		ProvidedInputs: map[string]string{"week": "3"},
		Recipes:        []*recipes.Recipe{game, workouts},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 2 {
		t.Fatalf("expected 2 candidates, got %d", len(cands))
	}
	if cands[0].RecipeID != "player-workouts" {
		t.Errorf("workouts should rank first: %+v", cands[0])
	}
	kinds := map[string]bool{}
	for _, s := range cands[0].Signals {
		kinds[s.Kind] = true
	}
	for _, want := range []string{SignalTopicMatch, SignalSourceDomain, SignalInputShape} {
		if !kinds[want] {
			t.Errorf("missing signal %q in %+v", want, cands[0].Signals)
		}
	}
	if len(cands[0].Reasons()) == 0 {
		t.Error("candidate has no reasons")
	}
	// Entity "Ada" appears nowhere: no entity signal.
	for _, s := range cands[0].Signals {
		if s.Kind == SignalEntityPattern {
			t.Errorf("entity signal fired without evidence: %+v", s)
		}
	}
}

func TestRecommendConfidenceBoundedAndDeterministic(t *testing.T) {
	r := &recipes.Recipe{ID: "a", Title: "Alpha recap", Description: "alpha"}
	in := Input{Topic: "alpha alpha alpha", Recipes: []*recipes.Recipe{r, r}}
	c1, err := New(nil).Recommend(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := New(nil).Recommend(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	for i := range c1 {
		if c1[i].Confidence != c2[i].Confidence || c1[i].RecipeID != c2[i].RecipeID {
			t.Errorf("not deterministic: %+v vs %+v", c1[i], c2[i])
		}
		if c1[i].Confidence < 0 || c1[i].Confidence > 1 {
			t.Errorf("confidence out of bounds: %v", c1[i].Confidence)
		}
	}
}

func TestRecommendMissingRequiredInputPenalized(t *testing.T) {
	r := &recipes.Recipe{ID: "needs-input", Title: "Weekly", Description: "weekly", Inputs: []recipes.Input{{Name: "week", Type: "int", Required: true}}}
	cands, err := New(nil).Recommend(context.Background(), Input{Topic: "weekly", Recipes: []*recipes.Recipe{r}})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range cands[0].Signals {
		if s.Kind == SignalInputShape && s.Weight < 0 {
			found = true
		}
	}
	if !found {
		t.Errorf("missing required input not penalized: %+v", cands[0].Signals)
	}
}

func TestRecommendRequiredDomainMiss(t *testing.T) {
	r := &recipes.Recipe{ID: "official", Title: "League", Description: "league news", Source: &recipes.SourcePolicy{RequiredDomains: []string{".nfl.com"}}}
	cands, err := New(nil).Recommend(context.Background(), Input{
		Topic:   "league",
		URLs:    []string{"https://blog.example.com/x"},
		Recipes: []*recipes.Recipe{r},
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range cands[0].Signals {
		if s.Kind == SignalSourceDomain && s.Weight < 0 {
			found = true
		}
	}
	if !found {
		t.Errorf("required domain miss not flagged: %+v", cands[0].Signals)
	}
}

func TestRecommendExecutionMemoryAdvisory(t *testing.T) {
	store := memorystore.NewFakeStore()
	execSvc := recipeexec.NewService(store, func() time.Time { return testNow })
	writeExec := func(recipeID string, outcome memory.RecipeOutcome) {
		if _, err := execSvc.Record(context.Background(), recipeexec.Execution{
			RecipeID: recipeID, RunID: "run-" + recipeID + "-" + string(outcome),
			Outcome: outcome, ExecutedAt: testNow,
		}); err != nil {
			t.Fatal(err)
		}
	}
	writeExec("shaky", memory.RecipeOutcomeSuccess)
	writeExec("shaky", memory.RecipeOutcomeFailure)
	r := &recipes.Recipe{ID: "shaky", Title: "Shaky", Description: "shaky runs"}
	cands, err := New(store).Recommend(context.Background(), Input{Topic: "shaky", Recipes: []*recipes.Recipe{r}})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range cands[0].Signals {
		if s.Kind == SignalExecutionMemory && s.Weight == 0 {
			found = true
		}
	}
	// 1 success + 1 failure nets zero; the signal records the nudge.
	if !found {
		t.Errorf("execution memory signal missing: %+v", cands[0].Signals)
	}
}

func TestRecommendStoreFailureDegrades(t *testing.T) {
	store := &failingStore{}
	r := &recipes.Recipe{ID: "r", Title: "R", Description: "r"}
	cands, err := New(store).Recommend(context.Background(), Input{Topic: "r", Recipes: []*recipes.Recipe{r}})
	if err != nil {
		t.Fatalf("store failure must not fail recommendation: %v", err)
	}
	for _, s := range cands[0].Signals {
		if s.Kind == SignalExecutionMemory {
			t.Error("memory signal fired from a failing store")
		}
	}
}

func TestRecommendRejectsEmpty(t *testing.T) {
	if _, err := New(nil).Recommend(context.Background(), Input{}); err == nil {
		t.Error("empty recipe list accepted")
	}
}

func TestHelpers(t *testing.T) {
	if !matchDomain([]string{"www.nfl.com"}, ".nfl.com") || matchDomain([]string{"nfl.com.evil.io"}, "nfl.com") {
		t.Error("domain matching drifted")
	}
	if got := tokens("The Week-3 NFL results!!"); len(got) != 4 {
		t.Errorf("tokens drifted: %v", got)
	}
	if got := urlHosts([]string{"https://A.Example.com/x", "not a url"}); len(got) != 1 || got[0] != "a.example.com" {
		t.Errorf("urlHosts drifted: %v", got)
	}
}

type failingStore struct {
	*memorystore.FakeStore
}

func (f *failingStore) Query(_ context.Context, _ memorystore.Query) ([]*memory.MemoryRecord, error) {
	return nil, errors.New("store down")
}
