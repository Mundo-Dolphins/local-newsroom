package tui

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/charmbracelet/bubbletea"
)

// fakeStructuredService is a scripted StructuredService for tests.
type fakeStructuredService struct {
	mu        sync.Mutex
	datasets  []DatasetView
	page      DatasetPageView
	pageErr   error
	findings  []CompletenessFindingView
	evals     []EvalReportView
	recs      []RecommendationView
	recErr    error
	recTopics []string
	runs      []string // recipe IDs the confirmed action ran
	runErr    error
	workflows []WorkflowRunView
	comp      ComparisonView
	analytics AnalyticsView
}

func (f *fakeStructuredService) Datasets(context.Context) ([]DatasetView, error) {
	return f.datasets, nil
}

func (f *fakeStructuredService) DatasetPage(_ context.Context, _ string, page int) (DatasetPageView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.page
	p.Page = page
	return p, f.pageErr
}

func (f *fakeStructuredService) CompletenessFindings(context.Context, string) ([]CompletenessFindingView, error) {
	return f.findings, nil
}

func (f *fakeStructuredService) Evaluations(context.Context) ([]EvalReportView, error) {
	return f.evals, nil
}

func (f *fakeStructuredService) Recommendations(_ context.Context, topic string) ([]RecommendationView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recTopics = append(f.recTopics, topic)
	return f.recs, f.recErr
}

func (f *fakeStructuredService) RunRecommendedRecipe(_ context.Context, recipeID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, recipeID)
	if f.runErr != nil {
		return "", f.runErr
	}
	return "run-42", nil
}

func (f *fakeStructuredService) Workflows(context.Context) ([]WorkflowRunView, error) {
	return f.workflows, nil
}

func (f *fakeStructuredService) Comparison(context.Context) (ComparisonView, error) {
	return f.comp, nil
}

func (f *fakeStructuredService) AnalyticsSummary(context.Context) (AnalyticsView, error) {
	return f.analytics, nil
}

func newTestStructuredModel(svc Service, v08 StructuredService) Model {
	m := NewWithStructured(svc, nil, nil, v08)
	m, _ = m.Update(keyNameMsg("d"))
	if load := m.v08ReloadCurrent(); load != nil {
		m, _ = m.Update(load())
	}
	return m
}

// applyCmd applies a key and delivers the returned command's message (the
// plain apply helper drops commands).
func applyCmd(t *testing.T, m Model, msg tea.Msg) Model {
	t.Helper()
	next, cmd := m.Update(msg)
	m = next
	if cmd != nil {
		m, _ = m.Update(cmd())
	}
	return m
}

func loadV08(m Model) Model {
	if load := m.loadV08Section(m.v08Section); load != nil {
		m, _ = m.Update(load())
	}
	return m
}

func TestStructuredEntryAndDatasets(t *testing.T) {
	v08 := &fakeStructuredService{
		datasets: []DatasetView{
			{ID: "dataset-a", Title: "Weekly workouts", RowCount: 3, GeneratedAt: "2025-03-01 10:00"},
			{ID: "dataset-b", Title: "Game stats", RowCount: 1, GeneratedAt: "2025-03-02 10:00"},
		},
		page: DatasetPageView{PageCount: 1, Rows: []DatasetRowView{{RowID: "r1", Values: []DatasetFieldView{{Field: "player", Value: "Ada", State: "present", SourceIDs: []string{"src-1"}}}}}},
	}
	m := newTestStructuredModel(newFakeService(), v08)
	if m.screen != screenStructured {
		t.Fatalf("screen = %v, want screenStructured", m.screen)
	}
	out, err := safeView(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"dataset-a", "dataset-b", "Weekly workouts", "player", "Ada"} {
		if !strings.Contains(out, want) {
			t.Errorf("view missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "provenance:") {
		t.Error("provenance rendered without the on-demand toggle")
	}

	// "p" reveals provenance on demand.
	m = apply(t, m, keyNameMsg("p"))
	out, _ = safeView(m)
	if !strings.Contains(out, "provenance: src-1") {
		t.Errorf("provenance toggle failed:\n%s", out)
	}
}

func TestStructuredNoEntryWithoutService(t *testing.T) {
	m := newTestModel(newFakeService())
	m, _ = m.Update(keyNameMsg("d"))
	if m.screen != screenList {
		t.Fatalf("screen = %v, want screenList (no v0.8 surface)", m.screen)
	}
	if !strings.Contains(m.status, "not available") {
		t.Errorf("status = %q, want availability note", m.status)
	}
}

func TestStructuredPagination(t *testing.T) {
	v08 := &fakeStructuredService{
		datasets: []DatasetView{{ID: "dataset-a", RowCount: 30}},
		page:     DatasetPageView{PageCount: 3, Rows: []DatasetRowView{{RowID: "r1"}}},
	}
	m := newTestStructuredModel(newFakeService(), v08)
	if m.v08PageNum != 1 {
		t.Fatalf("page = %d, want 1", m.v08PageNum)
	}
	m = apply(t, m, keyNameMsg("]"))
	m = loadV08(m)
	if m.v08PageNum != 2 || m.v08Page.Page != 2 {
		t.Errorf("page = %d (view %d), want 2", m.v08PageNum, m.v08Page.Page)
	}
	// Clamped at the last page.
	m = apply(t, m, keyNameMsg("]"))
	m = loadV08(m)
	m = apply(t, m, keyNameMsg("]"))
	m = loadV08(m)
	if m.v08PageNum != 3 {
		t.Errorf("page = %d, want clamp at 3", m.v08PageNum)
	}
	m = apply(t, m, keyNameMsg("["))
	m = loadV08(m)
	if m.v08PageNum != 2 {
		t.Errorf("page = %d, want back to 2", m.v08PageNum)
	}
}

func TestStructuredDatasetFilter(t *testing.T) {
	v08 := &fakeStructuredService{
		datasets: []DatasetView{
			{ID: "dataset-a", Title: "Weekly workouts"},
			{ID: "dataset-b", Title: "Game stats"},
		},
		page: DatasetPageView{PageCount: 1},
	}
	m := newTestStructuredModel(newFakeService(), v08)
	m = apply(t, m, keyNameMsg("/"), keyR("game"), keyNameMsg("enter"))
	m = loadV08(m)
	list := m.v08FilteredDatasets()
	if len(list) != 1 || list[0].ID != "dataset-b" {
		t.Errorf("filtered = %+v", list)
	}
}

func TestStructuredRecommendationRequiresConfirmation(t *testing.T) {
	v08 := &fakeStructuredService{
		recs: []RecommendationView{{RecipeID: "player-workouts", Title: "Workouts", Confidence: 0.9, Reasons: []string{"topic match"}}},
	}
	m := newTestStructuredModel(newFakeService(), v08)

	// Move to the recommendations section.
	for range 3 {
		m = apply(t, m, keyNameMsg("tab"))
	}
	if m.v08Section != v08RecsSection {
		t.Fatalf("section = %v, want recs", m.v08Section)
	}
	m = loadV08(m)

	// Enter arms the confirmation — nothing runs yet.
	m = apply(t, m, keyNameMsg("enter"))
	if m.confirm == nil || m.confirm.kind != confirmRunRecipe {
		t.Fatalf("confirm = %+v, want the run-recipe modal", m.confirm)
	}
	if len(v08.runs) != 0 {
		t.Fatal("recipe ran without confirmation")
	}
	out, _ := safeView(m)
	if !strings.Contains(out, "Run recipe player-workouts?") {
		t.Errorf("modal missing:\n%s", out)
	}

	// Declining runs nothing.
	m = apply(t, m, keyNameMsg("n"))
	if len(v08.runs) != 0 || m.confirm != nil {
		t.Errorf("decline failed: runs=%v confirm=%+v", v08.runs, m.confirm)
	}

	// Confirming runs exactly the selected recipe and returns to the list.
	m = apply(t, m, keyNameMsg("enter"))
	m = applyCmd(t, m, keyNameMsg("y"))
	if len(v08.runs) != 1 || v08.runs[0] != "player-workouts" {
		t.Fatalf("runs = %v", v08.runs)
	}
	if m.screen != screenList {
		t.Errorf("screen = %v, want screenList after the confirmed start", m.screen)
	}
	if !strings.Contains(m.status, "run-42") {
		t.Errorf("status = %q, want the started run id", m.status)
	}
}

func TestStructuredRunError(t *testing.T) {
	v08 := &fakeStructuredService{
		recs:   []RecommendationView{{RecipeID: "r1"}},
		runErr: errors.New("runner busy"),
	}
	m := newTestStructuredModel(newFakeService(), v08)
	for range 3 {
		m = apply(t, m, keyNameMsg("tab"))
	}
	m = loadV08(m)
	m = apply(t, m, keyNameMsg("enter"))
	m = applyCmd(t, m, keyNameMsg("y"))
	if !strings.Contains(m.err, "runner busy") {
		t.Errorf("err = %q", m.err)
	}
}

func TestStructuredTopicRanking(t *testing.T) {
	v08 := &fakeStructuredService{
		recs: []RecommendationView{{RecipeID: "player-workouts", Confidence: 0.8}},
	}
	m := newTestStructuredModel(newFakeService(), v08)
	for range 3 {
		m = apply(t, m, keyNameMsg("tab"))
	}
	m = apply(t, m, keyNameMsg("/"), keyR("workout logs"), keyNameMsg("enter"))
	m = loadV08(m)
	if len(v08.recTopics) == 0 || v08.recTopics[len(v08.recTopics)-1] != "workout logs" {
		t.Errorf("topics = %v", v08.recTopics)
	}
	out, _ := safeView(m)
	if !strings.Contains(out, "advisory") || !strings.Contains(out, "player-workouts") {
		t.Errorf("ranking missing:\n%s", out)
	}
}

func TestStructuredRemainingSections(t *testing.T) {
	v08 := &fakeStructuredService{
		datasets: []DatasetView{{ID: "dataset-a", Title: "Weekly workouts"}},
		findings: []CompletenessFindingView{{Code: "missing-required", Severity: "error", RowID: "r1", FieldKey: "week", Message: "required field missing"}},
		evals:    []EvalReportView{{ID: "recipe-eval-x.json", Total: 4, Passed: 3, Failed: 1, GeneratedAt: "2025-03-01 10:00"}},
		workflows: []WorkflowRunView{{WorkflowID: "workflow-abc", Overall: "partial", Updated: "2025-03-02 10:00",
			Steps: []WorkflowStepView{{ID: "gather", Status: "passed"}, {ID: "write", Status: "failed", Attempt: 2, Error: "gate"}}}},
		comp: ComparisonView{Available: true, DiffID: "dataset-diff-x", KeyFields: []string{"player"}, Added: 1, Removed: 0, Changed: 2, Unchanged: 5,
			Rows: []ComparisonRowView{{Key: "Ada", Kind: "changed"}, {Key: "Cy", Kind: "added"}}},
		analytics: AnalyticsView{RunsTotal: 3, SuccessRate: 0.66, FailureRate: 0.33, EvalPassRate: 0.75,
			MostCorrected: []AnalyticsCorrectedView{{RecipeID: "player-workouts", Count: 2}}},
	}
	m := newTestStructuredModel(newFakeService(), v08)

	// findings
	m = apply(t, m, keyNameMsg("tab"))
	m = loadV08(m)
	out, _ := safeView(m)
	if !strings.Contains(out, "missing-required") || !strings.Contains(out, "week") {
		t.Errorf("findings missing:\n%s", out)
	}

	// evaluations
	m = apply(t, m, keyNameMsg("tab"))
	m = loadV08(m)
	out, _ = safeView(m)
	if !strings.Contains(out, "recipe-eval-x.json") || !strings.Contains(out, "3/4") {
		t.Errorf("evals missing:\n%s", out)
	}

	// workflows (section index 4)
	m = apply(t, m, keyNameMsg("tab"), keyNameMsg("tab"))
	m = loadV08(m)
	out, _ = safeView(m)
	if !strings.Contains(out, "workflow-abc") || !strings.Contains(out, "gate") || !strings.Contains(out, "attempt 2") {
		t.Errorf("workflows missing:\n%s", out)
	}

	// trends
	m = apply(t, m, keyNameMsg("tab"))
	m = loadV08(m)
	out, _ = safeView(m)
	for _, want := range []string{"dataset-diff-x", "+1 added", "~2 changed", "never infers causality"} {
		if !strings.Contains(out, want) {
			t.Errorf("trends missing %q:\n%s", want, out)
		}
	}

	// analytics
	m = apply(t, m, keyNameMsg("tab"))
	m = loadV08(m)
	out, _ = safeView(m)
	for _, want := range []string{"runs: 3", "player-workouts: 2", "no telemetry"} {
		if !strings.Contains(out, want) {
			t.Errorf("analytics missing %q:\n%s", want, out)
		}
	}
}

func TestStructuredEmptySections(t *testing.T) {
	m := newTestStructuredModel(newFakeService(), &fakeStructuredService{})
	for i, want := range []string{"no persisted datasets", "select a dataset first", "no persisted evaluation", "advisory", "no persisted workflow", "no persisted dataset comparison"} {
		m = loadV08(m)
		out, _ := safeView(m)
		if !strings.Contains(out, want) {
			t.Errorf("section %d missing %q:\n%s", i, want, out)
		}
		if i < 5 {
			m = apply(t, m, keyNameMsg("tab"))
		}
	}
}

func TestStructuredEscBackToList(t *testing.T) {
	m := newTestStructuredModel(newFakeService(), &fakeStructuredService{})
	m = apply(t, m, keyNameMsg("esc"))
	if m.screen != screenList {
		t.Errorf("screen = %v, want screenList", m.screen)
	}
}

func TestStructuredStaleLoadIgnored(t *testing.T) {
	v08 := &fakeStructuredService{datasets: []DatasetView{{ID: "dataset-a"}}}
	m := newTestStructuredModel(newFakeService(), v08)
	stale := v08LoadedMsg{section: v08EvalsSection, evals: []EvalReportView{{ID: "late.json"}}}
	m, _ = m.Update(stale)
	if len(m.v08Evals) != 0 {
		t.Error("stale section load applied")
	}
}
