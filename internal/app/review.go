// The review verdict of a run, as a front end shows it (issue #179).
//
// The review bundle is a deterministic document (internal/review) that a
// person reads to decide what a run produced. This file does not add a rule
// of its own: it calls review.Build and review.Readiness — the same two
// functions the rendered bundle, the publication gate and `newsroom review`
// use — and projects their verdict into display numbers. The bundle itself
// is a run artifact (review.md), served by its own route, so a client reads
// the prose from one place and the verdict from another.

package app

import (
	"fmt"

	"github.com/Mundo-Dolphins/local-newsroom/internal/review"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
)

// ReviewVerdict is the review picture of one run: whether its output is
// ready to use, why (not), and the numbers a reviewer reads first.
type ReviewVerdict struct {
	// RunID and Topic identify the run under review.
	RunID string
	Topic string
	// Status is the run's own status (succeeded / failed / cancelled / ...).
	Status string

	// Ready is the readiness verdict — the exact rule the rendered bundle
	// states — and Reason explains it in the operator's language.
	Ready  bool
	Reason string

	// FinalCheck is the final factual check status ("" when not reached);
	// Findings is its actionable finding count; Quality is the
	// verification quality score (nil when the stage was not reached).
	FinalCheck string
	Findings   int
	Quality    *float64

	// OutputMissing lists the rendered outputs that are not on disk: a run
	// that passed its final check but lost its article is not ready, and
	// the reviewer must see which file is missing.
	OutputMissing []string
	// BuildNotes are the bundle's own non-fatal complaints (a stage
	// succeeded but its artifact file is missing, and so on).
	BuildNotes []string
	// Warnings are the run-level warning messages, oldest first.
	Warnings []string
	// Errors are the run-level error messages, oldest first.
	Errors []string

	// BundleKind is the artifact kind whose route serves review.md
	// (app.ViewableArtifacts' "review"). The verdict never carries the
	// document itself: one route owns the bundle's bytes, and it routes on a
	// kind, never on a path a client could steer.
	BundleKind string
	// ReviewFile is review.md's run-relative path ("" when the run has no
	// bundle on disk yet).
	ReviewFile string
}

// Review returns the review verdict of a run.
//
// A run that has not finished gets a verdict too — "the run has not
// finished" is the honest answer, and a review page that only worked for
// finished runs would be useless exactly when a reader is watching.
func (a *App) Review(id string) (ReviewVerdict, error) {
	m, err := a.loadRun(id)
	if err != nil {
		return ReviewVerdict{}, err
	}
	b, err := review.Build(a.store, m)
	if err != nil {
		return ReviewVerdict{}, fmt.Errorf("building the review bundle for run %s: %w", id, err)
	}
	// A finished run's bundle belongs on disk: a run this session did not
	// start (another process wrote it, or an older version did) has no
	// review.md yet, and the reviewer's page would show a verdict with no
	// document behind it. Saving is idempotent and non-fatal — the verdict is
	// the answer either way.
	if m.Status == run.RunStatusSucceeded || m.Status == run.RunStatusFailed || m.Status == run.RunStatusCancelled {
		_, _ = review.Save(a.store, b)
	}
	ready, reason := review.Readiness(b)

	out := ReviewVerdict{
		RunID:         string(b.RunID),
		Topic:         b.Topic,
		Status:        string(b.Status),
		Ready:         ready,
		Reason:        reason,
		FinalCheck:    string(b.FinalCheckStatus),
		Findings:      len(b.Findings),
		OutputMissing: append([]string(nil), b.OutputMissing...),
		BuildNotes:    append([]string(nil), b.BuildNotes...),
		BundleKind:    ReviewArtifactKind,
		ReviewFile:    "",
	}
	if b.QualityScoreSet {
		score := b.QualityScore
		out.Quality = &score
	}
	for _, w := range b.Warnings {
		out.Warnings = append(out.Warnings, WarningText(w))
	}
	for _, e := range b.Errors {
		out.Errors = append(out.Errors, ErrorText(e))
	}
	// review.md is a convenience file, not a pipeline artifact: a run that
	// has not had its bundle refreshed on disk yet has no file, and the
	// verdict is still worth showing.
	if dir, err := a.store.RunDir(m.ID); err == nil {
		if _, err := a.runFilePath(dir, run.ReviewFileName); err == nil {
			out.ReviewFile = run.ReviewFileName
		}
	}
	return out, nil
}
