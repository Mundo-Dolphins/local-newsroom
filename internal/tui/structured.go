package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbletea"
)

// ---------------------------------------------------------------------------
// Structured data & recipe intelligence surface (v0.8)
//
// The v0.8 screen is presentation-only: every value shown is produced by a
// StructuredService implementation in the application layer (which delegates
// to the persisted artifacts and services: contracts datasets, validation
// findings, recipe evaluation reports, recommendations, workflow state,
// dataset comparisons, analytics). This package holds the interface, the
// display DTOs, and the Model/rendering state machine — no business logic.
//
// Safety: recommendations are ADVISORY — starting a run from a candidate
// always goes through an explicit yes/no confirmation modal.
// ---------------------------------------------------------------------------

// StructuredService is the capability the v0.8 screen may use.
// Implementations live in the application layer; the TUI only renders the
// display DTOs.
type StructuredService interface {
	// Datasets returns the persisted structured datasets, newest first.
	Datasets(ctx context.Context) ([]DatasetView, error)

	// DatasetPage returns one page of a dataset's rows (page is 1-based).
	// Large datasets are never rendered in full at once.
	DatasetPage(ctx context.Context, datasetID string, page int) (DatasetPageView, error)

	// CompletenessFindings returns the validation findings for one
	// dataset (empty when the dataset has no persisted validation).
	CompletenessFindings(ctx context.Context, datasetID string) ([]CompletenessFindingView, error)

	// Evaluations returns the persisted recipe evaluation reports, newest
	// first.
	Evaluations(ctx context.Context) ([]EvalReportView, error)

	// Recommendations ranks recipes for the typed topic. Advisory only:
	// this never selects or runs anything by itself.
	Recommendations(ctx context.Context, topic string) ([]RecommendationView, error)

	// RunRecommendedRecipe starts a run for the confirmed recipe. The TUI
	// only calls this after an explicit operator confirmation.
	RunRecommendedRecipe(ctx context.Context, recipeID string) (string, error)

	// Workflows returns the persisted multi-recipe workflow states, most
	// recently updated first.
	Workflows(ctx context.Context) ([]WorkflowRunView, error)

	// Comparison returns the newest persisted dataset comparison.
	Comparison(ctx context.Context) (ComparisonView, error)

	// AnalyticsSummary returns the local editorial analytics summary
	// (no external telemetry).
	AnalyticsSummary(ctx context.Context) (AnalyticsView, error)
}

// DatasetView is one persisted dataset as displayed.
type DatasetView struct {
	ID          string
	Title       string
	Topic       string
	SchemaID    string
	RowCount    int
	GeneratedAt string
}

// DatasetRowView is one dataset row as displayed. Values keeps field order
// stable; Provenance (per-field source IDs) renders only on demand.
type DatasetRowView struct {
	RowID     string
	Values    []DatasetFieldView
	SourceIDs []string
}

// DatasetFieldView is one field of a dataset row.
type DatasetFieldView struct {
	Field     string
	Value     string
	State     string
	SourceIDs []string
}

// DatasetPageView is one page of dataset rows.
type DatasetPageView struct {
	Page      int
	PageCount int
	Rows      []DatasetRowView
}

// CompletenessFindingView is one validation finding as displayed.
type CompletenessFindingView struct {
	Code     string
	Severity string
	RowID    string
	FieldKey string
	Message  string
}

// EvalReportView is one persisted recipe evaluation report.
type EvalReportView struct {
	ID          string
	Total       int
	Passed      int
	Failed      int
	GeneratedAt string
}

// RecommendationView is one advisory recipe candidate.
type RecommendationView struct {
	RecipeID   string
	Title      string
	Confidence float64
	Reasons    []string
}

// WorkflowStepView is one child step of a workflow run.
type WorkflowStepView struct {
	ID      string
	Status  string
	Attempt int
	Error   string
}

// WorkflowRunView is one persisted workflow run.
type WorkflowRunView struct {
	WorkflowID string
	Overall    string
	Updated    string
	Steps      []WorkflowStepView
}

// ComparisonRowView is one row outcome of a dataset comparison.
type ComparisonRowView struct {
	Key  string
	Kind string
}

// ComparisonView is the newest persisted dataset comparison.
type ComparisonView struct {
	Available bool
	DiffID    string
	SchemaID  string
	KeyFields []string
	Added     int
	Removed   int
	Changed   int
	Unchanged int
	Rows      []ComparisonRowView
}

// AnalyticsCorrectedView is one entry of the most-corrected leaderboard.
type AnalyticsCorrectedView struct {
	RecipeID string
	Count    int
}

// AnalyticsView is the editorial analytics summary.
type AnalyticsView struct {
	RunsTotal               int
	SuccessRate             float64
	FailureRate             float64
	FinalCheckFailureRate   float64
	CompletenessFailureRate float64
	AvgSourcesPerRun        float64
	AvgFollowUpAttempts     float64
	SourceUsefulness        float64
	MostCorrected           []AnalyticsCorrectedView
	EvalPassRate            float64
}

// v08Section is one section of the v0.8 screen.
type v08Section int

const (
	v08DatasetsSection v08Section = iota
	v08FindingsSection
	v08EvalsSection
	v08RecsSection
	v08WorkflowsSection
	v08TrendsSection
	v08AnalyticsSection
	v08SectionCount
)

// v08SectionNames renders the section bar.
var v08SectionNames = []string{"datasets", "findings", "evaluations", "recommend", "workflows", "trends", "analytics"}

// v08LoadedMsg carries one section load.
type v08LoadedMsg struct {
	section    v08Section
	datasets   []DatasetView
	page       DatasetPageView
	findings   []CompletenessFindingView
	evals      []EvalReportView
	recs       []RecommendationView
	workflows  []WorkflowRunView
	comparison ComparisonView
	analytics  AnalyticsView
	err        error
}

// v08ActionMsg reports the outcome of a deliberate v0.8 action.
type v08ActionMsg struct {
	note string
	err  error
}

// gotoStructured enters the v0.8 screen (loaded with the datasets section).
func (m Model) gotoStructured() (Model, tea.Cmd) {
	m.screen = screenStructured
	m.v08Typing = false
	m.v08Prov = false
	m.v08Sel = 0
	m.v08PageNum = 1
	m.v08ErrClear()
	return m, m.loadV08Section(m.v08Section)
}

// v08ErrClear resets the v0.8 screen transient state.
func (m *Model) v08ErrClear() {
	m.err = ""
	m.status = ""
}

// loadV08Section returns the command loading the given section.
func (m Model) loadV08Section(section v08Section) tea.Cmd {
	return func() tea.Msg {
		msg := v08LoadedMsg{section: section}
		switch section {
		case v08DatasetsSection:
			datasets, err := m.v08Svc.Datasets(context.Background())
			msg.datasets = datasets
			msg.err = err
			if err == nil {
				page, err := m.v08Svc.DatasetPage(context.Background(), m.v08SelectedDataset().ID, m.v08PageNum)
				msg.page = page
				msg.err = err
			}
		case v08FindingsSection:
			findings, err := m.v08Svc.CompletenessFindings(context.Background(), m.v08SelectedDataset().ID)
			msg.findings = findings
			msg.err = err
		case v08EvalsSection:
			evals, err := m.v08Svc.Evaluations(context.Background())
			msg.evals = evals
			msg.err = err
		case v08RecsSection:
			recs, err := m.v08Svc.Recommendations(context.Background(), strings.TrimSpace(m.v08Query.buf))
			msg.recs = recs
			msg.err = err
		case v08WorkflowsSection:
			workflows, err := m.v08Svc.Workflows(context.Background())
			msg.workflows = workflows
			msg.err = err
		case v08TrendsSection:
			comparison, err := m.v08Svc.Comparison(context.Background())
			msg.comparison = comparison
			msg.err = err
		case v08AnalyticsSection:
			analytics, err := m.v08Svc.AnalyticsSummary(context.Background())
			msg.analytics = analytics
			msg.err = err
		}
		return msg
	}
}

// v08RunRecipeCmd returns the command starting a confirmed run for the
// recommended recipe. This is only ever reached after the operator
// confirmed the modal prompt — recommendations never execute themselves.
func (m Model) v08RunRecipeCmd(recipeID string) tea.Cmd {
	return func() tea.Msg {
		runID, err := m.v08Svc.RunRecommendedRecipe(context.Background(), recipeID)
		if err != nil {
			return v08ActionMsg{err: err}
		}
		return v08ActionMsg{note: fmt.Sprintf("recipe %s accepted — run %s started in the background", recipeID, runID)}
	}
}

// v08ReloadCurrent reloads the visible section.
func (m Model) v08ReloadCurrent() tea.Cmd {
	return m.loadV08Section(m.v08Section)
}

// v08FilteredDatasets applies the typed filter to the dataset list
// (case-insensitive substring over ID and title).
func (m Model) v08FilteredDatasets() []DatasetView {
	q := strings.ToLower(strings.TrimSpace(m.v08Query.buf))
	out := m.v08Datasets
	if q == "" {
		return out
	}
	filtered := make([]DatasetView, 0, len(out))
	for _, d := range out {
		if strings.Contains(strings.ToLower(d.ID), q) || strings.Contains(strings.ToLower(d.Title), q) {
			filtered = append(filtered, d)
		}
	}
	return filtered
}

// v08SelectedDataset returns the selected dataset (zero ID when none).
func (m Model) v08SelectedDataset() DatasetView {
	list := m.v08FilteredDatasets()
	if len(list) == 0 {
		return DatasetView{}
	}
	return list[min(m.v08Sel, len(list)-1)]
}

// v08Items is the number of selectable rows in the current section.
func (m Model) v08Items() int {
	switch m.v08Section {
	case v08DatasetsSection:
		return len(m.v08FilteredDatasets())
	case v08FindingsSection:
		return len(m.v08Findings)
	case v08EvalsSection:
		return len(m.v08Evals)
	case v08RecsSection:
		return len(m.v08Recs)
	case v08WorkflowsSection:
		return len(m.v08Workflows)
	default:
		return 0
	}
}

// handleStructuredKey implements the v0.8 screen keys.
func (m Model) handleStructuredKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	// Filter input mode: the query line owns every key.
	if m.v08Typing {
		switch msg.Type {
		case tea.KeyEnter:
			m.v08Typing = false
			m.v08Sel = 0
			if m.v08Section == v08RecsSection {
				// The typed topic re-ranks the advisory candidates.
				return m, m.loadV08Section(v08RecsSection)
			}
			m.v08PageNum = 1
			return m, m.loadV08Section(m.v08Section)
		case tea.KeyEsc:
			m.v08Typing = false
			return m, nil
		default:
			m.v08Query.key(msg)
			return m, nil
		}
	}
	switch keyName(msg) {
	case "q", "ctrl+c":
		return m.requestQuit()
	case "esc":
		m.screen = screenList
		m.status = ""
		return m, m.refreshList()
	case "tab", "l", "right":
		m.v08Section = (m.v08Section + 1) % v08SectionCount
		m.v08Sel = 0
		m.v08PageNum = 1
		return m, m.v08ReloadCurrent()
	case "h", "left":
		m.v08Section = (m.v08Section + v08SectionCount - 1) % v08SectionCount
		m.v08Sel = 0
		m.v08PageNum = 1
		return m, m.v08ReloadCurrent()
	case "j", "down":
		if m.v08Items() > 0 {
			m.v08Sel = (m.v08Sel + 1) % m.v08Items()
			if m.v08Section == v08DatasetsSection {
				return m, m.v08ReloadCurrent()
			}
		}
		return m, nil
	case "k", "up":
		if m.v08Items() > 0 {
			m.v08Sel = (m.v08Sel - 1 + m.v08Items()) % m.v08Items()
			if m.v08Section == v08DatasetsSection {
				return m, m.v08ReloadCurrent()
			}
		}
		return m, nil
	case "[":
		if m.v08Section == v08DatasetsSection && m.v08PageNum > 1 {
			m.v08PageNum--
			return m, m.v08ReloadCurrent()
		}
		return m, nil
	case "]":
		if m.v08Section == v08DatasetsSection && m.v08PageNum < m.v08PageCount {
			m.v08PageNum++
			return m, m.v08ReloadCurrent()
		}
		return m, nil
	case "/":
		m.v08Typing = true
		m.v08Query.cur = len(m.v08Query.runes())
		if m.v08Section == v08RecsSection {
			m.status = "type the topic to rank recipes for"
		}
		return m, nil
	case "r", "R":
		return m, m.v08ReloadCurrent()
	case "p":
		// Provenance on demand: toggles source IDs on dataset rows.
		if m.v08Section == v08DatasetsSection {
			m.v08Prov = !m.v08Prov
		}
		return m, nil
	case "enter":
		// Starting a run from a recommendation is always confirmed.
		if m.v08Section == v08RecsSection {
			if len(m.v08Recs) == 0 {
				m.status = "no candidates yet — type a topic with /"
				return m, nil
			}
			rec := m.v08Recs[min(m.v08Sel, len(m.v08Recs)-1)]
			m.confirm = &confirm{
				kind:   confirmRunRecipe,
				id:     rec.RecipeID,
				prompt: fmt.Sprintf("Run recipe %s?", rec.RecipeID),
				detail: "Advisory candidate: a new run starts in the background with this recipe. Inputs come from the recipe defaults.",
			}
			return m, nil
		}
	}
	return m, nil
}
