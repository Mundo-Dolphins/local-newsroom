package discovery

import (
	"context"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// The provenance of an exchange is recorded per query, so a run can be
// re-explained later without re-running it.
func TestQueryProvenanceIsRecordedPerQuery(t *testing.T) {
	plan := buildFakeSearchPlan("ai act", "eu official")
	responses := []search.Response{
		{
			OriginalQuery: "ai act",
			Results:       []search.SearchResult{buildSearchResult("https://example.com/a", "searxng", 1)},
			ProviderInfo: map[string]string{
				search.InfoProvider:  "searxng",
				search.InfoAttempted: "searxng",
				search.InfoElapsedMS: "42",
			},
		},
		{
			OriginalQuery: "eu official",
			Results:       []search.SearchResult{buildSearchResult("https://europa.eu/b", "searxng", 1)},
			ProviderInfo: map[string]string{
				search.InfoProvider:  "searxng",
				search.InfoAttempted: "scrapping-service, searxng",
				search.InfoSkipped:   "scrapping-service",
				search.InfoFallback:  "true",
				search.InfoStale:     "true",
				search.InfoFromCache: "true",
				search.InfoWarnings:  "engine duckduckgo timed out",
			},
		},
	}

	disc := NewDiscovery(NewFakePlanner(plan), NewFakeProvider(responses), DefaultConfig())
	result, err := disc.Discover(context.Background(), "AI Act", "en", nil)
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}

	prov := result.QueryProvenances()
	if len(prov) != 2 {
		t.Fatalf("QueryProvenances() = %d entries, want 2", len(prov))
	}

	first := prov[0]
	if first.QueryIndex != 0 || first.Query != "ai act" {
		t.Errorf("first entry = %+v, want query 0 'ai act'", first)
	}
	if first.Provider != "searxng" {
		t.Errorf("first Provider = %q, want searxng", first.Provider)
	}
	if first.Status != QueryStatusSuccess {
		t.Errorf("first Status = %q, want success", first.Status)
	}
	if first.ResultsReturned != 1 {
		t.Errorf("first ResultsReturned = %d, want 1", first.ResultsReturned)
	}
	// The elapsed time is measured by the caller, so it is always recorded
	// even when the provider reports none.
	if first.ElapsedMS < 0 {
		t.Errorf("first ElapsedMS = %d, want a measured value", first.ElapsedMS)
	}

	second := prov[1]
	if !second.Fallback {
		t.Error("second Fallback = false, want true")
	}
	if !second.Stale || !second.FromCache {
		t.Errorf("second cache state = %+v, want stale and from cache", second)
	}
	if len(second.Attempted) != 2 || second.Attempted[0] != "scrapping-service" {
		t.Errorf("second Attempted = %v, want the full order", second.Attempted)
	}
	if len(second.Skipped) != 1 || second.Skipped[0] != "scrapping-service" {
		t.Errorf("second Skipped = %v", second.Skipped)
	}
	if len(second.Warnings) != 1 || second.Warnings[0] != "engine duckduckgo timed out" {
		t.Errorf("second Warnings = %v", second.Warnings)
	}
}

// A failed query still records what the chain tried: that is precisely when an
// operator wants to know.
func TestQueryProvenanceRecordsAFailedChain(t *testing.T) {
	plan := buildFakeSearchPlan("ai act")
	provider := NewFakeProvider(nil).WithError(&stubAggregate{
		backends: []string{"scrapping-service", "searxng"},
	})

	disc := NewDiscovery(NewFakePlanner(plan), provider, DefaultConfig())
	results := disc.executeQueries(context.Background(), plan)

	if len(results) != 1 {
		t.Fatalf("executeQueries returned %d results, want 1", len(results))
	}
	qr := results[0]
	if qr.Status != QueryStatusFailed {
		t.Errorf("Status = %q, want failed", qr.Status)
	}
	if got := qr.Provenance.Attempted; len(got) != 2 || got[1] != "searxng" {
		t.Errorf("Attempted = %v, want the chain's backends", got)
	}
	if qr.Provenance.Provider != "" {
		t.Errorf("Provider = %q, want none (nothing answered)", qr.Provenance.Provider)
	}
	if qr.Error == "" {
		t.Error("Error is empty; the failure reason must survive")
	}
}

// stubAggregate mimics a fallback chain that could not serve anything: an
// error that carries the trail of backends it walked.
type stubAggregate struct{ backends []string }

func (s *stubAggregate) Error() string {
	return "all " + strings.Join(s.backends, ", ") + " search providers failed"
}

func (s *stubAggregate) AttemptedProviders() []string { return s.backends }

// The run-level summary aggregates the per-query records so a view can state
// the outcome in one line.
func TestSearchProvenanceAggregatesTheRun(t *testing.T) {
	plan := buildFakeSearchPlan("q1", "q2", "q3")
	responses := []search.Response{
		{
			OriginalQuery: "q1",
			Results:       []search.SearchResult{buildSearchResult("https://a.example/1", "searxng", 1)},
			ProviderInfo:  map[string]string{search.InfoProvider: "searxng"},
		},
		{
			OriginalQuery: "q2",
			Results:       []search.SearchResult{buildSearchResult("https://b.example/2", "searxng", 1)},
			ProviderInfo: map[string]string{
				search.InfoProvider:  "searxng",
				search.InfoAttempted: "scrapping-service, searxng",
				search.InfoFallback:  "true",
				search.InfoWarnings:  "cache is cold",
			},
		},
		{
			OriginalQuery: "q3",
			Results:       []search.SearchResult{buildSearchResult("https://c.example/3", "searxng", 1)},
			ProviderInfo: map[string]string{
				search.InfoProvider:  "searxng",
				search.InfoStale:     "true",
				search.InfoFromCache: "true",
				search.InfoWarnings:  "cache is cold",
			},
		},
	}

	disc := NewDiscovery(NewFakePlanner(plan), NewFakeProvider(responses), DefaultConfig())
	result, err := disc.Discover(context.Background(), "topic", "en", nil)
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}

	sum := result.Provenance()
	if sum.Queries != 3 {
		t.Errorf("Queries = %d, want 3", sum.Queries)
	}
	if len(sum.Providers) != 1 || sum.Providers[0] != "searxng" {
		t.Errorf("Providers = %v, want one entry", sum.Providers)
	}
	if len(sum.Attempted) != 2 {
		t.Errorf("Attempted = %v, want both backends once", sum.Attempted)
	}
	if sum.FallbackQueries != 1 {
		t.Errorf("FallbackQueries = %d, want 1", sum.FallbackQueries)
	}
	if sum.StaleQueries != 1 || sum.CachedQueries != 1 {
		t.Errorf("StaleQueries = %d, CachedQueries = %d, want 1 and 1", sum.StaleQueries, sum.CachedQueries)
	}
	// A warning repeated across queries is one fact, not three.
	if len(sum.Warnings) != 1 || sum.Warnings[0] != "cache is cold" {
		t.Errorf("Warnings = %v, want the distinct warning once", sum.Warnings)
	}
	for i, q := range result.QueryResults {
		if q.Provenance.ElapsedMS < 0 {
			t.Errorf("query %d ElapsedMS = %d", i, q.Provenance.ElapsedMS)
		}
	}
}

func TestSearchProvenanceOfAnEmptyDiscoverySaysNothing(t *testing.T) {
	var nilResult *DiscoveryResult
	if sum := nilResult.Provenance(); sum.Queries != 0 || sum.Providers != nil {
		t.Errorf("nil result summary = %+v", sum)
	}
	if prov := (&DiscoveryResult{}).QueryProvenances(); prov != nil {
		t.Errorf("empty QueryProvenances = %v, want nil", prov)
	}

	// A run that did not search produces no provenance at all. Discovery
	// refuses an empty plan, so the record is empty by construction here.
	if got := (&DiscoveryResult{Candidates: []Candidate{}}).QueryProvenances(); got != nil {
		t.Errorf("QueryProvenances = %v, want nil for a run with no queries", got)
	}
}

// Candidates keep the provider that discovered them, so the review bundle can
// cite where a source came from.
func TestCandidatesKeepTheDiscoveringProvider(t *testing.T) {
	plan := buildFakeSearchPlan("ai act")
	responses := []search.Response{{
		OriginalQuery: "ai act",
		Results: []search.SearchResult{
			buildSearchResult("https://example.com/keep", "scrapping-service", 1),
		},
		ProviderInfo: map[string]string{search.InfoProvider: "scrapping-service"},
	}}

	disc := NewDiscovery(NewFakePlanner(plan), NewFakeProvider(responses), DefaultConfig())
	result, err := disc.Discover(context.Background(), "AI Act", "en", nil)
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	if len(result.Candidates) == 0 {
		t.Fatal("expected a candidate")
	}
	if got := result.Candidates[0].BestProviderName; got != "scrapping-service" {
		t.Errorf("BestProviderName = %q, want scrapping-service", got)
	}
}

// A cancelled context still records the exchange it gave up on.
func TestQueryProvenanceRecordsCancellation(t *testing.T) {
	plan := buildFakeSearchPlan("q1", "q2")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	disc := NewDiscovery(NewFakePlanner(plan), NewFakeProvider(nil), DefaultConfig())
	results := disc.executeQueries(ctx, plan)
	if len(results) == 0 {
		t.Fatal("expected the cancellation to be recorded")
	}
	for _, qr := range results {
		if qr.Provenance.Provider != "" {
			t.Errorf("cancelled query claims provider %q", qr.Provenance.Provider)
		}
	}
	if results[0].Status != QueryStatusCancelled {
		t.Errorf("Status = %q, want cancelled", results[0].Status)
	}
}
