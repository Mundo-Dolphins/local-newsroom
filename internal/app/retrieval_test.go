package app

import (
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
)

func inputs(pairs ...string) []recipes.ResolvedInput {
	out := make([]recipes.ResolvedInput, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, recipes.ResolvedInput{Input: recipes.Input{Name: pairs[i]}, Value: pairs[i+1], Provided: true})
	}
	return out
}

func TestResolveRetrieval_NoSpecMeansNoRetrieval(t *testing.T) {
	// The default has to be exactly nothing: a run that says nothing about the
	// corpus must read exactly what it read before the corpus existed.
	q, err := resolveRetrieval(nil, nil)
	if err != nil {
		t.Fatalf("resolveRetrieval: %v", err)
	}
	if q != nil {
		t.Fatalf("a recipe with no retrieval spec produced a query: %+v", q)
	}
	q, err = resolveRetrieval(&recipes.RetrievalSpec{Mode: recipes.RetrievalModeOff}, inputs("date", "2026-12-15"))
	if err != nil {
		t.Fatalf("resolveRetrieval: %v", err)
	}
	if q != nil {
		t.Fatalf("mode %q produced a query: %+v", recipes.RetrievalModeOff, q)
	}
}

func TestResolveRetrieval_RendersTheRecipeTemplates(t *testing.T) {
	spec := &recipes.RetrievalSpec{
		Mode:   recipes.RetrievalModeCorpus,
		Origin: "{beat}",
		From:   "{date}",
		To:     "{date}",
		TopK:   6,
	}
	q, err := resolveRetrieval(spec, inputs("beat", "phins-news-bot", "date", "2026-12-15"))
	if err != nil {
		t.Fatalf("resolveRetrieval: %v", err)
	}
	if q == nil {
		t.Fatal("a corpus spec produced no query")
	}
	if q.Origin != "phins-news-bot" {
		t.Errorf("origin = %q, want the rendered input", q.Origin)
	}
	if q.TopK != 6 {
		t.Errorf("top_k = %d, want 6", q.TopK)
	}
}

func TestResolveRetrieval_ABareUpperDateMeansTheWholeDay(t *testing.T) {
	// Reading "to=2026-12-15" as midnight would drop every article published
	// after 00:00 on the 15th — nearly all of them — and the run would report
	// that the corpus had nothing that day rather than that it was read wrong.
	q, err := resolveRetrieval(&recipes.RetrievalSpec{
		Mode: recipes.RetrievalModeCorpus,
		From: "2026-12-15",
		To:   "2026-12-15",
	}, nil)
	if err != nil {
		t.Fatalf("resolveRetrieval: %v", err)
	}
	if q.From.IsZero() || q.To.IsZero() {
		t.Fatalf("the bounds were lost: from=%v to=%v", q.From, q.To)
	}
	end := q.To
	if end.Hour() < 23 {
		t.Errorf("the upper bound is %v; a bare date means the whole day, not its first second", end)
	}
	if !end.After(q.From) {
		t.Errorf("the range is %v..%v, want the 15th to be inside it", q.From, end)
	}
}

func TestResolveRetrieval_AnUnresolvedPlaceholderIsAnError(t *testing.T) {
	// A recipe input that does not exist is a mistake in the recipe, and a run
	// that silently read the whole corpus because "{datte}" meant nothing would
	// never report it.
	cases := map[string]*recipes.RetrievalSpec{
		"origin":                   {Mode: recipes.RetrievalModeCorpus, Origin: "{beat}"},
		"from":                     {Mode: recipes.RetrievalModeCorpus, From: "{date}"},
		"a misspelled placeholder": {Mode: recipes.RetrievalModeCorpus, To: "{datte}"},
	}
	for name, spec := range cases {
		t.Run(name, func(t *testing.T) {
			// "beat" and "date" are given, so those two templates resolve; what
			// every case here has in common is a placeholder the inputs cannot
			// answer — either by spelling or because the run has no such input.
			given := inputs("beat", "phins-news-bot", "date", "2026-12-15")
			if strings.Contains(name, "misspelled") {
				_, err := resolveRetrieval(spec, given)
				if err == nil {
					t.Fatalf("a misspelled placeholder was accepted: %+v", spec)
				}
				if !strings.Contains(err.Error(), "unresolved placeholder") {
					t.Errorf("error = %v, want it to name the placeholder", err)
				}
				return
			}
			// With the inputs present the same spec is fine, which is what makes
			// the failure above about the placeholder rather than the mode.
			if _, err := resolveRetrieval(spec, given); err != nil {
				t.Fatalf("a spec whose inputs were given was refused: %v", err)
			}
			if _, err := resolveRetrieval(spec, nil); err == nil {
				t.Fatalf("a spec with no inputs was accepted: %+v", spec)
			}
		})
	}
}

func TestResolveRetrieval_RefusesAModeTheEngineDoesNotHave(t *testing.T) {
	// The recipes package should have refused this at load; if one arrives here
	// anyway, reading nothing while claiming to read the corpus is worse than
	// failing.
	_, err := resolveRetrieval(&recipes.RetrievalSpec{Mode: "web-search"}, nil)
	if err == nil {
		t.Fatal("an unsupported mode was accepted")
	}
}

func TestResolveRetrieval_CarriesTheRelevanceFloor(t *testing.T) {
	zero := 0.0
	q, err := resolveRetrieval(&recipes.RetrievalSpec{Mode: recipes.RetrievalModeCorpus, MinScore: &zero}, nil)
	if err != nil {
		t.Fatalf("resolveRetrieval: %v", err)
	}
	if !q.MinScoreSet || q.MinScore != 0 {
		t.Errorf("a floor of zero was recorded as %+v; a zero floor is a real setting", q)
	}
	q, err = resolveRetrieval(&recipes.RetrievalSpec{Mode: recipes.RetrievalModeCorpus}, nil)
	if err != nil {
		t.Fatalf("resolveRetrieval: %v", err)
	}
	if q.MinScoreSet {
		t.Error("no floor was recorded as a floor; that would exclude half the corpus")
	}
}

func TestResolveRetrieval_RefusesBoundsTheEngineCannotHonour(t *testing.T) {
	high := 1000
	above := 2.5
	cases := map[string]*recipes.RetrievalSpec{
		"top k over the ceiling": {Mode: recipes.RetrievalModeCorpus, TopK: high},
		"a floor above one":      {Mode: recipes.RetrievalModeCorpus, MinScore: &above},
		"a range the wrong way":  {Mode: recipes.RetrievalModeCorpus, From: "2026-12-20", To: "2026-12-10"},
		"an unreadable date":     {Mode: recipes.RetrievalModeCorpus, From: "the fifteenth"},
	}
	for name, spec := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := resolveRetrieval(spec, nil); err == nil {
				t.Fatalf("the spec was accepted: %+v", spec)
			}
		})
	}
}

func TestRetrievalSummary_DescribesWhatTheRunRead(t *testing.T) {
	// The manifest is the only place a review can see what a run read from the
	// archive, so it has to say the origin, the window and the bound.
	q, err := resolveRetrieval(&recipes.RetrievalSpec{
		Mode:   recipes.RetrievalModeCorpus,
		Origin: "{beat}",
		From:   "{date}",
		To:     "{date}",
		TopK:   4,
	}, inputs("beat", "phins-news-bot", "date", "2026-12-15"))
	if err != nil {
		t.Fatalf("resolveRetrieval: %v", err)
	}
	got := retrievalSummary(q)
	for _, want := range []string{"mode=corpus", "origin=phins-news-bot", "top_k=4", "2026-12-15"} {
		if !strings.Contains(got, want) {
			t.Errorf("summary %q does not mention %q", got, want)
		}
	}
	if got := retrievalSummary(nil); got != "" {
		t.Errorf("a run that read no corpus produced summary %q; the record should say nothing", got)
	}
}

func TestRetrievalSummary_CarriesNoCredential(t *testing.T) {
	// An origin is a service name and a date is a date. If a future field ever
	// carries something secret, this is where it would show up.
	q, err := resolveRetrieval(&recipes.RetrievalSpec{
		Mode:   recipes.RetrievalModeCorpus,
		Origin: "phins-news-bot",
	}, nil)
	if err != nil {
		t.Fatalf("resolveRetrieval: %v", err)
	}
	q.MinScore = 0.25
	q.MinScoreSet = true
	got := retrievalSummary(q)
	if strings.Contains(got, "key") || strings.Contains(got, "token") || strings.Contains(got, "secret") {
		t.Errorf("the summary carries something that looks like a credential: %q", got)
	}
	if !strings.Contains(got, "min_score=0.25") {
		t.Errorf("the floor is missing from %q", got)
	}
}

func TestRetrievalSpec_IsReadOffTheResolvedRecipe(t *testing.T) {
	if got := retrievalSpec(nil); got != nil {
		t.Errorf("a standard run produced a retrieval spec: %+v", got)
	}
	if got := retrievalSpec(&recipes.Resolved{}); got != nil {
		t.Errorf("a recipe-less resolution produced a retrieval spec: %+v", got)
	}
	spec := &recipes.RetrievalSpec{Mode: recipes.RetrievalModeCorpus}
	got := retrievalSpec(&recipes.Resolved{Recipe: &recipes.Recipe{Retrieval: spec}})
	if got != spec {
		t.Errorf("the recipe's spec was not read: %+v", got)
	}
}

func TestRecipeVars_ComeFromTheResolvedInputs(t *testing.T) {
	vars := recipeVars(inputs("date", "2026-12-15", "beat", "phins-news-bot"))
	if vars["date"] != "2026-12-15" || vars["beat"] != "phins-news-bot" {
		t.Errorf("vars = %v", vars)
	}
	if len(recipeVars(nil)) != 0 {
		t.Error("no inputs produced variables")
	}
}

func TestRetrievalWindowIsAFullDayInUTC(t *testing.T) {
	// The bound is stored as an instant and compared against a UTC column, so
	// the window the record shows has to be the window that was applied.
	q, err := resolveRetrieval(&recipes.RetrievalSpec{
		Mode: recipes.RetrievalModeCorpus,
		From: "2026-12-15T08:30:00Z",
	}, nil)
	if err != nil {
		t.Fatalf("resolveRetrieval: %v", err)
	}
	if q.From.Location() != time.UTC {
		t.Errorf("from is in %v, want UTC: the archive compares against a UTC column", q.From.Location())
	}
}
