package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/discovery"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// provDiscovery builds a discovery result whose queries were served the way a
// configured chain would serve them.
func provDiscovery() *discovery.DiscoveryResult {
	return &discovery.DiscoveryResult{
		Candidates: []discovery.Candidate{
			{CandidateURL: "https://a.example/1", CandidateDomain: "example", BestRank: 1, BestProviderName: "searxng"},
			{CandidateURL: "https://b.example/2", CandidateDomain: "example", BestRank: 2, BestProviderName: "searxng"},
		},
		QueryResults: []discovery.QueryResult{
			{
				QueryIndex: 0, QueryText: "ai act", Status: discovery.QueryStatusSuccess,
				ResultsReturned: 1,
				Provenance: search.Provenance{
					Provider: "searxng", Attempted: []string{"searxng"}, ElapsedMS: 120,
				},
			},
			{
				QueryIndex: 1, QueryText: "eu official", Status: discovery.QueryStatusSuccess,
				ResultsReturned: 1,
				Provenance: search.Provenance{
					Provider: "searxng", Attempted: []string{"scrapping-service", "searxng"},
					Skipped: []string{"scrapping-service"}, Fallback: true, Stale: true,
					FromCache: true, Warnings: []string{"cache is cold"}, ElapsedMS: 900,
				},
			},
		},
	}
}

// discoveredRun runs a discovered-mode run and returns the persisted sources
// index plus the run's warnings.
func discoveredRun(t *testing.T, res *discovery.DiscoveryResult) (*run.Manifest, sourcesIndex, []run.Warning) {
	t.Helper()
	store := newTestStore(t)
	m := testManifest(t, store, "Test Topic", string(run.SourceModeDiscovered))

	o, svcs := newOrchestrator(t, store, Config{
		Discovery: &fakeDiscovery{res: res},
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			"https://a.example/1": "<html><body><p>one</p></body></html>",
			"https://b.example/2": "<html><body><p>two</p></body></html>",
		}},
		Research: &fakeResearch{dossier: testDossier("Test Topic", "https://a.example/1", "https://b.example/2")},
		Verify:   &fakeVerify{},
		Write:    &fakeWrite{artifact: testArtifact()},
		Check:    &fakeCheck{},
	})
	svcs.verify.res = testVerification(svcs.research.dossier)
	if _, err := o.Run(context.Background(), m, false); err != nil {
		t.Fatalf("run failed: %v (status=%s)", err, m.Status)
	}

	data, err := store.LoadArtifact(m.ID, sourcesIndexPath)
	if err != nil {
		t.Fatalf("loading sources index: %v", err)
	}
	var idx sourcesIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatalf("parsing sources index: %v", err)
	}
	return m, idx, m.Warnings
}

// The run workspace records, per query, which provider served it — and nothing
// else about the exchange.
func TestSearchProvenanceIsPersistedInTheSourcesIndex(t *testing.T) {
	store := newTestStore(t)
	m := testManifest(t, store, "Test Topic", string(run.SourceModeDiscovered))

	o, svcs := newOrchestrator(t, store, Config{
		Discovery: &fakeDiscovery{res: provDiscovery()},
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			"https://a.example/1": "<html><body><p>one</p></body></html>",
			"https://b.example/2": "<html><body><p>two</p></body></html>",
		}},
		Research: &fakeResearch{dossier: testDossier("Test Topic", "https://a.example/1", "https://b.example/2")},
		Verify:   &fakeVerify{},
		Write:    &fakeWrite{artifact: testArtifact()},
		Check:    &fakeCheck{},
	})
	svcs.verify.res = testVerification(svcs.research.dossier)
	if _, err := o.Run(context.Background(), m, false); err != nil {
		t.Fatalf("run failed: %v (status=%s)", err, m.Status)
	}

	data, err := store.LoadArtifact(m.ID, sourcesIndexPath)
	if err != nil {
		t.Fatalf("loading sources index: %v", err)
	}

	// Read the persisted document the way every consumer does: by field name.
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("parsing sources index: %v", err)
	}
	entries, ok := raw["search_provenance"].([]any)
	if !ok || len(entries) != 2 {
		t.Fatalf("search_provenance = %v, want two entries", raw["search_provenance"])
	}
	first, _ := entries[0].(map[string]any)
	if first["query"] != "ai act" || first["provider"] != "searxng" {
		t.Errorf("first entry = %v", first)
	}
	if first["status"] != string(discovery.QueryStatusSuccess) {
		t.Errorf("first status = %v", first["status"])
	}
	second, _ := entries[1].(map[string]any)
	if second["fallback"] != true || second["stale"] != true || second["from_cache"] != true {
		t.Errorf("second entry = %v, want fallback, stale and cached", second)
	}
	if got, _ := second["attempted"].([]any); len(got) != 2 {
		t.Errorf("second attempted = %v, want both backends", second["attempted"])
	}
	if got, _ := second["skipped"].([]any); len(got) != 1 {
		t.Errorf("second skipped = %v, want the bypassed backend", second["skipped"])
	}
	if got, _ := second["warnings"].([]any); len(got) != 1 {
		t.Errorf("second warnings = %v", second["warnings"])
	}
	if second["elapsed_ms"] == nil {
		t.Error("second elapsed_ms is missing")
	}

	// Provenance is metadata: the exchange's results are not part of it.
	body := string(data)
	for _, banned := range []string{"\"results\":", "raw_payload", "snippet"} {
		if strings.Contains(body, banned) {
			t.Errorf("persisted index carries %s; provenance must not carry payloads", banned)
		}
	}
}

// A run that used a fallback, or was served stale results, warns on the run so
// the operator reads it with the right suspicion.
func TestFallbackAndStaleResultsWarnOnTheRun(t *testing.T) {
	_, _, warnings := discoveredRun(t, provDiscovery())

	codes := map[string]bool{}
	for _, w := range warnings {
		codes[w.Code] = true
		if w.Message == "" {
			t.Errorf("warning %s has no message", w.Code)
		}
	}
	if !codes["search.fallback_used"] {
		t.Errorf("warnings = %v, want search.fallback_used", warnings)
	}
	if !codes["search.stale_results"] {
		t.Errorf("warnings = %v, want search.stale_results", warnings)
	}
	if !codes["search.provider_warning"] {
		t.Errorf("warnings = %v, want the provider's own warning", warnings)
	}
	for _, w := range warnings {
		if w.Code == "search.fallback_used" && !strings.Contains(w.Message, "searxng") {
			t.Errorf("fallback warning = %q, want the provider named", w.Message)
		}
	}
}

// A run whose search behaved normally must not warn: a warning that is always
// raised is noise, and noise trains the operator to ignore warnings.
func TestHealthySearchDoesNotWarn(t *testing.T) {
	res := &discovery.DiscoveryResult{
		Candidates: []discovery.Candidate{{CandidateURL: "https://a.example/1", BestRank: 1}},
		QueryResults: []discovery.QueryResult{{
			QueryIndex: 0, QueryText: "ai act", Status: discovery.QueryStatusSuccess,
			ResultsReturned: 1,
			Provenance:      search.Provenance{Provider: "searxng", Attempted: []string{"searxng"}, ElapsedMS: 50},
		}},
	}

	_, _, warnings := discoveredRun(t, res)
	for _, w := range warnings {
		if strings.HasPrefix(w.Code, "search.") {
			t.Errorf("unexpected search warning %s: %s", w.Code, w.Message)
		}
	}
}

// The summary re-derives the provenance from the persisted artifact, so a
// resumed run and a run detail view report the same thing.
func TestSummaryReportsThePersistedSearchProvenance(t *testing.T) {
	store := newTestStore(t)
	m := testManifest(t, store, "Test Topic", string(run.SourceModeDiscovered))

	o, svcs := newOrchestrator(t, store, Config{
		Discovery: &fakeDiscovery{res: provDiscovery()},
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			"https://a.example/1": "<html><body><p>one</p></body></html>",
		}},
		Research: &fakeResearch{dossier: testDossier("Test Topic", "https://a.example/1")},
		Verify:   &fakeVerify{},
		Write:    &fakeWrite{artifact: testArtifact()},
		Check:    &fakeCheck{},
	})
	svcs.verify.res = testVerification(svcs.research.dossier)
	if _, err := o.Run(context.Background(), m, false); err != nil {
		t.Fatalf("run failed: %v (status=%s)", err, m.Status)
	}

	sum, err := BuildSummary(store, m)
	if err != nil {
		t.Fatalf("BuildSummary: %v", err)
	}
	if sum.Search == nil {
		t.Fatal("Summary.Search is nil, want the persisted provenance")
	}
	if sum.Search.Queries != 2 {
		t.Errorf("Queries = %d, want 2", sum.Search.Queries)
	}
	if sum.Search.FallbackQueries != 1 || sum.Search.StaleQueries != 1 {
		t.Errorf("summary = %+v, want one fallback and one stale query", sum.Search)
	}
	if len(sum.Search.Providers) != 1 || sum.Search.Providers[0] != "searxng" {
		t.Errorf("Providers = %v", sum.Search.Providers)
	}
	if !strings.Contains(sum.String(), "Search:") {
		t.Errorf("summary rendering omits the search line:\n%s", sum.String())
	}
}

// A run written before provenance existed still loads: the field is optional,
// and "no provenance" is not the same statement as "provenance: nothing".
func TestRunRecordedBeforeProvenanceStillLoads(t *testing.T) {
	legacy := []byte(`{
	  "mode": "discovered",
	  "topic": "old run",
	  "queries": [{"query": "ai act", "purpose": "primary"}],
	  "selected": ["https://a.example/1"],
	  "selected_at": "2024-01-15T10:00:00Z"
	}`)

	// The legacy document is what a pre-provenance run left on disk: same
	// path, no search_provenance field at all. It is written into a run the
	// store has claimed, exactly as the pipeline writes it.
	store := newTestStore(t)
	m := testManifest(t, store, "old run", string(run.SourceModeDiscovered))
	if _, err := store.CreateRun(m); err != nil {
		t.Fatalf("creating the run: %v", err)
	}
	ref := run.ArtifactRef{
		Kind:       run.ArtifactKindCustom,
		ID:         "sources",
		Stage:      run.StageDiscovery,
		Path:       sourcesIndexPath,
		ProducedAt: run.NewTimestamp(testTime),
	}
	if _, err := store.SaveArtifact(m.ID, ref, legacy); err != nil {
		t.Fatalf("writing the legacy artifact: %v", err)
	}

	data, err := store.LoadArtifact(m.ID, sourcesIndexPath)
	if err != nil {
		t.Fatalf("loading the legacy artifact: %v", err)
	}
	var idx sourcesIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatalf("parsing the legacy artifact: %v", err)
	}
	if len(idx.Selected) != 1 || idx.Selected[0] != "https://a.example/1" {
		t.Errorf("Selected = %v", idx.Selected)
	}
	if idx.Search != nil {
		t.Errorf("Search = %v, want nil for a run recorded before provenance", idx.Search)
	}

	sum, err := BuildSummary(store, m)
	if err != nil {
		t.Fatalf("BuildSummary: %v", err)
	}
	if sum.Search != nil {
		t.Errorf("Summary.Search = %+v, want nil", sum.Search)
	}
	if sum.SourcesAttempted != 1 {
		t.Errorf("SourcesAttempted = %d, want 1", sum.SourcesAttempted)
	}
}

// Provider warnings are quoted, but a provider that emits a hundred of them
// must not bury the run's real problems.
func TestProviderWarningsAreBounded(t *testing.T) {
	warnings := make([]string, 0, 10)
	for i := range 10 {
		warnings = append(warnings, "engine "+string(rune('a'+i))+" timed out")
	}
	res := &discovery.DiscoveryResult{QueryResults: []discovery.QueryResult{{
		QueryIndex: 0, QueryText: "q", Status: discovery.QueryStatusSuccess,
		Provenance: search.Provenance{Provider: "searxng", Warnings: warnings},
	}}}

	got := searchProvenanceWarnings(res)
	if len(got) != 1 {
		t.Fatalf("warnings = %+v, want one aggregated entry", got)
	}
	if !strings.Contains(got[0].Message, "and 7 more") {
		t.Errorf("message = %q, want the remainder counted", got[0].Message)
	}
	if strings.Count(got[0].Message, "timed out") != maxProvenanceWarnings {
		t.Errorf("message = %q, want only %d quoted warnings", got[0].Message, maxProvenanceWarnings)
	}
}

// A discovery that never ran produces no warnings and no provenance.
func TestNoProvenanceMeansNoWarnings(t *testing.T) {
	if got := searchProvenanceWarnings(nil); got != nil {
		t.Errorf("warnings = %+v, want none", got)
	}
	if got := searchProvenanceWarnings(&discovery.DiscoveryResult{}); got != nil {
		t.Errorf("warnings = %+v, want none", got)
	}
}
