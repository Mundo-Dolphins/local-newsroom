package app

import (
	"fmt"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/corpus"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
	"github.com/Mundo-Dolphins/local-newsroom/internal/sourceimport"
)

// resolveRetrieval turns a recipe's retrieval spec into the query a run will
// ask the archive (issue #249).
//
// # Why the spec is resolved here rather than at retrieval time
//
// The templates in a spec are written against the recipe's inputs, and the
// inputs are only known once the recipe has been resolved. Rendering them at
// retrieval time would mean rendering them again on every resume, from
// whatever the resumed run happens to hold — and a run that reads a different
// day than the one it was started for is worse than a run that refuses.
//
// So the query is resolved once, recorded on the manifest, and every stage
// including a resumed one reads the same query.
//
// # Why a spec that cannot be honoured is an error
//
// A recipe that says "read the corpus" and silently reads nothing produces an
// article that looks corpus-backed and is not. The run is told instead.
func resolveRetrieval(spec *recipes.RetrievalSpec, inputs []recipes.ResolvedInput) (*corpus.Query, error) {
	if spec == nil {
		return nil, nil
	}
	switch spec.Mode {
	case "", recipes.RetrievalModeOff:
		return nil, nil
	case recipes.RetrievalModeCorpus:
	default:
		return nil, fmt.Errorf("retrieval mode %q is not supported; the recipe should have been refused at load", spec.Mode)
	}

	vars := recipeVars(inputs)
	q := &corpus.Query{TopK: spec.TopK}
	if spec.MinScore != nil {
		q.MinScore = *spec.MinScore
		q.MinScoreSet = true
	}

	// The bounds are parsed by the same code that parses a --material-ref,
	// because they are the same bounds over the same columns and a second
	// parser would eventually disagree about what "to=2026-12-15" means. The
	// rule worth inheriting is exactly that one: a bare date on the upper side
	// means the whole day, and reading it as midnight would silently drop
	// every article published after 00:00 — nearly all of them.
	ref, err := retrievalRef(spec, vars)
	if err != nil {
		return nil, err
	}
	if ref != "" {
		sel, err := sourceimport.ParseMaterialRef(ref)
		if err != nil {
			return nil, fmt.Errorf("retrieval: %w", err)
		}
		q.Origin = sel.Origin
		q.From = sel.From
		q.To = sel.EffectiveTo()
	}

	if err := q.ValidateScope(); err != nil {
		return nil, fmt.Errorf("retrieval: %w", err)
	}
	return q, nil
}

// retrievalRef renders the spec's bounds into a material reference.
//
// A reference is the format the command line, the recipe file and the manifest
// already use, so a spec that renders one is checkable against a run that could
// have been started by hand.
func retrievalRef(spec *recipes.RetrievalSpec, vars map[string]string) (string, error) {
	fields := []struct {
		field string
		key   string
		tmpl  string
	}{
		{"retrieval.origin", sourceimport.MaterialKeyOrigin, spec.Origin},
		{"retrieval.from", sourceimport.MaterialKeyFrom, spec.From},
		{"retrieval.to", sourceimport.MaterialKeyTo, spec.To},
	}
	pairs := make([]string, 0, len(fields))
	for _, f := range fields {
		v := strings.TrimSpace(recipes.RenderTemplate(f.tmpl, vars))
		if v == "" {
			continue
		}
		if strings.ContainsRune(v, '{') {
			return "", fmt.Errorf("%s still holds an unresolved placeholder %q; the recipe has no input by that name", f.field, v)
		}
		if strings.ContainsRune(v, ',') {
			return "", fmt.Errorf("%s may not contain a comma; it is a %s value, not a whole reference", f.field, f.key)
		}
		pairs = append(pairs, f.key+"="+v)
	}
	return strings.Join(pairs, ","), nil
}

// recipeVars renders the {name} variables a template may use.
func recipeVars(inputs []recipes.ResolvedInput) map[string]string {
	vars := make(map[string]string, len(inputs))
	for _, in := range inputs {
		vars[in.Name] = in.Value
	}
	return vars
}

// retrievalSpec reads the retrieval spec off a resolved recipe.
//
// A standard run has no recipe and therefore no spec: retrieval is a recipe
// decision, because it changes what the writer is shown, and a run that was
// not written as a recipe should not start reading the corpus on its own.
func retrievalSpec(resolved *recipes.Resolved) *recipes.RetrievalSpec {
	if resolved == nil || resolved.Recipe == nil {
		return nil
	}
	return resolved.Recipe.Retrieval
}

// retrievalSummary renders a resolved query for the run record.
//
// The record has to say what the run read from the archive, in a form a person
// can read in a manifest. It carries no credential: an origin is a service
// name, a date is a date, and a top-k is a number.
func retrievalSummary(q *corpus.Query) string {
	if q == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("mode=corpus")
	if q.Origin != "" {
		fmt.Fprintf(&b, ",origin=%s", q.Origin)
	}
	if !q.From.IsZero() {
		fmt.Fprintf(&b, ",from=%s", q.From.UTC().Format(time.RFC3339))
	}
	if !q.To.IsZero() {
		fmt.Fprintf(&b, ",to=%s", q.To.UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(&b, ",top_k=%d", q.TopKOrDefault())
	if q.MinScoreSet {
		fmt.Fprintf(&b, ",min_score=%g", q.MinScore)
	}
	return b.String()
}
