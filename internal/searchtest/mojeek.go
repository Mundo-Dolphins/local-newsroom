package searchtest

// This file is the offline fake of the Mojeek Search API (issue #261). It
// follows the package rule stated in searchtest.go: the fake serves the
// *wire contract* — the same endpoint, query parameters, result envelope and
// status vocabulary — so tests exercise the real adapter with no network and
// no bill.
//
// Mojeek differs from the other fakes in the two ways #261 calls out:
//
//   - The credential travels in a **query parameter** (`api_key=…`), the
//     only scheme Mojeek publishes. The fake therefore records the raw
//     query string of every request, because on this backend the key
//     *always* travels in the URL — what matters is that nothing the
//     newsroom keeps (error text, run artifacts) quotes it back.
//   - Failures are reported **inside an HTTP 200**, as
//     `status: "ERROR: <message>"`, with no documented HTTP status codes.
//     An adapter that only inspected the HTTP status would read a dead
//     backend as success-with-zero-results and freeze the fallback chain.
//     The fake reproduces that shape exactly, which is what makes the
//     daily-limit scenario worth an end-to-end test.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"
)

// MojeekScenario names the behaviour a MojeekService is set to.
//
// Mojeek publishes no error codes — only free text inside the `status`
// field — so the scenarios are named after the failure *shapes* the
// documentation describes, plus the ordinary HTTP statuses a deployment
// still produces.
type MojeekScenario string

const (
	// MojeekScenarioSuccess is an answered query with status "OK".
	MojeekScenarioSuccess MojeekScenario = "success"
	// MojeekScenarioDailyLimit is the documented in-body failure: HTTP 200
	// carrying `status: "ERROR: Daily Limit Reached"`. The chain must treat
	// it as unavailability and advance; an adapter that only read HTTP
	// status would see a successful, empty search and freeze.
	MojeekScenarioDailyLimit MojeekScenario = "daily_limit"
	// MojeekScenarioProviderError is any other in-body `ERROR: <message>`
	// Mojeek's documentation does not enumerate. Free text nobody
	// anticipated: the contract says it must not disable the fallback.
	MojeekScenarioProviderError MojeekScenario = "provider_error"
	// MojeekScenarioCredentialRejected is a refused key, reported the only
	// way Mojeek reports: in-body, as an authentication failure. The
	// request and the backend are fine; the credential is not.
	// #nosec G101 -- a scenario name, not a credential: it contains the word
	// "credential" and nothing else credential-shaped.
	MojeekScenarioCredentialRejected MojeekScenario = "credential_rejected"
	// MojeekScenarioRateLimited is the per-second limit as an HTTP 429 —
	// undocumented but ordinary for an HTTP service.
	MojeekScenarioRateLimited MojeekScenario = "rate_limited"
	// MojeekScenarioOutage is Mojeek failing: 5xx.
	MojeekScenarioOutage MojeekScenario = "outage"
)

// MojeekRequest is one recorded call, kept so a test can assert which
// queries arrived and that the credential arrived the way Mojeek requires —
// in the api_key query parameter.
type MojeekRequest struct {
	Method string
	Path   string
	// Query is the q parameter the adapter sent.
	Query string
	// RawQuery is the full query string, verbatim. On this backend it
	// carries the api_key parameter by design; what must never quote it
	// back is anything the newsroom stores.
	RawQuery string
	// Keyed reports whether the request presented the configured api_key.
	// It is recorded whether or not the fake enforces it.
	Keyed bool
}

// MojeekService is an offline fake of the Mojeek Search API.
//
// The zero value is not useful; use NewMojeekService. A MojeekService is
// safe for concurrent use: a run may issue several queries at once, and the
// request log is shared.
type MojeekService struct {
	mu sync.Mutex

	scenario MojeekScenario
	results  []Result

	// bodyError, when set, is the free text served as `ERROR: <message>`
	// inside an HTTP 200, overriding the scenario's message. Mojeek's
	// errors are free text, so a test that needs a specific message — for
	// instance one that echoes the request back — sets this.
	bodyError string

	// authKey is the key the service accepts; empty means it accepts
	// anything.
	authKey string

	requests []MojeekRequest
}

// NewMojeekService returns a fake answering the success scenario with the
// default fixtures and accepting any credential.
func NewMojeekService() *MojeekService {
	return &MojeekService{
		scenario: MojeekScenarioSuccess,
		results:  DefaultResults(),
	}
}

// Start serves the fake on a loopback port and returns the test server. The
// caller closes it (normally with t.Cleanup).
func (s *MojeekService) Start() *httptest.Server { return httptest.NewServer(s) }

// ServeHTTP implements http.Handler.
func (s *MojeekService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	entry := MojeekRequest{
		Method:   r.Method,
		Path:     r.URL.Path,
		Query:    query.Get("q"),
		RawQuery: r.URL.RawQuery,
	}

	s.mu.Lock()
	scenario := s.scenario
	results := s.results
	authKey := s.authKey
	bodyError := s.bodyError
	s.mu.Unlock()

	entry.Keyed = authKey == "" || query.Get("api_key") == authKey

	s.mu.Lock()
	s.requests = append(s.requests, entry)
	s.mu.Unlock()

	// Only the search endpoint exists on the real service, and Mojeek
	// documents no error envelope for anything else — a plain 404 is the
	// honest answer to a wrong path.
	if r.Method != http.MethodGet || r.URL.Path != "/search" {
		http.NotFound(w, r)
		return
	}

	switch scenario {
	case MojeekScenarioRateLimited:
		http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
		return
	case MojeekScenarioOutage:
		http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
		return
	}

	// A configured key that does not arrive is refused the only way Mojeek
	// refuses: inside a 200, as free text in the status field.
	if authKey != "" && query.Get("api_key") != authKey {
		writeMojeekBodyError(w, "Authentication Failed", "")
		return
	}

	switch scenario {
	case MojeekScenarioDailyLimit:
		writeMojeekBodyError(w, "Daily Limit Reached", bodyError)
		return
	case MojeekScenarioProviderError:
		writeMojeekBodyError(w, "The search index is temporarily unavailable", bodyError)
		return
	case MojeekScenarioCredentialRejected:
		writeMojeekBodyError(w, "Authentication Failed", bodyError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"response": map[string]any{
			"status": "OK",
			"head": map[string]any{
				"return":  len(results),
				"exact":   true,
				"results": len(results),
				"more":    0,
			},
			"results": wireMojeekResults(results),
		},
	})
}

// SetScenario sets the behaviour every subsequent request answers with.
func (s *MojeekService) SetScenario(scenario MojeekScenario) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scenario = scenario
	s.bodyError = ""
}

// SetBodyError overrides the in-body error message with free text of the
// test's choosing, inside the current scenario's HTTP shape. Mojeek's
// failures are free text, so a test that needs a specific message — one
// that echoes the request back, say — sets this rather than asking the fake
// to enumerate prose. Passing "" restores the scenario's default message.
func (s *MojeekService) SetBodyError(message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bodyError = message
}

// SetResults replaces the fixture results returned by a successful query.
func (s *MojeekService) SetResults(results ...Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.results = results
}

// RequireKey makes the service reject requests that do not present key in
// the api_key query parameter, the way Mojeek documents. Passing "" accepts
// anything.
func (s *MojeekService) RequireKey(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authKey = key
}

// Requests returns the recorded calls in order.
func (s *MojeekService) Requests() []MojeekRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]MojeekRequest(nil), s.requests...)
}

// SearchCalls counts the search calls the fake received.
func (s *MojeekService) SearchCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.requests {
		if r.Method == http.MethodGet && r.Path == "/search" {
			n++
		}
	}
	return n
}

// Reset clears the request log, leaving the configured behaviour in place.
func (s *MojeekService) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = nil
}

// String describes the fake in a test failure message.
func (s *MojeekService) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprintf("searchtest.MojeekService{scenario=%q, requests=%d}", s.scenario, len(s.requests))
}

// wireMojeekResults maps the fixtures onto Mojeek's result shape.
func wireMojeekResults(results []Result) []map[string]any {
	out := make([]map[string]any, 0, len(results))
	for _, res := range results {
		entry := map[string]any{
			"url":   res.URL,
			"title": res.Title,
			"desc":  res.Snippet,
			// pdate is Mojeek's publication date in Unix seconds; 0 means
			// "not reported", which is what a fixture without a date
			// sends.
			"pdate": uint64(0),
		}
		// A pre-1970 fixture date has no representation in pdate's unsigned
		// wire field, and wrapping it around would claim a 1970 publication
		// the fixture never asked for. Such a fixture sends "not reported".
		if res.PublishedAt != nil && !res.PublishedAt.Before(time.Unix(0, 0)) {
			// #nosec G115 -- guarded above: the conversion only runs for
			// dates at or after the Unix epoch, so it cannot go negative.
			entry["pdate"] = uint64(res.PublishedAt.Unix())
		}
		out = append(out, entry)
	}
	return out
}

// writeMojeekBodyError answers HTTP 200 carrying `status: "ERROR: <message>"`,
// the only failure channel Mojeek documents. The override, when set, replaces
// the default message verbatim.
func writeMojeekBodyError(w http.ResponseWriter, message, override string) {
	if override != "" {
		message = override
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"response": map[string]any{
			"status": "ERROR: " + message,
		},
	})
}
