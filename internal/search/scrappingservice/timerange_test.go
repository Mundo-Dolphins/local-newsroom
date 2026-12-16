package scrappingservice_test

import (
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search/scrappingservice"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The newsroom emits three time-range vocabularies: relative presets
// ("last_week"), absolute windows ("2024-01-01..2024-12-31"), and open-ended
// bounds ("from:2024-01-01"). The service only has four coarse filters. This
// table pins the translation, including the cases where there is no honest
// translation.

var now = time.Date(2026, time.March, 15, 12, 0, 0, 0, time.UTC)

func TestTimeRangeTranslation(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
		ok    bool
	}{
		// Relative presets are the same intent spelled differently.
		{"day preset", "last_day", "day", true},
		{"week preset", "last_week", "week", true},
		{"month preset", "last_month", "month", true},
		{"year preset", "last_year", "year", true},
		{"preset without prefix", "week", "week", true},
		{"presets are case-insensitive", "  Last_Week ", "week", true},
		{"an hour has no finer filter", "last_hour", "day", true},

		// Absolute windows reduce to the coarsest filter that covers them.
		{"single day window", "2026-03-15..2026-03-15", "day", true},
		{"one day apart", "2026-03-14..2026-03-15", "day", true},
		{"two days apart", "2026-03-13..2026-03-15", "week", true},
		{"one week apart", "2026-03-08..2026-03-15", "week", true},
		{"one month apart", "2026-02-15..2026-03-15", "month", true},
		{"one year apart", "2025-03-15..2026-03-15", "year", true},

		// A bare year is the newsroom's shorthand for that calendar year.
		{"bare year", "2026", "year", true},

		// Open-ended bounds anchor at now.
		{"from two days ago", "from:2026-03-13", "week", true},
		{"from today", "from:2026-03-15", "day", true},
		{"from last month", "from:2026-02-15", "month", true},

		// No honest translation: the caller must not silently widen the search.
		{"empty", "", "", false},
		{"blank", "   ", "", false},
		{"to: has no lower bound", "to:2026-12-31", "", false},
		{"wider than a year", "2023-01-01..2026-01-01", "", false},
		{"from more than a year ago", "from:2020-01-01", "", false},
		{"inverted window", "2026-03-15..2026-03-01", "", false},
		{"malformed window", "March 2026", "", false},
		{"malformed date", "2026-13-45..2026-03-15", "", false},
		{"partial date", "2026-03", "", false},
		{"five digits is not a year", "20261", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := scrappingservice.TimeRange(tt.input, now)
			assert.Equal(t, tt.ok, ok, "TimeRange(%q)", tt.input)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestTimeRangeUsesTheSuppliedClock(t *testing.T) {
	// The conversion is a pure function of its arguments: it never consults
	// the wall clock, so a caller can reason about it deterministically.
	// Two anchors that both fall within a week of the same lower bound agree.
	a, okA := scrappingservice.TimeRange("from:2026-03-13", now)
	b, okB := scrappingservice.TimeRange("from:2026-03-13", now.AddDate(0, 0, 4))
	assert.True(t, okA)
	assert.True(t, okB)
	assert.Equal(t, a, b)
	assert.Equal(t, "week", a)

	// An anchor far enough away that the window exceeds a year has no
	// translation, which only holds if the supplied clock is really used.
	c, okC := scrappingservice.TimeRange("from:2026-03-13", now.AddDate(-3, 0, 0))
	assert.False(t, okC)
	assert.Empty(t, c)
}

func TestSupportedTimeRangesIsDefensive(t *testing.T) {
	first := scrappingservice.SupportedTimeRanges()
	require.Len(t, first, 4)

	// Callers must not be able to mutate the package's view of the contract.
	first[0] = "tampered"
	assert.Equal(t, "day", scrappingservice.SupportedTimeRanges()[0])
}
