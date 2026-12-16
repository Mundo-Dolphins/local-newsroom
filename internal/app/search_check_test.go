package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/searchcheck"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// ---------------------------------------------------------------------------
// Issue #188: the environment panel reports the last search check.
// ---------------------------------------------------------------------------

// writeSearchCheckRecord records a check the way the CLI does, so the app reads
// exactly the file a real check leaves behind rather than a hand-built struct.
func writeSearchCheckRecord(t *testing.T, root string, rec searchcheck.Record) {
	t.Helper()
	store, err := workspace.NewStoreWithSanitizer(root, nil)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	if _, err := searchcheck.Save(store, rec); err != nil {
		t.Fatalf("save: %v", err)
	}
}

// newCheckApp builds an app over a configured searxng with a workspace that
// already holds a recorded check.
func newCheckApp(t *testing.T, rec searchcheck.Record) *App {
	t.Helper()
	a := newSearchApp(t, "search:\n  provider: searxng\n  base_url: http://127.0.0.1:7777\n", nil)
	writeSearchCheckRecord(t, a.store.Root(), rec)
	return a
}

// TestInfoReportsTheRecordedSearchCheck is the acceptance test for #188's "the
// TUI and web environment panel show the selected provider and whether the
// last check passed": the panels read one field, derived from the recorded
// verdict.
func TestInfoReportsTheRecordedSearchCheck(t *testing.T) {
	checked := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	a := newCheckApp(t, searchcheck.Record{
		CheckedAt: checked,
		Provider:  search.ProviderSearxNG,
		Results: []searchcheck.Summary{{
			Name:    search.ProviderSearxNG,
			Status:  searchcheck.StatusOK,
			Results: 3,
		}},
	})

	info, err := a.Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.SearchCheck == nil {
		t.Fatal("the recorded check is missing from Info")
	}
	if !info.SearchCheck.OK {
		t.Error("a passed check should report ok")
	}
	if info.SearchCheck.Status != string(searchcheck.StatusOK) {
		t.Errorf("status = %q, want %q", info.SearchCheck.Status, searchcheck.StatusOK)
	}
	if !info.SearchCheck.CheckedAt.Equal(checked) {
		t.Errorf("checked_at = %v, want %v", info.SearchCheck.CheckedAt, checked)
	}
}

// TestInfoReportsAFailedCheck keeps a broken backend visible: the panel must
// not silently claim search works.
func TestInfoReportsAFailedCheck(t *testing.T) {
	a := newCheckApp(t, searchcheck.Record{
		CheckedAt: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC),
		Provider:  search.ProviderSearxNG,
		Results: []searchcheck.Summary{{
			Name:   search.ProviderSearxNG,
			Status: searchcheck.StatusUnreachable,
		}},
	})

	info, err := a.Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.SearchCheck == nil || info.SearchCheck.OK {
		t.Fatalf("check = %+v, want a failed record", info.SearchCheck)
	}
	if info.SearchCheck.Status != string(searchcheck.StatusUnreachable) {
		t.Errorf("status = %q", info.SearchCheck.Status)
	}
}

// TestInfoWithoutARecordStaysQuiet keeps "never checked" distinguishable from
// "checked and broken": no record means no field, not a false verdict.
func TestInfoWithoutARecordStaysQuiet(t *testing.T) {
	a := newSearchApp(t, "search:\n  provider: searxng\n  base_url: http://127.0.0.1:7777\n", nil)

	info, err := a.Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.SearchCheck != nil {
		t.Errorf("an unchecked workspace should report nothing, got %+v", info.SearchCheck)
	}
}

// TestInfoIgnoresACheckOfAnotherProvider keeps the status tied to the backend
// a run would actually use, rather than to whatever was checked last.
func TestInfoIgnoresACheckOfAnotherProvider(t *testing.T) {
	a := newCheckApp(t, searchcheck.Record{
		CheckedAt: time.Now(),
		Provider:  search.ProviderScrappingService,
		Results: []searchcheck.Summary{{
			Name:   search.ProviderScrappingService,
			Status: searchcheck.StatusOK,
		}},
	})

	info, err := a.Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.SearchCheck == nil {
		t.Fatal("the record should still be reported")
	}
	// The check covers a different backend, so no verdict is claimed for the
	// selected one — but the environment is still usable.
	if info.SearchCheck.Status != "" {
		t.Errorf("status = %q, want empty for a backend that was not selected", info.SearchCheck.Status)
	}
	if !info.SearchCheck.OK {
		t.Error("the recorded check found a usable backend")
	}
}

// TestInfoIgnoresACorruptRecord keeps a damaged state file from breaking the
// panel: the honest answer is "never checked".
func TestInfoIgnoresACorruptRecord(t *testing.T) {
	a := newSearchApp(t, "search:\n  provider: searxng\n  base_url: http://127.0.0.1:7777\n", nil)
	dir := filepath.Join(a.store.Root(), workspace.StateDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, searchcheck.StateName), []byte("not json"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	info, err := a.Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.SearchCheck != nil {
		t.Errorf("a corrupt record should be ignored, got %+v", info.SearchCheck)
	}
}

// TestInfoSearchConfiguredWithoutACheck keeps the two signals independent: a
// configured backend with no check is still configured.
func TestInfoSearchConfiguredWithoutACheck(t *testing.T) {
	a := newSearchApp(t, "search:\n  provider: searxng\n  base_url: http://127.0.0.1:7777\n", nil)
	info, err := a.Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if !info.SearchConfigured {
		t.Error("search should be configured")
	}
	if info.SearchProvider != search.ProviderSearxNG {
		t.Errorf("provider = %q", info.SearchProvider)
	}
	_ = config.SettingSearchBaseURL
}
