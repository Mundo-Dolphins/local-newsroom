package brave

import (
	"testing"
	"time"
)

var now = time.Date(2026, time.December, 16, 12, 0, 0, 0, time.UTC)

func TestTimeRangeMapsRelativePresets(t *testing.T) {
	cases := map[string]string{
		"last_hour":  freshnessDay,
		"last_day":   freshnessDay,
		"last_week":  freshnessWeek,
		"last_month": freshnessMonth,
		"last_year":  freshnessYear,
		// The newsroom's vocabulary is case-insensitive; a config file is not
		// a program and should not have to be exact about it.
		"LAST_WEEK": freshnessWeek,
	}
	for value, want := range cases {
		got, ok := TimeRange(value, now)
		if !ok || got != want {
			t.Errorf("TimeRange(%q) = %q, %v; want %q, true", value, got, ok, want)
		}
	}
}

func TestTimeRangeTranslatesAbsoluteWindowsExactly(t *testing.T) {
	cases := map[string]string{
		"2024-01-01..2024-03-31": "2024-01-01to2024-03-31",
		"from:2024-01-01":        "2024-01-01to2026-12-16",
		"2024":                   "2024-01-01to2024-12-31",
	}
	for value, want := range cases {
		got, ok := TimeRange(value, now)
		if !ok || got != want {
			t.Errorf("TimeRange(%q) = %q, %v; want %q, true", value, got, ok, want)
		}
	}
}

func TestTimeRangeRefusesWhatBraveCannotExpress(t *testing.T) {
	// Each of these would silently return a different set of sources than the
	// operator asked for, so each is refused instead.
	for _, value := range []string{
		"",
		"   ",
		"to:2024-03-31",          // no lower bound; Brave's range needs one
		"last-fortnight",         // not in the vocabulary
		"2024-13-01..2024-03-31", // not a date
		"2024-03-31..2024-01-01", // reversed
		"from:not-a-date",        // not a date
		"twenty-four",            // not a year
		"24",                     // too short to be a year
	} {
		if got, ok := TimeRange(value, now); ok {
			t.Errorf("TimeRange(%q) = %q; the contract cannot express it", value, got)
		}
	}
}

func TestSupportedTimeRangesNamesKindsNotWireValues(t *testing.T) {
	// An operator reading this list should learn what the adapter can express
	// rather than have to remember what "pw" means.
	want := []string{"day", "week", "month", "year", "absolute"}
	got := SupportedTimeRanges()
	if len(got) != len(want) {
		t.Fatalf("SupportedTimeRanges() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("SupportedTimeRanges()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}
