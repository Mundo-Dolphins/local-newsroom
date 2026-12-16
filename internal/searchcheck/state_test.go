package searchcheck

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// newStore opens a temporary workspace with a secret value configured, so the
// sanitizer boundary under test is the same one the CLI uses.
func newStore(t *testing.T) *workspace.Store {
	t.Helper()
	store, err := workspace.NewStoreWithSanitizer(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	t.Cleanup(func() {})
	return store
}

// TestRecordRoundTrip keeps the persisted record readable by a front end that
// never ran the check: it reads a file, not a live backend.
func TestRecordRoundTrip(t *testing.T) {
	store := newStore(t)
	rec := Record{
		CheckedAt: pinnedNow(),
		Provider:  search.ProviderScrappingService,
		Chain:     []string{search.ProviderSearxNG, search.ProviderScrappingService},
		Results: []Summary{
			{Name: search.ProviderSearxNG, Status: StatusUnreachable, Endpoint: "http://searx.local:8080"},
			{Name: search.ProviderScrappingService, Status: StatusOK, Results: 4, LatencyMS: 210},
		},
	}

	written, err := Save(store, rec)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if !written {
		t.Fatal("a workspace store must accept the record")
	}

	got, ok, err := Load(store)
	if err != nil || !ok {
		t.Fatalf("load = (%v, %v, %v)", got, ok, err)
	}
	if !got.CheckedAt.Equal(pinnedNow()) {
		t.Errorf("checked_at = %v, want %v", got.CheckedAt, pinnedNow())
	}
	if got.Provider != rec.Provider {
		t.Errorf("provider = %q, want %q", got.Provider, rec.Provider)
	}
	if !got.OK() {
		t.Error("one usable backend must make the record ok")
	}
	summary, found := got.For(search.ProviderSearxNG)
	if !found || summary.Status != StatusUnreachable {
		t.Errorf("summary = (%+v, %v)", summary, found)
	}
	if _, found := got.For("nope"); found {
		t.Error("an unknown provider must not be reported as checked")
	}
}

// TestLoadWithoutARecord keeps "never checked" distinguishable from "broken":
// a fresh workspace has no state file, and that is not an error.
func TestLoadWithoutARecord(t *testing.T) {
	store := newStore(t)
	rec, ok, err := Load(store)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if ok {
		t.Errorf("an empty workspace must report no record, got %+v", rec)
	}
	if _, ok, err := Load(nil); ok || err != nil {
		t.Errorf("a nil store must report no record, got (%v, %v)", ok, err)
	}
}

// TestLoadIgnoresACorruptRecord keeps a damaged state file from breaking the
// environment panel: the honest answer is "no record".
func TestLoadIgnoresACorruptRecord(t *testing.T) {
	store := newStore(t)
	if _, err := store.SaveState(StateName, []byte("{not json")); err != nil {
		t.Fatalf("save: %v", err)
	}
	rec, ok, err := Load(store)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if ok {
		t.Errorf("a corrupt record must be ignored, got %+v", rec)
	}
}

// TestSaveSanitizesTheRecord keeps a credential out of the state file even if
// one somehow reached the record: the store is the boundary, not the caller.
func TestSaveSanitizesTheRecord(t *testing.T) {
	dir := t.TempDir()
	store, err := workspace.NewStoreWithSanitizer(dir, nil)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	// The endpoint of a check is redacted by the checker, so a credential can
	// only arrive through a summary a caller built by hand.
	rec := Record{
		CheckedAt: pinnedNow(),
		Provider:  search.ProviderSearxNG,
		Results: []Summary{{
			Name:     search.ProviderSearxNG,
			Status:   StatusOK,
			Endpoint: "token=sk-abcdefghijklmnop1234567890",
		}},
	}
	if _, err := Save(store, rec); err != nil {
		// Failing closed is the correct outcome: the record is not written.
		if !errors.Is(err, workspace.ErrSanitization) {
			t.Fatalf("save: %v", err)
		}
		if _, _, err := Load(store); !errors.Is(err, workspace.ErrStateNotFound) {
			t.Errorf("a rejected record must not be on disk: %v", err)
		}
		return
	}

	data, err := os.ReadFile(filepath.Join(dir, workspace.StateDirName, StateName))
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if strings.Contains(string(data), "sk-abcdefghijklmnop1234567890") {
		t.Errorf("the state file kept a credential:\n%s", data)
	}
}

// TestRecordFromKeepsWhatAFrontEndNeeds pins the reduction: the record carries
// the verdict and the endpoint, and drops the prose a terminal reads.
func TestRecordFromKeepsWhatAFrontEndNeeds(t *testing.T) {
	report := Report{
		CheckedAt: pinnedNow(),
		Query:     DefaultQuery,
		Results: []Result{{
			Name:      search.ProviderSearxNG,
			Endpoint:  "http://searx.local:8080",
			Status:    StatusDegraded,
			Results:   2,
			LatencyMS: 90,
			Hint:      "prose that no panel should show",
			Diagnostics: &search.Diagnostics{
				Health: &search.BackendHealth{Status: search.HealthDegraded},
			},
		}},
	}

	rec := RecordFrom(report, search.ProviderSearxNG, []string{search.ProviderSearxNG})
	if rec.Provider != search.ProviderSearxNG {
		t.Errorf("provider = %q", rec.Provider)
	}
	if len(rec.Results) != 1 {
		t.Fatalf("results = %d, want 1", len(rec.Results))
	}
	if rec.Results[0].Status != StatusDegraded || rec.Results[0].Results != 2 {
		t.Errorf("summary = %+v", rec.Results[0])
	}

	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(data), "prose that no panel should show") {
		t.Error("the record must not carry the report's prose")
	}
}

// TestRecordOKIsDerived keeps the verdict derived from the summaries rather
// than stored alongside them, so the two can never disagree.
func TestRecordOKIsDerived(t *testing.T) {
	empty := Record{}
	if empty.OK() {
		t.Error("an empty record must not be ok")
	}
	failed := Record{Results: []Summary{{Status: StatusUnreachable}, {Status: StatusFailed}}}
	if failed.OK() {
		t.Error("a record with no usable backend must not be ok")
	}
	mixed := Record{Results: []Summary{{Status: StatusUnreachable}, {Status: StatusDegraded}}}
	if !mixed.OK() {
		t.Error("a degraded backend still serves, so the record must be ok")
	}
}

// TestSaveWithoutAWorkspaceIsNotAFailure keeps the check useful when the
// workspace cannot be written: the operator still gets the report.
func TestSaveWithoutAWorkspaceIsNotAFailure(t *testing.T) {
	written, err := Save(nil, Record{Provider: search.ProviderSearxNG})
	if err != nil || written {
		t.Fatalf("save = (%v, %v), want (false, nil)", written, err)
	}
}

// TestStateNameIsAPlainFileName keeps the state directory from being written
// through a caller-supplied name.
func TestStateNameIsAPlainFileName(t *testing.T) {
	store := newStore(t)
	for _, name := range []string{"", "../escape.json", "a/b.json", ".hidden", string(filepath.Separator)} {
		if _, err := store.SaveState(name, []byte("{}")); err == nil {
			t.Errorf("SaveState(%q) should be rejected", name)
		}
		if _, err := store.LoadState(name); err == nil {
			t.Errorf("LoadState(%q) should be rejected", name)
		}
	}
}

// TestRecordSurvivesATimeRoundTrip pins the timestamp format the panels read.
func TestRecordSurvivesATimeRoundTrip(t *testing.T) {
	store := newStore(t)
	rec := Record{CheckedAt: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)}
	if _, err := Save(store, rec); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, _, err := Load(store)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !got.CheckedAt.Equal(rec.CheckedAt) {
		t.Errorf("checked_at = %v, want %v", got.CheckedAt, rec.CheckedAt)
	}
}
