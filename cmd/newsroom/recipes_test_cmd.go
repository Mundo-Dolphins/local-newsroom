package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Mundo-Dolphins/local-newsroom/internal/recipeeval"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
)

// recipesTestCmd runs the v0.8 recipe evaluation cases (issue #163):
// `newsroom recipes test [id]`. Cases are YAML documents under
// <recipes-root>/common/evals/ (and <recipes-root>/authors/<author>/evals/
// when an author layer resolves). The command is CI-friendly: deterministic,
// offline (structural case/recipe consistency plus optional recorded-result
// replay via --replay), machine-readable via --format json, and it exits
// non-zero when any case fails.
var recipesTestCmd = &cobra.Command{
	Use:   "test [recipe-id]",
	Short: "Run the recipe evaluation cases",
	Long: `Run the offline evaluation cases for editorial recipes.

Without an id, every discovered case runs. With an id, only that
recipe's cases run. Each case is checked two ways:

  1. structural consistency against the resolved recipe (inputs, dataset
     declarations, blueprint roles) — always, offline;
  2. behavior assertions against a recorded result (--replay dir holding
     one recorded-result JSON per case id).

Exits non-zero when any case fails; --format json prints the
machine-readable evaluation report.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id := ""
		if len(args) == 1 {
			id = args[0]
		}
		return runRecipesTest(cmd, id)
	},
}

// recipesTestFlags are the `recipes test` command flags.
type recipesTestFlags struct {
	format    string
	replayDir string
	baseline  string
	outputDir string
}

var rtf recipesTestFlags

func init() {
	f := recipesTestCmd.Flags()
	f.StringVar(&rtf.format, "format", "text", "output format: text or json")
	f.StringVar(&rtf.replayDir, "replay", "", "directory of recorded results (one JSON per case id) for behavior evaluation")
	f.StringVar(&rtf.baseline, "baseline", "", "previous evaluation report JSON to compare against (regression detection)")
	f.StringVar(&rtf.outputDir, "output-dir", "", "persist the evaluation report as a JSON artifact in this directory")
	recipesCmd.AddCommand(recipesTestCmd)
}

// evalFinding categories for the text summary.
const (
	categoryCompleteness = "completeness"
	categoryProvenance   = "provenance"
	categoryUnits        = "output units"
	categoryConstraints  = "recipe constraints"
	categoryOther        = "other"
)

func runRecipesTest(cmd *cobra.Command, recipeID string) error {
	if rtf.format != "text" && rtf.format != "json" {
		return fmt.Errorf("--format must be text or json, got %q", rtf.format)
	}
	start := time.Now()
	root, err := recipesRoot(cmd)
	if err != nil {
		return err
	}
	author, loader, err := recipesLoader(root, rc.author)
	if err != nil {
		return err
	}
	cases, err := loadEvalCases(root, author, recipeID)
	if err != nil {
		return err
	}
	if len(cases) == 0 {
		msg := fmt.Sprintf("No evaluation cases found under %s (author layer: %q). Cases are YAML documents in common/evals/ or authors/<author>/evals/.", root, author)
		if rtf.format == "json" {
			return printEvalJSON(&recipeeval.Report{})
		}
		fmt.Println(msg)
		return nil
	}

	results, err := evaluateCases(cmd, loader, cases)
	if err != nil {
		return err
	}
	report := &recipeeval.Report{Cases: results, Total: len(results)}
	for _, cr := range results {
		if cr.Passed {
			report.Passed++
		} else {
			report.Failed++
		}
	}
	if report.Total > 0 {
		report.PassRate = float64(report.Passed) / float64(report.Total)
	}
	report.DurationMs = time.Since(start).Milliseconds()

	if rtf.format == "json" {
		if err := printEvalJSON(report); err != nil {
			return err
		}
		if report.Failed > 0 {
			return fmt.Errorf("%d of %d evaluation cases failed", report.Failed, report.Total)
		}
		return nil
	}
	printEvalText(report, rtf.baseline)
	if rtf.outputDir != "" {
		path, err := recipeeval.PersistReport(report, rtf.outputDir)
		if err != nil {
			return err
		}
		fmt.Printf("Report persisted: %s\n", path)
	}
	if report.Failed > 0 {
		return fmt.Errorf("%d of %d evaluation cases failed", report.Failed, report.Total)
	}
	return nil
}

// loadEvalCases discovers the case documents under the recipes root
// (common evals/ plus the author layer's evals/ when an author resolves)
// and filters by recipe id.
func loadEvalCases(root, author, recipeID string) ([]recipeeval.Case, error) {
	var dirs []string
	common := filepath.Join(root, "common", "evals")
	if st, err := os.Stat(common); err == nil && st.IsDir() {
		dirs = append(dirs, common)
	}
	if author != "" {
		authDir := filepath.Join(root, "authors", author, "evals")
		if st, err := os.Stat(authDir); err == nil && st.IsDir() {
			dirs = append(dirs, authDir)
		}
	}
	var cases []recipeeval.Case
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("reading eval dir %s: %w", dir, err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if ext != ".yaml" && ext != ".yml" {
				continue
			}
			// #nosec G304 -- path is built from the operator-supplied recipes
			// root plus directory entries; read-only inspection.
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				return nil, fmt.Errorf("reading %s: %w", e.Name(), err)
			}
			parsed, err := recipeeval.ParseCases(data)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", filepath.Join(dir, e.Name()), err)
			}
			cases = append(cases, parsed...)
		}
	}
	if recipeID != "" {
		var filtered []recipeeval.Case
		for _, c := range cases {
			if c.RecipeID == recipeID {
				filtered = append(filtered, c)
			}
		}
		cases = filtered
	}
	sort.SliceStable(cases, func(i, j int) bool { return cases[i].ID < cases[j].ID })
	return cases, nil
}

// evaluateCases runs the structural consistency checks against the resolved
// recipes and, when a replay directory is configured, the behavior
// assertions against the recorded results.
func evaluateCases(cmd *cobra.Command, loader *recipes.Loader, cases []recipeeval.Case) ([]recipeeval.CaseResult, error) {
	resolved := map[string]*recipes.Recipe{}
	out := make([]recipeeval.CaseResult, 0, len(cases))
	for _, c := range cases {
		cr := recipeeval.CaseResult{CaseID: c.ID, RecipeID: c.RecipeID}
		if _, ok := resolved[c.RecipeID]; !ok {
			r, err := loader.Resolve(c.RecipeID, "")
			if err != nil {
				cr.Findings = append(cr.Findings, recipeeval.Finding{Code: "case-recipe-unresolved", Ref: c.RecipeID, Message: err.Error()})
				resolved[c.RecipeID] = nil
			} else {
				resolved[c.RecipeID] = r.Recipe
			}
		}
		cr.Findings = append(cr.Findings, checkCaseConsistency(c, resolved[c.RecipeID])...)
		if rtf.replayDir != "" {
			findings, err := replayFindings(rtf.replayDir, c)
			if err != nil {
				return nil, err
			}
			cr.Findings = append(cr.Findings, findings...)
		}
		sort.Slice(cr.Findings, func(i, j int) bool {
			if cr.Findings[i].Code != cr.Findings[j].Code {
				return cr.Findings[i].Code < cr.Findings[j].Code
			}
			return cr.Findings[i].Ref < cr.Findings[j].Ref
		})
		cr.Passed = len(cr.Findings) == 0
		out = append(out, cr)
	}
	return out, nil
}

// checkCaseConsistency asserts the case's fixtures match the resolved
// recipe: known inputs, every required input covered, declared datasets
// and fields, and blueprint roles. It is LLM-free and deterministic.
func checkCaseConsistency(c recipeeval.Case, recipe *recipes.Recipe) []recipeeval.Finding {
	if recipe == nil {
		return nil // already flagged as unresolved
	}
	var out []recipeeval.Finding

	declared := map[string]bool{}
	required := map[string]bool{}
	for _, in := range recipe.Inputs {
		declared[in.Name] = true
		if in.Required {
			required[in.Name] = true
		}
	}
	provided := map[string]bool{}
	names := make([]string, 0, len(c.Inputs))
	for name := range c.Inputs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		provided[name] = true
		if !declared[name] {
			out = append(out, recipeeval.Finding{Code: "case-input-unknown", Ref: name, Message: "the recipe does not declare this input"})
		}
	}
	reqNames := make([]string, 0, len(required))
	for name := range required {
		reqNames = append(reqNames, name)
	}
	sort.Strings(reqNames)
	for _, name := range reqNames {
		if !provided[name] {
			out = append(out, recipeeval.Finding{Code: "case-input-missing", Ref: name, Message: "the case does not provide a required recipe input"})
		}
	}

	datasets := map[string]*recipes.DatasetSpec{}
	for i := range recipe.Datasets {
		datasets[recipe.Datasets[i].ID] = &recipe.Datasets[i]
	}
	for _, want := range c.Expect.Datasets {
		spec, ok := datasets[want.ID]
		if !ok {
			out = append(out, recipeeval.Finding{Code: "case-dataset-unknown", Ref: want.ID, Message: "the recipe does not declare this dataset"})
			continue
		}
		fields := map[string]bool{}
		for _, f := range spec.Fields {
			fields[f.Key] = true
		}
		for _, key := range want.RequiredFields {
			if !fields[key] {
				out = append(out, recipeeval.Finding{Code: "case-field-unknown", Ref: want.ID + "/" + key, Message: "the dataset does not declare this field"})
			}
		}
	}

	if recipe.Blueprint != nil {
		roles := map[string]bool{}
		for _, u := range recipe.Blueprint.Units {
			roles[u.Role] = true
		}
		for _, want := range c.Expect.Units.Roles {
			if !roles[want.Role] {
				out = append(out, recipeeval.Finding{Code: "case-role-unknown", Ref: want.Role, Message: "the blueprint does not declare this unit role"})
			}
		}
	}
	return out
}

// replayFindings evaluates one case against its recorded result.
func replayFindings(dir string, c recipeeval.Case) ([]recipeeval.Finding, error) {
	path := filepath.Join(dir, c.ID+".json")
	// #nosec G304 -- path is operator-supplied replay dir + validated case ID.
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []recipeeval.Finding{{Code: recipeeval.CodeExecutorFailed, Ref: c.ID, Message: "no recorded result for this case in the replay directory"}}, nil
		}
		return nil, fmt.Errorf("reading recorded result %s: %w", path, err)
	}
	var res recipeeval.ExecuteResult
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, fmt.Errorf("parsing recorded result %s: %w", path, err)
	}
	return recipeeval.CheckResult(c, &res), nil
}

// printEvalJSON prints the machine-readable report.
func printEvalJSON(r *recipeeval.Report) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding report: %w", err)
	}
	fmt.Println(string(data))
	return nil
}

// printEvalText renders the human summary: case outcomes, failure
// categories, totals and regressions vs the baseline when available.
func printEvalText(r *recipeeval.Report, baseline string) {
	for _, c := range r.Cases {
		status := "PASS"
		if !c.Passed {
			status = "FAIL"
		}
		fmt.Printf("%s  %s (%s)  %dms\n", status, c.CaseID, c.RecipeID, c.DurationMs)
		counts := map[string]int{}
		for _, f := range c.Findings {
			counts[findingCategory(f.Code)]++
		}
		if len(counts) > 0 {
			var parts []string
			for _, cat := range []string{categoryCompleteness, categoryProvenance, categoryUnits, categoryConstraints, categoryOther} {
				if n := counts[cat]; n > 0 {
					parts = append(parts, fmt.Sprintf("%d %s", n, cat))
				}
			}
			fmt.Printf("      failures: %s\n", strings.Join(parts, ", "))
		}
		for _, f := range c.Findings {
			ref := f.Ref
			if ref != "" {
				ref = " [" + ref + "]"
			}
			fmt.Printf("      - %s%s: %s\n", f.Code, ref, f.Message)
		}
	}
	fmt.Printf("\n%d/%d cases passed (%.0f%%) in %dms\n", r.Passed, r.Total, r.PassRate*100, r.DurationMs)
	if baseline != "" {
		printEvalRegressions(r, baseline)
	}
}

func findingCategory(code string) string {
	switch {
	case strings.HasPrefix(code, "dataset-"):
		return categoryCompleteness
	case strings.Contains(code, "citation"), strings.Contains(code, "provenance"), strings.Contains(code, "uncited"), strings.Contains(code, "fabricated"):
		return categoryProvenance
	case strings.HasPrefix(code, "unit-"), code == recipeeval.CodeOutputUnitCount:
		return categoryUnits
	case strings.HasPrefix(code, "case-"):
		return categoryConstraints
	default:
		return categoryOther
	}
}

// printEvalRegressions compares the report against a previous baseline
// report: cases that passed before but fail now are regressions.
func printEvalRegressions(r *recipeeval.Report, baseline string) {
	// #nosec G304 -- path is operator-supplied (--baseline flag); read-only.
	data, err := os.ReadFile(baseline)
	if err != nil {
		fmt.Printf("baseline %s: %v (skipping regression comparison)\n", baseline, err)
		return
	}
	var prev recipeeval.Report
	if err := json.Unmarshal(data, &prev); err != nil {
		fmt.Printf("baseline %s: unparsable report (skipping regression comparison)\n", baseline)
		return
	}
	prevState := map[string]bool{}
	for _, c := range prev.Cases {
		prevState[c.CaseID] = c.Passed
	}
	var regressions, fixed []string
	for _, c := range r.Cases {
		was, ok := prevState[c.CaseID]
		if !ok {
			continue
		}
		switch {
		case was && !c.Passed:
			regressions = append(regressions, c.CaseID)
		case !was && c.Passed:
			fixed = append(fixed, c.CaseID)
		}
	}
	if len(regressions) == 0 {
		fmt.Println("regressions vs baseline: none")
	} else {
		fmt.Printf("regressions vs baseline: %s\n", strings.Join(regressions, ", "))
	}
	if len(fixed) > 0 {
		fmt.Printf("newly passing: %s\n", strings.Join(fixed, ", "))
	}
}
