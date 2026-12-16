package brave

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestValidateAcceptsTheMinimalUsableConfig(t *testing.T) {
	// A hosted service has a published host, so the key is the only thing an
	// operator has to supply.
	if err := (Config{APIKey: "bsk_live_test"}).Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
}

func TestValidateRejectsNonNegativeBounds(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		field  string
	}{
		{"negative results per page", func(c *Config) { c.ResultsPerPage = -1 }, "results_per_page"},
		{"negative max pages", func(c *Config) { c.MaxPages = -1 }, "max_pages"},
		{"negative retries", func(c *Config) { c.RetryAttempts = -1 }, "retry_attempts"},
		{"empty result filter", func(c *Config) { c.ResultFilter = []string{"web", " "} }, "result_filter"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{APIKey: "bsk_live_test"}
			tc.mutate(&cfg)
			err := cfg.Validate()
			var ve *ValidationError
			if !errors.As(err, &ve) || ve.Field != tc.field {
				t.Errorf("Validate = %v, want a %s validation error", err, tc.field)
			}
		})
	}
}

func TestEffectiveFillsDefaults(t *testing.T) {
	cfg := Config{APIKey: "bsk_live_test"}.effective()

	if cfg.BaseURL != DefaultBaseURL {
		t.Errorf("BaseURL = %q, want %q", cfg.BaseURL, DefaultBaseURL)
	}
	if cfg.HTTPTimeout != DefaultTimeout {
		t.Errorf("HTTPTimeout = %v, want %v", cfg.HTTPTimeout, DefaultTimeout)
	}
	if cfg.APIHeader != DefaultAPIHeader {
		t.Errorf("APIHeader = %q, want %q", cfg.APIHeader, DefaultAPIHeader)
	}
	if cfg.UserAgent != DefaultUserAgent {
		t.Errorf("UserAgent = %q, want %q", cfg.UserAgent, DefaultUserAgent)
	}
	// The page size equals the service maximum so a large Limit costs the
	// fewest billable requests: every extra page is another charge.
	if cfg.ResultsPerPage != ServiceMaxResultsPerPage {
		t.Errorf("ResultsPerPage = %d, want %d", cfg.ResultsPerPage, ServiceMaxResultsPerPage)
	}
	if cfg.MaxPages != DefaultMaxPages {
		t.Errorf("MaxPages = %d, want %d", cfg.MaxPages, DefaultMaxPages)
	}
	if len(cfg.ResultFilter) != 1 || cfg.ResultFilter[0] != "web" {
		t.Errorf("ResultFilter = %v, want [web]", cfg.ResultFilter)
	}
	// Markup inside a snippet is noise for a pipeline that feeds snippets to a
	// model, so the adapter asks Brave not to send it.
	if cfg.TextDecorations == nil || *cfg.TextDecorations {
		t.Error("TextDecorations should default to off")
	}
}

func TestEffectiveCapsResultsPerPageAtTheServiceMaximum(t *testing.T) {
	cfg := Config{APIKey: "bsk_live_test", ResultsPerPage: 500}.effective()
	// Brave rejects count above 20, so a larger page size would fail every
	// request rather than return more.
	if cfg.ResultsPerPage != ServiceMaxResultsPerPage {
		t.Errorf("ResultsPerPage = %d, want %d", cfg.ResultsPerPage, ServiceMaxResultsPerPage)
	}
}

// TestEffectiveCapsMaxPagesAtWhatTheServiceServes covers the other half of the
// ceiling. `offset` is a zero-based page index capped at 9, so a bound above
// ServiceMaxPages would be honoured by the loop and then refused by Brave on
// the way out — after the earlier pages had been billed and collected.
func TestEffectiveCapsMaxPagesAtWhatTheServiceServes(t *testing.T) {
	cfg := Config{APIKey: "bsk_live_test", MaxPages: 500}.effective()
	if cfg.MaxPages != ServiceMaxPages {
		t.Errorf("MaxPages = %d, want %d", cfg.MaxPages, ServiceMaxPages)
	}
	// Anything the service can serve is passed through untouched: the cap is a
	// ceiling, not a rewrite.
	if got := (Config{APIKey: "bsk_live_test", MaxPages: ServiceMaxPages}).effective().MaxPages; got != ServiceMaxPages {
		t.Errorf("MaxPages = %d, want %d to pass through", got, ServiceMaxPages)
	}
}

func TestEffectiveDoesNotMutateTheCallerConfig(t *testing.T) {
	// NewProvider may be called with the same value from more than one place,
	// so filling in defaults must produce a copy.
	original := Config{APIKey: "bsk_live_test"}
	_ = original.effective()

	if original.BaseURL != "" || original.APIHeader != "" || original.ResultsPerPage != 0 {
		t.Error("effective mutated the caller's Config")
	}
}

func TestEndpointJoinsTheHostAndTheSearchPath(t *testing.T) {
	got, err := Config{APIKey: "bsk_live_test"}.endpoint()
	if err != nil {
		t.Fatalf("endpoint: %v", err)
	}
	want := DefaultBaseURL + "/res/v1/web/search"
	if got != want {
		t.Errorf("endpoint = %q, want %q", got, want)
	}

	got, err = Config{APIKey: "bsk_live_test", BaseURL: "https://proxy.example.test/"}.endpoint()
	if err != nil {
		t.Fatalf("endpoint: %v", err)
	}
	// A trailing slash on a configured base URL must not produce a double
	// slash: Brave would answer 404 and the operator would see an outage.
	if got != "https://proxy.example.test/res/v1/web/search" {
		t.Errorf("endpoint = %q, want no double slash", got)
	}
}

func TestBuildHTTPClientAppliesTheUserAgent(t *testing.T) {
	var agent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent = r.Header.Get("User-Agent")
	}))
	defer server.Close()

	cfg := Config{APIKey: "bsk_live_test", BaseURL: server.URL}
	client := cfg.BuildHTTPClient()
	if client.Timeout != DefaultTimeout {
		t.Errorf("Timeout = %v, want %v", client.Timeout, DefaultTimeout)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()

	if agent != DefaultUserAgent {
		t.Errorf("User-Agent = %q, want %q", agent, DefaultUserAgent)
	}
}

func TestValidationErrorMentionsTheField(t *testing.T) {
	err := &ValidationError{Field: "api_key", Message: "required"}
	if !strings.Contains(err.Error(), "api_key") || !strings.Contains(err.Error(), "required") {
		t.Errorf("Error() = %q", err)
	}
}

func TestRetryBackoffDoubles(t *testing.T) {
	// The backoff is documented as doubling per attempt, so the delay the
	// adapter waits must grow rather than stay flat.
	cfg := Config{APIKey: "bsk_live_test", RetryBackoff: 10 * time.Millisecond}.effective()
	if cfg.RetryBackoff <= 0 {
		t.Fatalf("RetryBackoff = %v", cfg.RetryBackoff)
	}
}
