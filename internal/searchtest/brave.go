package searchtest

// This file is the offline fake of the Brave Search API's Web Search
// endpoint (issue #260). It follows the package rule stated in
// searchtest.go: the fake serves the *wire contract* — the same path, the
// same query parameters, the same result and error envelopes — so tests
// exercise the real adapter, JSON decoding and failure classification with
// no network and no bill.
//
// Brave differs from the scrapping-service fake in the two ways that matter
// for a paid backend:
//
//   - The credential travels in a **header** (`X-Subscription-Token`), so a
//     request whose query string carries the key is a defect, and the fake
//     records the raw query string precisely so a contract test can prove it
//     never happens.
//   - Failures are **billed events with codes**: an exhausted quota, an
//     exhausted prepaid balance and a refused token are distinct scenarios
//     with distinct published codes, and the fallback chain treats them
//     differently. The fake reproduces each one's documented shape.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"
)

// DefaultBraveAPIHeader is the header Brave reads the subscription token
// from, matching brave.DefaultAPIHeader.
const DefaultBraveAPIHeader = "X-Subscription-Token"

// braveSearchPath is the Web Search endpoint below the API host. The fake
// refuses any other path: an adapter that grows a second endpoint without
// the fake learning about it should fail loudly, not be answered.
const braveSearchPath = "/res/v1/web/search"

// BraveScenario names the behaviour a BraveService is set to.
//
// The scenarios are Brave's own failure vocabulary — the published error
// codes on billing and rate-limit responses, plus the refusals a fallback
// chain has to distinguish — and nothing invented.
type BraveScenario string

const (
	// BraveScenarioSuccess is an answered query with a healthy quota.
	BraveScenarioSuccess BraveScenario = "success"
	// BraveScenarioQuotaExhausted is the plan's monthly request quota gone
	// (HTTP 429, code QUOTA_LIMITED). Retryable in name only: it does not
	// come back until the month rolls over, but the request itself was fine,
	// so another backend can serve it.
	BraveScenarioQuotaExhausted BraveScenario = "quota_exhausted"
	// BraveScenarioCreditsExhausted is the prepaid balance too low for the
	// request (HTTP 402, code CREDIT_EXHAUSTED). Only a top-up helps.
	BraveScenarioCreditsExhausted BraveScenario = "credits_exhausted"
	// BraveScenarioRateLimited is the per-second burst limit (HTTP 429, code
	// RATE_LIMITED). The one-second window rolls over, so this is transient.
	BraveScenarioRateLimited BraveScenario = "rate_limited"
	// BraveScenarioCredentialRejected is a refused subscription token
	// (HTTP 401, code SUBSCRIPTION_NOT_FOUND). The request and the backend
	// are fine; the credential is not, and no other backend inherits the
	// problem.
	// #nosec G101 -- a scenario name, not a credential: it contains the word
	// "credential" and nothing else credential-shaped.
	BraveScenarioCredentialRejected BraveScenario = "credential_rejected"
	// BraveScenarioOutage is Brave failing: 5xx.
	BraveScenarioOutage BraveScenario = "outage"
)

// BraveRequest is one recorded call, kept so a test can assert which queries
// arrived, with which credential — and that the credential arrived in the
// header rather than the query string.
type BraveRequest struct {
	Method string
	Path   string
	// Query is the q parameter the adapter sent.
	Query string
	// RawQuery is the full query string, verbatim. A contract test reads
	// this to prove the subscription token never travels in the URL.
	RawQuery string
	// Token is the subscription token the request presented.
	Token string
	// Credentialed reports whether the request presented the configured
	// token. It is recorded whether or not the fake enforces it.
	Credentialed bool
}

// BraveService is an offline fake of the Brave Search API's Web Search
// endpoint.
//
// The zero value is not useful; use NewBraveService. A BraveService is safe
// for concurrent use: a run may issue several queries at once, and the
// request log is shared.
type BraveService struct {
	mu sync.Mutex

	scenario BraveScenario
	results  []Result

	// authKey is the token the service accepts; empty means it accepts
	// anything.
	authKey string

	requests []BraveRequest
}

// NewBraveService returns a fake answering the success scenario with the
// default fixtures and accepting any credential.
func NewBraveService() *BraveService {
	return &BraveService{
		scenario: BraveScenarioSuccess,
		results:  DefaultResults(),
	}
}

// Start serves the fake on a loopback port and returns the test server. The
// caller closes it (normally with t.Cleanup).
func (s *BraveService) Start() *httptest.Server { return httptest.NewServer(s) }

// ServeHTTP implements http.Handler.
func (s *BraveService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	entry := BraveRequest{
		Method:   r.Method,
		Path:     r.URL.Path,
		Query:    query.Get("q"),
		RawQuery: r.URL.RawQuery,
		Token:    r.Header.Get(DefaultBraveAPIHeader),
	}

	s.mu.Lock()
	scenario := s.scenario
	results := s.results
	authKey := s.authKey
	s.mu.Unlock()

	entry.Credentialed = authKey == "" || entry.Token == authKey

	s.mu.Lock()
	s.requests = append(s.requests, entry)
	s.mu.Unlock()

	// A configured key is enforced: a request that does not present it is
	// refused with Brave's documented 401, the same shape the
	// credential_rejected scenario serves.
	if authKey != "" && entry.Token != authKey {
		writeBraveError(w, http.StatusUnauthorized, "SUBSCRIPTION_NOT_FOUND",
			"The provided subscription token is not valid.")
		return
	}

	// Only the Web Search endpoint exists on the real service. A probe of
	// anywhere else is a wrong path, and answering it would hide that.
	if r.Method != http.MethodGet || r.URL.Path != braveSearchPath {
		writeBraveError(w, http.StatusNotFound, "",
			"The resource requested could not be found.")
		return
	}

	switch scenario {
	case BraveScenarioCredentialRejected:
		writeBraveError(w, http.StatusUnauthorized, "SUBSCRIPTION_NOT_FOUND",
			"The provided subscription token is not valid.")
		return
	case BraveScenarioRateLimited:
		writeBraveError(w, http.StatusTooManyRequests, "RATE_LIMITED",
			"You have exceeded your per-second rate limit.")
		return
	case BraveScenarioQuotaExhausted:
		writeBraveError(w, http.StatusTooManyRequests, "QUOTA_LIMITED",
			"You have exhausted your monthly quota.")
		return
	case BraveScenarioCreditsExhausted:
		writeBraveError(w, http.StatusPaymentRequired, "CREDIT_EXHAUSTED",
			"Your prepaid balance is too low to process this request.")
		return
	case BraveScenarioOutage:
		writeBraveError(w, http.StatusServiceUnavailable, "",
			"Brave is temporarily unavailable.")
		return
	}

	setBraveRateLimitHeaders(w.Header(), scenario)
	writeJSON(w, http.StatusOK, map[string]any{
		"type":  "search",
		"query": map[string]any{"original": entry.Query},
		"web": map[string]any{
			"type":    "search",
			"results": wireBraveResults(results),
		},
	})
}

// SetScenario sets the behaviour every subsequent request answers with.
func (s *BraveService) SetScenario(scenario BraveScenario) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scenario = scenario
}

// SetResults replaces the fixture results returned by a successful query.
func (s *BraveService) SetResults(results ...Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.results = results
}

// RequireKey makes the service reject requests that do not present key in
// the subscription-token header. Passing "" accepts anything.
func (s *BraveService) RequireKey(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authKey = key
}

// Requests returns the recorded calls in order.
func (s *BraveService) Requests() []BraveRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]BraveRequest(nil), s.requests...)
}

// SearchCalls counts the successful-path Web Search calls the fake received.
func (s *BraveService) SearchCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.requests {
		if r.Method == http.MethodGet && r.Path == braveSearchPath {
			n++
		}
	}
	return n
}

// Reset clears the request log, leaving the configured behaviour in place.
func (s *BraveService) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = nil
}

// String describes the fake in a test failure message.
func (s *BraveService) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprintf("searchtest.BraveService{scenario=%q, requests=%d}", s.scenario, len(s.requests))
}

// wireBraveResults maps the fixtures onto Brave's web result shape.
func wireBraveResults(results []Result) []map[string]any {
	out := make([]map[string]any, 0, len(results))
	for _, res := range results {
		entry := map[string]any{
			"title":       res.Title,
			"url":         res.URL,
			"description": res.Snippet,
		}
		// page_age is Brave's publication date; the format the adapter
		// documents is RFC 3339.
		if res.PublishedAt != nil {
			entry["page_age"] = res.PublishedAt.Format(time.RFC3339)
		}
		out = append(out, entry)
	}
	return out
}

// writeBraveError answers with Brave's error envelope.
func writeBraveError(w http.ResponseWriter, status int, code, detail string) {
	err := map[string]any{"status": status, "detail": detail}
	if code != "" {
		err["code"] = code
	}
	writeJSON(w, status, map[string]any{
		"type":  "ErrorResponse",
		"error": err,
	})
}

// setBraveRateLimitHeaders writes the X-RateLimit-* headers Brave documents
// on responses to an authenticated request. The values are positional:
// per-second burst first, monthly quota second.
//
// The headers are only written where they bear on behaviour: a healthy plan
// on success, an empty monthly quota when the quota scenario says the plan
// is spent. A failure the headers cannot describe carries none, because
// claiming a quota figure would be a claim the fake cannot support.
func setBraveRateLimitHeaders(header http.Header, scenario BraveScenario) {
	switch scenario {
	case BraveScenarioSuccess:
		header.Set("X-RateLimit-Limit", "50,100000")
		header.Set("X-RateLimit-Remaining", "49,99999")
		header.Set("X-RateLimit-Reset", "1,2592000")
	case BraveScenarioQuotaExhausted:
		header.Set("X-RateLimit-Limit", "50,100000")
		header.Set("X-RateLimit-Remaining", "0,0")
		header.Set("X-RateLimit-Reset", "1,2592000")
	}
}
