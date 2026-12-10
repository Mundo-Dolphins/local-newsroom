package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Mundo-Dolphins/local-newsroom/internal/analytics"
	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetdiff"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipeeval"
	"github.com/Mundo-Dolphins/local-newsroom/internal/reciperec"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
	"github.com/Mundo-Dolphins/local-newsroom/internal/tui"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workflowrun"
)

// tuiV08PageSize bounds how many dataset rows the TUI page renders: large
// datasets are paginated, never rendered in full at once.
const tuiV08PageSize = 12

// tuiStructuredApp is the tui.StructuredService implementation for the
// newsroom application (v0.8): the TUI screen is presentation-only and
// every value here is a display DTO assembled from the persisted v0.8
// artifacts (datasets, validation findings, evaluation reports, dataset
// comparisons, workflow state) and the local services (recommendation,
// analytics). It contains no business logic of its own.
type tuiStructuredApp struct {
	dataRoot string
	store    memorystore.Store // may be nil: recommendations/analytics degrade, never fail the screen
	command  *cobra.Command    // flag overrides feed the recipe resolution chain
	startRun func(ctx context.Context, intent tui.NewRunIntent) (string, error)
	topic    string // last typed recommendation topic
}

// newTuiStructuredApp builds the TUI v0.8 surface over the persisted
// artifact root, the command (recipe config chain) and — optionally — the
// memory store.
func newTuiStructuredApp(cmd *cobra.Command, dataRoot string, store memorystore.Store, startRun func(context.Context, tui.NewRunIntent) (string, error)) (*tuiStructuredApp, error) {
	dataRoot = strings.TrimSpace(dataRoot)
	if dataRoot == "" {
		return nil, fmt.Errorf("no data root: pass --data-root")
	}
	abs, err := filepath.Abs(dataRoot)
	if err != nil {
		return nil, fmt.Errorf("resolving data root: %w", err)
	}
	return &tuiStructuredApp{dataRoot: abs, store: store, command: cmd, startRun: startRun}, nil
}

// Datasets scans the artifact root for persisted datasets
// (*-dataset-<id>.json), ordered by dataset ID.
func (a *tuiStructuredApp) Datasets(ctx context.Context) ([]tui.DatasetView, error) {
	entries, err := os.ReadDir(a.dataRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil // no artifacts yet: empty screen, not an error
		}
		return nil, err
	}
	var out []tui.DatasetView
	for _, e := range entries {
		ds, ok := a.readDatasetEntry(e)
		if !ok {
			continue // unreadable artifact: skipped, never fails the screen
		}
		out = append(out, tui.DatasetView{
			ID:          ds.StableID,
			Title:       ds.Title,
			Topic:       ds.Topic,
			SchemaID:    ds.SchemaID,
			RowCount:    len(ds.Rows),
			GeneratedAt: ds.GeneratedAt.Format("2006-01-02 15:04"),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// DatasetPage returns one page of a dataset's rows.
func (a *tuiStructuredApp) DatasetPage(ctx context.Context, datasetID string, page int) (tui.DatasetPageView, error) {
	if page < 1 {
		page = 1
	}
	ds, err := a.loadDatasetByID(datasetID)
	if err != nil || ds == nil {
		return tui.DatasetPageView{Page: page, PageCount: 1}, err
	}
	pageCount := (len(ds.Rows) + tuiV08PageSize - 1) / tuiV08PageSize
	if pageCount == 0 {
		pageCount = 1
	}
	if page > pageCount {
		page = pageCount
	}
	view := tui.DatasetPageView{Page: page, PageCount: pageCount}
	start := (page - 1) * tuiV08PageSize
	for _, row := range ds.Rows[start:min(start+tuiV08PageSize, len(ds.Rows))] {
		rv := tui.DatasetRowView{RowID: row.RowID, SourceIDs: append([]string(nil), row.SourceIDs...)}
		for _, key := range sortedFieldKeys(row.Values) {
			v := row.Values[key]
			rv.Values = append(rv.Values, tui.DatasetFieldView{
				Field:     key,
				Value:     renderFieldValue(&v),
				State:     string(v.State),
				SourceIDs: append([]string(nil), v.SourceIDs...),
			})
		}
		view.Rows = append(view.Rows, rv)
	}
	return view, nil
}

// CompletenessFindings returns the persisted validation findings for one
// dataset.
func (a *tuiStructuredApp) CompletenessFindings(ctx context.Context, datasetID string) ([]tui.CompletenessFindingView, error) {
	entries, err := os.ReadDir(a.dataRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []tui.CompletenessFindingView
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "dataset-validation-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		var res contracts.DatasetValidationResult
		if !readJSONFile(filepath.Join(a.dataRoot, name), &res) {
			continue
		}
		if res.DatasetID != datasetID {
			continue
		}
		for _, f := range res.Findings {
			out = append(out, tui.CompletenessFindingView{
				Code:     string(f.Code),
				Severity: string(f.Severity),
				RowID:    f.RowID,
				FieldKey: f.FieldKey,
				Message:  f.Message,
			})
		}
	}
	return out, nil
}

// Evaluations returns the persisted recipe evaluation reports, newest
// first.
func (a *tuiStructuredApp) Evaluations(ctx context.Context) ([]tui.EvalReportView, error) {
	entries, err := os.ReadDir(a.dataRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []tui.EvalReportView
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "recipe-eval-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		var rep recipeeval.Report
		if !readJSONFile(filepath.Join(a.dataRoot, name), &rep) {
			continue
		}
		out = append(out, tui.EvalReportView{
			ID:          name,
			Total:       rep.Total,
			Passed:      rep.Passed,
			Failed:      rep.Failed,
			GeneratedAt: rep.GeneratedAt.Format("2006-01-02 15:04"),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GeneratedAt > out[j].GeneratedAt })
	return out, nil
}

// Recommendations ranks recipes for the typed topic. Advisory only: the
// result never selects or runs anything by itself.
func (a *tuiStructuredApp) Recommendations(ctx context.Context, topic string) ([]tui.RecommendationView, error) {
	a.topic = topic
	if strings.TrimSpace(topic) == "" || a.store == nil {
		return nil, nil
	}
	root, err := recipesRoot(a.command)
	if err != nil {
		return nil, nil // recipe chain unavailable: advisory section stays empty
	}
	_, loader, err := recipesLoader(root, "")
	if err != nil {
		return nil, nil
	}
	summaries, err := loader.List("")
	if err != nil {
		return nil, nil
	}
	var candidates []*recipes.Recipe
	for _, s := range summaries {
		res, err := loader.Resolve(s.ID, "")
		if err != nil || res == nil || res.Recipe == nil {
			continue
		}
		candidates = append(candidates, res.Recipe)
	}
	recs, err := reciperec.New(a.store).Recommend(ctx, reciperec.Input{Topic: topic, Recipes: candidates})
	if err != nil {
		return nil, err
	}
	var out []tui.RecommendationView
	for _, c := range recs {
		out = append(out, tui.RecommendationView{
			RecipeID:   c.RecipeID,
			Title:      c.Title,
			Confidence: c.Confidence,
			Reasons:    c.Reasons(),
		})
	}
	return out, nil
}

// RunRecommendedRecipe starts a background run for the confirmed recipe.
// The TUI only calls this after an explicit operator confirmation —
// recommendations are advisory, never auto-executed.
func (a *tuiStructuredApp) RunRecommendedRecipe(ctx context.Context, recipeID string) (string, error) {
	if a.startRun == nil {
		return "", fmt.Errorf("starting runs is not available in this workspace")
	}
	topic := strings.TrimSpace(a.topic)
	if topic == "" {
		topic = "recipe run: " + recipeID
	}
	return a.startRun(ctx, tui.NewRunIntent{Topic: topic, Recipe: recipeID})
}

// Workflows returns the persisted workflow states, most recently updated
// first.
func (a *tuiStructuredApp) Workflows(ctx context.Context) ([]tui.WorkflowRunView, error) {
	entries, err := os.ReadDir(a.dataRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []tui.WorkflowRunView
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "workflow-state-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		var st workflowrun.State
		if !readJSONFile(filepath.Join(a.dataRoot, name), &st) {
			continue
		}
		view := tui.WorkflowRunView{
			WorkflowID: st.WorkflowID,
			Overall:    st.Overall,
			Updated:    st.UpdatedAt.Format("2006-01-02 15:04"),
		}
		for id, step := range st.Steps {
			sv := tui.WorkflowStepView{ID: id}
			if step != nil {
				sv.Status = step.Status
				sv.Attempt = step.Attempt
				sv.Error = step.Error
			}
			view.Steps = append(view.Steps, sv)
		}
		sort.Slice(view.Steps, func(i, j int) bool { return view.Steps[i].ID < view.Steps[j].ID })
		out = append(out, view)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated > out[j].Updated })
	return out, nil
}

// Comparison returns the newest persisted dataset comparison.
func (a *tuiStructuredApp) Comparison(ctx context.Context) (tui.ComparisonView, error) {
	entries, err := os.ReadDir(a.dataRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return tui.ComparisonView{}, nil
		}
		return tui.ComparisonView{}, err
	}
	var newest *datasetdiff.Diff
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "dataset-diff-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		var d datasetdiff.Diff
		if !readJSONFile(filepath.Join(a.dataRoot, name), &d) {
			continue
		}
		if newest == nil || d.GeneratedAt.After(newest.GeneratedAt) {
			copy := d
			newest = &copy
		}
	}
	if newest == nil {
		return tui.ComparisonView{}, nil
	}
	view := tui.ComparisonView{
		Available: true,
		DiffID:    newest.StableID,
		SchemaID:  newest.SchemaID,
		KeyFields: newest.KeyFields,
		Added:     newest.Added,
		Removed:   newest.Removed,
		Changed:   newest.Changed,
		Unchanged: newest.Unchanged,
	}
	for i, row := range newest.Rows {
		if i >= 20 {
			break // the screen shows a bounded slice; the artifact holds all
		}
		view.Rows = append(view.Rows, tui.ComparisonRowView{Key: row.Key, Kind: row.Kind})
	}
	return view, nil
}

// AnalyticsSummary derives the analytics summary from local persisted data
// only (no external telemetry).
func (a *tuiStructuredApp) AnalyticsSummary(ctx context.Context) (tui.AnalyticsView, error) {
	if a.store == nil {
		return tui.AnalyticsView{}, nil
	}
	rep, err := analytics.Build(ctx, analytics.Input{Store: a.store, EvalDirs: []string{a.dataRoot}})
	if err != nil {
		return tui.AnalyticsView{}, err
	}
	view := tui.AnalyticsView{
		RunsTotal:               rep.RunsTotal,
		SuccessRate:             rep.SuccessRate,
		FailureRate:             rep.FailureRate,
		FinalCheckFailureRate:   rep.FinalCheckFailureRate,
		CompletenessFailureRate: rep.CompletenessFailureRate,
		AvgSourcesPerRun:        rep.AvgSourcesPerRun,
		AvgFollowUpAttempts:     rep.AvgFollowUpAttempts,
		SourceUsefulness:        rep.SourceUsefulness,
		EvalPassRate:            rep.EvalPassRate,
	}
	for _, mc := range rep.MostCorrected {
		view.MostCorrected = append(view.MostCorrected, tui.AnalyticsCorrectedView{RecipeID: mc.RecipeID, Count: mc.Count})
	}
	return view, nil
}

// loadDatasetByID finds the persisted dataset with the given stable ID.
func (a *tuiStructuredApp) loadDatasetByID(id string) (*contracts.Dataset, error) {
	if id == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(a.dataRoot)
	if err != nil {
		return nil, nil
	}
	for _, e := range entries {
		ds, ok := a.readDatasetEntry(e)
		if !ok {
			continue
		}
		if ds.StableID == id {
			return ds, nil
		}
	}
	return nil, nil
}

// readDatasetEntry parses one dataset artifact when the entry name matches
// the persisted dataset pattern.
func (a *tuiStructuredApp) readDatasetEntry(e os.DirEntry) (*contracts.Dataset, bool) {
	name := e.Name()
	// Validation artifacts embed the dataset ID in their name, so match the
	// pattern precisely and confirm the parsed document is a dataset.
	if strings.HasPrefix(name, "dataset-validation-") || !strings.Contains(name, "-dataset-") || !strings.HasSuffix(name, ".json") {
		return nil, false
	}
	var ds contracts.Dataset
	if !readJSONFile(filepath.Join(a.dataRoot, name), &ds) {
		return nil, false
	}
	if !strings.HasPrefix(ds.StableID, "dataset-") {
		return nil, false
	}
	return &ds, true
}

// readJSONFile reads and parses one artifact file; unreadable or invalid
// artifacts are skipped, never fatal to the screen.
func readJSONFile(path string, out any) bool {
	data, err := os.ReadFile(path) // #nosec G304 -- operator-supplied artifact root, fixed name pattern.
	if err != nil {
		return false
	}
	return json.Unmarshal(data, out) == nil
}

// sortedFieldKeys returns the field keys in deterministic order.
func sortedFieldKeys(values map[string]contracts.FieldValue) []string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// renderFieldValue renders a field value for display (presentation only;
// the same shapes the dataset contracts define).
func renderFieldValue(v *contracts.FieldValue) string {
	switch v.State {
	case contracts.FieldValueStateUnknown, contracts.FieldValueStateEmpty:
		return ""
	}
	switch {
	case v.Text != nil:
		return *v.Text
	case v.Number != nil:
		return fmt.Sprintf("%g", *v.Number)
	case v.Boolean != nil:
		return fmt.Sprintf("%t", *v.Boolean)
	case v.Date != nil:
		return v.Date.Format("2006-01-02")
	case v.Entity != nil:
		return v.Entity.Kind + ":" + v.Entity.Name
	case v.Ref != nil:
		return string(v.Ref.Kind) + ":" + v.Ref.ID
	case len(v.Items) > 0:
		parts := make([]string, 0, len(v.Items))
		for i := range v.Items {
			parts = append(parts, renderFieldValue(&v.Items[i]))
		}
		return strings.Join(parts, ",")
	}
	return ""
}

// memoryForTui exposes the memory store for the v0.8 surface (nil-safe):
// the analytics surface reads recipe execution and editorial feedback
// records from the same local store the memory screen uses.
func memoryForTui(mem *tuiMemoryApp) memorystore.Store {
	if mem == nil {
		return nil
	}
	return mem.store
}
