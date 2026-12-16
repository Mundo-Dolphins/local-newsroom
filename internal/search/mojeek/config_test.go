package mojeek

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateAcceptsTheMinimalUsableConfig(t *testing.T) {
	// A hosted service has a published host, so the key is the only thing an
	// operator has to supply.
	if err := (Config{APIKey: testKey}).Validate(); err != nil {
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{APIKey: testKey}
			tc.mutate(&cfg)
			var ve *ValidationError
			if !errors.As(cfg.Validate(), &ve) || ve.Field != tc.field {
				t.Errorf("Validate = %v, want a %s validation error", cfg.Validate(), tc.field)
			}
		})
	}
}

func TestEffectiveFillsDefaults(t *testing.T) {
	cfg := Config{APIKey: testKey}.effective()

	if cfg.BaseURL != DefaultBaseURL {
		t.Errorf("BaseURL = %q, want %q", cfg.BaseURL, DefaultBaseURL)
	}
	if cfg.HTTPTimeout != DefaultTimeout {
		t.Errorf("HTTPTimeout = %v, want %v", cfg.HTTPTimeout, DefaultTimeout)
	}
	if cfg.APIKeyParam != DefaultAPIKeyParam {
		t.Errorf("APIKeyParam = %q, want %q", cfg.APIKeyParam, DefaultAPIKeyParam)
	}
	if cfg.UserAgent != DefaultUserAgent {
		t.Errorf("UserAgent = %q, want %q", cfg.UserAgent, DefaultUserAgent)
	}
	// The default page size is the *lowest* published plan cap: a plan with a
	// lower cap would reject a larger value rather than truncate it.
	if cfg.ResultsPerPage != DefaultResultsPerPage {
		t.Errorf("ResultsPerPage = %d, want %d", cfg.ResultsPerPage, DefaultResultsPerPage)
	}
	if DefaultResultsPerPage >= MaxResultsPerPage {
		t.Errorf("the default page size (%d) is not below the service maximum (%d)",
			DefaultResultsPerPage, MaxResultsPerPage)
	}
	if cfg.MaxPages != DefaultMaxPages {
		t.Errorf("MaxPages = %d, want %d", cfg.MaxPages, DefaultMaxPages)
	}
	if cfg.RestrictLanguage == nil || !*cfg.RestrictLanguage {
		t.Error("RestrictLanguage should default to true: a language setting means results in that language")
	}
	if cfg.IncludeDates == nil || !*cfg.IncludeDates {
		t.Error("IncludeDates should default to true: the contract's PublishedAt needs a date")
	}
}

func TestEffectiveCapsResultsPerPage(t *testing.T) {
	cfg := Config{APIKey: testKey, ResultsPerPage: 5000}.effective()
	if cfg.ResultsPerPage != MaxResultsPerPage {
		t.Errorf("ResultsPerPage = %d, want %d", cfg.ResultsPerPage, MaxResultsPerPage)
	}
}

func TestEffectiveDoesNotMutateTheCallerConfig(t *testing.T) {
	// NewProvider may be called with the same value from more than one place,
	// so filling in defaults must produce a copy.
	original := Config{APIKey: testKey}
	_ = original.effective()

	if original.BaseURL != "" || original.APIKeyParam != "" || original.ResultsPerPage != 0 {
		t.Error("effective mutated the caller's Config")
	}
}

func TestEndpointJoinsTheHostAndTheSearchPath(t *testing.T) {
	got, err := Config{APIKey: testKey}.endpoint()
	if err != nil {
		t.Fatalf("endpoint: %v", err)
	}
	if want := DefaultBaseURL + "/search"; got != want {
		t.Errorf("endpoint = %q, want %q", got, want)
	}

	got, err = Config{APIKey: testKey, BaseURL: "https://proxy.example.test/"}.endpoint()
	if err != nil {
		t.Fatalf("endpoint: %v", err)
	}
	// A trailing slash on a configured base URL must not produce a double
	// slash: Mojeek would answer 404 and the operator would see an outage.
	if got != "https://proxy.example.test/search" {
		t.Errorf("endpoint = %q, want no double slash", got)
	}
}

func TestBuildHTTPClientAppliesTheUserAgent(t *testing.T) {
	var agent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent = r.Header.Get("User-Agent")
	}))
	defer server.Close()

	cfg := Config{APIKey: testKey, BaseURL: server.URL}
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
