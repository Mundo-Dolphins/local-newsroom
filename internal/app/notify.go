package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/factcheck"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
	"github.com/Mundo-Dolphins/local-newsroom/internal/review"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// Notifier is the review surface: the half that sends messages and the half
// that answers a button press.
//
// It is one interface because it is one thing. A newsroom either has a review
// surface or it does not, and splitting it in two would mean a host could be
// handed a surface that sends but cannot answer — or the reverse — with no way
// to notice. The methods are few so the wiring can be tested with a recording
// fake, and so no caller has to hold a concrete notifier: the question "is the
// surface on, is the credential there" is answered once, by whoever built it.
type Notifier interface {
	// SendRun sends the message for one finished run and returns its ID.
	SendRun(ctx context.Context, facts notify.RunFacts) (string, error)
	// SendTest sends one message that is about the wiring and nothing else.
	SendTest(ctx context.Context) (string, error)
	// VerifyCallback checks a button press, refusing an unknown, replayed or
	// stale callback.
	VerifyCallback(token string) (notify.Callback, error)
	// Answer renders what the newsroom says back after a button press.
	Answer(cb notify.Callback, err error) string
}

// ReportFinishedRun sends the message for one finished run.
//
// It is called when a run reaches a terminal status, and it never fails the
// run: a newsroom whose Telegram is unreachable still finished its run, and
// losing the result because a notification could not be delivered would be the
// wrong trade. The error is returned so the caller can log it, and the run
// record is untouched either way.
//
// A run that is not in a terminal status is not reported. The surface reports
// finished runs; a message per stage would be noise. A nil notifier is not an
// error either — it is a newsroom that never turned the surface on.
func ReportFinishedRun(ctx context.Context, store *workspace.Store, n Notifier, m *run.Manifest, logf func(string, ...any)) error {
	if m == nil || n == nil || store == nil {
		return nil
	}
	switch m.Status {
	case run.RunStatusSucceeded, run.RunStatusFailed, run.RunStatusCancelled:
	default:
		return nil
	}
	facts, err := NotifyFacts(store, m)
	if err != nil {
		return err
	}
	id, err := n.SendRun(ctx, facts)
	if err != nil {
		return fmt.Errorf("reporting run %s: %w", m.ID, err)
	}
	if logf != nil {
		logf("notified about run %s (%s), message %s", m.ID, m.Status, id)
	}
	return nil
}

// NotifyFacts builds the message facts of one finished run.
//
// It reads what the run already recorded — the manifest, the review verdict,
// the fact-check report and the article — rather than recomputing anything. A
// message that disagreed with the run's own record would be worse than no
// message: the operator would act on the message and find the workspace says
// something else.
//
// Every part is optional. A run that failed in discovery has no article and no
// fact check, and the message still has to go: "the run failed" is the most
// useful thing this surface has to say about it.
func NotifyFacts(store *workspace.Store, m *run.Manifest) (notify.RunFacts, error) {
	if m == nil {
		return notify.RunFacts{}, errors.New("app: no run to report")
	}
	if store == nil {
		return notify.RunFacts{}, errors.New("app: no workspace to read the run from")
	}
	facts := notify.RunFacts{
		RunID:    string(m.ID),
		Topic:    m.Topic,
		Status:   string(m.Status),
		Recipe:   recipeName(m),
		Errors:   errorSummaries(m.Errors),
		Warnings: warningSummaries(m.Warnings),
	}
	if m.FinishedAt != nil {
		facts.FinishedAt = m.FinishedAt.Time()
	}

	// The review verdict is the readiness line, built the same way the review
	// page builds it, so the message and the page cannot disagree about whether
	// the run is usable.
	if b, err := review.Build(store, m); err == nil {
		ready, reason := review.Readiness(b)
		facts.Ready = ready
		facts.Reason = reason
	}

	facts.Findings = notifyFindings(store, m)
	facts.Artifact, facts.ArtifactTruncated = notifyArtifact(store, m)
	return facts, nil
}

// notifyFindings reads the deterministic fact-check report of a run.
//
// It returns nothing when there is no report: a run that never reached the
// write stage has no artifact to check, and "no findings" would read as "the
// article is clean". The verdict line already says whether the run is usable.
func notifyFindings(store *workspace.Store, m *run.Manifest) []notify.Finding {
	data, err := store.LoadArtifact(m.ID, run.ArtifactPathFactCheck)
	if err != nil {
		return nil
	}
	var report factcheck.Report
	if err := json.Unmarshal(data, &report); err != nil {
		return nil
	}
	out := make([]notify.Finding, 0, len(report.Findings))
	for _, f := range report.Findings {
		out = append(out, notify.Finding{
			Check:   string(f.Check),
			Field:   string(f.Field),
			Post:    f.Post,
			Span:    f.Span,
			Message: f.Message,
		})
	}
	return out
}

// notifyArtifactKinds are the artifact kinds a message may quote, in the order
// they are preferred. A thread comes first because that is what the operator
// reviews: the posts are what gets read, and an article that is never posted is
// a draft.
var notifyArtifactKinds = []string{"thread", "article"}

// notifyArtifact reads the rendered artifact for the message.
func notifyArtifact(store *workspace.Store, m *run.Manifest) (string, bool) {
	for _, kind := range notifyArtifactKinds {
		var path string
		switch kind {
		case "thread":
			path = run.ArtifactPathThread
		case "article":
			path = run.ArtifactPathArticle
		}
		data, err := store.LoadArtifact(m.ID, path)
		if err != nil {
			continue
		}
		if text := strings.TrimSpace(string(data)); text != "" {
			return text, false
		}
	}
	return "", false
}

// recipeName is the recipe a run used, or "" for a run that was not a recipe
// run.
func recipeName(m *run.Manifest) string {
	if m.Recipe == nil {
		return ""
	}
	return m.Recipe.ID
}

// warningSummaries and errorSummaries flatten the manifest's run-level records
// into their messages, dropping the empty ones.
//
// The messages are already redacted by the manifest, which is why they are safe
// to send anywhere. The two records have the same shape and no shared
// interface, so they are read separately rather than through a generic that
// could not reach the field.
func warningSummaries(items []run.Warning) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		if msg := strings.TrimSpace(it.Message); msg != "" {
			out = append(out, msg)
		}
	}
	return out
}

// errorSummaries is warningSummaries over the run's error records.
func errorSummaries(items []run.ErrorSummary) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		if msg := strings.TrimSpace(it.Message); msg != "" {
			out = append(out, msg)
		}
	}
	return out
}
