package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
)

// ---------------------------------------------------------------------------
// Issue #179: the review verdict a review page shows.
// ---------------------------------------------------------------------------

// reviewTime is the timestamp the fixture's stage clock starts from; the
// manifest refuses a timestamp that goes backwards, so every helper steps it
// forward.
var reviewTime = time.Date(2026, 7, 11, 10, 0, 0, 0, time.UTC)

// reviewFixture creates an app over a temporary workspace, one started run,
// and a writer that persists a stage document through the store — the same
// path a real pipeline run takes — returning the app, the manifest and the
// writer.
func reviewFixture(t *testing.T, topic string) (*App, *run.Manifest, func(rel string, v any)) {
	t.Helper()
	a, err := New(Options{Config: config.New(nil, ""), WorkspaceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	store := a.Store()
	m, err := run.NewManifest(run.NewManifestParams{
		Workspace:  run.Workspace{Name: "review-runs", Path: a.workspaceRoot},
		Topic:      topic,
		SourceMode: run.SourceModeExplicit,
		Model:      run.NewModelMetadata("fake", "test-model", "http://127.0.0.1:1/v1"),
		StartedAt:  reviewTime,
	})
	if err != nil {
		t.Fatalf("NewManifest: %v", err)
	}
	if _, err := store.CreateRun(m); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if err := m.Start(reviewTime); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := store.SaveManifest(m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}
	write := func(rel string, v any) {
		t.Helper()
		buf, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal %s: %v", rel, err)
		}
		dir, err := store.RunDir(m.ID)
		if err != nil {
			t.Fatalf("RunDir: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		writeAppFile(t, filepath.Join(dir, rel), string(buf))
	}
	return a, m, write
}

// driveStages walks the run's planned stages in order, skipping every one
// except `succeed` — the bookkeeping a real pipeline performs, reduced to the
// parts a review verdict depends on. It returns the clock after the walk.
func driveStages(t *testing.T, m *run.Manifest, succeed run.StageName) time.Time {
	t.Helper()
	now := reviewTime
	for _, s := range m.Stages {
		now = now.Add(time.Second)
		if s.Name != succeed {
			// A pending stage may be skipped; a started one may not.
			if err := m.SkipStage(s.Name, now, "not needed for this fixture"); err != nil {
				t.Fatalf("SkipStage(%s): %v", s.Name, err)
			}
			continue
		}
		if err := m.StartStage(s.Name, now); err != nil {
			t.Fatalf("StartStage(%s): %v", s.Name, err)
		}
		now = now.Add(time.Millisecond)
		if err := m.SucceedStage(s.Name, now); err != nil {
			t.Fatalf("SucceedStage(%s): %v", s.Name, err)
		}
	}
	return now
}

// addRendered records the run's rendered output and writes its file, which is
// what the render stage does; `at` must be at or after the manifest's clock.
func addRendered(t *testing.T, a *App, m *run.Manifest, rel string, at time.Time) {
	t.Helper()
	dir, err := a.Store().RunDir(m.ID)
	if err != nil {
		t.Fatalf("RunDir: %v", err)
	}
	ref := run.ArtifactRef{
		Kind:       run.ArtifactKindRendered,
		ID:         "rendered-article",
		Stage:      run.StageRender,
		Path:       rel,
		ProducedAt: run.NewTimestamp(at),
	}
	if err := m.AddArtifact(ref); err != nil {
		t.Fatalf("AddArtifact: %v", err)
	}
	writeAppFile(t, filepath.Join(dir, rel), "# Signing\n")
}

// finalCheck is a minimal final factual-check result.
func finalCheck(t *testing.T, status contracts.FactualCheckStatus, findings ...contracts.FactualFinding) contracts.FactualCheckResult {
	t.Helper()
	return contracts.FactualCheckResult{
		StableID:        "check-1",
		InputArtifactID: "artifact-1",
		CheckedAt:       reviewTime,
		OverallStatus:   status,
		ConfidenceLevel: contracts.ConfidenceHigh,
		Summary:         "checked every statement against the dossier",
		FactualFindings: findings,
	}
}

// TestReviewVerdictReadyRun covers the verdict of a run whose final check
// passed and whose rendered output is on disk: ready, with the quality score
// and the bundle route the page follows.
func TestReviewVerdictReadyRun(t *testing.T) {
	a, m, write := reviewFixture(t, "Rookie signing")
	write(run.ArtifactPathVerification, contracts.VerificationResult{
		StableID:     "verify-1",
		VerifiedAt:   reviewTime,
		QualityScore: 92,
	})
	write(run.ArtifactPathFinalCheck, finalCheck(t, contracts.FactualCheckStatusPass))

	at := driveStages(t, m, run.StageRender)
	addRendered(t, a, m, run.ArtifactPathArticle, at.Add(time.Millisecond))
	if err := m.Succeed(at.Add(2 * time.Millisecond)); err != nil {
		t.Fatalf("Succeed: %v", err)
	}
	if _, err := a.Store().SaveManifest(m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	v, err := a.Review(string(m.ID))
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if !v.Ready {
		t.Errorf("a run with a passing final check must be ready (reason %q)", v.Reason)
	}
	if v.Reason == "" {
		t.Error("the verdict must always explain itself")
	}
	if v.Status != string(run.RunStatusSucceeded) {
		t.Errorf("status = %q, want succeeded", v.Status)
	}
	if v.FinalCheck != string(contracts.FactualCheckStatusPass) {
		t.Errorf("final check = %q, want pass", v.FinalCheck)
	}
	if v.Quality == nil || *v.Quality != 92 {
		t.Errorf("quality = %v, want 92", v.Quality)
	}
	if v.RunID != string(m.ID) || v.Topic != "Rookie signing" {
		t.Errorf("identity = %q/%q", v.RunID, v.Topic)
	}
	if v.BundleKind != ReviewArtifactKind {
		t.Errorf("bundle kind = %q, want %q", v.BundleKind, ReviewArtifactKind)
	}
	if len(v.OutputMissing) != 0 {
		t.Errorf("missing outputs = %v, want none", v.OutputMissing)
	}
}

// TestReviewVerdictFailedRunNotReady covers the case a reviewer needs most:
// a failed run is not ready, and its status says so.
func TestReviewVerdictFailedRunNotReady(t *testing.T) {
	a, m, _ := reviewFixture(t, "Broken run")
	if err := m.StartStage(run.StageDiscovery, reviewTime.Add(time.Second)); err != nil {
		t.Fatalf("StartStage: %v", err)
	}
	if err := m.FailStage(run.StageDiscovery, reviewTime.Add(2*time.Second), "search.error", "search exploded"); err != nil {
		t.Fatalf("FailStage: %v", err)
	}
	if err := m.Fail(reviewTime.Add(3*time.Second), "search.error", "search exploded"); err != nil {
		t.Fatalf("Fail: %v", err)
	}
	if _, err := a.Store().SaveManifest(m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	v, err := a.Review(string(m.ID))
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if v.Ready {
		t.Error("a failed run must never be ready")
	}
	if v.Status != string(run.RunStatusFailed) {
		t.Errorf("status = %q, want failed", v.Status)
	}
	if v.Quality != nil {
		t.Errorf("quality = %v, want unset", *v.Quality)
	}
	if v.Reason == "" {
		t.Error("a refusal must explain itself")
	}
}

// TestReviewVerdictPendingRunIsNotReady covers a run still in flight: the
// review page works for it too, and says plainly that nothing is ready yet.
func TestReviewVerdictPendingRunIsNotReady(t *testing.T) {
	a, m, _ := reviewFixture(t, "Still running")
	v, err := a.Review(string(m.ID))
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if v.Ready {
		t.Error("an unfinished run must not be ready")
	}
	if v.Reason == "" {
		t.Error("the verdict must explain why it is not ready")
	}
}

// TestReviewVerdictMissingOutputIsNotReady covers the trap the verdict exists
// to catch: the final check passed, but the rendered file is gone.
func TestReviewVerdictMissingOutputIsNotReady(t *testing.T) {
	a, m, write := reviewFixture(t, "Vanishing output")
	write(run.ArtifactPathFinalCheck, finalCheck(t, contracts.FactualCheckStatusPass))

	at := driveStages(t, m, run.StageRender)
	// The manifest records an output that is not on disk: the file was never
	// written, or it was deleted after the run finished.
	ref := run.ArtifactRef{
		Kind:       run.ArtifactKindRendered,
		ID:         "rendered-article",
		Stage:      run.StageRender,
		Path:       run.ArtifactPathArticle,
		ProducedAt: run.NewTimestamp(at.Add(time.Millisecond)),
	}
	if err := m.AddArtifact(ref); err != nil {
		t.Fatalf("AddArtifact: %v", err)
	}
	if err := m.Succeed(at.Add(2 * time.Millisecond)); err != nil {
		t.Fatalf("Succeed: %v", err)
	}
	if _, err := a.Store().SaveManifest(m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	v, err := a.Review(string(m.ID))
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if v.Ready {
		t.Error("a run whose output is missing must not be ready")
	}
	if len(v.OutputMissing) == 0 {
		t.Error("the verdict must name the missing output")
	}
}

// TestReviewVerdictFinalCheckFindings covers a run the checker failed: the
// verdict is not ready and reports the finding count the reviewer reads.
func TestReviewVerdictFinalCheckFindings(t *testing.T) {
	a, m, write := reviewFixture(t, "Contradicted story")
	write(run.ArtifactPathFinalCheck, finalCheck(t, contracts.FactualCheckStatusFail,
		contracts.FactualFinding{
			FindingID:   "finding-1",
			FindingType: contracts.FindingTypeError,
			Category:    contracts.FindingCategoryAccuracy,
			Statement:   "the score was 30-20",
			Evidence:    "no source records that score",
			Severity:    contracts.WarningSeverityHigh,
		}))
	at := driveStages(t, m, "")
	if err := m.Succeed(at.Add(time.Millisecond)); err != nil {
		t.Fatalf("Succeed: %v", err)
	}
	if _, err := a.Store().SaveManifest(m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	v, err := a.Review(string(m.ID))
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if v.Ready {
		t.Error("a failed final check must not be ready")
	}
	if v.Findings != 1 {
		t.Errorf("findings = %d, want 1", v.Findings)
	}
	if v.FinalCheck != string(contracts.FactualCheckStatusFail) {
		t.Errorf("final check = %q", v.FinalCheck)
	}
}

// TestReviewVerdictUnknownRun covers an ID the workspace does not know.
func TestReviewVerdictUnknownRun(t *testing.T) {
	a, err := New(Options{Config: config.New(nil, ""), WorkspaceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := a.Review("run-20260711T100000Z-00000000"); err == nil {
		t.Fatal("an unknown run must be an error")
	}
}
