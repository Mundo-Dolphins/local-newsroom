package app

import (
	"testing"
)

// TestFactCheckOptions_DisabledMeansNil is the whole point of the nil: the
// orchestrator's gate is a pointer, and nil is how a newsroom that never
// configured it avoids growing an artifact it did not ask for.
func TestFactCheckOptions_DisabledMeansNil(t *testing.T) {
	if got := factCheckOptions(&runResolved{factCheckEnabled: false, factCheckMaxPostGraphemes: 280}); got != nil {
		t.Errorf("a disabled gate produced %+v, want nil", got)
	}
}

// TestFactCheckOptions_CarriesTheSettings pins the three inputs the gate needs
// and where each of them comes from.
func TestFactCheckOptions_CarriesTheSettings(t *testing.T) {
	got := factCheckOptions(&runResolved{
		factCheckEnabled:          true,
		factCheckMaxPostGraphemes: 300,
		factCheckNameExceptions:   []string{"Team A"},
	})
	if got == nil {
		t.Fatal("an enabled gate produced nil")
	}
	if got.MaxPostGraphemes != 300 {
		t.Errorf("ceiling = %d, want 300", got.MaxPostGraphemes)
	}
	if len(got.NameExceptions) != 1 || got.NameExceptions[0] != "Team A" {
		t.Errorf("exceptions = %v, want [Team A]", got.NameExceptions)
	}
}

// TestFactCheckOptions_NoCeilingMeansNoCeiling is the shape of a run that never
// configured a length limit: zero, which the checker reads as "not configured"
// rather than as "every post must be empty".
func TestFactCheckOptions_NoCeilingMeansNoCeiling(t *testing.T) {
	got := factCheckOptions(&runResolved{factCheckEnabled: true})
	if got == nil {
		t.Fatal("an enabled gate produced nil")
	}
	if got.MaxPostGraphemes != 0 {
		t.Errorf("ceiling = %d, want 0 (unset)", got.MaxPostGraphemes)
	}
}

// TestFactCheckOptions_ClampsANegativeCeiling is the second line of defence:
// the config validator already rejects a negative, but a caller that built the
// settings by hand must not get a gate that flags every post in the thread.
func TestFactCheckOptions_ClampsANegativeCeiling(t *testing.T) {
	r := &runResolved{factCheckEnabled: true, factCheckMaxPostGraphemes: -5}
	got := factCheckOptions(r)
	if got == nil {
		t.Fatal("an enabled gate produced nil")
	}
	if got.MaxPostGraphemes != 0 {
		t.Errorf("ceiling = %d, want 0", got.MaxPostGraphemes)
	}
	if r.factCheckMaxPostGraphemes != 0 {
		t.Errorf("the caller's setting was not clamped: %d", r.factCheckMaxPostGraphemes)
	}
}
