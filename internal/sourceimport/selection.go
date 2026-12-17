package sourceimport

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
)

// MaterialKeyOrigin, MaterialKeyFrom, MaterialKeyTo and MaterialKeyLimit are the
// keys a material reference accepts.
const (
	MaterialKeyOrigin = "origin"
	MaterialKeyFrom   = "from"
	MaterialKeyTo     = "to"
	MaterialKeyLimit  = "limit"
)

// materialKeys lists them in the order the error messages present them.
var materialKeys = []string{MaterialKeyOrigin, MaterialKeyFrom, MaterialKeyTo, MaterialKeyLimit}

// MaterialLayouts are the date layouts a material reference accepts. The
// archive stores dates as ISO-8601 text, so the day-level form is the one that
// matches how an operator thinks.
var MaterialLayouts = []string{"2006-01-02", time.RFC3339}

// DefaultMaterialLimit bounds how much imported material one run may take.
//
// A run that reads a whole corpus is not a run, it is a report. The bound is
// generous enough for a daily digest and small enough that a mistake is visible
// rather than expensive.
const DefaultMaterialLimit = 200

// MaterialSelection selects imported material for a run.
type MaterialSelection struct {
	// Origin restricts the selection to one collecting service. Empty means
	// "whatever was imported", which is rarely what an operator wants.
	Origin string

	// From and To are inclusive day bounds. Zero values are unbounded.
	From, To time.Time

	// Limit is the newest-first ceiling; zero applies DefaultMaterialLimit.
	Limit int

	// toDay reports whether To was given as a bare date, which means "the
	// whole day" rather than the instant midnight.
	//
	// An operator writing to=2026-12-15 means the 15th, not the first second
	// of it. Reading it as midnight would drop every article published that
	// day — the entire selection a daily digest run exists to read — and do it
	// silently.
	toDay bool
}

// ParseMaterialRef parses a material reference into a selection.
//
// A reference is a comma-separated list of key=value pairs —
// "origin=phins-news-bot,from=2026-12-15,to=2026-12-15,limit=50" — because a
// run's inputs travel as one string through a recipe file, a command line and a
// manifest. An unknown key is an error rather than an ignored word: a typo that
// silently drops the date bound would hand the run the whole corpus.
func ParseMaterialRef(ref string) (MaterialSelection, error) {
	var sel MaterialSelection
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return sel, errors.New("a material reference is empty")
	}

	seen := map[string]bool{}
	for _, part := range strings.Split(ref, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, value, ok := strings.Cut(part, "=")
		if !ok {
			return sel, fmt.Errorf("material reference %q: %q is not key=value", ref, part)
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		switch key {
		case MaterialKeyOrigin:
			sel.Origin = value
		case MaterialKeyFrom, MaterialKeyTo:
			if value == "" {
				return sel, fmt.Errorf("material reference %q: %s is empty", ref, key)
			}
			at, err := parseMaterialDate(value)
			if err != nil {
				return sel, fmt.Errorf("material reference %q: %s %w", ref, key, err)
			}
			if key == MaterialKeyFrom {
				sel.From = at
			} else {
				sel.To = at
				sel.toDay = isBareDate(value)
			}
		case MaterialKeyLimit:
			n, err := strconv.Atoi(value)
			if err != nil || n <= 0 {
				return sel, fmt.Errorf("material reference %q: limit must be a positive integer", ref)
			}
			sel.Limit = n
		default:
			return sel, fmt.Errorf("material reference %q: unknown key %q (expected one of %s)",
				ref, key, strings.Join(materialKeys, ", "))
		}
		seen[key] = true
	}

	if !sel.From.IsZero() && !sel.To.IsZero() && sel.From.After(sel.To) {
		return sel, fmt.Errorf("material reference %q: from (%s) is after to (%s)",
			ref, sel.From.Format("2006-01-02"), sel.To.Format("2006-01-02"))
	}
	return sel, nil
}

// Ref renders the selection back to its reference form, for the manifest.
func (s MaterialSelection) Ref() string {
	parts := make([]string, 0, len(materialKeys))
	for _, key := range materialKeys {
		switch key {
		case MaterialKeyOrigin:
			if s.Origin != "" {
				parts = append(parts, key+"="+s.Origin)
			}
		case MaterialKeyFrom:
			if !s.From.IsZero() {
				parts = append(parts, key+"="+s.From.Format("2006-01-02"))
			}
		case MaterialKeyTo:
			if !s.To.IsZero() {
				parts = append(parts, key+"="+s.To.Format("2006-01-02"))
			}
		case MaterialKeyLimit:
			if s.Limit > 0 {
				parts = append(parts, key+"="+strconv.Itoa(s.Limit))
			}
		}
	}
	return strings.Join(parts, ",")
}

// EffectiveLimit resolves the ceiling the selection will apply.
func (s MaterialSelection) EffectiveLimit() int {
	if s.Limit > 0 {
		return s.Limit
	}
	return DefaultMaterialLimit
}

// EndOfDay is the last instant of a UTC day.
//
// The archive stores publication dates as "2006-01-02 15:04:05.999999999" text
// and compares them lexicographically, so an upper bound that means "the whole
// day" has to be the day's last representable instant rather than its first
// second.
var EndOfDay = time.Date(0, 1, 1, 23, 59, 59, int(time.Second)-1, time.UTC)

// Filter renders the selection as an archive filter.
//
// A bare-date upper bound is widened to the end of that day, because the
// archive compares publication dates as ISO-8601 text and "up to midnight at
// the start of the day" excludes the whole day.
func (s MaterialSelection) Filter() archive.ImportedFilter {
	return archive.ImportedFilter{
		Origin: s.Origin,
		From:   s.From,
		To:     s.EffectiveTo(),
		Limit:  s.EffectiveLimit(),
	}
}

// EffectiveTo returns the upper bound a selection actually applies.
//
// It is exported because a caller other than Select needs the same widening —
// the corpus retrieval path builds its own window out of a rendered material
// reference, and a second implementation of "a bare date means the whole day"
// would eventually disagree with this one about which articles a day contains.
func (s MaterialSelection) EffectiveTo() time.Time {
	if !s.toDay || s.To.IsZero() {
		return s.To
	}
	return time.Date(s.To.Year(), s.To.Month(), s.To.Day(),
		EndOfDay.Hour(), EndOfDay.Minute(), EndOfDay.Second(), EndOfDay.Nanosecond(), time.UTC)
}

// isBareDate reports whether a bound was written as a day rather than an
// instant.
func isBareDate(value string) bool {
	_, err := time.Parse("2006-01-02", value)
	return err == nil
}

// Select returns the imported documents a run may start from.
//
// The order is the archive's own — newest first — so two runs over the same
// selection read the same material in the same order.
func (s MaterialSelection) Select(ctx context.Context, store archive.Store) ([]*archive.ArchiveDocument, error) {
	if store == nil {
		return nil, errors.New("no archive is configured")
	}
	return store.ListImported(ctx, s.Filter())
}

// URLs extracts the canonical URLs of a selection.
//
// Documents without a URL are skipped rather than passed on as empty strings:
// an empty URL is a fetch the pipeline will have to reject, and the run's
// source list would then claim a source it never had.
func URLs(docs []*archive.ArchiveDocument) []string {
	out := make([]string, 0, len(docs))
	seen := map[string]bool{}
	for _, doc := range docs {
		u := doc.SourceProvenance.SourceURL
		if u == "" || seen[u] {
			continue
		}
		// A URL with credentials in it is not a source a run should fetch: the
		// archive may legitimately hold one, but a run would put it in a query,
		// a log line and the manifest.
		parsed, err := url.Parse(u)
		if err != nil || parsed.User != nil {
			continue
		}
		seen[u] = true
		out = append(out, u)
	}
	return out
}

// parseMaterialDate accepts the day-level form and full timestamps.
func parseMaterialDate(value string) (time.Time, error) {
	for _, layout := range MaterialLayouts {
		if at, err := time.Parse(layout, value); err == nil {
			return at.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("must be a date (YYYY-MM-DD) or an RFC 3339 timestamp, got %q", value)
}

// SortDocs orders documents newest first, by source URL for ties.
//
// It exists so a caller that has collected documents from several places can
// present them in the archive's own order rather than in arrival order.
func SortDocs(docs []*archive.ArchiveDocument) {
	// The archive stores the publication date as ISO-8601 text, which sorts
	// chronologically as text and needs no parsing here.
	sort.SliceStable(docs, func(i, j int) bool {
		li, lj := docs[i].SourceProvenance.PublishedAt, docs[j].SourceProvenance.PublishedAt
		if li != lj {
			return li > lj
		}
		return docs[i].SourceProvenance.SourceURL < docs[j].SourceProvenance.SourceURL
	})
}
