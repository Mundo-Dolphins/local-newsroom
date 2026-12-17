package config

import (
	"strings"
	"testing"
	"time"
)

// llmRotationConfig is a config file with an ordered LLM rotation.
const llmRotationConfig = `
llm:
  providers:
    - name: local
      base_url: http://localhost:8000/v1
      model: llama3.1:8b
      timeout: 45
    - name: cloud
      base_url: https://api.example.com/v1
      model: gpt-4o-mini
      api_key:
        env: EXAMPLE_API_KEY
      quota_429_means_exhausted: true
  park_minutes: 20
  park_after_failures: 3
`

// TestLLMRotation_ResolvesTheOrder pins the ordering guarantee: the list is
// the priority, not a set. Reordering the endpoints must reorder the rotation,
// because the first entry is the endpoint the pipeline prefers.
func TestLLMRotation_ResolvesTheOrder(t *testing.T) {
	f, err := LoadBytes([]byte(llmRotationConfig), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	cfg := New(f, "test")

	rotation, err := cfg.LLMRotation(nil)
	if err != nil {
		t.Fatalf("LLMRotation: %v", err)
	}
	if len(rotation.Endpoints) != 2 {
		t.Fatalf("resolved %d endpoints, want 2", len(rotation.Endpoints))
	}

	if rotation.Endpoints[0].Name != "local" {
		t.Errorf("first endpoint = %q, want local", rotation.Endpoints[0].Name)
	}
	if rotation.Endpoints[1].Name != "cloud" {
		t.Errorf("second endpoint = %q, want cloud", rotation.Endpoints[1].Name)
	}
	if rotation.Endpoints[0].BaseURL != "http://localhost:8000/v1" {
		t.Errorf("first base URL = %q", rotation.Endpoints[0].BaseURL)
	}
	if rotation.Endpoints[0].Model != "llama3.1:8b" {
		t.Errorf("first model = %q", rotation.Endpoints[0].Model)
	}
	if rotation.Endpoints[0].Timeout != 45*time.Second {
		t.Errorf("first timeout = %s, want 45s", rotation.Endpoints[0].Timeout)
	}
	// A local endpoint needs no credential, and must not be forced to have one.
	if rotation.Endpoints[0].APIKey != "" {
		t.Errorf("keyless endpoint resolved a credential %q", rotation.Endpoints[0].APIKey)
	}
	if rotation.Endpoints[0].Quota429MeansExhausted {
		t.Error("the local endpoint claims a daily quota it never configured")
	}
	if !rotation.Endpoints[1].Quota429MeansExhausted {
		t.Error("quota_429_means_exhausted was not resolved")
	}
}

// TestLLMRotation_ReadsTheCredentialFromTheNamedEnvironmentVariable is the
// contract that a key never appears in the config file.
func TestLLMRotation_ReadsTheCredentialFromTheNamedEnvironmentVariable(t *testing.T) {
	t.Setenv("EXAMPLE_API_KEY", "sk-rotation-secret")

	f, err := LoadBytes([]byte(llmRotationConfig), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	cfg := New(f, "test")
	rotation, err := cfg.LLMRotation(nil)
	if err != nil {
		t.Fatalf("LLMRotation: %v", err)
	}
	if got := rotation.Endpoints[1].APIKey; got != "sk-rotation-secret" {
		t.Errorf("credential = %q, want the environment value", got)
	}

	// The credential must not appear in anything an operator copies out.
	report := cfg.TextReport(nil)
	if strings.Contains(report, "sk-rotation-secret") {
		t.Error("the credential leaks into the text report")
	}
}

// TestLLMRotation_SingleEndpointStillWorks is the compatibility guarantee for
// every config written before the rotation existed.
func TestLLMRotation_SingleEndpointStillWorks(t *testing.T) {
	f, err := LoadBytes([]byte(`
llm:
  base_url: http://localhost:8000/v1
  model: llama3.1:8b
`), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	cfg := New(f, "test")

	rotation, err := cfg.LLMRotation(nil)
	if err != nil {
		t.Fatalf("LLMRotation: %v", err)
	}
	if len(rotation.Endpoints) != 1 {
		t.Fatalf("resolved %d endpoints, want 1", len(rotation.Endpoints))
	}
	if rotation.Endpoints[0].BaseURL != "http://localhost:8000/v1" {
		t.Errorf("base URL = %q", rotation.Endpoints[0].BaseURL)
	}
	// An unnamed endpoint still needs a name, because the manifest records it.
	if rotation.Endpoints[0].Name == "" {
		t.Error("a single endpoint resolved with no name")
	}
}

// TestLLMRotation_NoEndpointIsNotAnError records that "no LLM configured" is a
// legal state that the callers turn into their own actionable message. Failing
// config resolution here would break every command that does not use the model.
func TestLLMRotation_NoEndpointIsNotAnError(t *testing.T) {
	f, err := LoadBytes([]byte("defaults:\n  language: en\n"), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	cfg := New(f, "test")
	rotation, err := cfg.LLMRotation(nil)
	if err != nil {
		t.Fatalf("LLMRotation with no endpoint: %v", err)
	}
	if rotation.Configured() {
		t.Error("an unconfigured rotation reports configured")
	}
}

// TestLLMRotation_FlagsOverrideTheFile covers the precedence chain: a CLI flag
// must win over the config file, exactly as it does for every other setting.
func TestLLMRotation_FlagsOverrideTheFile(t *testing.T) {
	f, err := LoadBytes([]byte(llmRotationConfig), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	cfg := New(f, "test")

	overrides := map[string]Override{
		SettingLLMParkMinutes: {Value: "5", Changed: true},
		SettingLLMParkAfter:   {Value: "1", Changed: true},
	}
	rotation, err := cfg.LLMRotation(overrides)
	if err != nil {
		t.Fatalf("LLMRotation: %v", err)
	}
	if rotation.Park != 5*time.Minute {
		t.Errorf("park = %s, want 5m", rotation.Park)
	}
	if rotation.ParkAfter != 1 {
		t.Errorf("park after = %d, want 1", rotation.ParkAfter)
	}
}

// TestLLMRotation_ParkDefaults documents the two defaults, because an operator
// tuning them needs to know what they are tuning away from.
func TestLLMRotation_ParkDefaults(t *testing.T) {
	f, err := LoadBytes([]byte(`
llm:
  base_url: http://localhost:8000/v1
  model: m
`), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	cfg := New(f, "test")
	rotation, err := cfg.LLMRotation(nil)
	if err != nil {
		t.Fatalf("LLMRotation: %v", err)
	}
	if rotation.Park != 30*time.Minute {
		t.Errorf("default park = %s, want 30m", rotation.Park)
	}
	if rotation.ParkAfter != 2 {
		t.Errorf("default park after = %d, want 2", rotation.ParkAfter)
	}
}

// TestLLMSection_RejectsAnUnusableRotation covers every way the list can be
// written wrong. Each of these would otherwise fail at request time, after a
// run had started.
func TestLLMSection_RejectsAnUnusableRotation(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "unnamed provider",
			yaml: "llm:\n  providers:\n    - base_url: http://a/v1\n      model: m\n",
			want: "needs a name",
		},
		{
			name: "duplicate names",
			yaml: "llm:\n  providers:\n" +
				"    - name: a\n      base_url: http://a/v1\n      model: m\n" +
				"    - name: a\n      base_url: http://b/v1\n      model: m\n",
			want: "repeats the provider",
		},
		{
			name: "missing base url",
			yaml: "llm:\n  providers:\n    - name: a\n      model: m\n",
			want: "base_url is required",
		},
		{
			name: "missing model",
			yaml: "llm:\n  providers:\n    - name: a\n      base_url: http://a/v1\n",
			want: "model is required",
		},
		{
			name: "non-positive timeout",
			yaml: "llm:\n  providers:\n    - name: a\n      base_url: http://a/v1\n      model: m\n      timeout: 0\n",
			want: "timeout must be positive",
		},
		{
			name: "both the list and the section",
			yaml: "llm:\n  base_url: http://a/v1\n  model: m\n" +
				"  providers:\n    - name: a\n      base_url: http://b/v1\n      model: n\n",
			want: "are ignored",
		},
		{
			name: "negative park",
			yaml: "llm:\n  providers:\n    - name: a\n      base_url: http://a/v1\n      model: m\n  park_minutes: -5\n",
			want: "park_minutes must not be negative",
		},
		{
			name: "park after zero",
			yaml: "llm:\n  providers:\n    - name: a\n      base_url: http://a/v1\n      model: m\n  park_after_failures: 0\n",
			want: "park_after_failures must be at least 1",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadBytes([]byte(tc.yaml), "test")
			if err == nil {
				t.Fatalf("config loaded; want a rejection mentioning %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

// TestLLMSection_AValidRotationIsAccepted is the other half of the table: the
// rules above must not reject the configuration they are meant to protect.
func TestLLMSection_AValidRotationIsAccepted(t *testing.T) {
	if _, err := LoadBytes([]byte(llmRotationConfig), "test"); err != nil {
		t.Fatalf("a valid rotation was rejected: %v", err)
	}
}

// TestLLMProviders_NeverAppearInShow is the credential rule for the reporting
// path: `config show` is copied into shell histories and CI logs.
func TestLLMProviders_NeverAppearInShow(t *testing.T) {
	t.Setenv("EXAMPLE_API_KEY", "sk-show-secret")

	f, err := LoadBytes([]byte(llmRotationConfig), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	cfg := New(f, "test")

	text := cfg.TextReport(nil)
	if !strings.Contains(text, "local=http://localhost:8000/v1,llama3.1:8b") {
		t.Errorf("the rotation order is not reported:\n%s", text)
	}
	if strings.Contains(text, "sk-show-secret") {
		t.Error("the credential leaks into `config show`")
	}
	// The environment variable that holds the key is not itself a secret, but
	// the summary must not become a place where a resolved key can appear: it
	// is copied into shell histories and CI logs.
	if strings.Contains(text, "sk-show-secret") {
		t.Error("the credential leaks into `config show`")
	}

	effective, err := cfg.EffectiveJSON(nil)
	if err != nil {
		t.Fatalf("EffectiveJSON: %v", err)
	}
	if strings.Contains(string(effective), "sk-show-secret") {
		t.Error("the credential leaks into the JSON report")
	}
}

// TestLLMProviderNameFor_NeverCarriesTheCredential pins the naming rule for a
// single-endpoint endpoint: the derived name is logged and recorded, so a base
// URL with userinfo in it must not put the secret into the manifest.
func TestLLMProviderNameFor_NeverCarriesTheCredential(t *testing.T) {
	f, err := LoadBytes([]byte(`
llm:
  base_url: https://user:sk-inline-secret@api.example.com/v1
  model: m
`), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	cfg := New(f, "test")
	rotation, err := cfg.LLMRotation(nil)
	if err != nil {
		t.Fatalf("LLMRotation: %v", err)
	}
	name := rotation.Endpoints[0].Name
	if strings.Contains(name, "sk-inline-secret") {
		t.Errorf("derived name %q leaks the credential", name)
	}
	if !strings.Contains(name, "api.example.com") {
		t.Errorf("derived name %q does not identify the host", name)
	}
}
