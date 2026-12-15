// The artifact transport of the web API (issue #178): what a run produced,
// and the content of one of its artifacts.
//
// The route takes an artifact *kind*, never a path. The allowlist that maps a
// kind to a run-relative file lives in the application service
// (app.ViewableArtifacts), which also refuses anything that resolves outside
// the run's own directory — so this layer has no path handling to get wrong,
// and an unknown or malicious kind is simply a 404.
//
// The content endpoint answers JSON with the text of the artifact, which is
// what a viewer renders; `?download=1` answers the bytes themselves as an
// attachment, which is what "raw download" means.
package webapi

import (
	"fmt"
	"net/http"
	"path"
	"sort"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
)

// MaxArtifactBytes bounds the content the viewer endpoint will inline. A run
// artifact is a document; anything larger is a download, not a screen.
const MaxArtifactBytes = 4 << 20 // 4 MiB

// codeTooLarge is the error code of an artifact the viewer refuses to inline.
const codeTooLarge = "too_large"

// codeNotAvailable is the error code of a capability this server has not got.
const codeNotAvailable = "not_available"

// ---------------------------------------------------------------------------
// Wire types
// ---------------------------------------------------------------------------

// ArtifactFileResponse is one viewable artifact of a run.
type ArtifactFileResponse struct {
	// Kind is the artifact kind the content route takes ("article", …).
	Kind string `json:"kind"`
	// Name is the display name of the viewer.
	Name string `json:"name"`
	// Path is the run-relative path of the artifact (never a server path).
	Path string `json:"path"`
	// MediaType is the content type a viewer should treat it as.
	MediaType string `json:"media_type"`
	// Size is the size in bytes, or -1 when the artifact is not present.
	Size int64 `json:"size"`
	// Present reports whether the run produced this artifact.
	Present bool `json:"present"`
}

// ArtifactListResponse is GET /api/v1/runs/{id}/artifacts.
type ArtifactListResponse struct {
	// ID is the run the artifacts belong to.
	ID string `json:"id"`
	// Files is every viewable artifact, present ones first.
	Files []ArtifactFileResponse `json:"files"`
}

// ArtifactContentResponse is GET /api/v1/runs/{id}/artifacts/{kind}.
type ArtifactContentResponse struct {
	// Kind is the artifact kind that was served.
	Kind string `json:"kind"`
	// Path is the run-relative path it was read from.
	Path string `json:"path"`
	// MediaType is the content type of the artifact.
	MediaType string `json:"media_type"`
	// Size is the size of the content in bytes.
	Size int64 `json:"size"`
	// Content is the artifact's text.
	Content string `json:"content"`
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

// handleRunArtifacts serves GET /api/v1/runs/{id}/artifacts.
func (s *server) handleRunArtifacts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, APIVersion+"/runs/{id}/artifacts")
		return
	}
	id, err := runIDParam(r)
	if err != nil {
		writeError(w, err)
		return
	}
	files, err := s.svc.RunArtifacts(id)
	if err != nil {
		writeError(w, err)
		return
	}
	out := make([]ArtifactFileResponse, 0, len(files))
	for _, file := range files {
		out = append(out, ArtifactFileResponse{
			Kind:      file.Kind,
			Name:      file.Name,
			Path:      file.Path,
			MediaType: mediaTypeFor(file.Path),
			Size:      file.Size,
			Present:   file.Present,
		})
	}
	// Present artifacts first: the viewer leads with what the run produced.
	sortArtifactFiles(out)
	writeJSON(w, http.StatusOK, ArtifactListResponse{ID: id, Files: out})
}

// handleRunArtifact serves GET /api/v1/runs/{id}/artifacts/{kind}.
//
// With ?download=1 the bytes are served as an attachment instead of JSON, so
// the browser saves the file exactly as the run wrote it.
func (s *server) handleRunArtifact(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, APIVersion+"/runs/{id}/artifacts/{kind}")
		return
	}
	id, err := runIDParam(r)
	if err != nil {
		writeError(w, err)
		return
	}
	kind := strings.TrimSpace(r.PathValue("kind"))
	artifact, err := s.svc.RunArtifact(id, kind)
	if err != nil {
		writeError(w, err)
		return
	}
	if len(artifact.Data) > MaxArtifactBytes {
		writeError(w, &apiError{
			status: http.StatusRequestEntityTooLarge,
			code:   codeTooLarge,
			err: fmt.Errorf("%s is %d bytes; the viewer inlines at most %d",
				artifact.Path, len(artifact.Data), MaxArtifactBytes),
		})
		return
	}
	if wantDownload(r) {
		writeAttachment(w, artifact)
		return
	}
	writeJSON(w, http.StatusOK, ArtifactContentResponse{
		Kind:      artifact.Kind,
		Path:      artifact.Path,
		MediaType: mediaTypeFor(artifact.Path),
		Size:      artifact.Size,
		Content:   string(artifact.Data),
	})
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// wantDownload reports whether the client asked for the raw bytes.
func wantDownload(r *http.Request) bool {
	switch strings.ToLower(r.URL.Query().Get("download")) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// writeAttachment serves an artifact as a download. The file name is the
// artifact's own base name: it is a run-directory document name, never a
// client-supplied string.
func writeAttachment(w http.ResponseWriter, artifact app.RunArtifact) {
	name := path.Base(artifact.Path)
	media := mediaTypeFor(artifact.Path)
	w.Header().Set("Content-Type", media+"; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(artifact.Data)
}

// mediaTypeFor maps a run-relative artifact path to the content type a viewer
// should treat it as. Only the extensions the run directory can hold appear
// here; anything else is served as plain text, because every artifact is a
// document the pipeline wrote.
func mediaTypeFor(relPath string) string {
	switch strings.ToLower(path.Ext(relPath)) {
	case ".md":
		return "text/markdown"
	case ".json":
		return "application/json"
	case ".txt":
		return "text/plain"
	case ".html", ".htm":
		return "text/html"
	case ".csv":
		return "text/csv"
	default:
		return "text/plain"
	}
}

// sortArtifactFiles puts the artifacts the run produced ahead of the ones it
// did not, keeping the allowlist's order inside each group.
func sortArtifactFiles(files []ArtifactFileResponse) {
	sort.SliceStable(files, func(i, j int) bool {
		if files[i].Present != files[j].Present {
			return files[i].Present
		}
		return false
	})
}
