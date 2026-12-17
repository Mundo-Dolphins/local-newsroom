package config

import (
	"strings"
	"testing"
)

// factCheckConfig is a config file that configures the deterministic gate.
const factCheckConfig = `
factcheck:
  enabled: true
  max_post_graphemes: 280
  name_exceptions:
    - "Team A"
`

// TestFactCheckSettings_ResolvesTheFile pins the three settings the gate reads.
// A setting that silently stops being read is the worst kind of regression
// here, because the gate keeps running and simply stops honouring the file.
func TestFactCheckSettings_ResolvesTheFile(t *testing.T) {
	f, err := LoadBytes([]byte(factCheckConfig), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	cfg := New(f, "test")

	enabled, source, err := cfg.Resolve(SettingFactCheckEnabled, Override{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if enabled != "true" || source != "config" {
		t.Errorf("enabled = %q from %q, want true from %q", enabled, source, "file")
	}

	max, source, err := cfg.Resolve(SettingFactCheckMaxPost, Override{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if max != "280" || source != "config" {
		t.Errorf("max post = %q from %q, want 280 from %q", max, source, "file")
	}

	if len(f.FactCheck.NameExceptions) != 1 || f.FactCheck.NameExceptions[0] != "Team A" {
		t.Errorf("name exceptions = %v, want [Team A]", f.FactCheck.NameExceptions)
	}
}

// TestFactCheckSettings_Defaults is the shape a newsroom gets when it has never
// heard of the gate: on, with no ceiling. On because the check costs no model
// call and no network; no ceiling because a length limit is a decision about
// the destination, and the package must not invent one.
func TestFactCheckSettings_Defaults(t *testing.T) {
	cfg := New(&File{}, "test")

	enabled, source, err := cfg.Resolve(SettingFactCheckEnabled, Override{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if enabled != "true" || source != "default" {
		t.Errorf("enabled = %q from %q, want true from the default", enabled, source)
	}

	max, source, err := cfg.Resolve(SettingFactCheckMaxPost, Override{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if max != "" || source != "unset" {
		t.Errorf("max post = %q from %q, want unset", max, source)
	}
}

// TestFactCheckSettings_EnvironmentWins is the override every setting in this
// package answers to: an operator turning the gate off in an emergency must not
// have to edit the file.
func TestFactCheckSettings_EnvironmentWins(t *testing.T) {
	t.Setenv("NEWSROOM_FACTCHECK_ENABLED", "false")
	t.Setenv("NEWSROOM_FACTCHECK_MAX_POST_GRAPHEMES", "500")

	cfg := New(&File{}, "test")

	enabled, source, err := cfg.Resolve(SettingFactCheckEnabled, Override{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if enabled != "false" || !strings.HasPrefix(source, "env:") {
		t.Errorf("enabled = %q from %q, want false from the environment", enabled, source)
	}

	max, source, err := cfg.Resolve(SettingFactCheckMaxPost, Override{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if max != "500" || !strings.HasPrefix(source, "env:") {
		t.Errorf("max post = %q from %q, want 500 from the environment", max, source)
	}
}

// TestFactCheckSettings_RejectANegativeCeiling stops a typo from becoming a
// gate that flags every post in the thread.
func TestFactCheckSettings_RejectANegativeCeiling(t *testing.T) {
	cfg := New(&File{FactCheck: FactCheckSection{MaxPostGraphemes: intPtr(-1)}}, "test")

	if _, _, err := cfg.Resolve(SettingFactCheckMaxPost, Override{}); err == nil {
		t.Fatal("a negative ceiling was accepted")
	}
}

// TestFactCheckSettings_RejectANonBoolean pins the same guard the other boolean
// settings have: "yes" and "1" are not the same word to a reader of the file.
func TestFactCheckSettings_RejectANonBoolean(t *testing.T) {
	cfg := New(&File{FactCheck: FactCheckSection{Enabled: boolPtr(false)}}, "test")
	if _, _, err := cfg.Resolve(SettingFactCheckEnabled, Override{Value: "maybe", Changed: true}); err == nil {
		t.Fatal("a non-boolean override was accepted")
	}
}

func intPtr(v int) *int    { return &v }
func boolPtr(v bool) *bool { return &v }
