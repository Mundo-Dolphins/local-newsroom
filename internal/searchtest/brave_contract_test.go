package searchtest

// This file is the contract test between the Brave fake and the real Brave
// adapter. The same rule the scrapping-service contract test follows applies:
// the fake is only worth building on if it and the adapter agree, so the
// adapter is pointed at the fake here and the agreement is asserted
// directly — the result shape, the failure vocabulary and the credential
// transport.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/brave"
)

// braveTestKey is the credential both sides of the contract test agree on.
const braveTestKey = "bsk_contract-test-key"

// braveAdapter points the real adapter at a running Brave fake.
func braveAdapter(t *testing.T, baseURL string) *brave.Provider {
	t.Helper()

	p, err := brave.NewProvider(&brave.Config{
		BaseURL: baseURL,
		APIKey:  braveTestKey,
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	return p
}

// startBraveFake serves the fake and returns its URL.
func startBraveFake(t *testing.T, svc *BraveService) string {
	t.Helper()
	srv := svc.Start()
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestTheBraveAdapterAcceptsTheBraveFake is the smallest possible proof that
// the two agree: a query against the fake comes back as search results, with
// the provenance fields a run records intact.
func TestTheBraveAdapterAcceptsTheBraveFake(t *testing.T) {
	published := time.Date(2026, 2, 20, 9, 0, 0, 0, time.UTC)
	svc := NewBraveService()
	svc.SetResults(Result{
		Title:       "Dolphins land trade before deadline",
		URL:         "https://example-sports.test/dolphins-trade",
		Snippet:     "Miami complete a trade for a starting receiver.",
		PublishedAt: &published,
	})

	resp, err := braveAdapter(t, startBraveFake(t, svc)).Search(context.Background(),
		search.Request{Query: "dolphins trade", Limit: 5})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(resp.Results) != 1 {
		t.Fatalf("results = %d, want 1", len(resp.Results))
	}

	first := resp.Results[0]
	if first.URL != "https://example-sports.test/dolphins-trade" {
		t.Errorf("url = %q, want the fixture URL", first.URL)
	}
	if first.Title == nil || *first.Title != "Dolphins land trade before deadline" {
		t.Errorf("title = %v, want the fixture title", first.Title)
	}
	if first.Snippet == nil || !strings.Contains(*first.Snippet, "trade") {
		t.Errorf("snippet = %v, want the fixture snippet", first.Snippet)
	}
	// page_age is the freshness signal the research stage reads before it
	// spends a fetch, so the wire-to-contract mapping is part of the fake's
	// job to prove.
	if first.PublishedAt == nil || !first.PublishedAt.Equal(published) {
		t.Errorf("published = %v, want the fixture date through page_age", first.PublishedAt)
	}
	if got := resp.ProviderInfo[search.InfoProvider]; got != search.ProviderBrave {
		t.Errorf("provider info = %q, want %q", got, search.ProviderBrave)
	}
}

// TestTheBraveAdapterClassifiesTheBraveFakeFailures pins the failure
// vocabulary the fallback chain acts on. The distinction that matters is
// money and trust: an exhausted balance must let the chain advance, a
// refused credential must not.
func TestTheBraveAdapterClassifiesTheBraveFakeFailures(t *testing.T) {
	tests := []struct {
		scenario    BraveScenario
		unavailable bool
		class       search.Failure
		braveType   brave.ErrorType
	}{
		{BraveScenarioQuotaExhausted, true, search.FailureUnavailable, brave.TypeQuotaExhausted},
		{BraveScenarioCreditsExhausted, true, search.FailureUnavailable, brave.TypeCreditsExhausted},
		{BraveScenarioRateLimited, true, search.FailureUnavailable, brave.TypeRateLimited},
		{BraveScenarioOutage, true, search.FailureUnavailable, brave.TypeUnavailable},
		{BraveScenarioCredentialRejected, false, search.FailureRequest, brave.TypeAuthentication},
	}

	for _, tc := range tests {
		t.Run(string(tc.scenario), func(t *testing.T) {
			svc := NewBraveService()
			svc.SetScenario(tc.scenario)

			_, err := braveAdapter(t, startBraveFake(t, svc)).Search(context.Background(),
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

			var be *brave.BraveError
			if !errors.As(err, &be) {
				t.Fatalf("error %v is not a BraveError", err)
			}
			if be.Type != tc.braveType {
				t.Errorf("type = %q, want %q", be.Type, tc.braveType)
			}
			if be.Message == "" {
				t.Error("Brave's detail was dropped")
			}
		})
	}
}

// TestTheBraveCredentialNeverTravelsInAQuery is the leak-surface test for a
// header-authenticated backend: the fake records the raw query string of
// every request, and not one of them may contain the subscription token.
//
// A regression that moved the token into the URL would still authenticate
// against nothing — but the version that kept working would put a live
// credential in proxy logs and access logs, which is why this is a contract
// and not a nicety.
func TestTheBraveCredentialNeverTravelsInAQuery(t *testing.T) {
	svc := NewBraveService()
	svc.RequireKey(braveTestKey)

	_, err := braveAdapter(t, startBraveFake(t, svc)).Search(context.Background(),
		search.Request{Query: "dolphins trade", Limit: 5})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	requests := svc.Requests()
	if len(requests) == 0 {
		t.Fatal("the fake recorded no requests")
	}
	for _, r := range requests {
		if strings.Contains(r.RawQuery, braveTestKey) {
			t.Errorf("the subscription token travelled in the query string: %q", r.RawQuery)
		}
		if !r.Credentialed {
			t.Errorf("a request reached the fake without the configured token (path %q)", r.Path)
		}
		if r.Token != braveTestKey {
			t.Errorf("token = %q in %s, want the configured one", r.Token, DefaultBraveAPIHeader)
		}
	}
}

// TestTheBraveFakeRefusesARejectedToken pins the other side of the
// credential contract: with a key required, a request carrying the wrong one
// is refused, and the refusal is the documented 401 envelope the adapter
// classifies.
func TestTheBraveFakeRefusesARejectedToken(t *testing.T) {
	svc := NewBraveService()
	svc.RequireKey("bsk_the-right-key")

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet,
		startBraveFake(t, svc)+braveSearchPath+"?q=dolphins", nil)
	if err != nil {
		t.Fatalf("request build: %v", err)
	}
	req.Header.Set(DefaultBraveAPIHeader, "bsk_the-wrong-key")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
	if got := svc.Requests()[0].Credentialed; got {
		t.Error("a request with the wrong token was recorded as credentialed")
	}
}
