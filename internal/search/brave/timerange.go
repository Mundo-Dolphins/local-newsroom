package brave

import (
	"strings"
	"time"
)

// Brave expresses recency as a single `freshness` value, and the newsroom's
// `search.Request.TimeRange` is a provider-neutral vocabulary with more in it:
// relative presets, absolute date windows, open-ended "from:"/"to:" bounds and
// a bare year. Translating between them happens here and nowhere else.
//
// Brave is the more expressive of the two: it accepts both the coarse presets
// and an exact `YYYY-MM-DDtoYYYY-MM-DD` range, so an absolute window is
// translated exactly rather than rounded to the nearest preset. That matters
// for a newsroom, where "last month" and "the 3rd to the 9th" are different
// questions.

// Brave freshness presets, as published.
const (
	freshnessDay   = "pd" // pages aged 24 hours or less
	freshnessWeek  = "pw" // pages aged 7 days or less
	freshnessMonth = "pm" // pages aged 31 days or less
	freshnessYear  = "py" // pages aged 365 days or less
)

// dateLayout is the newsroom's absolute date form.
const dateLayout = "2006-01-02"

// TimeRange translates a newsroom time-range value into Brave's `freshness`
// value, reporting whether the contract can express it.
//
// An untranslatable value returns ("", false). Brave's custom range needs both
// ends, so an open-ended "before <date>" has no equivalent: the caller decides
// what that means, but dropping the filter would silently widen the search and
// return stale sources as current ones.
//
// now is a parameter so the absolute-range conversion is testable.
func TimeRange(value string, now time.Time) (string, bool) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", false
	}

	if mapped, ok := relativeTimeRange(trimmed); ok {
		return mapped, true
	}

	if w, ok := parseWindow(trimmed, now); ok {
		return exactRange(w.start, w.end)
	}

	return "", false
}

// relativeTimeRange maps the newsroom's relative vocabulary onto Brave's
// presets. "last_hour" is folded into the 24-hour preset: Brave has nothing
// finer, and an hour-wide window is a subset of a day, so asking for the day
// widens rather than narrows.
func relativeTimeRange(value string) (string, bool) {
	lower := strings.ToLower(value)
	lower = strings.TrimPrefix(lower, "last_")

	switch lower {
	case "hour", "day":
		return freshnessDay, true
	case "week":
		return freshnessWeek, true
	case "month":
		return freshnessMonth, true
	case "year":
		return freshnessYear, true
	}
	return "", false
}

// window is a closed date interval in the newsroom's absolute forms.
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
	if strings.Contains(value, "..") {
		parts := strings.SplitN(value, "..", 2)
		start, err1 := time.Parse(dateLayout, strings.TrimSpace(parts[0]))
		end, err2 := time.Parse(dateLayout, strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil || end.Before(start) {
			return window{}, false
		}
		return window{start: start, end: end}, true
	}

	lower := strings.ToLower(value)
	switch {
	case strings.HasPrefix(lower, "from:"):
		start, err := time.Parse(dateLayout, strings.TrimSpace(value[len("from:"):]))
		if err != nil {
			return window{}, false
		}
		// Brave's range is inclusive of both ends and the newsroom's "from:"
		// is open at the far end, so today closes it.
		return window{start: start, end: now}, true
	case strings.HasPrefix(lower, "to:"):
		// No lower bound. Brave's custom range requires a start, and guessing
		// one — "the beginning of time" is not a date Brave accepts — would be
		// inventing a filter the operator did not ask for.
		return window{}, false
	}

	// A bare year is the newsroom's "search within this year" shorthand.
	if len(value) == 4 {
		if year, err := time.Parse("2006", value); err == nil {
			return window{start: year, end: year.AddDate(1, 0, 0).AddDate(0, 0, -1)}, true
		}
	}

	return window{}, false
}

// exactRange renders a window in Brave's `YYYY-MM-DDtoYYYY-MM-DD` form.
func exactRange(start, end time.Time) (string, bool) {
	if end.Before(start) {
		return "", false
	}
	return start.Format(dateLayout) + "to" + end.Format(dateLayout), true
}

// SupportedTimeRanges lists the freshness vocabulary this adapter can produce.
//
// It is a list of *kinds* rather than of wire values, because one of them is
// a computed range: an operator reading it should learn what the adapter can
// express, not memorise "pd".
func SupportedTimeRanges() []string {
	return []string{
		"day",      // last_hour, last_day
		"week",     // last_week
		"month",    // last_month
		"year",     // last_year, YYYY
		"absolute", // YYYY-MM-DD..YYYY-MM-DD, from:YYYY-MM-DD
	}
}
