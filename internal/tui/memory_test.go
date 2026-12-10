package tui

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/charmbracelet/bubbletea"
)

// fakeMemoryService is a scripted MemoryService for tests.
type fakeMemoryService struct {
	mu        sync.Mutex
	stats     MemoryStatsView
	statsErr  error
	records   []MemoryRecordView
	queryErr  error
	stale     []MemoryRecordView
	patterns  []FeedbackPatternView
	patErr    error
	sugs      []SuggestionView
	sugErr    error
	decisions [][3]string // id, decision, actor
	invCalls  [][2]string // id, reason
	forgotten []string
	errs      map[string]error
}

func newFakeMemoryService() *fakeMemoryService {
	return &fakeMemoryService{errs: map[string]error{}}
}

func (f *fakeMemoryService) MemoryStats(_ context.Context) (MemoryStatsView, error) {
	return f.stats, f.statsErr
}

func (f *fakeMemoryService) MemoryQuery(_ context.Context, query string) ([]MemoryRecordView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if query != "" {
		return f.records, f.queryErr
	}
	return f.records, f.queryErr
}

func (f *fakeMemoryService) MemoryStale(_ context.Context) ([]MemoryRecordView, error) {
	return f.stale, f.queryErr
}

func (f *fakeMemoryService) RecentCorrections(_ context.Context) ([]MemoryRecordView, error) {
	return f.records, f.queryErr
}

func (f *fakeMemoryService) FeedbackPatterns(_ context.Context) ([]FeedbackPatternView, error) {
	return f.patterns, f.patErr
}

func (f *fakeMemoryService) PendingSuggestions(_ context.Context) ([]SuggestionView, error) {
	return f.sugs, f.sugErr
}

func (f *fakeMemoryService) ReviewSuggestion(_ context.Context, id, decision string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decisions = append(f.decisions, [3]string{id, decision, "tui"})
	return f.errs["review"]
}

func (f *fakeMemoryService) InvalidateRecord(_ context.Context, id, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invCalls = append(f.invCalls, [2]string{id, reason})
	return f.errs["invalidate"]
}

func (f *fakeMemoryService) ForgetRecord(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgotten = append(f.forgotten, id)
	return f.errs["forget"]
}

// newTestMemoryModel builds a Model with a memory surface attached.
func newTestMemoryModel(svc Service, mem MemoryService) Model {
	m := NewWithMemory(svc, nil, mem)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 32})
	return m
}

// loadMem drives one section load: apply the key, then deliver the command's
// message by injecting the equivalent memLoadedMsg.
func loadMem(m Model, mem *fakeMemoryService) Model {
	next, cmd := m.Update(keyNameMsg("m"))
	m = next
	if cmd != nil {
		msg := cmd()
		m, _ = m.Update(msg)
	}
	return m
}

func TestMemoryEntryAndSections(t *testing.T) {
	svc := newFakeService()
	mem := newFakeMemoryService()
	mem.stats = MemoryStatsView{Total: 7, Active: 5, Stale: 2,
		ByKind: []MemoryKindCount{{Kind: "factual", Active: 5}}}
	m := newTestMemoryModel(svc, mem)

	m = loadMem(m, mem)
	if m.screen != screenMemory {
		t.Fatalf("screen = %v, want screenMemory", m.screen)
	}
	out, err := safeView(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "stats") || !strings.Contains(out, "factual") {
		t.Errorf("stats section missing content:\n%s", out)
	}

	// Cycle sections: entity shows the browse hint and record rows.
	m = apply(t, m, keyNameMsg("tab"))
	m.memSection = memEntity
	msg := m.loadMemSection(memEntity)()
	m, _ = m.Update(msg)
	out, _ = safeView(m)
	if !strings.Contains(out, "entity") {
		t.Errorf("entity section missing:\n%s", out)
	}
}

func TestMemoryNoEntryWithoutService(t *testing.T) {
	svc := newFakeService()
	m := newTestModel(svc)
	m, _ = m.Update(keyNameMsg("m"))
	if m.screen != screenList {
		t.Fatalf("screen = %v, want screenList (no memory surface)", m.screen)
	}
	if !strings.Contains(m.status, "not available") {
		t.Errorf("status = %q, want availability note", m.status)
	}
}

func TestMemorySearchQuery(t *testing.T) {
	svc := newFakeService()
	mem := newFakeMemoryService()
	mem.records = []MemoryRecordView{{ID: "rec-1", Kind: "factual", Subject: "entity Malik", Status: "active"}}
	m := newTestMemoryModel(svc, mem)
	m = loadMem(m, mem)

	// "/" focuses the query line; type; enter searches the entity section.
	m = apply(t, m, keyNameMsg("/"))
	if !m.memTyping || m.memSection != memEntity {
		t.Fatalf("memTyping=%v section=%v, want typing entity", m.memTyping, m.memSection)
	}
	m = apply(t, m, keyR("x"), keyNameMsg("enter"))
	m.memSection = memEntity
	msg := m.loadMemSection(memEntity)()
	m, _ = m.Update(msg)
	if strings.TrimSpace(m.memQuery.buf) != "x" {
		t.Errorf("query = %q", m.memQuery.buf)
	}
	out, _ := safeView(m)
	if !strings.Contains(out, "rec-1") {
		t.Errorf("record row missing:\n%s", out)
	}
}

func TestMemoryInvalidateRequiresReasonAndConfirmation(t *testing.T) {
	svc := newFakeService()
	mem := newFakeMemoryService()
	mem.records = []MemoryRecordView{{ID: "rec-9", Kind: "factual", Status: "active"}}
	m := newTestMemoryModel(svc, mem)
	m = loadMem(m, mem)
	m.memSection = memEntity
	msg := m.loadMemSection(memEntity)()
	m, _ = m.Update(msg)

	// "i" asks for a reason first — nothing happens without it.
	m = apply(t, m, keyNameMsg("i"))
	if !m.memReasoning {
		t.Fatal("memReasoning not armed")
	}
	m = apply(t, m, keyNameMsg("enter")) // empty reason: refused
	if len(mem.invCalls) != 0 {
		t.Fatalf("invalidated without a reason")
	}
	if m.confirm != nil {
		t.Fatal("confirmation armed without a reason")
	}

	// The reason prompt stays armed after the refusal; type and confirm.
	m = apply(t, m, keyR("wrong data"))
	m = apply(t, m, keyNameMsg("enter"))
	if m.confirm == nil || m.confirm.kind != confirmInvalidate {
		t.Fatalf("confirm = %+v, want confirmInvalidate", m.confirm)
	}
	if len(mem.invCalls) != 0 {
		t.Fatal("invalidated before confirmation")
	}
	out, _ := safeView(m)
	if !strings.Contains(out, "provenance") {
		t.Errorf("confirmation should explain the soft semantics:\n%s", out)
	}

	// "y" performs the invalidation with the typed reason.
	m, cmd := m.Update(keyNameMsg("y"))
	msg = cmd()
	m, _ = m.Update(msg)
	if len(mem.invCalls) != 1 || mem.invCalls[0][1] != "wrong data" {
		t.Fatalf("invCalls = %v", mem.invCalls)
	}
}

func TestMemoryForgetAlwaysConfirms(t *testing.T) {
	svc := newFakeService()
	mem := newFakeMemoryService()
	mem.records = []MemoryRecordView{{ID: "rec-9", Kind: "factual", Status: "active"}}
	m := newTestMemoryModel(svc, mem)
	m = loadMem(m, mem)
	m.memSection = memEntity
	msg := m.loadMemSection(memEntity)()
	m, _ = m.Update(msg)

	m = apply(t, m, keyNameMsg("f"))
	if m.confirm == nil || m.confirm.kind != confirmForget || m.confirm.id != "rec-9" {
		t.Fatalf("confirm = %+v, want confirmForget rec-9", m.confirm)
	}
	out, _ := safeView(m)
	if !strings.Contains(strings.ToLower(out), "irreversible") {
		t.Errorf("forget prompt must say IRREVERSIBLE:\n%s", out)
	}
	if len(mem.forgotten) != 0 {
		t.Fatal("forgotten before confirmation")
	}

	// Dismissing with "n" deletes nothing.
	m, _ = m.Update(keyNameMsg("n"))
	if len(mem.forgotten) != 0 {
		t.Fatal("deleted despite dismissal")
	}

	// Re-arm and confirm for real.
	m, _ = m.Update(keyNameMsg("f"))
	m, cmd := m.Update(keyNameMsg("y"))
	msg = cmd()
	m, _ = m.Update(msg)
	if len(mem.forgotten) != 1 || mem.forgotten[0] != "rec-9" {
		t.Fatalf("forgotten = %v", mem.forgotten)
	}
}

func TestMemorySuggestionReview(t *testing.T) {
	svc := newFakeService()
	mem := newFakeMemoryService()
	mem.sugs = []SuggestionView{{ID: "sug-1", Kind: "profile", Status: "proposed", Proposal: "be terse"}}
	m := newTestMemoryModel(svc, mem)
	m = loadMem(m, mem)
	m.memSection = memSuggestions
	msg := m.loadMemSection(memSuggestions)()
	m, _ = m.Update(msg)

	out, _ := safeView(m)
	if !strings.Contains(out, "sug-1") || !strings.Contains(out, "be terse") {
		t.Errorf("suggestion missing:\n%s", out)
	}

	m = apply(t, m, keyNameMsg("a"))
	if m.confirm == nil || m.confirm.kind != confirmSuggestion || m.confirm.decision != "accept" {
		t.Fatalf("confirm = %+v", m.confirm)
	}
	m, cmd := m.Update(keyNameMsg("y"))
	msg = cmd()
	m, _ = m.Update(msg)
	if len(mem.decisions) != 1 || mem.decisions[0][0] != "sug-1" || mem.decisions[0][1] != "accept" {
		t.Fatalf("decisions = %v", mem.decisions)
	}

	// A rejected-on-purpose suggestion is not deleted, only decided.
	if len(mem.forgotten) != 0 {
		t.Fatal("review must never delete")
	}
}

func TestMemoryErrorDegradesGracefully(t *testing.T) {
	svc := newFakeService()
	mem := newFakeMemoryService()
	mem.statsErr = errors.New("db down")
	m := newTestMemoryModel(svc, mem)
	m = loadMem(m, mem)
	if !strings.Contains(m.err, "db down") {
		t.Errorf("err = %q, want the load error surfaced", m.err)
	}
	// The screen still renders after an error.
	if _, err := safeView(m); err != nil {
		t.Fatal(err)
	}
}
