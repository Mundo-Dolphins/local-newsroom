package orchestrator

import (
	"context"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipeexec"
)

// TestStoreMemoryServiceRecipeHints proves the issue #151 wiring: a recipe
// execution recorded in the memory store is projected as an advisory
// source-usefulness hint block for future runs of the same recipe, and a
// recipe without history projects no block.
func TestStoreMemoryServiceRecipeHints(t *testing.T) {
	ctx := context.Background()
	svc, err := NewMemoryService(ctx, MemoryConfig{Enabled: true, DBPath: ":memory:"})
	if err != nil {
		t.Fatalf("NewMemoryService: %v", err)
	}
	defer func() { _ = svc.Close() }()

	stored, ok := svc.(*storeMemoryService)
	if !ok {
		t.Skip("memory service implementation changed; recipe-execution wiring no longer applies")
	}

	// No recorded history yet: no hints.
	block, err := stored.RecipeHints(ctx, "transfer-news")
	if err != nil {
		t.Fatalf("RecipeHints: %v", err)
	}
	if block != "" {
		t.Fatalf("expected no hints without history, got %q", block)
	}

	execs := recipeexec.NewService(stored.store.Store(), nil)
	_, err = execs.Record(ctx, recipeexec.Execution{
		RecipeID: "transfer-news",
		RunID:    "run-1",
		Outcome:  memory.RecipeOutcomeSuccess,
		Sources: []memory.SourceOutcome{
			{SourceID: "https://good.test/a", Domain: "good.test", Useful: true, Parsed: true, Fields: []string{"player"}},
			{SourceID: "https://bad.test/b", Domain: "bad.test", Parsed: false},
		},
	})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}

	block, err = stored.RecipeHints(ctx, "transfer-news")
	if err != nil {
		t.Fatalf("RecipeHints: %v", err)
	}
	if !strings.Contains(block, "transfer-news") || !strings.Contains(block, "good.test/a") {
		t.Errorf("recipe hints missing the ranked sources: %q", block)
	}
	// Advisory-only: never a hard block.
	if !strings.Contains(block, "NEVER A BLACKLIST") {
		t.Error("recipe hints missing the advisory framing")
	}

	// An unrelated recipe gets no hints.
	block, err = stored.RecipeHints(ctx, "other-recipe")
	if err != nil {
		t.Fatalf("RecipeHints: %v", err)
	}
	if block != "" {
		t.Errorf("unrelated recipe got hints: %q", block)
	}

	// An empty recipe ID never queries.
	block, err = stored.RecipeHints(ctx, "")
	if err != nil {
		t.Fatalf("RecipeHints: %v", err)
	}
	if block != "" {
		t.Errorf("empty recipe ID got hints: %q", block)
	}
}
