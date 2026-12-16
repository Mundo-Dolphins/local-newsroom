package review

import (
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/discovery"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// The bundle cites which search provider discovered each source, so a reader
// can tell where the evidence came from.
func TestRenderCitesTheDiscoveringProvider(t *testing.T) {
	b := &Bundle{
		Status:     run.RunStatusSucceeded,
		RunID:      "run-20260711T100000Z-abcdef01",
		Topic:      "AI Act",
		SourceMode: run.SourceModeDiscovered,
		SourcesSelected: []string{
			"https://europa.eu/ai-act",
			"https://example.com/report",
		},
		FetchResults: []SourceFetch{
			{URL: "https://europa.eu/ai-act", Title: "AI Act", OK: true},
			{URL: "https://example.com/report", Title: "Report", OK: true},
		},
		FetchSuccesses: 2,
		SourceProviders: map[string]string{
			"https://europa.eu/ai-act":   "scrapping-service",
			"https://example.com/report": "searxng",
		},
	}

	doc := b.Render()
	for _, want := range []string{"## Sources", "Found by", "scrapping-service", "searxng"} {
		if !strings.Contains(doc, want) {
			t.Errorf("render lacks %q:\n%s", want, doc)
		}
	}
}

// A run whose provenance is unknown must not grow an empty column: an empty
// column reads as "no provider found anything".
func TestRenderOmitsTheProviderColumnWhenUnknown(t *testing.T) {
	b := &Bundle{
		Status:          run.RunStatusSucceeded,
		RunID:           "run-20260711T100000Z-abcdef02",
		Topic:           "AI Act",
		SourcesSelected: []string{"https://example.com/report"},
		FetchResults:    []SourceFetch{{URL: "https://example.com/report", OK: true}},
		FetchSuccesses:  1,
	}

	doc := b.Render()
	if strings.Contains(doc, "Found by") {
		t.Errorf("render grew a provider column with nothing to show:\n%s", doc)
	}
	if !strings.Contains(doc, "## Sources") {
		t.Errorf("sources section is missing:\n%s", doc)
	}
}

// The provenance section records who served each query, including the case an
// audit cares about: a fallback that answered from a stale cache.
func TestRenderSearchProvenance(t *testing.T) {
	b := &Bundle{
		Status:          run.RunStatusSucceeded,
		RunID:           "run-20260711T100000Z-abcdef03",
		Topic:           "AI Act",
		SourcesSelected: []string{"https://europa.eu/ai-act"},
		SearchProvenance: []discovery.QueryProvenance{
			{
				QueryIndex: 0, Query: "ai act", Status: discovery.QueryStatusSuccess,
				ResultsReturned: 5,
				Provenance: search.Provenance{
					Provider: "searxng", Attempted: []string{"scrapping-service", "searxng"},
					Skipped: []string{"scrapping-service"}, Fallback: true,
				},
			},
			{
				QueryIndex: 1, Query: "eu official", Status: discovery.QueryStatusSuccess,
				ResultsReturned: 0,
				Provenance: search.Provenance{
					Provider: "searxng", Attempted: []string{"searxng"}, Stale: true, FromCache: true,
					Warnings: []string{"cache is cold"}, ElapsedMS: 8,
				},
			},
		},
	}

	doc := b.Render()
	for _, want := range []string{
		"### Search provenance",
		"ai act",
		"eu official",
		"searxng",
		"(fallback)",
		"skipped: scrapping-service",
		"stale",
		"Provider warnings:",
		"cache is cold",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("render lacks %q:\n%s", want, doc)
		}
	}
}

// A run with no search provenance renders no section at all.
func TestRenderOmitsSearchProvenanceWhenAbsent(t *testing.T) {
	b := &Bundle{
		Status:          run.RunStatusSucceeded,
		RunID:           "run-20260711T100000Z-abcdef04",
		Topic:           "AI Act",
		SourcesSelected: []string{"https://example.com/x"},
	}
	doc := b.Render()
	if strings.Contains(doc, "Search provenance") {
		t.Errorf("render grew a provenance section for a run that did not search:\n%s", doc)
	}
}

// sourceProviders keeps the best-ranked provider for a URL and ignores
// candidates that carry no provider at all.
func TestSourceProvidersKeepsTheBestProvider(t *testing.T) {
	got := sourceProviders([]discovery.Candidate{
		{CandidateURL: "https://a.example/1", BestProviderName: "searxng"},
		{CandidateURL: "https://b.example/2"},
		{CandidateURL: "  ", BestProviderName: "searxng"},
	})
	if got["https://a.example/1"] != "searxng" {
		t.Errorf("a.example = %q", got["https://a.example/1"])
	}
	if _, ok := got["https://b.example/2"]; ok {
		t.Errorf("a candidate without a provider must not be recorded: %v", got)
	}
	if len(got) != 1 {
		t.Errorf("sourceProviders = %v, want one entry", got)
	}
	if got := sourceProviders(nil); len(got) != 0 {
		t.Errorf("sourceProviders(nil) = %v, want empty", got)
	}
}
