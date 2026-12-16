package mojeek

import (
	"testing"
	"time"
)

var now = time.Date(2026, time.December, 16, 12, 0, 0, 0, time.UTC)

func TestTimeRangeMapsRelativePresets(t *testing.T) {
	cases := map[string]string{
		"last_hour":  dateDay,
		"last_day":   dateDay,
		"last_month": dateMonth,
		"last_year":  dateYear,
		// The newsroom's vocabulary is case-insensitive; a config file is not
		// a program and should not have to be exact about it.
		"LAST_MONTH": dateMonth,
	}
	for value, want := range cases {
		got, ok := TimeRange(value, now)
		if !ok || got.Since != want || got.Before != "" {
			t.Errorf("TimeRange(%q) = %+v, %v; want Since %q, true", value, got, ok, want)
		}
	}
}

func TestTimeRangeComputesTheWeekMojeekHasNoKeywordFor(t *testing.T) {
	got, ok := TimeRange("last_week", now)
	if !ok {
		t.Fatal("TimeRange refused last_week")
	}
	want := now.AddDate(0, 0, -7).Format(compactLayout)
	if got.Since != want {
		t.Errorf("since = %q, want %q", got.Since, want)
	}
	// Rounding a week to "month" would widen the search and return sources the
	// operator did not ask for.
	if got.Since == dateMonth {
		t.Error("last_week was rounded to the month keyword")
	}
}

func TestTimeRangeTranslatesAbsoluteWindows(t *testing.T) {
	cases := []struct {
		value         string
		since, before string
	}{
		{"2024-01-01..2024-03-31", "20240101", "20240401"},
		{"from:2024-01-01", "20240101", "20261217"},
		{"2024", "20240101", "20250101"},
	}
	for _, tc := range cases {
		got, ok := TimeRange(tc.value, now)
		if !ok || got.Since != tc.since || got.Before != tc.before {
			t.Errorf("TimeRange(%q) = %+v, %v; want Since %q Before %q",
				tc.value, got, ok, tc.since, tc.before)
		}
	}
}

func TestTimeRangeLeavesAnOpenLowerBoundEmpty(t *testing.T) {
	got, ok := TimeRange("to:2024-03-31", now)
	if !ok {
		t.Fatal("TimeRange refused to:2024-03-31")
	}
	// Mojeek accepts a `before` with no `since`, which is the one open-ended
	// form the coarse-filter adapters have to refuse. Inventing a start date
	// would be a filter the operator never asked for.
	if got.Since != "" {
		t.Errorf("since = %q, want empty", got.Since)
	}
	// Mojeek's `before` is exclusive, so the requested end date is pushed one
	// day forward to include it.
	if got.Before != "20240401" {
		t.Errorf("before = %q, want 20240401", got.Before)
	}
}

func TestTimeRangeRefusesWhatMojeekCannotExpress(t *testing.T) {
	for _, value := range []string{
		"",
		"   ",
		"last-fortnight",         // not in the vocabulary
		"2024-13-01..2024-03-31", // not a date
		"2024-03-31..2024-01-01", // reversed
		"from:not-a-date",        // not a date
		"to:not-a-date",          // not a date
		"twenty-four",            // not a year
		"24",                     // too short to be a year
	} {
		if got, ok := TimeRange(value, now); ok {
			t.Errorf("TimeRange(%q) = %+v; the contract cannot express it", value, got)
		}
	}
}

func TestSupportedTimeRangesNamesKindsNotWireValues(t *testing.T) {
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
