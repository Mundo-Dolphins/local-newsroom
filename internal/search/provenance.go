package search

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// ProviderInfo keys that carry search provenance.
//
// The diagnostic map is a flat string map by contract, so these are the one
// vocabulary shared by the providers that produce these values and the
// consumers that audit them (run artifacts, the review bundle, diagnostics).
// A key that is written here but read somewhere else is a provenance record
// that silently stops being trustworthy.
const (
	// InfoProvider names the backend that answered the call.
	InfoProvider = "search_provider"

	// InfoAttempted lists, in order, every backend the call tried. Joined with
	// ", " because the contract carries map[string]string.
	InfoAttempted = "search_providers_attempted"

	// InfoSkipped lists backends an open circuit bypassed without a call.
	InfoSkipped = "search_providers_skipped"

	// InfoFallback reports whether the answering backend was not the head of
	// the configured chain.
	InfoFallback = "search_fallback"

	// InfoFailures describes what each failed backend reported, when the chain
	// fell back (one "backend: error" entry per failure, "; "-joined).
	InfoFailures = "search_provider_failures"

	// InfoFromCache reports whether the results came from a cache. Optional:
	// providers whose backend caches report it, others omit it.
	InfoFromCache = "from_cache"

	// InfoStale reports whether cached results were served although fresher
	// ones were requested. Optional, and the reason a run warns.
	InfoStale = "stale"

	// InfoWarnings carries the provider's own non-fatal notes about the answer
	// (degraded engines, dropped parameters), "; "-joined. Optional.
	InfoWarnings = "warnings"

	// InfoElapsedMS is the answering backend's own report of how long the
	// exchange took it. Optional: a newsroom-side measurement is always
	// recorded separately, because it also covers the calls that failed.
	InfoElapsedMS = "elapsed_ms"

	// ListSeparator joins and splits list-valued entries of ProviderInfo.
	ListSeparator = ", "

	// WarningSeparator joins and splits InfoWarnings. It differs from the list
	// separator so a warning that itself contains a comma stays one warning.
	WarningSeparator = "; "
)

// Provenance is the auditable record of one search exchange.
//
// It answers the three questions a run has to be able to re-explain later:
// which backend produced these results, what else was tried on the way, and
// what the caller should know before trusting them (cached, stale, warned).
//
// It deliberately carries no results and no raw payloads: provenance is
// metadata, and a run workspace must stay a small, reviewable document.
//
// Per-backend failure reasons are not duplicated here either: a query that
// could not be served at all already records them in its error, and a query
// that was served keeps the provider's own diagnostic map on QueryResult.
type Provenance struct {
	// Provider is the backend that answered. Empty when no backend did.
	Provider string `json:"provider,omitempty"`

	// Attempted lists every backend the exchange tried, in order.
	Attempted []string `json:"attempted,omitempty"`

	// Skipped lists backends that were bypassed without a call because their
	// circuit was open.
	Skipped []string `json:"skipped,omitempty"`

	// Fallback reports that the answering backend was not the head of the
	// configured chain.
	Fallback bool `json:"fallback,omitempty"`

	// FromCache reports that the results came from a cache.
	FromCache bool `json:"from_cache,omitempty"`

	// Stale reports that cached results were served although the caller asked
	// for fresh ones. A run warns about this: the operator should know the
	// sources may be older than the requested window.
	Stale bool `json:"stale,omitempty"`

	// Warnings are the provider's own non-fatal notes about the answer.
	Warnings []string `json:"warnings,omitempty"`

	// ElapsedMS is how long the exchange took, measured by the caller. Zero
	// when the caller did not measure (a failed query still gets one).
	ElapsedMS int64 `json:"elapsed_ms"`
}

// AttemptedReader reports which backends an exchange tried, even when it
// failed and produced no response to read provenance from.
//
// A chain that could not serve anything is exactly when an operator wants to
// know what was tried, and the information only exists on the error. The
// fallback package's aggregate implements this, so a failed run still records
// the order it walked.
type AttemptedReader interface {
	// AttemptedProviders returns the backends tried, in order.
	AttemptedProviders() []string
}

// ProvenanceFrom reads one exchange's provenance out of a response's
// diagnostic map, together with the wall-clock time the caller spent on it.
//
// The elapsed time is a parameter rather than a read because only the caller
// knows what it measured: a provider's own elapsed_ms covers its side of the
// exchange, while the caller's covers the request, any retry and every
// backend the chain tried. Keys the provider did not report are simply absent.
func ProvenanceFrom(info map[string]string, elapsed time.Duration) Provenance {
	p := Provenance{
		Provider:  strings.TrimSpace(info[InfoProvider]),
		Attempted: splitListWith(info[InfoAttempted], ListSeparator),
		Skipped:   splitListWith(info[InfoSkipped], ListSeparator),
		Fallback:  parseBool(info[InfoFallback]),
		FromCache: parseBool(info[InfoFromCache]),
		Stale:     parseBool(info[InfoStale]),
		Warnings:  splitListWith(info[InfoWarnings], WarningSeparator),
	}
	if ms, err := strconv.ParseInt(strings.TrimSpace(info[InfoElapsedMS]), 10, 64); err == nil {
		p.ElapsedMS = ms
	}
	if elapsed > 0 {
		p.ElapsedMS = elapsed.Milliseconds()
	}
	return p
}

// AttemptedProvidersOf reports which backends an exchange tried, using the
// error itself when the call produced no response (a failed chain records its
// trail on the aggregate error). It returns nil when nothing is known.
func AttemptedProvidersOf(err error) []string {
	if err == nil {
		return nil
	}
	var reader AttemptedReader
	if errors.As(err, &reader) {
		return reader.AttemptedProviders()
	}
	return nil
}

// splitListWith splits a joined diagnostic value, returning nil when empty.
func splitListWith(v, sep string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	parts := strings.Split(v, sep)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseBool(v string) bool {
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	return err == nil && b
}
