package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbletea"
)

// ---------------------------------------------------------------------------
// Memory & feedback surface (v0.7)
//
// The memory screen is presentation-only: every value shown is produced by
// a MemoryService implementation in the application layer (which delegates
// to the memory services: memorystore, suggestions, correctionmemory,
// patterns). This package holds the interface, the display DTOs, and the
// Model/rendering state machine — no memory business logic.
//
// Safety: no destructive action is ever bound to a single key. Invalidate
// and forget require an explicit yes/no confirmation modal, and forget is
// labelled as irreversible in that modal.
// ---------------------------------------------------------------------------

// MemoryService is the capability the memory screen may use. Implementations
// live in the application layer over the memory services; the TUI only
// renders their display DTOs.
type MemoryService interface {
	// MemoryStats returns aggregate counts for the memory store.
	MemoryStats(ctx context.Context) (MemoryStatsView, error)

	// MemoryQuery returns records matching query ("" returns the most
	// recent records — browsing; non-empty is a case-insensitive search).
	MemoryQuery(ctx context.Context, query string) ([]MemoryRecordView, error)

	// MemoryStale returns active records that are due for re-verification.
	MemoryStale(ctx context.Context) ([]MemoryRecordView, error)

	// RecentCorrections returns the newest factual corrections, newest
	// first (hints to re-check — never copy).
	RecentCorrections(ctx context.Context) ([]MemoryRecordView, error)

	// FeedbackPatterns returns recurring editorial feedback patterns.
	FeedbackPatterns(ctx context.Context) ([]FeedbackPatternView, error)

	// PendingSuggestions returns improvement suggestions awaiting review.
	PendingSuggestions(ctx context.Context) ([]SuggestionView, error)

	// ReviewSuggestion records a decision (accept, reject or defer).
	ReviewSuggestion(ctx context.Context, id, decision string) error

	// InvalidateRecord marks a record as invalidated (soft, auditable:
	// provenance is kept, consumers stop using the record).
	InvalidateRecord(ctx context.Context, id, reason string) error

	// ForgetRecord physically deletes a record (irreversible).
	ForgetRecord(ctx context.Context, id string) error
}

// MemoryStatsView is the aggregate picture shown on the stats section.
type MemoryStatsView struct {
	Total       int
	Active      int
	Superseded  int
	Invalidated int
	Stale       int
	ByKind      []MemoryKindCount
}

// MemoryKindCount is one kind row of the stats view.
type MemoryKindCount struct {
	Kind        string
	Active      int
	Superseded  int
	Invalidated int
}

// MemoryRecordView is one memory record as displayed. Provenance holds
// display-safe source hints; Summary is a sanitized payload sketch.
type MemoryRecordView struct {
	ID           string
	Kind         string
	Subject      string
	Field        string
	Status       string
	Stale        bool
	Updated      string
	LastVerified string
	Provenance   []string
	Summary      string
}

// FeedbackPatternView is one recurring-feedback pattern.
type FeedbackPatternView struct {
	Category    string
	GroupKey    string
	Occurrences int
	Sample      string
}

// SuggestionView is one improvement suggestion awaiting (or holding) review.
type SuggestionView struct {
	ID         string
	Kind       string
	Status     string
	Target     string
	Wording    string
	Proposal   string
	Evidence   []string
	ReviewedBy string
}

// memSection is one section of the memory screen.
type memSection int

const (
	memStats memSection = iota
	memEntity
	memStale
	memCorrections
	memPatterns
	memSuggestions
	memSectionCount
)

// memSectionNames renders the section bar.
var memSectionNames = []string{"stats", "entity", "stale", "corrections", "patterns", "suggestions"}

// memLoadedMsg carries one section load.
type memLoadedMsg struct {
	section     memSection
	stats       *MemoryStatsView
	records     []MemoryRecordView
	patterns    []FeedbackPatternView
	suggestions []SuggestionView
	err         error
}

// memActionMsg reports the outcome of a deliberate memory action.
type memActionMsg struct {
	note string
	err  error
}

// gotoMemory enters the memory screen (loaded with the stats section).
func (m Model) gotoMemory() (Model, tea.Cmd) {
	m.screen = screenMemory
	m.memTyping = false
	m.memReasoning = false
	m.memErrClear()
	return m, m.loadMemSection(m.memSection)
}

// memErrClear resets the memory-screen transient state.
func (m *Model) memErrClear() {
	m.err = ""
	m.status = ""
}

// loadMemSection returns the command loading the given section.
func (m Model) loadMemSection(section memSection) tea.Cmd {
	return func() tea.Msg {
		msg := memLoadedMsg{section: section}
		switch section {
		case memStats:
			stats, err := m.memSvc.MemoryStats(context.Background())
			msg.stats = &stats
			msg.err = err
		case memEntity:
			records, err := m.memSvc.MemoryQuery(context.Background(), strings.TrimSpace(m.memQuery.buf))
			msg.records = records
			msg.err = err
		case memStale:
			records, err := m.memSvc.MemoryStale(context.Background())
			msg.records = records
			msg.err = err
		case memCorrections:
			records, err := m.memSvc.RecentCorrections(context.Background())
			msg.records = records
			msg.err = err
		case memPatterns:
			patterns, err := m.memSvc.FeedbackPatterns(context.Background())
			msg.patterns = patterns
			msg.err = err
		case memSuggestions:
			suggestions, err := m.memSvc.PendingSuggestions(context.Background())
			msg.suggestions = suggestions
			msg.err = err
		}
		return msg
	}
}

// memReloadCurrent reloads the visible section.
func (m Model) memReloadCurrent() tea.Cmd {
	return m.loadMemSection(m.memSection)
}

// memSelectedRecord returns the selected record view ("" id when none).
func (m Model) memSelectedRecord() MemoryRecordView {
	if len(m.memRecords) == 0 {
		return MemoryRecordView{}
	}
	return m.memRecords[min(m.memRecSel, len(m.memRecords)-1)]
}

// memSelectedSuggestion returns the selected suggestion ("" id when none).
func (m Model) memSelectedSuggestion() SuggestionView {
	if len(m.memSuggestions) == 0 {
		return SuggestionView{}
	}
	return m.memSuggestions[min(m.memRecSel, len(m.memSuggestions)-1)]
}

// memItems is the number of selectable rows in the current section.
func (m Model) memItems() int {
	switch m.memSection {
	case memSuggestions:
		return len(m.memSuggestions)
	case memPatterns:
		return len(m.memPatterns)
	default:
		return len(m.memRecords)
	}
}

// handleMemoryKey implements the memory screen keys.
func (m Model) handleMemoryKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	// Reason input mode: type the invalidation reason, enter to confirm.
	if m.memReasoning {
		switch msg.Type {
		case tea.KeyEnter:
			reason := strings.TrimSpace(m.memReason.buf)
			if reason == "" {
				m.status = "a reason is required to invalidate"
				return m, nil
			}
			rec := m.memSelectedRecord()
			m.memReasoning = false
			m.confirm = &confirm{
				kind:   confirmInvalidate,
				id:     rec.ID,
				prompt: fmt.Sprintf("Invalidate memory record %s?", rec.ID),
				detail: "reason: " + reason + " — the record stays in the store with its provenance, but consumers stop using it.",
			}
			return m, nil
		case tea.KeyEsc:
			m.memReasoning = false
			m.status = "invalidation cancelled"
			return m, nil
		default:
			m.memReason.key(msg)
			return m, nil
		}
	}
	// Search input mode: the query line owns every key.
	if m.memTyping {
		switch msg.Type {
		case tea.KeyEnter:
			m.memTyping = false
			m.memSection = memEntity
			m.memRecSel = 0
			return m, m.loadMemSection(memEntity)
		case tea.KeyEsc:
			m.memTyping = false
			return m, nil
		default:
			m.memQuery.key(msg)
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
		m.memSection = (m.memSection + 1) % memSectionCount
		m.memRecSel = 0
		m.memTyping = false
		return m, m.memReloadCurrent()
	case "h", "left":
		m.memSection = (m.memSection + memSectionCount - 1) % memSectionCount
		m.memRecSel = 0
		m.memTyping = false
		return m, m.memReloadCurrent()
	case "j", "down":
		if m.memItems() > 0 {
			m.memRecSel = (m.memRecSel + 1) % m.memItems()
		}
		return m, nil
	case "k", "up":
		if m.memItems() > 0 {
			m.memRecSel = (m.memRecSel - 1 + m.memItems()) % m.memItems()
		}
		return m, nil
	case "/":
		m.memSection = memEntity
		m.memRecSel = 0
		m.memTyping = true
		m.memQuery.cur = len(m.memQuery.runes())
		return m, nil
	case "r", "R":
		// Reload the current section.
		return m, m.memReloadCurrent()
	case "i":
		// Invalidate the selected record: deliberate, reason + confirm.
		rec := m.memSelectedRecord()
		if rec.ID == "" {
			m.status = "no record selected"
			return m, nil
		}
		m.memReasoning = true
		m.memReason.buf = ""
		m.memReason.cur = 0
		m.status = "type the reason to invalidate " + rec.ID
		return m, nil
	case "f":
		// Forget the selected record: destructive, always confirmed.
		rec := m.memSelectedRecord()
		if rec.ID == "" {
			m.status = "no record selected"
			return m, nil
		}
		m.confirm = &confirm{
			kind:   confirmForget,
			id:     rec.ID,
			prompt: fmt.Sprintf("Physically delete memory record %s?", rec.ID),
			detail: "IRREVERSIBLE: the record and its provenance are gone. Prefer invalidate to keep an auditable history.",
		}
		return m, nil
	case "a":
		if m.memSection == memSuggestions {
			return m.armSuggestionDecision("accept")
		}
	case "x":
		if m.memSection == memSuggestions {
			return m.armSuggestionDecision("reject")
		}
	case "d":
		if m.memSection == memSuggestions {
			return m.armSuggestionDecision("defer")
		}
	}
	return m, nil
}

// armSuggestionDecision arms the confirmation for a suggestion decision.
func (m Model) armSuggestionDecision(decision string) (Model, tea.Cmd) {
	sug := m.memSelectedSuggestion()
	if sug.ID == "" {
		m.status = "no suggestion selected"
		return m, nil
	}
	m.confirm = &confirm{
		kind:     confirmSuggestion,
		id:       sug.ID,
		decision: decision,
		prompt:   fmt.Sprintf("%s suggestion %s?", decision, sug.ID),
	}
	return m, nil
}

// memDecisionCmd returns the command performing a suggestion review.
func (m Model) memDecisionCmd(id, decision string) tea.Cmd {
	return func() tea.Msg {
		err := m.memSvc.ReviewSuggestion(context.Background(), id, decision)
		return memActionMsg{note: fmt.Sprintf("suggestion %s: %s", id, decision), err: err}
	}
}

// memInvalidateCmd returns the command invalidating a record.
func (m Model) memInvalidateCmd(id, reason string) tea.Cmd {
	return func() tea.Msg {
		err := m.memSvc.InvalidateRecord(context.Background(), id, reason)
		return memActionMsg{note: fmt.Sprintf("record %s invalidated", id), err: err}
	}
}

// memForgetCmd returns the command forgetting a record.
func (m Model) memForgetCmd(id string) tea.Cmd {
	return func() tea.Msg {
		err := m.memSvc.ForgetRecord(context.Background(), id)
		return memActionMsg{note: fmt.Sprintf("record %s forgotten", id), err: err}
	}
}
