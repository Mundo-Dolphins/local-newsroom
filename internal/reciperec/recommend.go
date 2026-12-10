// Package reciperec implements advisory recipe recommendation (issue
// #164): rank the recipes available to a run by how well they fit a topic,
// supplied sources, detected entity patterns and input shape, with
// transparent per-signal reasons.
//
// Core rule: RECOMMENDATION IS ADVISORY. The service never selects a
// recipe — it returns ranked candidates with confidence and reasons, and
// the caller (CLI/TUI/operator) must explicitly accept one. Prior recipe
// execution memory (v0.7) nudges confidence but can never hard-block or
// auto-choose a recipe.
package reciperec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"unicode"

	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
)

// Signal kinds.
const (
	// SignalTopicMatch: topic text overlaps the recipe's title/description.
	SignalTopicMatch = "topic-match"

	// SignalSourceDomain: supplied source URLs match the recipe's source
	// policy domains (preferred or required).
	SignalSourceDomain = "source-domain"

	// SignalEntityPattern: a detected entity name appears in the recipe's
	// text (description or research instructions).
	SignalEntityPattern = "entity-pattern"

	// SignalInputShape: the provided input values cover the recipe's
	// declared inputs (or miss required ones).
	SignalInputShape = "input-shape"

	// SignalExecutionMemory: prior execution memory for the recipe nudges
	// confidence (success up, failure down; always advisory).
	SignalExecutionMemory = "execution-memory"
)

// Signal is one weighted contribution to a candidate's confidence, with
// the human-readable reason it produced.
type Signal struct {
	// Kind is one of the Signal* constants.
	Kind string `json:"kind"`

	// Weight is the signed contribution (bounded per kind).
	Weight float64 `json:"weight"`

	// Detail explains the signal for the operator.
	Detail string `json:"detail"`
}

// Candidate is one ranked recipe recommendation.
type Candidate struct {
	// RecipeID is the recipe the candidate points at.
	RecipeID string `json:"recipe_id"`

	// Title is the recipe's display title.
	Title string `json:"title"`

	// Confidence is the clamped aggregate signal score in [0,1].
	Confidence float64 `json:"confidence"`

	// Signals are the contributing signals in kind order (deterministic).
	Signals []Signal `json:"signals"`
}

// Reasons renders the candidate's signals as human-readable reason lines.
func (c *Candidate) Reasons() []string {
	out := make([]string, 0, len(c.Signals))
	for _, s := range c.Signals {
		out = append(out, fmt.Sprintf("%s: %s (%+.2f)", s.Kind, s.Detail, s.Weight))
	}
	return out
}

// Service ranks recipes for a topic and its surrounding signals.
type Service struct {
	// Store is the optional memory store consulted for prior recipe
	// execution outcomes (nil = skip that signal; a failing query never
	// fails the recommendation).
	Store memorystore.Store
}

// New creates the service.
func New(store memorystore.Store) *Service {
	return &Service{Store: store}
}

// Input is one recommendation request.
type Input struct {
	// Topic is the run topic text.
	Topic string

	// URLs are the source URLs the run would consult.
	URLs []string

	// Entities are detected entity names (planner/discovery hints).
	Entities []string

	// ProvidedInputs maps recipe input names to the values the operator
	// provided.
	ProvidedInputs map[string]string

	// Recipes are the candidate recipe documents (non-empty).
	Recipes []*recipes.Recipe
}

// Recommend ranks the recipes for the input: deterministic, transparent
// and advisory.
func (s *Service) Recommend(_ context.Context, in Input) ([]Candidate, error) {
	if len(in.Recipes) == 0 {
		return nil, errors.New("reciperec: no recipes to rank")
	}
	topicTokens := tokens(in.Topic)
	domains := urlHosts(in.URLs)

	out := make([]Candidate, 0, len(in.Recipes))
	for _, r := range in.Recipes {
		if r == nil {
			continue
		}
		out = append(out, s.score(r, in, topicTokens, domains))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Confidence != out[j].Confidence {
			return out[i].Confidence > out[j].Confidence
		}
		return out[i].RecipeID < out[j].RecipeID
	})
	return out, nil
}

func (s *Service) score(r *recipes.Recipe, in Input, topicTokens []string, domains []string) Candidate {
	c := Candidate{RecipeID: r.ID, Title: r.Title}
	text := strings.ToLower(strings.Join([]string{r.ID, r.Title, r.Description, researchText(r)}, " "))

	// Topic match: overlap of topic tokens with the recipe text.
	if len(topicTokens) > 0 {
		matched := 0
		for _, tok := range topicTokens {
			if strings.Contains(text, tok) {
				matched++
			}
		}
		ratio := float64(matched) / float64(len(topicTokens))
		if ratio > 0 {
			w := clamp(0.4*ratio, 0, 0.4)
			c.add(SignalTopicMatch, w, fmt.Sprintf("%d of %d topic terms appear in the recipe text", matched, len(topicTokens)))
		}
	}

	// Source domains.
	if r.Source != nil {
		for _, dom := range r.Source.RequiredDomains {
			if matchDomain(domains, dom) {
				c.add(SignalSourceDomain, 0.2, fmt.Sprintf("source matches required domain %s", dom))
				break
			}
		}
		for _, dom := range r.Source.PreferredDomains {
			if matchDomain(domains, dom) {
				c.add(SignalSourceDomain, 0.1, fmt.Sprintf("source matches preferred domain %s", dom))
				break
			}
		}
		if len(r.Source.RequiredDomains) > 0 && !anyDomain(domains, r.Source.RequiredDomains) {
			c.add(SignalSourceDomain, -0.3, "supplied sources miss the recipe's required domains")
		}
	}

	// Detected entity patterns.
	entityHits := 0
	lower := strings.ToLower(text)
	for _, e := range in.Entities {
		e = strings.ToLower(strings.TrimSpace(e))
		if len(e) >= 3 && strings.Contains(lower, e) {
			entityHits++
		}
	}
	if entityHits > 0 {
		w := clamp(0.1*float64(entityHits), 0, 0.2)
		c.add(SignalEntityPattern, w, fmt.Sprintf("%d detected entities appear in the recipe text", entityHits))
	}

	// Input shape.
	if len(r.Inputs) > 0 {
		covered, missingRequired := 0, 0
		for _, req := range r.Inputs {
			_, ok := in.ProvidedInputs[req.Name]
			switch {
			case ok:
				covered++
			case req.Required:
				missingRequired++
			}
		}
		coverage := float64(covered) / float64(len(r.Inputs))
		if coverage > 0 {
			c.add(SignalInputShape, clamp(0.2*coverage, 0, 0.2), fmt.Sprintf("%d of %d declared inputs provided", covered, len(r.Inputs)))
		}
		if missingRequired > 0 {
			c.add(SignalInputShape, -0.3, fmt.Sprintf("%d required inputs not provided", missingRequired))
		}
	}

	// Prior execution memory (advisory; failures degrade gracefully).
	if s.Store != nil {
		if succ, fail, err := executionMemory(context.Background(), s.Store, r.ID); err == nil {
			switch {
			case succ > 0 && fail > 0:
				c.add(SignalExecutionMemory, clamp(0.1*float64(succ-fail), -0.2, 0.2), fmt.Sprintf("%d successful and %d failed prior executions", succ, fail))
			case succ > 0:
				c.add(SignalExecutionMemory, clamp(0.1*float64(succ), 0, 0.2), fmt.Sprintf("%d successful prior executions", succ))
			case fail > 0:
				c.add(SignalExecutionMemory, -clamp(0.1*float64(fail), 0, 0.2), fmt.Sprintf("%d failed prior executions", fail))
			}
		}
	}

	c.Confidence = clamp(c.total(), 0, 1)
	return c
}

func (c *Candidate) add(kind string, weight float64, detail string) {
	c.Signals = append(c.Signals, Signal{Kind: kind, Weight: weight, Detail: detail})
}

func (c *Candidate) total() float64 {
	sum := 0.0
	for _, s := range c.Signals {
		sum += s.Weight
	}
	return sum
}

// executionMemory counts success/failure records for a recipe in memory.
func executionMemory(ctx context.Context, store memorystore.Store, recipeID string) (succ, fail int, err error) {
	recs, err := store.Query(ctx, memorystore.Query{Kind: memory.KindRecipeExecution})
	if err != nil {
		return 0, 0, err
	}
	for _, rec := range recs {
		if rec == nil {
			continue
		}
		var v memory.RecipeExecutionRecord
		if err := json.Unmarshal(rec.Value, &v); err != nil {
			continue
		}
		if v.RecipeID != recipeID {
			continue
		}
		switch v.Outcome {
		case memory.RecipeOutcomeSuccess:
			succ++
		case memory.RecipeOutcomeFailure, memory.RecipeOutcomePartial:
			fail++
		}
	}
	return succ, fail, nil
}

// tokens extracts comparable lowercase word tokens (>= 3 chars).
func tokens(s string) []string {
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	var out []string
	seen := map[string]bool{}
	for _, w := range words {
		if len(w) < 3 || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}

// urlHosts extracts lowercase hosts from URLs.
func urlHosts(urls []string) []string {
	var out []string
	for _, u := range urls {
		if parsed, err := url.Parse(u); err == nil && parsed.Host != "" {
			out = append(out, strings.ToLower(parsed.Hostname()))
		}
	}
	return out
}

// matchDomain suffix-matches a host against a declared domain
// (".nfl.com" matches "www.nfl.com"), case-insensitive.
func matchDomain(hosts []string, domain string) bool {
	domain = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(domain), "."))
	for _, h := range hosts {
		if h == domain || strings.HasSuffix(h, "."+domain) {
			return true
		}
	}
	return false
}

func anyDomain(hosts []string, domains []string) bool {
	for _, d := range domains {
		if matchDomain(hosts, d) {
			return true
		}
	}
	return false
}

// researchText concatenates the recipe's research instruction text.
func researchText(r *recipes.Recipe) string {
	if r.Research == nil {
		return ""
	}
	parts := append([]string{r.Research.Instructions}, r.Research.RequiredFacts...)
	return strings.Join(parts, " ")
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
