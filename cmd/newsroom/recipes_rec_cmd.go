package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
	"github.com/Mundo-Dolphins/local-newsroom/internal/reciperec"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
)

// recipesRecCmd ranks the resolved recipes for a topic (issue #164). The
// ranking is advisory: it never selects a recipe, and the operator must
// accept one explicitly with `newsroom run --recipe <id>`.
type recipesRecFlags struct {
	topic  string
	urls   []string
	inputs []string
	format string
	author string
	root   string
}

var rrf recipesRecFlags

var recipesRecCmd = &cobra.Command{
	Use:   "recommend",
	Short: "Rank recipes for a topic (advisory; never auto-selects)",
	Long: `Rank the editorial recipes available to a run against a topic, the
source URLs it would consult, and the inputs the operator provided. Every
candidate carries its confidence and the signals that produced it.

Recommendation is advisory: this command never runs a recipe and never
selects one. Accept a candidate explicitly with: newsroom run --recipe <id>`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if strings.TrimSpace(rrf.topic) == "" {
			return fmt.Errorf("--topic is required")
		}
		if rrf.format != "text" && rrf.format != "json" {
			return fmt.Errorf("invalid --format %q: want text or json", rrf.format)
		}
		root, err := recipesRoot(cmd)
		if err != nil {
			return err
		}
		author, loader, err := recipesLoader(root, rrf.author)
		if err != nil {
			return err
		}
		provided := map[string]string{}
		for _, kv := range rrf.inputs {
			if kv == "" || kv == "[]" { // pflag DefValue sentinel after test resets
				continue
			}
			name, value, ok := strings.Cut(kv, "=")
			if !ok || strings.TrimSpace(name) == "" {
				return fmt.Errorf("invalid --input %q: want name=value", kv)
			}
			provided[strings.TrimSpace(name)] = value
		}
		summaries, err := loader.List(author)
		if err != nil {
			return err
		}
		var docs []*recipes.Recipe
		var ids []string
		for _, s := range summaries {
			res, err := loader.Resolve(s.ID, author)
			if err != nil || res == nil || res.Recipe == nil {
				continue // unresolvable recipes cannot be ranked
			}
			docs = append(docs, res.Recipe)
			ids = append(ids, s.ID)
		}
		if len(docs) == 0 {
			return fmt.Errorf("no resolvable recipes under %s (author layer: %q)", root, author)
		}
		// Memory is an optional advisory signal: if the store is
		// unavailable, rank without execution memory.
		var store memorystore.Store
		if st, err := memoryStore(cmd); err == nil {
			store = st
		}
		cands, err := reciperec.New(store).Recommend(context.Background(), reciperec.Input{
			Topic:          rrf.topic,
			URLs:           rrf.urls,
			ProvidedInputs: provided,
			Recipes:        docs,
		})
		if err != nil {
			return err
		}
		if rrf.format == "json" {
			return printRecJSON(cands, ids)
		}
		printRecText(cands)
		return nil
	},
}

func printRecJSON(cands []reciperec.Candidate, _ []string) error {
	data, err := json.MarshalIndent(cands, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(data))
	return nil
}

func printRecText(cands []reciperec.Candidate) {
	for i, c := range cands {
		title := c.Title
		if title == "" {
			title = c.RecipeID
		}
		fmt.Printf("%d. %s (%s)  confidence %.2f\n", i+1, title, c.RecipeID, c.Confidence)
		for _, reason := range c.Reasons() {
			fmt.Printf("   - %s\n", reason)
		}
	}
	fmt.Println("\nAdvisory ranking — accept explicitly: newsroom run --recipe <id>")
}

func init() {
	f := recipesRecCmd.Flags()
	f.StringVar(&rrf.topic, "topic", "", "topic text to rank recipes against (required)")
	f.StringArrayVar(&rrf.urls, "url", nil, "source URL the run would consult (repeatable)")
	f.StringArrayVar(&rrf.inputs, "input", nil, "input value the operator provided, name=value (repeatable)")
	f.StringVar(&rrf.format, "format", "text", "output format: text or json")
	f.StringVar(&rrf.author, "author", "", "author layer for recipe resolution")
	f.StringVar(&rrf.root, "profile-root", "", "profiles root directory")
	recipesCmd.AddCommand(recipesRecCmd)
}

var _ context.Context
