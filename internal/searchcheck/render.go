package searchcheck

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// This file renders a check for a human and a check for a machine.
//
// The two outputs answer the same question at different depths. The text form
// leads with the verdict and the fix, because an operator reading a terminal
// wants to know whether to worry and what to type. The JSON form carries
// everything, for scripts and for the CI that gates a release.
//
// Nothing here prints a credential. The endpoint on each result is redacted
// by the checker, and the text form prints only the fields a Result exposes.

// glyphs maps a verdict to a leading marker. The output is plain text, so the
// markers are ASCII-safe; a terminal that cannot render them still reads.
func glyph(status Status) string {
	switch status {
	case StatusOK:
		return "ok"
	case StatusDegraded:
		return "warn"
	case StatusUnauthenticated:
		return "denied"
	case StatusUnreachable:
		return "down"
	default:
		return "fail"
	}
}

// Render writes the human-readable report to w.
func Render(w io.Writer, report Report) error {
	writes := []func() error{
		func() error {
			_, err := fmt.Fprintf(w, "search check — %s\n", report.CheckedAt.Format(time.RFC3339))
			return err
		},
		func() error {
			_, err := fmt.Fprintf(w, "  query: %q\n\n", report.Query)
			return err
		},
	}
	for _, fn := range writes {
		if err := fn(); err != nil {
			return err
		}
	}

	for _, res := range report.Results {
		if err := renderResult(w, res); err != nil {
			return err
		}
	}

	if err := renderVerdict(w, report); err != nil {
		return err
	}
	return nil
}

// renderResult writes one backend's block.
func renderResult(w io.Writer, res Result) error {
	_, err := fmt.Fprintf(w, "  [%s] %s\n", glyph(res.Status), res.Name)
	if err != nil {
		return err
	}
	if res.Endpoint != "" {
		if _, err := fmt.Fprintf(w, "        endpoint  %s\n", res.Endpoint); err != nil {
			return err
		}
	}
	if res.AuthNote != "" {
		if _, err := fmt.Fprintf(w, "        auth      %s\n", res.AuthNote); err != nil {
			return err
		}
	}
	if res.Status.Usable() {
		if _, err := fmt.Fprintf(w, "        results   %d in %dms\n", res.Results, res.LatencyMS); err != nil {
			return err
		}
	}
	if res.Error != "" {
		// A usable backend that carries a note is not failing, so the line is
		// labelled accordingly: an operator should not read "error" next to a
		// [warn] that still served the query.
		label := "error"
		if res.Status.Usable() {
			label = "note"
		}
		if _, err := fmt.Fprintf(w, "        %-8s  %s\n", label, res.Error); err != nil {
			return err
		}
	}
	if res.Diagnostics != nil {
		if err := renderDiagnostics(w, *res.Diagnostics); err != nil {
			return err
		}
	}
	if res.Hint != "" {
		if _, err := fmt.Fprintf(w, "        fix       %s\n", res.Hint); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(w)
	return err
}

// renderDiagnostics writes the backend's self-report, when it offered one.
func renderDiagnostics(w io.Writer, diags search.Diagnostics) error {
	if diags.Health != nil {
		h := diags.Health
		parts := []string{}
		if h.Status != "" {
			parts = append(parts, "health "+h.Status)
		}
		if h.Readiness != "" {
			parts = append(parts, "ready "+h.Readiness)
		}
		if h.Version != "" {
			parts = append(parts, "version "+h.Version)
		}
		if len(parts) > 0 {
			if _, err := fmt.Fprintf(w, "        service   %s\n", strings.Join(parts, ", ")); err != nil {
				return err
			}
		}
		if len(h.Checks) > 0 {
			names := make([]string, 0, len(h.Checks))
			for name, status := range h.Checks {
				names = append(names, name+"="+status)
			}
			slices.Sort(names)
			if _, err := fmt.Fprintf(w, "        checks    %s\n", strings.Join(names, " ")); err != nil {
				return err
			}
		}
	}
	if diags.Capabilities != nil {
		caps := diags.Capabilities
		if len(caps.Providers) > 0 {
			parts := make([]string, 0, len(caps.Providers))
			for _, p := range caps.Providers {
				state := "off"
				if p.Available {
					state = "on"
				}
				parts = append(parts, p.Name+":"+state)
			}
			if _, err := fmt.Fprintf(w, "        backends  %s\n", strings.Join(parts, " ")); err != nil {
				return err
			}
		}
		if len(caps.Verticals) > 0 {
			if _, err := fmt.Fprintf(w, "        verticals %s\n", strings.Join(caps.Verticals, " ")); err != nil {
				return err
			}
		}
		if len(caps.TimeRanges) > 0 {
			if _, err := fmt.Fprintf(w, "        ranges    %s\n", strings.Join(caps.TimeRanges, " ")); err != nil {
				return err
			}
		}
		if caps.MaxResults > 0 {
			if _, err := fmt.Fprintf(w, "        max       %d results per request\n", caps.MaxResults); err != nil {
				return err
			}
		}
	}
	return nil
}

// renderVerdict writes the closing line: whether the environment can search.
func renderVerdict(w io.Writer, report Report) error {
	if report.OK() {
		usable := report.Usable()
		names := make([]string, 0, len(usable))
		for _, res := range usable {
			names = append(names, res.Name)
		}
		_, err := fmt.Fprintf(w, "search is usable: %s\n", strings.Join(names, ", "))
		return err
	}
	if len(report.Results) == 0 {
		_, err := fmt.Fprintln(w, "no search provider is configured")
		return err
	}
	_, err := fmt.Fprintln(w, "search is NOT usable: no configured provider can serve a query")
	return err
}

// RenderJSON writes the full report as JSON.
func RenderJSON(w io.Writer, report Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}
