package search

import (
	"errors"
	"testing"
	"time"
)

func TestProvenanceFromReadsTheContractKeys(t *testing.T) {
	info := map[string]string{
		InfoProvider:          "searxng",
		InfoAttempted:         "scrapping-service, searxng",
		InfoSkipped:           "",
		InfoFallback:          "true",
		InfoFromCache:         "false",
		InfoStale:             "true",
		InfoWarnings:          "engine duckduckgo timed out; 2 results dropped",
		InfoElapsedMS:         "1234",
		"service":             "http://example:8080",
		"providers_attempted": "upstream-a, upstream-b",
	}

	got := ProvenanceFrom(info, 0)

	if got.Provider != "searxng" {
		t.Errorf("Provider = %q, want searxng", got.Provider)
	}
	if len(got.Attempted) != 2 || got.Attempted[0] != "scrapping-service" || got.Attempted[1] != "searxng" {
		t.Errorf("Attempted = %v, want the two backends in order", got.Attempted)
	}
	if !got.Fallback {
		t.Error("Fallback = false, want true")
	}
	if !got.Stale {
		t.Error("Stale = false, want true")
	}
	if got.FromCache {
		t.Error("FromCache = true, want false")
	}
	if len(got.Warnings) != 2 {
		t.Fatalf("Warnings = %v, want two entries", got.Warnings)
	}
	if got.Warnings[1] != "2 results dropped" {
		t.Errorf("second warning = %q", got.Warnings[1])
	}
	if got.ElapsedMS != 1234 {
		t.Errorf("ElapsedMS = %d, want the provider's own 1234", got.ElapsedMS)
	}
	if len(got.Skipped) != 0 {
		t.Errorf("Skipped = %v, want none", got.Skipped)
	}
}

// The caller's own measurement wins over the provider's self-report: only the
// caller knows what the exchange cost this run (retries and a whole fallback
// chain included).
func TestProvenanceFromPrefersTheCallersMeasurement(t *testing.T) {
	info := map[string]string{InfoElapsedMS: "40"}
	got := ProvenanceFrom(info, 250*time.Millisecond)
	if got.ElapsedMS != 250 {
		t.Errorf("ElapsedMS = %d, want the caller's 250ms", got.ElapsedMS)
	}

	// A zero elapsed means "not measured", so the provider's value stands.
	if got := ProvenanceFrom(info, 0); got.ElapsedMS != 40 {
		t.Errorf("ElapsedMS = %d, want the provider's 40ms", got.ElapsedMS)
	}
}

func TestProvenanceFromToleratesAMissingOrBrokenMap(t *testing.T) {
	for name, info := range map[string]map[string]string{
		"nil":     nil,
		"empty":   {},
		"partial": {InfoProvider: "searxng"},
		"broken":  {InfoFallback: "maybe", InfoElapsedMS: "soon", InfoAttempted: " , "},
	} {
		got := ProvenanceFrom(info, 0)
		switch name {
		case "nil", "empty":
			if got.Provider != "" || got.Attempted != nil || got.Warnings != nil {
				t.Errorf("%s: got %+v, want the zero record", name, got)
			}
		case "partial":
			if got.Provider != "searxng" {
				t.Errorf("%s: Provider = %q", name, got.Provider)
			}
		case "broken":
			if got.Fallback || got.ElapsedMS != 0 || got.Attempted != nil {
				t.Errorf("%s: unparseable values must be dropped, got %+v", name, got)
			}
		}
	}
}

// A warning that contains a comma must stay one warning: the two separators
// differ precisely so the two lists do not corrupt each other.
func TestProvenanceFromKeepsCommaInsideAWarning(t *testing.T) {
	info := map[string]string{InfoWarnings: "engines a, b and c were slow; cache is cold"}
	got := ProvenanceFrom(info, 0)
	if len(got.Warnings) != 2 {
		t.Fatalf("Warnings = %v, want two entries", got.Warnings)
	}
	if got.Warnings[0] != "engines a, b and c were slow" {
		t.Errorf("first warning = %q", got.Warnings[0])
	}
}

type fakeAttemptedReader struct{ names []string }

func (f fakeAttemptedReader) Error() string                { return "fake failure" }
func (f fakeAttemptedReader) AttemptedProviders() []string { return f.names }

func TestAttemptedProvidersOfReadsTheFailedChainsTrail(t *testing.T) {
	if got := AttemptedProvidersOf(nil); got != nil {
		t.Errorf("AttemptedProvidersOf(nil) = %v, want nil", got)
	}
	if got := AttemptedProvidersOf(errors.New("plain failure")); got != nil {
		t.Errorf("AttemptedProvidersOf(plain) = %v, want nil", got)
	}

	got := AttemptedProvidersOf(fakeAttemptedReader{names: []string{"a", "b"}})
	if len(got) != 2 || got[0] != "a" {
		t.Errorf("AttemptedProvidersOf = %v, want [a b]", got)
	}

	// A wrapped reader is found too: the chain's aggregate is usually wrapped
	// by the caller before it reaches the record.
	wrapped := errors.Join(errors.New("discovery: "), fakeAttemptedReader{names: []string{"only"}})
	if got := AttemptedProvidersOf(wrapped); len(got) != 1 || got[0] != "only" {
		t.Errorf("AttemptedProvidersOf(wrapped) = %v, want [only]", got)
	}
}

// The zero value must be safe to persist: a run that never searched writes an
// empty record rather than something that reads as "someone answered".
func TestProvenanceZeroValueSaysNothing(t *testing.T) {
	var p Provenance
	if p.Provider != "" || p.Fallback || p.Stale || p.FromCache || p.ElapsedMS != 0 {
		t.Errorf("zero Provenance = %+v", p)
	}
	if len(p.Attempted) != 0 || len(p.Warnings) != 0 || len(p.Skipped) != 0 {
		t.Errorf("zero Provenance slices = %v %v %v", p.Attempted, p.Warnings, p.Skipped)
	}
}
