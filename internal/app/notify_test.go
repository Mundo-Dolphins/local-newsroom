package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/factcheck"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
)

// ---------------------------------------------------------------------------
// A recording surface
// ---------------------------------------------------------------------------

// fakeSurface records what the run path asked it to send.
type fakeSurface struct {
	sent     []notify.RunFacts
	tests    int
	err      error
	callback notify.Callback
	cbErr    error
	answers  []string
}

func (f *fakeSurface) SendRun(_ context.Context, facts notify.RunFacts) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	f.sent = append(f.sent, facts)
	return "msg-1", nil
}

func (f *fakeSurface) SendTest(context.Context) (string, error) {
	f.tests++
	return "msg-2", nil
}

func (f *fakeSurface) VerifyCallback(string) (notify.Callback, error) {
	return f.callback, f.cbErr
}

func (f *fakeSurface) Answer(cb notify.Callback, err error) string {
	out := "answered " + string(cb.Action)
	if err != nil {
		out += ": " + err.Error()
	}
	f.answers = append(f.answers, out)
	return out
}

// ---------------------------------------------------------------------------
// A fixture over a real workspace
// ---------------------------------------------------------------------------

var notifyTime = time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)

// notifyFixture creates a run in a temporary workspace and returns the app and
// a manifest the notification path can read.
//
// The run stays pending on disk. A terminal manifest has to account for every
// stage it claims to have finished, and the notification path reads the
// manifest it was handed — manufacturing that record would be building a test
// about the manifest validator instead. The status is set on the copy, which is
// what the real path receives at the end of a run.
func notifyFixture(t *testing.T, status run.RunStatus) (*App, *run.Manifest) {
	t.Helper()
	a, err := New(Options{Config: config.New(nil, ""), WorkspaceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	store := a.Store()
	ws := run.Workspace{Name: "review-runs", Path: a.workspaceRoot}

	m, err := run.NewManifest(run.NewManifestParams{
		Workspace:  ws,
		Topic:      "Dolphins off Palma",
		SourceMode: run.SourceModeExplicit,
		Model:      run.NewModelMetadata("fake", "test-model", "http://127.0.0.1:1/v1"),
		StartedAt:  notifyTime.Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("NewManifest: %v", err)
	}
	if _, err := store.CreateRun(m); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	finished := run.Timestamp(notifyTime)
	m.Status = status
	m.FinishedAt = &finished
	m.Warnings = append(m.Warnings, run.Warning{Code: "fetch_failed", Message: "one source could not be fetched", OccurredAt: run.Timestamp(notifyTime)})
	m.Errors = append(m.Errors, run.ErrorSummary{Code: "llm_timeout", Message: "the model did not answer", OccurredAt: run.Timestamp(notifyTime)})
	return a, m
}

func writeNotifyArtifact(t *testing.T, a *App, id run.RunID, relPath, body string) {
	t.Helper()
	dir, err := a.Store().RunDir(id)
	if err != nil {
		t.Fatalf("RunDir: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, relPath)), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, relPath), []byte(body), 0o644); err != nil {
		t.Fatalf("writing %s: %v", relPath, err)
	}
}

// ---------------------------------------------------------------------------
// Fact assembly
// ---------------------------------------------------------------------------

func TestNotifyFacts_ReportsAFinishedRunFromItsOwnRecord(t *testing.T) {
	a, m := notifyFixture(t, run.RunStatusSucceeded)
	writeNotifyArtifact(t, a, m.ID, run.ArtifactPathArticle, "# Dolphins\n\nTwo were seen off Palma.\n")

	report := factcheck.Report{
		CheckedAt:  notifyTime,
		TotalUnits: 3,
		Findings: []factcheck.Finding{
			{Check: "numbers", Field: "post", Post: 1, Span: "42", Message: "the figure 42 is not in any source"},
		},
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	writeNotifyArtifact(t, a, m.ID, run.ArtifactPathFactCheck, string(data))

	facts, err := NotifyFacts(a.Store(), m)
	if err != nil {
		t.Fatalf("NotifyFacts: %v", err)
	}
	if facts.RunID != string(m.ID) {
		t.Errorf("RunID = %q", facts.RunID)
	}
	if facts.Topic != "Dolphins off Palma" {
		t.Errorf("Topic = %q", facts.Topic)
	}
	if facts.Status != notify.StatusSucceeded {
		t.Errorf("Status = %q", facts.Status)
	}
	if !facts.FinishedAt.Equal(notifyTime) {
		t.Errorf("FinishedAt = %v", facts.FinishedAt)
	}
	if len(facts.Findings) != 1 || facts.Findings[0].Message == "" {
		t.Errorf("Findings = %+v", facts.Findings)
	}
	if facts.Findings[0].Post != 1 || facts.Findings[0].Span != "42" {
		t.Errorf("the finding lost its position: %+v", facts.Findings[0])
	}
	if !strings.Contains(facts.Artifact, "Two were seen off Palma") {
		t.Errorf("Artifact = %q", facts.Artifact)
	}
	if len(facts.Errors) != 1 || facts.Errors[0] != "the model did not answer" {
		t.Errorf("Errors = %+v", facts.Errors)
	}
	if len(facts.Warnings) != 1 || facts.Warnings[0] != "one source could not be fetched" {
		t.Errorf("Warnings = %+v", facts.Warnings)
	}
}

func TestNotifyFacts_PrefersTheThreadOverTheArticle(t *testing.T) {
	a, m := notifyFixture(t, run.RunStatusSucceeded)
	writeNotifyArtifact(t, a, m.ID, run.ArtifactPathArticle, "an article nobody will post")
	writeNotifyArtifact(t, a, m.ID, run.ArtifactPathThread, "the thread the operator reviews")

	facts, err := NotifyFacts(a.Store(), m)
	if err != nil {
		t.Fatalf("NotifyFacts: %v", err)
	}
	if !strings.Contains(facts.Artifact, "the thread the operator reviews") {
		t.Errorf("Artifact = %q", facts.Artifact)
	}
}

func TestNotifyFacts_FallsBackToTheArticleWhenThereIsNoThread(t *testing.T) {
	a, m := notifyFixture(t, run.RunStatusSucceeded)
	writeNotifyArtifact(t, a, m.ID, run.ArtifactPathArticle, "only an article")

	facts, err := NotifyFacts(a.Store(), m)
	if err != nil {
		t.Fatalf("NotifyFacts: %v", err)
	}
	if !strings.Contains(facts.Artifact, "only an article") {
		t.Errorf("Artifact = %q", facts.Artifact)
	}
}

func TestNotifyFacts_SkipsAnEmptyArtifact(t *testing.T) {
	a, m := notifyFixture(t, run.RunStatusSucceeded)
	writeNotifyArtifact(t, a, m.ID, run.ArtifactPathThread, "   \n ")
	writeNotifyArtifact(t, a, m.ID, run.ArtifactPathArticle, "the article")

	facts, err := NotifyFacts(a.Store(), m)
	if err != nil {
		t.Fatalf("NotifyFacts: %v", err)
	}
	if !strings.Contains(facts.Artifact, "the article") {
		t.Errorf("an empty thread must not win: %q", facts.Artifact)
	}
}

func TestNotifyFacts_SaysNothingAboutAReportThatIsNotThere(t *testing.T) {
	// A run that never reached the write stage has no fact check. Claiming
	// "no findings" would read as "the article is clean".
	a, m := notifyFixture(t, run.RunStatusFailed)
	facts, err := NotifyFacts(a.Store(), m)
	if err != nil {
		t.Fatalf("NotifyFacts: %v", err)
	}
	if facts.Findings != nil {
		t.Errorf("Findings = %+v", facts.Findings)
	}
	if facts.Artifact != "" {
		t.Errorf("Artifact = %q", facts.Artifact)
	}
}

func TestNotifyFacts_SurvivesACorruptFactCheckReport(t *testing.T) {
	a, m := notifyFixture(t, run.RunStatusSucceeded)
	writeNotifyArtifact(t, a, m.ID, run.ArtifactPathFactCheck, `{"findings": `)

	facts, err := NotifyFacts(a.Store(), m)
	if err != nil {
		t.Fatalf("a corrupt report must not fail the message: %v", err)
	}
	if facts.Findings != nil {
		t.Errorf("Findings = %+v", facts.Findings)
	}
}

func TestNotifyFacts_RefusesToInventARun(t *testing.T) {
	if _, err := NotifyFacts(nil, nil); err == nil {
		t.Error("a message about no run must be refused")
	}
	_, m := notifyFixture(t, run.RunStatusSucceeded)
	if _, err := NotifyFacts(nil, m); err == nil {
		t.Error("a run with no workspace to read must be refused")
	}
}

func TestNotifyFacts_NamesTheRecipeWhenThereIsOne(t *testing.T) {
	a, m := notifyFixture(t, run.RunStatusSucceeded)
	if facts, _ := NotifyFacts(a.Store(), m); facts.Recipe != "" {
		t.Errorf("a non-recipe run claimed recipe %q", facts.Recipe)
	}

	m.Recipe = &run.Recipe{ID: "daily-dolphins"}
	facts, err := NotifyFacts(a.Store(), m)
	if err != nil {
		t.Fatalf("NotifyFacts: %v", err)
	}
	if facts.Recipe != "daily-dolphins" {
		t.Errorf("Recipe = %q", facts.Recipe)
	}
}

// ---------------------------------------------------------------------------
// Reporting
// ---------------------------------------------------------------------------

func TestReportFinishedRun_SendsOneMessageForATerminalRun(t *testing.T) {
	for _, status := range []run.RunStatus{run.RunStatusSucceeded, run.RunStatusFailed, run.RunStatusCancelled} {
		t.Run(string(status), func(t *testing.T) {
			a, m := notifyFixture(t, status)
			surface := &fakeSurface{}
			var logged []string
			logf := func(format string, args ...any) {
				logged = append(logged, format)
			}
			if err := ReportFinishedRun(context.Background(), a.Store(), surface, m, logf); err != nil {
				t.Fatalf("ReportFinishedRun: %v", err)
			}
			if len(surface.sent) != 1 {
				t.Fatalf("sent %d messages", len(surface.sent))
			}
			if surface.sent[0].Status != string(status) {
				t.Errorf("status = %q", surface.sent[0].Status)
			}
			if len(logged) != 1 {
				t.Errorf("the send was not logged: %v", logged)
			}
		})
	}
}

func TestReportFinishedRun_SaysNothingAboutARunStillGoing(t *testing.T) {
	a, m := notifyFixture(t, run.RunStatusRunning)
	surface := &fakeSurface{}
	if err := ReportFinishedRun(context.Background(), a.Store(), surface, m, nil); err != nil {
		t.Fatalf("ReportFinishedRun: %v", err)
	}
	if len(surface.sent) != 0 {
		t.Error("a run in flight must not be reported")
	}
}

func TestReportFinishedRun_IsANoOpWithoutASurface(t *testing.T) {
	a, m := notifyFixture(t, run.RunStatusSucceeded)
	if err := ReportFinishedRun(context.Background(), a.Store(), nil, m, nil); err != nil {
		t.Fatalf("no surface must not be an error: %v", err)
	}
	if err := ReportFinishedRun(context.Background(), nil, &fakeSurface{}, m, nil); err != nil {
		t.Fatalf("no workspace must not be an error: %v", err)
	}
	if err := ReportFinishedRun(context.Background(), a.Store(), &fakeSurface{}, nil, nil); err != nil {
		t.Fatalf("no run must not be an error: %v", err)
	}
}

func TestReportFinishedRun_LeavesTheRunRecordAloneWhenTheSurfaceFails(t *testing.T) {
	// A newsroom whose Telegram is unreachable still finished its run. The
	// error is for the log; the workspace is untouched.
	a, m := notifyFixture(t, run.RunStatusSucceeded)
	surface := &fakeSurface{err: errors.New("telegram is down")}

	err := ReportFinishedRun(context.Background(), a.Store(), surface, m, nil)
	if err == nil {
		t.Fatal("a failed send must be reported to the caller")
	}
	if !strings.Contains(err.Error(), "telegram is down") {
		t.Errorf("err = %v", err)
	}
	if !strings.Contains(err.Error(), string(m.ID)) {
		t.Errorf("the run is not named in the error: %v", err)
	}
	got, _, err := a.Store().LoadManifest(m.ID)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if got.Status != run.RunStatusPending {
		t.Errorf("the run's status changed to %q", got.Status)
	}
}

func TestReportFinishedRun_ToleratesANilLogger(t *testing.T) {
	a, m := notifyFixture(t, run.RunStatusSucceeded)
	if err := ReportFinishedRun(context.Background(), a.Store(), &fakeSurface{}, m, nil); err != nil {
		t.Fatalf("ReportFinishedRun: %v", err)
	}
}

// ---------------------------------------------------------------------------
// The credential must not reach a record
// ---------------------------------------------------------------------------

func TestNotifierIsNotWrittenIntoTheRunRecord(t *testing.T) {
	// A run record is copied around, shown on the web page and kept forever.
	// Nothing about the review surface may appear in it.
	_, m := notifyFixture(t, run.RunStatusSucceeded)
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, needle := range []string{"notify", "telegram", "bot_token", "chat_id"} {
		if strings.Contains(strings.ToLower(string(data)), needle) {
			t.Errorf("the run record mentions %q: %s", needle, data)
		}
	}
}

func TestNotifySection_HasNoPublicationCredential(t *testing.T) {
	// The newsroom does not publish. A field that could hold a publication
	// credential would be a credential the newsroom does not need, so it must
	// not exist.
	body := []byte("notify:\n  publish_token: {env: X}\n")
	if _, err := config.LoadBytes(body, "<bytes>"); err == nil {
		t.Error("notify must not accept a publication credential")
	}
}
