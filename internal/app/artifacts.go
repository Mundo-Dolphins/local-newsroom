// Artifact reading for the front ends (issue #178).
//
// A run's outputs live in the run directory as documents with stable,
// well-known paths (internal/run/stage_paths.go documents the layout). This
// file is the read-only view of them that a UI needs: which artifacts a run
// has, and the content of one — strictly confined to that run's own directory.
//
// The confinement is the point. A viewer is reachable over HTTP, so the kind
// is an allowlist name and never a path: the caller cannot ask for a file, it
// asks for a *kind* of artifact, and this package decides where that lives.
// On top of that, the resolved target must stay inside the run directory
// after symlink resolution, so a symlink planted inside a run cannot serve
// another run's files (or anything else on the machine).
package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
)

// ErrArtifactNotFound reports that a run has no such artifact, or that the
// artifact it would resolve to does not belong to this run.
//
// Both cases are the same error on purpose: a viewer that learns "not here"
// must never learn "it exists somewhere else".
var ErrArtifactNotFound = errors.New("artifact not found")

// ViewableArtifact is one run-directory file a front end can open.
type ViewableArtifact struct {
	// Kind is the stable name a client routes on ("article", "thread", …).
	Kind string
	// Name is the display name of the viewer.
	Name string
	// Path is the run-relative location the pipeline writes it to.
	Path string
}

// viewableArtifacts is the allowlist: the run-directory documents a viewer
// may open, in the order a reader meets them. Kinds are stable identifiers;
// the paths come from the run package's own constants so a layout change is
// made once, where the pipeline makes it.
// ReviewArtifactKind is the kind that serves review.md. It is a constant
// because two front ends route on it (the reviewer's page and the artifact
// viewer), and a rename must not silently break either.
const ReviewArtifactKind = "review"

var viewableArtifacts = []ViewableArtifact{
	{Kind: "article", Name: "Article", Path: run.ArtifactPathArticle},
	{Kind: "thread", Name: "Thread", Path: run.ArtifactPathThread},
	{Kind: ReviewArtifactKind, Name: "Review bundle", Path: run.ReviewFileName},
	{Kind: "sources", Name: "Source selection", Path: run.ArtifactPathSourcesIndex},
	{Kind: "fetch", Name: "Fetch index", Path: run.ArtifactPathFetchIndex},
	{Kind: "documents", Name: "Documents", Path: run.ArtifactPathDocumentsIndex},
	{Kind: "research", Name: "Research index", Path: run.ArtifactPathResearchIndex},
	{Kind: "dossier", Name: "Dossier", Path: run.ArtifactPathDossier},
	{Kind: "verification", Name: "Verification", Path: run.ArtifactPathVerification},
	{Kind: "editorial", Name: "Editorial artifact", Path: run.ArtifactPathArtifact},
	{Kind: "content_plan", Name: "Content plan", Path: run.ArtifactPathContentPlan},
	{Kind: "final_check", Name: "Final check", Path: run.ArtifactPathFinalCheck},
}

// ViewableArtifacts returns the artifact kinds a front end can open.
func ViewableArtifacts() []ViewableArtifact {
	out := make([]ViewableArtifact, len(viewableArtifacts))
	copy(out, viewableArtifacts)
	return out
}

// RunArtifactInfo is the presence and size of one viewable artifact of a run.
type RunArtifactInfo struct {
	// Kind is the artifact kind (see ViewableArtifacts).
	Kind string
	// Name is the display name of the viewer.
	Name string
	// Path is the run-relative path of the artifact.
	Path string
	// Size is the size in bytes; -1 when the file could not be read.
	Size int64
	// Present reports whether the run actually produced this artifact.
	Present bool
}

// RunArtifact is the content of one run artifact.
type RunArtifact struct {
	// Kind is the artifact kind.
	Kind string
	// Path is the run-relative path of the artifact.
	Path string
	// Size is the size in bytes.
	Size int64
	// Data is the artifact's content.
	Data []byte
}

// RunArtifacts reports every viewable artifact of a run and whether the run
// produced it, so a viewer can offer the kinds and grey out the empty ones
// without reading a single byte.
func (a *App) RunArtifacts(id string) ([]RunArtifactInfo, error) {
	m, err := a.loadRun(id)
	if err != nil {
		return nil, err
	}
	a.ensureReviewBundle(m)
	dir, err := a.store.RunDir(m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]RunArtifactInfo, 0, len(viewableArtifacts))
	for _, view := range viewableArtifacts {
		info := RunArtifactInfo{Kind: view.Kind, Name: view.Name, Path: view.Path, Size: -1}
		if full, err := a.runFilePath(dir, view.Path); err == nil {
			if st, err := os.Stat(full); err == nil && st.Mode().IsRegular() {
				info.Present = true
				info.Size = st.Size()
			}
		}
		out = append(out, info)
	}
	return out, nil
}

// RunArtifact reads one artifact of a run by kind.
//
// The kind is resolved through the allowlist and the resolved file must stay
// inside the run's own directory, so nothing outside the run — another run,
// the workspace root, the machine — can be read through a viewer.
func (a *App) RunArtifact(id, kind string) (RunArtifact, error) {
	view, ok := viewableArtifact(kind)
	if !ok {
		return RunArtifact{}, fmt.Errorf("%w: unknown artifact kind %q", ErrArtifactNotFound, kind)
	}
	m, err := a.loadRun(id)
	if err != nil {
		return RunArtifact{}, err
	}
	a.ensureReviewBundle(m)
	dir, err := a.store.RunDir(m.ID)
	if err != nil {
		return RunArtifact{}, err
	}
	// Resolve the target first: an artifact that points outside the run is
	// refused before a single byte of it is read.
	if _, err := a.runFilePath(dir, view.Path); err != nil {
		return RunArtifact{}, err
	}
	data, err := a.store.LoadArtifact(m.ID, view.Path)
	if err != nil {
		return RunArtifact{}, err
	}
	return RunArtifact{Kind: view.Kind, Path: view.Path, Size: int64(len(data)), Data: data}, nil
}

// viewableArtifact resolves a kind through the allowlist.
func viewableArtifact(kind string) (ViewableArtifact, bool) {
	for _, view := range viewableArtifacts {
		if view.Kind == strings.TrimSpace(kind) {
			return view, true
		}
	}
	return ViewableArtifact{}, false
}

// ensureReviewBundle attaches the review bundle of a finished run whose
// review.md is not on disk yet.
//
// The pipeline persists a run's terminal status inside its work, while the
// session attaches the bundle afterwards (App.attachReviewBundle runs once the
// work returns). A client that observes "succeeded" can therefore arrive
// before the file exists — the same window App.Review already heals by
// building and saving the bundle on demand. The artifact view must agree with
// it: a run the reviewer can read must never show an empty review kind.
//
// An existing review.md is never touched here — not even a symlink planted
// where one should be: the confinement checks in runFilePath stay the only
// gate on what a kind resolves to.
func (a *App) ensureReviewBundle(m *run.Manifest) {
	if !m.Status.Terminal() {
		return
	}
	dir, err := a.store.RunDir(m.ID)
	if err != nil {
		return
	}
	if _, err := os.Stat(filepath.Join(dir, run.ReviewFileName)); err == nil {
		return
	}
	a.attachReviewBundle(m.ID)
}

// loadRun loads a manifest by ID, translating the workspace's own error.
func (a *App) loadRun(id string) (*run.Manifest, error) {
	m, _, err := a.store.LoadManifest(run.RunID(id))
	if err != nil {
		return nil, err
	}
	return m, nil
}

// runFilePath returns the run-relative path resolved against the run
// directory, after checking that the result stays inside that directory once
// symlinks are resolved.
//
// A missing file resolves to ErrArtifactNotFound: from a viewer's point of
// view an artifact the run never wrote and an artifact that points somewhere
// else are the same thing. So is a directory in its place.
func (a *App) runFilePath(dir, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) || strings.ContainsRune(rel, 0) {
		return "", fmt.Errorf("%w: %q is not a run-relative path", ErrArtifactNotFound, rel)
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("%w: %q leaves the run directory", ErrArtifactNotFound, rel)
	}
	full := filepath.Join(dir, clean)

	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrArtifactNotFound, rel)
	}
	realFile, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrArtifactNotFound, rel)
	}
	if !insideDir(realDir, realFile) {
		return "", fmt.Errorf("%w: %s does not belong to this run", ErrArtifactNotFound, rel)
	}
	// An artifact is a file. A directory planted where one should be is not an
	// artifact, and reading it would be an error the caller cannot act on.
	st, err := os.Stat(realFile)
	if err != nil || !st.Mode().IsRegular() {
		return "", fmt.Errorf("%w: %s is not a file", ErrArtifactNotFound, rel)
	}
	return full, nil
}

// insideDir reports whether target is root or lives inside it.
func insideDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
