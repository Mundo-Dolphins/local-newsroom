package searchcheck

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// TestRenderLeadsWithTheVerdict keeps the human output readable at a glance:
// the verdict and the fix come before the detail.
func TestRenderLeadsWithTheVerdict(t *testing.T) {
	var buf bytes.Buffer
	report := Report{
		CheckedAt: pinnedNow(),
		Query:     DefaultQuery,
		Results: []Result{{
			Name:     search.ProviderSearxNG,
			Endpoint: "http://searx.local:8080",
			Status:   StatusUnreachable,
			Error:    "dial tcp: connect: connection refused",
			Hint:     "connection refused: nothing is listening",
		}},
	}
	if err := Render(&buf, report); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := buf.String()

	for _, want := range []string{
		"search check",
		DefaultQuery,
		search.ProviderSearxNG,
		"http://searx.local:8080",
		"connection refused",
		"NOT usable",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "fix       \n") {
		t.Errorf("an empty hint should not print a line:\n%s", out)
	}
}

// TestRenderReportsAHealthyCheck keeps the success line affirmative: an
// operator should be able to see at a glance that search works.
func TestRenderReportsAHealthyCheck(t *testing.T) {
	var buf bytes.Buffer
	report := Report{
		CheckedAt: pinnedNow(),
		Query:     "test",
		Results: []Result{{
			Name:      search.ProviderScrappingService,
			Endpoint:  "http://svc:8000",
			Status:    StatusOK,
			Results:   7,
			LatencyMS: 120,
		}},
	}
	if err := Render(&buf, report); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "search is usable") {
		t.Errorf("output should say search is usable:\n%s", out)
	}
	if !strings.Contains(out, "7 in 120ms") {
		t.Errorf("output should carry the count and latency:\n%s", out)
	}
}

// TestRenderShowsCapabilities keeps the scrapping-service self-report visible:
// the ticket asks for the enabled backends, verticals and time ranges.
func TestRenderShowsCapabilities(t *testing.T) {
	var buf bytes.Buffer
	report := Report{
		CheckedAt: pinnedNow(),
		Query:     "test",
		Results: []Result{{
			Name:     search.ProviderScrappingService,
			Endpoint: "http://svc:8000",
			Status:   StatusOK,
			Results:  1,
			Diagnostics: &search.Diagnostics{
				Health: &search.BackendHealth{
					Status:    search.HealthOK,
					Readiness: search.HealthOK,
					Version:   "1.4.0",
					Checks:    map[string]string{"cache": "ok", "plugins": "ok"},
				},
				Capabilities: &search.ProviderCapabilities{
					Providers: []search.ProviderEntry{
						{Name: "duckduckgo", Available: true},
						{Name: "camofox", Available: false},
					},
					Verticals:  []string{"news", "web"},
					TimeRanges: []string{"day", "week"},
					MaxResults: 50,
				},
			},
		}},
	}
	if err := Render(&buf, report); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"health ok", "ready ok", "version 1.4.0", "cache=ok", "plugins=ok", "duckduckgo:on", "camofox:off", "news web", "day week", "50 results"} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
}

// TestRenderHandlesAnEmptyCheck keeps the no-provider case readable instead of
// printing an empty block.
func TestRenderHandlesAnEmptyCheck(t *testing.T) {
	var buf bytes.Buffer
	if err := Render(&buf, Report{CheckedAt: pinnedNow(), Query: "test", Results: []Result{}}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), "no search provider is configured") {
		t.Errorf("output = %q", buf.String())
	}
}

// TestRenderJSONCarriesEverything keeps the machine-readable form complete: a
// script must not have to parse the human output.
func TestRenderJSONCarriesEverything(t *testing.T) {
	var buf bytes.Buffer
	report := Report{
		CheckedAt: pinnedNow(),
		Query:     "test",
		Results: []Result{{
			Name:     search.ProviderSearxNG,
			Endpoint: "http://searx.local:8080",
			Status:   StatusUnauthenticated,
			AuthNote: "the backend refused the configured credential (HTTP 401)",
			Hint:     "check search.api_key",
			Failure:  "request",
		}},
	}
	if err := RenderJSON(&buf, report); err != nil {
		t.Fatalf("render json: %v", err)
	}

	var decoded Report
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("decode: %v\n%s", err, buf.String())
	}
	if len(decoded.Results) != 1 {
		t.Fatalf("results = %d", len(decoded.Results))
	}
	res := decoded.Results[0]
	if res.Status != StatusUnauthenticated || res.Failure != "request" {
		t.Errorf("result = %+v", res)
	}
	if res.AuthNote == "" || res.Hint == "" {
		t.Errorf("result = %+v, want the note and the hint", res)
	}
	if !decoded.CheckedAt.Equal(pinnedNow()) {
		t.Errorf("checked_at = %v", decoded.CheckedAt)
	}
}

// TestRenderNeverPrintsACredential is the output-level guarantee: a credential
// that reached a message is replaced before it is written.
func TestRenderNeverPrintsACredential(t *testing.T) {
	const secret = "leaked-credential-value"
	var buf bytes.Buffer
	report := Report{
		CheckedAt: pinnedNow(),
		Query:     "test",
		Results: []Result{{
			Name:     search.ProviderSearxNG,
			Status:   StatusFailed,
			Error:    redactMessage("upstream echoed "+secret, secret),
			Endpoint: "http://searx.local:8080",
		}},
	}
	if err := Render(&buf, report); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), secret) {
		t.Errorf("output leaked the credential:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "[REDACTED]") {
		t.Errorf("output should show the redaction:\n%s", buf.String())
	}
}

// TestGlyphCoversEveryVerdict keeps a new verdict from rendering blank.
func TestGlyphCoversEveryVerdict(t *testing.T) {
	for _, status := range []Status{
		StatusOK, StatusDegraded, StatusUnauthenticated,
		StatusUnreachable, StatusFailed, StatusNotConfigured,
	} {
		if glyph(status) == "" {
			t.Errorf("verdict %q has no marker", status)
		}
	}
}

// TestStatusUsablePinsTheVocabulary that drives the exit code.
func TestStatusUsablePinsTheVocabulary(t *testing.T) {
	usable := map[Status]bool{
		StatusOK:                true,
		StatusDegraded:          true,
		StatusUnreachable:       false,
		StatusUnauthenticated:   false,
		StatusFailed:            false,
		StatusNotConfigured:     false,
		Status("something-new"): false,
	}
	for status, want := range usable {
		if got := status.Usable(); got != want {
			t.Errorf("Usable(%q) = %v, want %v", status, got, want)
		}
	}
}
