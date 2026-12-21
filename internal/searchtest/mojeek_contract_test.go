package searchtest

// This file is the contract test between the Mojeek fake and the real
// Mojeek adapter. The rule the other contract tests follow applies with
// extra force here: the whole point of the fake is the *in-body* failure
// channel — an HTTP 200 carrying `status: "ERROR: ..."` — so the agreement
// under test is that the adapter reads that channel and classifies it the
// way the fallback chain needs, instead of mistaking a dead backend for a
// successful empty search.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/mojeek"
)

// mojeekTestKey is the credential both sides of the contract test agree on.
const mojeekTestKey = "mje_contract-test-key"

// mojeekAdapter points the real adapter at a running Mojeek fake.
func mojeekAdapter(t *testing.T, baseURL string) *mojeek.Provider {
	t.Helper()

	p, err := mojeek.NewProvider(&mojeek.Config{
		BaseURL: baseURL,
		APIKey:  mojeekTestKey,
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	return p
}

// startMojeekFake serves the fake and returns its URL.
func startMojeekFake(t *testing.T, svc *MojeekService) string {
	t.Helper()
	srv := svc.Start()
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestTheMojeekAdapterAcceptsTheMojeekFake is the smallest possible proof
// that the two agree: a query against the fake comes back as search results,
// with the provenance fields a run records intact.
func TestTheMojeekAdapterAcceptsTheMojeekFake(t *testing.T) {
	published := time.Date(2026, 2, 20, 9, 0, 0, 0, time.UTC)
	svc := NewMojeekService()
	svc.SetResults(Result{
		Title:       "Dolphins land trade before deadline",
		URL:         "https://example-sports.test/dolphins-trade",
		Snippet:     "Miami complete a trade for a starting receiver.",
		PublishedAt: &published,
	})

	resp, err := mojeekAdapter(t, startMojeekFake(t, svc)).Search(context.Background(),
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
	// pdate is the freshness signal #261 exists for: the research stage
	// reads it before it spends a fetch on the page.
	if first.PublishedAt == nil || !first.PublishedAt.Equal(published) {
		t.Errorf("published = %v, want the fixture date through pdate", first.PublishedAt)
	}
	if got := resp.ProviderInfo[search.InfoProvider]; got != search.ProviderMojeek {
		t.Errorf("provider info = %q, want %q", got, search.ProviderMojeek)
	}
}

// TestTheMojeekAdapterReadsTheInBodyFailures is the core of #261: the
// failures arrive inside HTTP 200s, and the chain's decision — advance or
// stop — is made from their free text.
//
// An adapter that only inspected the HTTP status would classify the daily
// limit as success-with-zero-results and freeze the fallback chain; every
// row here is a case that mistake would get wrong.
func TestTheMojeekAdapterReadsTheInBodyFailures(t *testing.T) {
	tests := []struct {
		scenario    MojeekScenario
		unavailable bool
		class       search.Failure
		mojeekType  mojeek.ErrorType
	}{
		// The documented example, inside a 200: the chain must advance.
		{MojeekScenarioDailyLimit, true, search.FailureUnavailable, mojeek.TypeRateLimited},
		// Free text nobody anticipated: the contract says an unanticipated
		// shape must not disable the fallback.
		{MojeekScenarioProviderError, true, search.FailureUnavailable, mojeek.TypeProviderError},
		// A refused credential describes the deployment, not the moment:
		// falling back would hide a misconfiguration behind a chain that
		// appears to work.
		{MojeekScenarioCredentialRejected, false, search.FailureRequest, mojeek.TypeAuthentication},
		// The HTTP statuses a deployment still produces.
		{MojeekScenarioRateLimited, true, search.FailureUnavailable, mojeek.TypeRateLimited},
		{MojeekScenarioOutage, true, search.FailureUnavailable, mojeek.TypeUnavailable},
	}

	for _, tc := range tests {
		t.Run(string(tc.scenario), func(t *testing.T) {
			svc := NewMojeekService()
			svc.SetScenario(tc.scenario)

			_, err := mojeekAdapter(t, startMojeekFake(t, svc)).Search(context.Background(),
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

			var me *mojeek.MojeekError
			if !errors.As(err, &me) {
				t.Fatalf("error %v is not a MojeekError", err)
			}
			if me.Type != tc.mojeekType {
				t.Errorf("type = %q, want %q", me.Type, tc.mojeekType)
			}
			if me.Message == "" {
				t.Error("Mojeek's message was dropped")
			}
		})
	}
}

// TestTheMojeekAdapterRedactsTheKeyFromErrorText pins the leak-surface rule
// for the backend whose credential travels in a URL: Mojeek's error text is
// free and could echo the request back, so every message the adapter keeps
// must pass through its redactor before a run records it.
func TestTheMojeekAdapterRedactsTheKeyFromErrorText(t *testing.T) {
	svc := NewMojeekService()
	svc.SetScenario(MojeekScenarioDailyLimit)
	// The fake echoes the key back the way a hostile or careless upstream
	// might: free text that quotes the request.
	svc.SetBodyError("Daily Limit Reached for account " + mojeekTestKey)

	_, err := mojeekAdapter(t, startMojeekFake(t, svc)).Search(context.Background(),
		search.Request{Query: "q", Limit: 5})
	if err == nil {
		t.Fatal("Search succeeded against a failing service")
	}
	if strings.Contains(err.Error(), mojeekTestKey) {
		t.Errorf("the API key survived into the error text: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("error %q does not say the credential was redacted", err.Error())
	}
	// Redaction must not lose the failure: the operator still needs to know
	// what happened.
	if !strings.Contains(err.Error(), "Daily Limit Reached") {
		t.Errorf("error %q lost the failure message", err.Error())
	}
}

// TestTheMojeekCredentialTravelsInTheQueryParameter documents the one place
// the key is *supposed* to appear: Mojeek publishes no header scheme, so the
// fake records the key arriving in api_key, on every request.
func TestTheMojeekCredentialTravelsInTheQueryParameter(t *testing.T) {
	svc := NewMojeekService()
	svc.RequireKey(mojeekTestKey)

	_, err := mojeekAdapter(t, startMojeekFake(t, svc)).Search(context.Background(),
		search.Request{Query: "dolphins trade", Limit: 5})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	requests := svc.Requests()
	if len(requests) == 0 {
		t.Fatal("the fake recorded no requests")
	}
	for _, r := range requests {
		if !r.Keyed {
			t.Errorf("a request reached the fake without the configured api_key (path %q)", r.Path)
		}
		if !strings.Contains(r.RawQuery, "api_key="+mojeekTestKey) {
			t.Errorf("query %q does not carry the key in api_key", r.RawQuery)
		}
	}
}

// TestTheMojeekFakeRefusesAWrongKeyInBody pins the other side of the
// credential contract: with a key required, a request carrying the wrong one
// is refused inside a 200 — the refusal shape Mojeek documents.
func TestTheMojeekFakeRefusesAWrongKeyInBody(t *testing.T) {
	svc := NewMojeekService()
	svc.RequireKey("mje_the-right-key")

	p, err := mojeek.NewProvider(&mojeek.Config{
		BaseURL: startMojeekFake(t, svc),
		APIKey:  "mje_the-wrong-key",
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	_, err = p.Search(context.Background(), search.Request{Query: "dolphins trade", Limit: 5})
	if err == nil {
		t.Fatal("Search succeeded with the wrong credential")
	}
	if search.Classify(err) != search.FailureRequest {
		t.Errorf("Classify = %q, want a request failure: %v", search.Classify(err), err)
	}
	for _, r := range svc.Requests() {
		if r.Keyed {
			t.Error("a request with the wrong key was recorded as keyed")
		}
	}
}
