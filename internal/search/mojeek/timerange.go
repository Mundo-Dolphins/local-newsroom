package mojeek

import (
	"strings"
	"time"
)

// Mojeek's date filters are more expressive than most: `since` and `before`
// each take a coarse keyword (`day`, `month`, `year`) *or* an exact
// `YYYYMMDD`, and `before` excludes its value. The newsroom's
// `search.Request.TimeRange` is a provider-neutral vocabulary with relative
// presets, absolute windows, open-ended bounds and a bare year.
//
// Because Mojeek accepts exact dates, an absolute window is translated
// exactly rather than rounded to the nearest keyword — and "before <date>",
// which Brave and scrapping-service cannot express, can be.

// Mojeek date keywords, as published.
const (
	dateDay   = "day"
	dateMonth = "month"
	dateYear  = "year"
)

// compactLayout is Mojeek's absolute date form.
const compactLayout = "20060102"

// dateLayout is the newsroom's absolute date form.
const dateLayout = "2006-01-02"

// DateFilter is one Mojeek date restriction.
type DateFilter struct {
	// Since keeps results dated on or after this value.
	Since string
	// Before drops results dated on or after this value.
	Before string
}

// TimeRange translates a newsroom time-range value into Mojeek's `since` and
// `before` values, reporting whether the contract can express it.
//
// An untranslatable value returns (DateFilter{}, false). In practice almost
// nothing is: Mojeek's absolute dates cover every window the newsroom emits,
// including the open-ended one the other adapters have to refuse. The refusal
// branch exists for a value that is neither a known preset nor a date the
// adapter can parse.
//
// now is a parameter so the relative presets are testable.
func TimeRange(value string, now time.Time) (DateFilter, bool) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return DateFilter{}, false
	}

	if filter, ok := relativeTimeRange(trimmed, now); ok {
		return filter, true
	}

	if w, ok := parseWindow(trimmed, now); ok {
		filter := DateFilter{}
		if !w.openStart {
			filter.Since = w.start.Format(compactLayout)
		}
		if !w.end.IsZero() {
			// Mojeek's `before` is exclusive, so the requested end date is
			// pushed one day forward to include it.
			filter.Before = w.end.AddDate(0, 0, 1).Format(compactLayout)
		}
		return filter, true
	}

	return DateFilter{}, false
}

// relativeTimeRange maps the newsroom's relative vocabulary onto Mojeek's
// keywords.
//
// Mojeek has no week keyword, so "last_week" is computed as an exact date
// seven days back. That is a faithful translation; rounding it to "month"
// would widen the window and return sources the operator did not ask for.
func relativeTimeRange(value string, now time.Time) (DateFilter, bool) {
	lower := strings.ToLower(value)
	lower = strings.TrimPrefix(lower, "last_")

	switch lower {
	case "hour", "day":
		// Mojeek's finest keyword is a day. An hour-wide window is a subset
		// of a day, so this widens rather than narrows.
		return DateFilter{Since: dateDay}, true
	case "week":
		// Mojeek has no week keyword, so the seven-day window is computed.
		// Rounding it to "month" would widen the search and return sources
		// the operator did not ask for.
		return DateFilter{Since: now.AddDate(0, 0, -7).Format(compactLayout)}, true
	case "month":
		return DateFilter{Since: dateMonth}, true
	case "year":
		return DateFilter{Since: dateYear}, true
	}
	return DateFilter{}, false
}

// window is a closed date interval in the newsroom's absolute forms.
type window struct {
	start time.Time
	end   time.Time
	// openStart marks a window with no lower bound ("to:<date>"), which Mojeek
	// expresses by omitting `since` rather than by widening the window.
	openStart bool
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
		return window{start: start, end: now}, true
	case strings.HasPrefix(lower, "to:"):
		// Mojeek's `before` needs no lower bound, so this is expressible
		// where the coarse-filter adapters have to refuse it.
		end, err := time.Parse(dateLayout, strings.TrimSpace(value[len("to:"):]))
		if err != nil {
			return window{}, false
		}
		return window{end: end, openStart: true}, true
	}

	// A bare year is the newsroom's "search within this year" shorthand.
	if len(value) == 4 {
		if year, err := time.Parse("2006", value); err == nil {
			return window{start: year, end: year.AddDate(1, 0, 0).AddDate(0, 0, -1)}, true
		}
	}

	return window{}, false
}

// SupportedTimeRanges lists the recency vocabulary this adapter can express.
//
// It lists *kinds* rather than wire values because the translation produces
// computed dates as well as keywords: an operator reading it should learn
// what the adapter can do, not memorise "20261209".
func SupportedTimeRanges() []string {
	return []string{
		"day",      // last_hour, last_day
		"week",     // last_week (computed, Mojeek has no week keyword)
		"month",    // last_month
		"year",     // last_year, YYYY
		"absolute", // YYYY-MM-DD..YYYY-MM-DD, from:YYYY-MM-DD, to:YYYY-MM-DD
	}
}
