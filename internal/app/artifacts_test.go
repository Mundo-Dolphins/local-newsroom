package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
)

// ---------------------------------------------------------------------------
// Issue #178: reading a run's artifacts, confined to the run's own directory.
// ---------------------------------------------------------------------------

// artifactFixture creates an app over a temporary workspace and one run whose
// directory holds a couple of the pipeline's documents, and returns both.
func artifactFixture(t *testing.T) (*App, run.RunID) {
	t.Helper()
	a, err := New(Options{Config: config.New(nil, ""), WorkspaceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	store := a.Store()
	ws := run.Workspace{Name: "artifact-runs", Path: a.workspaceRoot}

	m, err := run.NewManifest(run.NewManifestParams{
		Workspace:  ws,
		Topic:      "Rookie wide receiver signing",
		SourceMode: run.SourceModeExplicit,
		Model:      run.NewModelMetadata("fake", "test-model", "http://127.0.0.1:1/v1"),
		StartedAt:  time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("NewManifest: %v", err)
	}
	if _, err := store.CreateRun(m); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	dir, err := store.RunDir(m.ID)
	if err != nil {
		t.Fatalf("RunDir: %v", err)
	}
	writeAppFile(t, filepath.Join(dir, run.ArtifactPathArticle), "# Signing\n\nThe team signed a rookie.\n")
	writeAppFile(t, filepath.Join(dir, run.ReviewFileName), "# Review\n")
	writeAppFile(t, filepath.Join(dir, run.ArtifactPathDossier), `{"claims":[]}`)
	return a, m.ID
}

func artifactInfo(in []RunArtifactInfo, kind string) (RunArtifactInfo, bool) {
	for _, info := range in {
		if info.Kind == kind {
			return info, true
		}
	}
	return RunArtifactInfo{}, false
}

// all lists a run's artifacts, failing the test if it cannot be read.
func all(t *testing.T, a *App, id run.RunID) []RunArtifactInfo {
	t.Helper()
	infos, err := a.RunArtifacts(string(id))
	if err != nil {
		t.Fatalf("RunArtifacts: %v", err)
	}
	return infos
}

// TestRunArtifactsReportsPresence tests the viewer's map of a run: the
// artifacts the run wrote are present with their size, the ones it never wrote
// are offered but empty — a viewer greys them out instead of failing.
func TestRunArtifactsReportsPresence(t *testing.T) {
	a, id := artifactFixture(t)

	got, err := a.RunArtifacts(string(id))
	if err != nil {
		t.Fatalf("RunArtifacts: %v", err)
	}
	// Every viewable kind is listed, in the allowlist's order.
	want := make([]string, 0, len(ViewableArtifacts()))
	for _, view := range ViewableArtifacts() {
		want = append(want, view.Kind)
	}
	gotKinds := make([]string, 0, len(got))
	for _, info := range got {
		gotKinds = append(gotKinds, info.Kind)
	}
	if strings.Join(gotKinds, ",") != strings.Join(want, ",") {
		t.Errorf("RunArtifacts kinds = %v, want %v", gotKinds, want)
	}

	article, ok := artifactInfo(got, "article")
	if !ok || !article.Present {
		t.Fatalf("article = %+v, want present", article)
	}
	if article.Size <= 0 {
		t.Errorf("article size = %d, want the file's size", article.Size)
	}
	// The path a client sees is run-relative: a browser must never learn where
	// on the server the workspace lives.
	if article.Path != run.ArtifactPathArticle {
		t.Errorf("article path = %q, want %q", article.Path, run.ArtifactPathArticle)
	}
	if review, _ := artifactInfo(got, "review"); !review.Present {
		t.Errorf("review = %+v, want present", review)
	}
	thread, _ := artifactInfo(got, "thread")
	if thread.Present || thread.Size != -1 {
		t.Errorf("thread = %+v, want absent with size -1", thread)
	}
}

// TestRunArtifactReadsByKind is the happy path: a kind resolves to the
// run-directory file and its content comes back.
func TestRunArtifactReadsByKind(t *testing.T) {
	a, id := artifactFixture(t)

	got, err := a.RunArtifact(string(id), "article")
	if err != nil {
		t.Fatalf("RunArtifact: %v", err)
	}
	if got.Path != run.ArtifactPathArticle {
		t.Errorf("path = %q, want %q", got.Path, run.ArtifactPathArticle)
	}
	if !strings.Contains(string(got.Data), "signed a rookie") {
		t.Errorf("data = %q, want the article's text", got.Data)
	}
	if got.Size != int64(len(got.Data)) {
		t.Errorf("size = %d, want %d", got.Size, len(got.Data))
	}
}

// TestRunArtifactRefusesForeignKinds keeps the endpoint's vocabulary closed:
// an unknown kind, an empty one, or anything shaped like a path is a
// not-found, never a lookup.
func TestRunArtifactRefusesForeignKinds(t *testing.T) {
	a, id := artifactFixture(t)

	for _, kind := range []string{"", "manifest", "../manifest.json", "output/../manifest.json", "/etc/passwd", "ARTICLE"} {
		if _, err := a.RunArtifact(string(id), kind); !errors.Is(err, ErrArtifactNotFound) {
			t.Errorf("RunArtifact(%q) = %v, want ErrArtifactNotFound", kind, err)
		}
	}
}

// TestRunArtifactRefusesSymlinkOutsideTheRun is the confinement test: an
// artifact that is a symlink out of the run directory is refused, even though
// the target exists and is readable.
func TestRunArtifactRefusesSymlinkOutsideTheRun(t *testing.T) {
	a, id := artifactFixture(t)
	dir, err := a.Store().RunDir(id)
	if err != nil {
		t.Fatalf("RunDir: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "secret.md")
	writeAppFile(t, outside, "not this run's business")

	if err := os.Remove(filepath.Join(dir, run.ArtifactPathArticle)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, run.ArtifactPathArticle)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if _, err := a.RunArtifact(string(id), "article"); !errors.Is(err, ErrArtifactNotFound) {
		t.Errorf("RunArtifact through a symlink = %v, want ErrArtifactNotFound", err)
	}
	if infos, err := a.RunArtifacts(string(id)); err == nil {
		if article, _ := artifactInfo(infos, "article"); article.Present {
			t.Errorf("RunArtifacts reports the symlinked artifact present: %+v", article)
		}
	}
}

// TestRunArtifactRefusesSymlinkIntoAnotherRun closes the escape that stays
// inside the workspace: a symlink to a *neighbouring* run's file is still not
// this run's artifact.
func TestRunArtifactRefusesSymlinkIntoAnotherRun(t *testing.T) {
	a, id := artifactFixture(t)
	store := a.Store()

	// A second run, with a manifest of its own to point at.
	ws := run.Workspace{Name: "artifact-runs", Path: a.workspaceRoot}
	other, err := run.NewManifest(run.NewManifestParams{
		Workspace:  ws,
		Topic:      "Neighbouring run",
		SourceMode: run.SourceModeExplicit,
		Model:      run.NewModelMetadata("fake", "test-model", "http://127.0.0.1:1/v1"),
		StartedAt:  time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("NewManifest: %v", err)
	}
	if _, err := store.CreateRun(other); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	otherDir, err := store.RunDir(other.ID)
	if err != nil {
		t.Fatalf("RunDir: %v", err)
	}
	target := filepath.Join(otherDir, "manifest.json")
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("the neighbouring manifest is missing: %v", err)
	}

	dir, err := store.RunDir(id)
	if err != nil {
		t.Fatalf("RunDir: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, run.ArtifactPathArticle)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, run.ArtifactPathArticle)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if _, err := a.RunArtifact(string(id), "article"); !errors.Is(err, ErrArtifactNotFound) {
		t.Errorf("RunArtifact into another run = %v, want ErrArtifactNotFound", err)
	}
}

// TestRunArtifactRefusesADirectoryInPlaceOfAnArtifact keeps a planted directory
// where an artifact should be a "not found" rather than a read error the
// caller cannot act on.
func TestRunArtifactRefusesADirectoryInPlaceOfAnArtifact(t *testing.T) {
	a, id := artifactFixture(t)
	store := a.Store()
	dir, err := store.RunDir(id)
	if err != nil {
		t.Fatalf("RunDir: %v", err)
	}
	target := filepath.Join(dir, run.ArtifactPathArticle)
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(target, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := a.RunArtifact(string(id), "article"); !errors.Is(err, ErrArtifactNotFound) {
		t.Errorf("RunArtifact over a directory = %v, want ErrArtifactNotFound", err)
	}
	info, ok := artifactInfo(all(t, a, id), "article")
	if !ok {
		t.Fatal("the article kind is not listed")
	}
	if info.Present {
		t.Error("a directory where the article should be must not count as present")
	}
}

// TestRunArtifactUnknownRunIsNotFound keeps a bogus run ID a 404 rather than
// a panic or an empty artifact.
func TestRunArtifactUnknownRunIsNotFound(t *testing.T) {
	a, _ := artifactFixture(t)

	if _, err := a.RunArtifacts("run-does-not-exist"); err == nil {
		t.Error("RunArtifacts of an unknown run: want an error")
	}
	if _, err := a.RunArtifact("run-does-not-exist", "article"); err == nil {
		t.Error("RunArtifact of an unknown run: want an error")
	}
}

// TestRunArtifactsAttachTheReviewBundleOfAFinishedRun pins the window between
// the pipeline persisting a run's terminal status and the session attaching
// review.md (App.attachReviewBundle runs after the work returns). A client
// that observes "succeeded" must never see the review kind missing from the
// artifact view — App.Review heals the same way, so the two views must agree.
func TestRunArtifactsAttachTheReviewBundleOfAFinishedRun(t *testing.T) {
	a, id := artifactFixture(t)
	dir, err := a.Store().RunDir(id)
	if err != nil {
		t.Fatalf("RunDir: %v", err)
	}
	// Recreate the window: the bundle the fixture wrote is gone, and the run
	// finishes without the session ever attaching it.
	if err := os.Remove(filepath.Join(dir, run.ReviewFileName)); err != nil {
		t.Fatal(err)
	}
	m, _, err := a.Store().LoadManifest(id)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	// Walk the planned stages with a clock after the manifest's own (the
	// fixture stamps StartedAt with time.Now, not the review fixture's fixed
	// clock): skip every stage but render, then succeed the run — the
	// bookkeeping a real pipeline performs, reduced to reaching "succeeded".
	at := time.Now().UTC()
	for _, s := range m.Stages {
		at = at.Add(time.Millisecond)
		if s.Name != run.StageRender {
			if err := m.SkipStage(s.Name, at, "not needed for this fixture"); err != nil {
				t.Fatalf("SkipStage(%s): %v", s.Name, err)
			}
			continue
		}
		if err := m.StartStage(s.Name, at); err != nil {
			t.Fatalf("StartStage(%s): %v", s.Name, err)
		}
		at = at.Add(time.Millisecond)
		if err := m.SucceedStage(s.Name, at); err != nil {
			t.Fatalf("SucceedStage(%s): %v", s.Name, err)
		}
	}
	if err := m.Succeed(at.Add(time.Millisecond)); err != nil {
		t.Fatalf("Succeed: %v", err)
	}
	if _, err := a.Store().SaveManifest(m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	review, ok := artifactInfo(all(t, a, id), "review")
	if !ok || !review.Present || review.Size <= 0 {
		t.Errorf("review = %+v, want the bundle attached and present", review)
	}
	art, err := a.RunArtifact(string(id), "review")
	if err != nil {
		t.Fatalf("RunArtifact review: %v", err)
	}
	if art.Path != run.ReviewFileName {
		t.Errorf("review path = %q, want %q", art.Path, run.ReviewFileName)
	}
}
