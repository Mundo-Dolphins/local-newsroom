package scrappingservice

import (
	"strings"
	"time"
)

// The scrapping-service contract expresses recency as one of four coarse
// filters. The newsroom's `search.Request.TimeRange` is provider-neutral and
// carries more than that: relative presets, absolute date windows, and
// open-ended "from:"/"to:" bounds. Translating between the two vocabularies
// happens here and nowhere else.

// Service time ranges, in the order the service defines them.
var serviceTimeRanges = []string{"day", "week", "month", "year"}

// TimeRange translates a newsroom time-range value into the service's
// vocabulary, reporting whether the contract can express it.
//
// An untranslatable value returns ("", false): the service has no absolute
// date range and no filter wider than a year, so a multi-year window simply
// has no equivalent. The caller decides what that means — dropping the
// filter it was asked to apply would silently widen the search.
//
// now is a parameter so the absolute-range conversion is testable.
func TimeRange(value string, now time.Time) (string, bool) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", false
	}

	// Relative presets: the newsroom's "last_week" and the service's "week"
	// are the same intent spelled differently.
	if mapped, ok := relativeTimeRange(trimmed); ok {
		return mapped, true
	}

	// Absolute forms carry real dates, so they reduce to the coarsest filter
	// that still covers the requested window.
	if w, ok := parseWindow(trimmed, now); ok {
		return coveringTimeRange(w.start, w.end)
	}

	return "", false
}

// relativeTimeRange maps the newsroom's relative vocabulary onto the
// service's. Unknown values are not an error here — a value like "2024" is
// handled by parseWindow, and anything else is unexpressible.
func relativeTimeRange(value string) (string, bool) {
	lower := strings.ToLower(value)
	lower = strings.TrimPrefix(lower, "last_")

	switch lower {
	case "day", "week", "month", "year":
		return lower, true
	}
	// The newsroom also uses "hour" for very recent news; the service has no
	// finer filter than a day, so an hour-wide window becomes a day.
	if lower == "hour" {
		return "day", true
	}
	return "", false
}

// window is a half-open date interval in the newsroom's absolute forms.
type window struct {
	start time.Time
	end   time.Time
}

// parseWindow understands the three absolute forms the newsroom emits:
//
//	2024-01-01..2024-12-31   both bounds
//	from:2024-01-01          open-ended, anchored at now
//	to:2024-12-31            open-ended start
func parseWindow(value string, now time.Time) (window, bool) {
	const layout = "2006-01-02"

	if strings.Contains(value, "..") {
		parts := strings.SplitN(value, "..", 2)
		start, err1 := time.Parse(layout, strings.TrimSpace(parts[0]))
		end, err2 := time.Parse(layout, strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil || end.Before(start) {
			return window{}, false
		}
		return window{start: start, end: end}, true
	}

	lower := strings.ToLower(value)
	switch {
	case strings.HasPrefix(lower, "from:"):
		start, err := time.Parse(layout, strings.TrimSpace(value[len("from:"):]))
		if err != nil {
			return window{}, false
		}
		return window{start: start, end: now}, true
	case strings.HasPrefix(lower, "to:"):
		// No lower bound, so the window is open at the far past. No coarse
		// filter expresses "everything before X" without also being "all of
		// history", so this stays unexpressible rather than being silently
		// widened to a year.
		return window{}, false
	}

	// A bare year is the newsroom's "search within this year" shorthand.
	if len(value) == 4 {
		if year, err := time.Parse("2006", value); err == nil {
			return window{start: year, end: year.AddDate(1, 0, 0)}, true
		}
	}

	return window{}, false
}

// coveringTimeRange picks the coarsest service filter that still covers the
// window, so a seven-day window asks for "week" rather than "day".
func coveringTimeRange(start, end time.Time) (string, bool) {
	// An inverted window means the anchor predates the lower bound, which is
	// not a range the service can express.
	if end.Before(start) {
		return "", false
	}

	span := end.Sub(start)

	switch {
	case span <= 24*time.Hour:
		return "day", true
	case span <= 7*24*time.Hour:
		return "week", true
	case span <= 31*24*time.Hour:
		return "month", true
	case span <= 366*24*time.Hour:
		return "year", true
	}
	// Wider than a year: the contract has nothing to offer.
	return "", false
}

// SupportedTimeRanges lists the values the service contract accepts.
func SupportedTimeRanges() []string {
	return append([]string(nil), serviceTimeRanges...)
}
