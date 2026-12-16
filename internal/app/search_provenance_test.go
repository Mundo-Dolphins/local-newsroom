package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
)

// ---------------------------------------------------------------------------
// Issue #187: search provider provenance in runs.
// ---------------------------------------------------------------------------

// provenanceFixture builds a run whose sources index records the search
// provenance a fallback chain would have produced.
func provenanceFixture(t *testing.T, index string) (*App, run.RunID) {
	t.Helper()
	a, err := New(Options{Config: config.New(nil, ""), WorkspaceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	store := a.Store()

	m, err := run.NewManifest(run.NewManifestParams{
		Workspace:  run.Workspace{Name: "prov-runs", Path: a.workspaceRoot},
		Topic:      "Rookie wide receiver signing",
		SourceMode: run.SourceModeDiscovered,
		Model:      run.NewModelMetadata("fake", "test-model", "http://127.0.0.1:1/v1"),
		StartedAt:  time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("NewManifest: %v", err)
	}
	if _, err := store.CreateRun(m); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	ref := run.ArtifactRef{
		Kind:       run.ArtifactKindCustom,
		ID:         "sources",
		Stage:      run.StageDiscovery,
		Path:       run.ArtifactPathSourcesIndex,
		ProducedAt: run.NewTimestamp(time.Now().UTC()),
	}
	if _, err := store.SaveArtifact(m.ID, ref, []byte(index)); err != nil {
		t.Fatalf("SaveArtifact: %v", err)
	}
	return a, m.ID
}

// The run detail carries the search provenance so both front ends can show who
// served a run's discovery without opening the artifact themselves.
func TestRunDetailCarriesSearchProvenance(t *testing.T) {
	index := `{
	  "mode": "discovered",
	  "topic": "Rookie wide receiver signing",
	  "selected": ["https://a.example/1"],
	  "selected_at": "2026-06-15T12:00:00Z",
	  "search_provenance": [
	    {
	      "query_index": 0,
	      "query": "rookie signing",
	      "status": "success",
	      "results_returned": 4,
	      "provider": "searxng",
	      "attempted": ["scrapping-service", "searxng"],
	      "skipped": ["scrapping-service"],
	      "fallback": true,
	      "stale": true,
	      "from_cache": true,
	      "warnings": ["cache is cold"],
	      "elapsed_ms": 812
	    }
	  ]
	}`

	a, id := provenanceFixture(t, index)

	detail, err := a.RunDetail(context.Background(), string(id))
	if err != nil {
		t.Fatalf("RunDetail: %v", err)
	}
	if detail.Search == nil {
		t.Fatal("RunDetail.Search is nil, want the persisted provenance")
	}
	if len(detail.Search.Providers) != 1 || detail.Search.Providers[0] != "searxng" {
		t.Errorf("Providers = %v, want searxng", detail.Search.Providers)
	}
	if detail.Search.FallbackQueries != 1 || detail.Search.StaleQueries != 1 {
		t.Errorf("summary = %+v, want the fallback and the stale query counted", detail.Search)
	}
	if len(detail.Search.Warnings) != 1 || detail.Search.Warnings[0] != "cache is cold" {
		t.Errorf("Warnings = %v", detail.Search.Warnings)
	}
	if detail.Search.ElapsedMS != 812 {
		t.Errorf("ElapsedMS = %d, want 812", detail.Search.ElapsedMS)
	}
}

// A run recorded before provenance existed still loads, and simply has no
// provenance: the field is optional in both directions.
func TestRunDetailWithoutProvenanceStillLoads(t *testing.T) {
	legacy := `{
	  "mode": "discovered",
	  "topic": "Rookie wide receiver signing",
	  "selected": ["https://a.example/1"],
	  "selected_at": "2025-01-15T12:00:00Z"
	}`

	a, id := provenanceFixture(t, legacy)

	detail, err := a.RunDetail(context.Background(), string(id))
	if err != nil {
		t.Fatalf("RunDetail: %v", err)
	}
	if detail.Search != nil {
		t.Errorf("Search = %+v, want nil for a run recorded before provenance", detail.Search)
	}
	if detail.SourcesAttempted != 1 {
		t.Errorf("SourcesAttempted = %d, want 1", detail.SourcesAttempted)
	}
}

// A sources index that cannot be read contributes nothing rather than failing
// the whole run detail: the manifest is the run's source of truth.
func TestRunDetailSurvivesAnUnreadableSourcesIndex(t *testing.T) {
	a, id := provenanceFixture(t, `{"mode": "discovered", "selected": [`)

	detail, err := a.RunDetail(context.Background(), string(id))
	if err != nil {
		t.Fatalf("RunDetail: %v", err)
	}
	if detail.ID != string(id) {
		t.Errorf("ID = %q, want %q", detail.ID, id)
	}
	if detail.Search != nil {
		t.Errorf("Search = %+v, want nil", detail.Search)
	}
}

// The persisted provenance carries no secret: a provider URL or a warning that
// echoes a credential must reach the run detail already redacted.
func TestPersistedProvenanceIsRedactedAtTheBoundary(t *testing.T) {
	const secret = "super-secret-value"
	t.Setenv("SEARXNG_API_KEY", secret)
	cfg := config.New(&config.File{
		Search: config.SearchSection{APIKey: &config.APIKey{Env: "SEARXNG_API_KEY"}},
	}, "")
	a, err := New(Options{Config: cfg, WorkspaceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var found bool
	for _, v := range cfg.SecretValues(nil) {
		if v == secret {
			found = true
		}
	}
	if !found {
		t.Fatal("the live key was not registered with the sanitizer")
	}
	store := a.Store()

	m, err := run.NewManifest(run.NewManifestParams{
		Workspace:  run.Workspace{Name: "redact-runs", Path: a.workspaceRoot},
		Topic:      "topic",
		SourceMode: run.SourceModeDiscovered,
		Model:      run.NewModelMetadata("fake", "test-model", "http://127.0.0.1:1/v1"),
		StartedAt:  time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("NewManifest: %v", err)
	}
	if _, err := store.CreateRun(m); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	index := `{"mode":"discovered","topic":"topic","selected":["https://a.example/1"],` +
		`"selected_at":"2026-06-15T12:00:00Z","search_provenance":[{"query_index":0,` +
		`"query":"q","status":"success","provider":"searxng","warnings":["key super-secret-value rejected"],` +
		`"elapsed_ms":5}]}`
	ref := run.ArtifactRef{
		Kind:       run.ArtifactKindCustom,
		ID:         "sources",
		Stage:      run.StageDiscovery,
		Path:       run.ArtifactPathSourcesIndex,
		ProducedAt: run.NewTimestamp(time.Now().UTC()),
	}
	if _, err := store.SaveArtifact(m.ID, ref, []byte(index)); err != nil {
		t.Fatalf("SaveArtifact: %v", err)
	}

	data, err := store.LoadArtifact(m.ID, run.ArtifactPathSourcesIndex)
	if err != nil {
		t.Fatalf("LoadArtifact: %v", err)
	}
	if strings.Contains(string(data), "super-secret-value") {
		t.Errorf("the secret survived persistence:\n%s", data)
	}
	if !strings.Contains(string(data), "[REDACTED]") && !strings.Contains(string(data), "redacted") {
		t.Errorf("the redaction left no trace:\n%s", data)
	}
}
