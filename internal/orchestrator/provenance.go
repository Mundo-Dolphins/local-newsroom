package orchestrator

import (
	"fmt"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/discovery"
	"github.com/Mundo-Dolphins/local-newsroom/internal/runner"
)

// maxProvenanceWarnings bounds how many provider warnings one run warning
// quotes. The search provider's notes are for an operator reading the run, not
// for a warning log that is bounded to 64 entries and rendered three lines
// deep: quoting all of them would bury the run's real problems.
const maxProvenanceWarnings = 3

// searchProvenanceWarnings turns a discovery's search provenance into the run
// warnings an operator needs.
//
// Two facts change how a run should be read, so they are promoted to the run
// summary rather than left in an artifact nobody opens:
//
//   - a fallback provider answered, so the sources did not come from the
//     configured first choice (and the first choice was worth investigating);
//   - results were served stale, so the sources may be older than the window
//     the run asked for — the article can be right and still be about
//     yesterday.
//
// Provider warnings are quoted alongside them. Every message here crosses the
// store's sanitizer like any other run text.
func searchProvenanceWarnings(res *discovery.DiscoveryResult) []runner.Warning {
	sum := res.Provenance()
	if sum.Queries == 0 {
		return nil
	}
	var out []runner.Warning

	if sum.FallbackQueries > 0 {
		out = append(out, runner.Warning{
			Code: "search.fallback_used",
			Message: fmt.Sprintf(
				"%d of %d search queries were served by a fallback search provider (providers: %s)",
				sum.FallbackQueries, sum.Queries, strings.Join(sum.Providers, " -> "),
			),
		})
	}

	if sum.StaleQueries > 0 {
		cached := ""
		if sum.CachedQueries > sum.StaleQueries {
			cached = fmt.Sprintf(" (%d queries were served from cache)", sum.CachedQueries)
		}
		out = append(out, runner.Warning{
			Code: "search.stale_results",
			Message: fmt.Sprintf(
				"%d of %d search queries were served stale cached results%s; sources may be older than the requested window",
				sum.StaleQueries, sum.Queries, cached,
			),
		})
	}

	if len(sum.Warnings) > 0 {
		quoted := sum.Warnings
		truncated := ""
		if len(quoted) > maxProvenanceWarnings {
			truncated = fmt.Sprintf(" (and %d more)", len(quoted)-maxProvenanceWarnings)
			quoted = quoted[:maxProvenanceWarnings]
		}
		out = append(out, runner.Warning{
			Code:    "search.provider_warning",
			Message: "the search provider reported: " + strings.Join(quoted, "; ") + truncated,
		})
	}

	return out
}
