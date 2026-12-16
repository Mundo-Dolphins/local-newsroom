package searchtest

// This file is the contract test between the fake and the real adapter.
//
// The fake exists so a test can prove something about the newsroom's
// scrapping-service support without a network. That is only true if the fake
// and the adapter agree — if the fake's metadata block were misnamed, or its
// error envelope malformed, every test built on it would pass while the
// adapter would fail in production. So the adapter is pointed at the fake
// here, and the agreement is asserted directly.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/scrappingservice"
)

// adapterProvider points the real adapter at a running fake.
func adapterProvider(t *testing.T, baseURL string) *scrappingservice.Provider {
	t.Helper()

	p, err := scrappingservice.NewProvider(&scrappingservice.Config{
		BaseURL:     baseURL,
		HTTPTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	return p
}

// startFake serves the fake and returns its URL.
func startFake(t *testing.T, svc *Service) string {
	t.Helper()
	srv := svc.Start()
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestTheAdapterAcceptsTheFakeService is the smallest possible proof that the
// two agree: a query against the fake comes back as search results.
func TestTheAdapterAcceptsTheFakeService(t *testing.T) {
	svc := NewService()
	url := startFake(t, svc)

	p := adapterProvider(t, url)
	resp, err := p.Search(context.Background(), search.Request{Query: "tuca pelfrey", Limit: 5})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(resp.Results) != len(DefaultResults()) {
		t.Fatalf("results = %d, want %d", len(resp.Results), len(DefaultResults()))
	}

	first := resp.Results[0]
	if first.URL != DefaultResults()[0].URL {
		t.Errorf("url = %q, want the fixture URL", first.URL)
	}
	if first.Title == nil || *first.Title != DefaultResults()[0].Title {
		t.Errorf("title = %v, want the fixture title", first.Title)
	}
	// The service reports which routed provider answered; the adapter keeps
	// it, and that is the provenance a run records.
	if first.ProviderName != "duckduckgo+duckduckgo" && first.ProviderName != "duckduckgo" {
		t.Errorf("provider = %q, want the routed provider", first.ProviderName)
	}
	if resp.ProviderInfo[search.InfoProvider] == "" {
		t.Errorf("provider info = %v, want the answering provider", resp.ProviderInfo)
	}
}

// TestTheAdapterReadsCacheProvenanceFromTheFake pins the provenance fields a
// cached answer must carry, since a run reports them to the operator.
func TestTheAdapterReadsCacheProvenanceFromTheFake(t *testing.T) {
	tests := []struct {
		scenario  Scenario
		fromCache bool
		stale     bool
		warning   bool
	}{
		{ScenarioSuccess, false, false, false},
		{ScenarioCacheHit, true, false, false},
		{ScenarioStale, true, true, true},
	}

	for _, tc := range tests {
		t.Run(string(tc.scenario), func(t *testing.T) {
			svc := NewService()
			svc.SetScenario(tc.scenario)

			resp, err := adapterProvider(t, startFake(t, svc)).Search(context.Background(),
				search.Request{Query: "q", Limit: 5})
			if err != nil {
				t.Fatalf("Search: %v", err)
			}

			prov := search.ProvenanceFrom(resp.ProviderInfo, 0)
			if prov.Provider == "" {
				t.Error("provenance names no provider")
			}
			if prov.Stale != tc.stale {
				t.Errorf("stale = %v, want %v", prov.Stale, tc.stale)
			}
			if tc.warning && len(prov.Warnings) == 0 {
				t.Error("a stale answer carries no warning through the adapter")
			}
		})
	}
}

// TestTheAdapterClassifiesTheFakeFailures pins the failure vocabulary: an
// operator's "why did the run find nothing?" depends on these being right.
func TestTheAdapterClassifiesTheFakeFailures(t *testing.T) {
	tests := []struct {
		scenario    Scenario
		unavailable bool
		class       search.Failure
	}{
		{ScenarioValidationError, false, search.FailureRequest},
		{ScenarioRateLimited, true, search.FailureUnavailable},
		{ScenarioOutage, true, search.FailureUnavailable},
	}

	for _, tc := range tests {
		t.Run(string(tc.scenario), func(t *testing.T) {
			svc := NewService()
			t.Cleanup(svc.Start().Close)
			svc.SetScenario(tc.scenario)

			_, err := adapterProvider(t, startFake(t, svc)).Search(context.Background(),
				search.Request{Query: "q", Limit: 5})
			if err == nil {
				t.Fatal("Search succeeded against a failing service")
			}
			if got := search.Classify(err); got != tc.class {
				t.Errorf("Classify = %q, want %q", got, tc.class)
			}
			unavailable, ok := err.(search.Unavailable)
			if !ok {
				t.Fatalf("error %v does not answer Unavailable()", err)
			}
			if got := unavailable.Unavailable(); got != tc.unavailable {
				t.Errorf("Unavailable = %v, want %v", got, tc.unavailable)
			}

			var se *scrappingservice.ServiceError
			if !errors.As(err, &se) {
				t.Fatalf("error %v is not a ServiceError", err)
			}
			if se.Message == "" {
				t.Error("the service's message was dropped")
			}
		})
	}
}

// TestTheAdapterDiagnosticsReadTheFakeSelfReport pins the self-report the
// `newsroom search check` command renders.
func TestTheAdapterDiagnosticsReadTheFakeSelfReport(t *testing.T) {
	svc := NewService()

	diags, err := adapterProvider(t, startFake(t, svc)).Diagnostics(context.Background())
	if err != nil {
		t.Fatalf("Diagnostics: %v", err)
	}
	if diags.Health == nil || diags.Health.Status != "ok" {
		t.Fatalf("health = %+v, want ok", diags.Health)
	}
	if diags.Health.Readiness != search.HealthOK {
		t.Errorf("readiness = %q, want ok", diags.Health.Readiness)
	}
	if diags.Capabilities == nil {
		t.Fatal("capabilities are missing")
	}
	if len(diags.Capabilities.Providers) != 2 {
		t.Errorf("providers = %+v, want the two fixture backends", diags.Capabilities.Providers)
	}
	if !containsString(diags.Capabilities.Verticals, "news") {
		t.Errorf("verticals = %v, want news", diags.Capabilities.Verticals)
	}
}

// TestTheAdapterSurvivesAFakeWithoutHealth keeps the "not reported, not
// broken" rule honest: a service missing the endpoints still reports.
func TestTheAdapterSurvivesAFakeWithoutHealth(t *testing.T) {
	svc := NewService()
	svc.SetHealth(nil)
	svc.SetReady(nil)
	svc.SetCapabilities(nil)
	url := startFake(t, svc)

	diags, err := adapterProvider(t, url).Diagnostics(context.Background())
	if err != nil {
		t.Fatalf("Diagnostics: %v", err)
	}
	if diags.Health != nil || diags.Capabilities != nil {
		t.Errorf("diags = %+v, want an empty report", diags)
	}

	// The search still works: the self-report is an add-on, never a gate.
	if _, err := adapterProvider(t, url).Search(context.Background(),
		search.Request{Query: "q", Limit: 5}); err != nil {
		t.Errorf("Search without a self-report: %v", err)
	}
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
