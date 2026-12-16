// The run lifecycle transport of the web API (issue #175): starting, listing,
// inspecting, resuming, retrying and cancelling runs, plus the Server-Sent
// Events progress stream.
//
// Like the read API this is a thin projection of app.Service: it adds no
// pipeline logic, keeps no run state of its own, and never cancels a run
// because a client went away. The event stream is a *diff of RunDetail
// snapshots* — the application service deliberately exposes no event channel,
// and adding one would leak a front-end concern into the shared service.
package webapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/discovery"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// Lifecycle action names reported by RunAccepted.
const (
	actionStart  = "start"
	actionResume = "resume"
	actionRetry  = "retry"
	actionCancel = "cancel"
)

// ---------------------------------------------------------------------------
// Wire types
// ---------------------------------------------------------------------------

// RunCreateRequest is the body of POST /api/v1/runs. It mirrors the
// `newsroom run` flags; empty values mean "use the configured default".
type RunCreateRequest struct {
	// Topic is the editorial topic (required unless a recipe derives it).
	Topic string `json:"topic"`
	// Profile is the editorial profile spec ("" = profiles.name).
	Profile string `json:"profile,omitempty"`
	// Format is "article", "thread" or "hybrid" ("" = configured default).
	Format string `json:"format,omitempty"`
	// SourceMode is "auto", "explicit" or "supplement" ("" = auto).
	SourceMode string `json:"source_mode,omitempty"`
	// URLs are the explicit source URLs (explicit/supplement modes).
	URLs []string `json:"urls,omitempty"`
	// FollowUp enables bounded follow-up research.
	FollowUp bool `json:"follow_up,omitempty"`
	// Recipe selects an editorial recipe by ID ("" = none).
	Recipe string `json:"recipe,omitempty"`
	// RecipeInputs maps recipe input names to the values the operator typed.
	RecipeInputs map[string]string `json:"recipe_inputs,omitempty"`
}

// RunAccepted is the body of an accepted lifecycle action: the run it applies
// to, and the URLs the client follows next.
type RunAccepted struct {
	// ID is the run identifier.
	ID string `json:"id"`
	// Action is what was accepted (start, resume, retry, cancel).
	Action string `json:"action"`
	// Stage names the stage a retry targets ("" for every other action).
	Stage string `json:"stage,omitempty"`
	// DetailURL is the run's own endpoint (the polling fallback).
	DetailURL string `json:"detail_url"`
	// EventsURL is the Server-Sent Events progress stream.
	EventsURL string `json:"events_url"`
}

// RunListResponse is GET /api/v1/runs.
type RunListResponse struct {
	// Runs are the workspace's runs, most recently updated first.
	Runs []RunResponse `json:"runs"`
	// InFlight is the run currently executing ("" when none).
	InFlight string `json:"in_flight"`
}

// RunResponse is one entry of the run list.
type RunResponse struct {
	ID         string    `json:"id"`
	Topic      string    `json:"topic"`
	Status     string    `json:"status"`
	SourceMode string    `json:"source_mode,omitempty"`
	Profile    string    `json:"profile,omitempty"`
	Recipe     string    `json:"recipe,omitempty"`
	Model      string    `json:"model,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	Warnings   int       `json:"warnings"`
	Errors     int       `json:"errors"`
	Artifacts  int       `json:"artifacts"`
}

// StageResponse is one stage of a run.
type StageResponse struct {
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	SkipReason string    `json:"skip_reason,omitempty"`
	Error      string    `json:"error,omitempty"`
	Attempts   int       `json:"attempts"`
	StartedAt  time.Time `json:"started_at,omitempty"`
	FinishedAt time.Time `json:"finished_at,omitempty"`
}

// ArtifactResponse is one run artifact.
type ArtifactResponse struct {
	Kind string `json:"kind"`
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// RunDetailResponse is GET /api/v1/runs/{id}: the full display state, and what
// the polling fallback of the event stream serves.
type RunDetailResponse struct {
	ID         string    `json:"id"`
	Topic      string    `json:"topic"`
	Status     string    `json:"status"`
	SourceMode string    `json:"source_mode,omitempty"`
	Profile    string    `json:"profile,omitempty"`
	Recipe     string    `json:"recipe,omitempty"`
	Model      string    `json:"model,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	UpdatedAt  time.Time `json:"updated_at"`

	Reason      string `json:"reason,omitempty"`
	FailedStage string `json:"failed_stage,omitempty"`

	Stages    []StageResponse    `json:"stages"`
	Warnings  []string           `json:"warnings"`
	Errors    []string           `json:"errors"`
	Artifacts []ArtifactResponse `json:"artifacts"`

	Resumable    bool   `json:"resumable"`
	ResumeReason string `json:"resume_reason,omitempty"`

	SourcesAttempted int      `json:"sources_attempted"`
	SourcesFetched   int      `json:"sources_fetched"`
	Documents        int      `json:"documents"`
	ClaimsTotal      int      `json:"claims_total"`
	ClaimsSupported  int      `json:"claims_supported"`
	ClaimsUnresolved int      `json:"claims_unresolved"`
	QualityScore     *float64 `json:"quality_score,omitempty"`
	FinalCheck       string   `json:"final_check,omitempty"`
	Findings         int      `json:"findings"`

	PublicationStatus    string `json:"publication_status,omitempty"`
	PublicationTargets   int    `json:"publication_targets"`
	PublicationSucceeded int    `json:"publication_succeeded"`
	PublicationFailed    int    `json:"publication_failed"`

	// Search is the run's search provenance: which providers served the
	// discovery, whether a fallback answered, and whether results were served
	// stale or from a cache (issue #187). Omitted for runs that did not search.
	Search *discovery.SearchProvenance `json:"search_provenance,omitempty"`
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

// handleRuns serves POST /api/v1/runs (start) and GET /api/v1/runs (list).
func (s *server) handleRuns(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		s.startRun(w, r)
	case http.MethodGet:
		s.listRuns(w, r)
	default:
		writeMethodNotAllowed(w, r, APIVersion+"/runs")
	}
}

// startRun claims and persists a new run, then answers 202. Execution keeps
// going in the background: the run's context is deliberately detached from the
// request, so finishing — or abandoning — this request cannot stop it.
func (s *server) startRun(w http.ResponseWriter, r *http.Request) {
	var body RunCreateRequest
	if err := decodeJSONBody(r, &body); err != nil {
		writeError(w, asBadRequest(err))
		return
	}
	id, err := s.svc.StartNewRun(runContext(r), app.NewRunIntent{
		Topic:        strings.TrimSpace(body.Topic),
		Profile:      strings.TrimSpace(body.Profile),
		Format:       strings.TrimSpace(body.Format),
		SourceMode:   strings.TrimSpace(body.SourceMode),
		URLs:         body.URLs,
		FollowUp:     body.FollowUp,
		Recipe:       strings.TrimSpace(body.Recipe),
		RecipeInputs: body.RecipeInputs,
	})
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, RunAccepted{
		ID:        id,
		Action:    actionStart,
		DetailURL: runDetailURL(id),
		EventsURL: runEventsURL(id),
	})
}

// listRuns serves GET /api/v1/runs.
func (s *server) listRuns(w http.ResponseWriter, r *http.Request) {
	runs, err := s.svc.ListRuns(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	out := make([]RunResponse, 0, len(runs))
	for _, info := range runs {
		out = append(out, RunResponse{
			ID:         info.ID,
			Topic:      info.Topic,
			Status:     info.Status,
			SourceMode: info.SourceMode,
			Profile:    info.Profile,
			Recipe:     info.Recipe,
			Model:      info.Model,
			StartedAt:  info.StartedAt,
			UpdatedAt:  info.UpdatedAt,
			Warnings:   info.Warnings,
			Errors:     info.Errors,
			Artifacts:  info.Artifacts,
		})
	}
	writeJSON(w, http.StatusOK, RunListResponse{Runs: out, InFlight: s.svc.InFlight()})
}

// handleRunDetail serves GET /api/v1/runs/{id}.
func (s *server) handleRunDetail(w http.ResponseWriter, r *http.Request) {
	id, err := runIDParam(r)
	if err != nil {
		writeError(w, err)
		return
	}
	detail, err := s.svc.RunDetail(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, runDetailResponse(detail))
}

// handleRunResume serves POST /api/v1/runs/{id}/resume.
func (s *server) handleRunResume(w http.ResponseWriter, r *http.Request) {
	id, err := runIDParam(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if err := s.svc.ResumeRun(runContext(r), id); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, RunAccepted{
		ID:        id,
		Action:    actionResume,
		DetailURL: runDetailURL(id),
		EventsURL: runEventsURL(id),
	})
}

// handleRunRetry serves POST /api/v1/runs/{id}/stages/{stage}/retry.
func (s *server) handleRunRetry(w http.ResponseWriter, r *http.Request) {
	id, err := runIDParam(r)
	if err != nil {
		writeError(w, err)
		return
	}
	stage := strings.TrimSpace(r.PathValue("stage"))
	if !run.StageName(stage).Valid() {
		writeError(w, &apiError{
			status: http.StatusBadRequest,
			code:   codeBadRequest,
			err:    fmt.Errorf("unknown stage %q", stage),
		})
		return
	}
	if err := s.svc.RetryStage(runContext(r), id, stage); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, RunAccepted{
		ID:        id,
		Action:    actionRetry,
		Stage:     stage,
		DetailURL: runDetailURL(id),
		EventsURL: runEventsURL(id),
	})
}

// handleRunCancel serves POST /api/v1/runs/{id}/cancel.
//
// Cancelling *signals* the in-flight run: the pipeline finishes the stage it
// is in and persists the cancelled state asynchronously, which the event
// stream (or polling the detail endpoint) reports. A run that is not the one
// in flight is a conflict, so the client is never told a cancellation happened
// when nothing was stopped.
func (s *server) handleRunCancel(w http.ResponseWriter, r *http.Request) {
	id, err := runIDParam(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if _, err := s.svc.RunDetail(r.Context(), id); err != nil {
		writeError(w, err)
		return
	}
	inFlight := s.svc.InFlight()
	if inFlight != id {
		msg := "no run is in flight"
		if inFlight != "" {
			msg = fmt.Sprintf("run %s is in flight, not %s", inFlight, id)
		}
		writeConflict(w, inFlight, errors.New(msg))
		return
	}
	s.svc.Cancel()
	writeJSON(w, http.StatusAccepted, RunAccepted{
		ID:        id,
		Action:    actionCancel,
		DetailURL: runDetailURL(id),
		EventsURL: runEventsURL(id),
	})
}

// ---------------------------------------------------------------------------
// Run helpers
// ---------------------------------------------------------------------------

// runDetailURL and runEventsURL build the URLs a client follows next.
func runDetailURL(id string) string { return APIVersion + "/runs/" + id }

// runEventsURL is the Server-Sent Events stream of one run.
func runEventsURL(id string) string { return APIVersion + "/runs/" + id + "/events" }

// runContext detaches a run cycle from the request: closing the browser, or
// the handler returning, must never cancel a run that is already persisted.
// Values are preserved; only cancellation is dropped.
func runContext(r *http.Request) context.Context { return context.WithoutCancel(r.Context()) }

// runIDParam reads and validates the {id} path value with the run domain's own
// rule, so the transport never accepts an ID the workspace would refuse.
func runIDParam(r *http.Request) (string, error) {
	id := r.PathValue("id")
	if err := run.RunID(id).Validate(); err != nil {
		return "", &apiError{status: http.StatusBadRequest, code: codeBadRequest, err: err}
	}
	return id, nil
}

// writeConflict answers 409 with the ID of the run already in flight, which is
// what a client needs to point the operator at it.
func writeConflict(w http.ResponseWriter, inFlight string, err error) {
	writeJSON(w, http.StatusConflict, ConflictResponse{
		Error:    ErrorBody{Code: codeConflict, Message: err.Error()},
		InFlight: inFlight,
	})
}

// decodeJSONBody reads a bounded JSON object. An empty body decodes to the
// zero value, which keeps lifecycle calls trivial to make.
//
// The bound is a 413, not a parse error: a body over MaxBodyBytes is read one
// byte past the limit so the excess is *seen*, and the client is told how much
// was allowed instead of being shown a truncated document.
func decodeJSONBody(r *http.Request, dst any) error {
	defer func() { _ = r.Body.Close() }()
	buf, err := io.ReadAll(io.LimitReader(r.Body, MaxBodyBytes+1))
	if err != nil {
		return fmt.Errorf("reading the request body: %w", err)
	}
	if len(buf) > MaxBodyBytes {
		return &apiError{
			status: http.StatusRequestEntityTooLarge,
			code:   codeTooLarge,
			err:    fmt.Errorf("the request body must be at most %d bytes", MaxBodyBytes),
		}
	}
	dec := json.NewDecoder(bytes.NewReader(buf))
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return fmt.Errorf("reading the request body: %w", err)
	}
	if dec.More() {
		return errors.New("the request body must be a single JSON object")
	}
	return nil
}

// runDetailResponse projects an app.RunDetail onto the wire type. The slices
// are never nil, so a client can iterate them without a nil check.
func runDetailResponse(d app.RunDetail) RunDetailResponse {
	stages := make([]StageResponse, 0, len(d.Stages))
	for _, st := range d.Stages {
		stages = append(stages, StageResponse{
			Name:       st.Name,
			Status:     st.Status,
			SkipReason: st.SkipReason,
			Error:      st.Error,
			Attempts:   st.Attempts,
			StartedAt:  st.StartedAt,
			FinishedAt: st.FinishedAt,
		})
	}
	artifacts := make([]ArtifactResponse, 0, len(d.Artifacts))
	for _, a := range d.Artifacts {
		artifacts = append(artifacts, ArtifactResponse{Kind: a.Kind, Path: a.Path, Size: a.Size})
	}
	warnings, errs := orEmpty(d.Warnings), orEmpty(d.Errors)
	return RunDetailResponse{
		ID:                   d.ID,
		Topic:                d.Topic,
		Status:               d.Status,
		SourceMode:           d.SourceMode,
		Profile:              d.Profile,
		Recipe:               d.Recipe,
		Model:                d.Model,
		StartedAt:            d.StartedAt,
		UpdatedAt:            d.UpdatedAt,
		Reason:               d.Reason,
		FailedStage:          d.FailedStage,
		Stages:               stages,
		Warnings:             warnings,
		Errors:               errs,
		Artifacts:            artifacts,
		Resumable:            d.Resumable,
		ResumeReason:         d.ResumeReason,
		SourcesAttempted:     d.SourcesAttempted,
		SourcesFetched:       d.SourcesFetched,
		Documents:            d.Documents,
		ClaimsTotal:          d.ClaimsTotal,
		ClaimsSupported:      d.ClaimsSupported,
		ClaimsUnresolved:     d.ClaimsUnresolved,
		QualityScore:         d.QualityScore,
		FinalCheck:           d.FinalCheck,
		Findings:             d.Findings,
		PublicationStatus:    d.PublicationStatus,
		PublicationTargets:   d.PublicationTargets,
		PublicationSucceeded: d.PublicationSucceeded,
		PublicationFailed:    d.PublicationFailed,
		Search:               d.Search,
	}
}

// orEmpty returns a non-nil slice so the JSON is [] rather than null.
func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// isRunNotFound reports whether err says the run does not exist.
func isRunNotFound(err error) bool { return errors.Is(err, workspace.ErrRunNotFound) }
