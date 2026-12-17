// Package webapi exposes the newsroom application service over HTTP for the
// web UI (issues #174 and #175).
//
// The package is a thin transport layer: it serialises the DTOs the
// application service already returns and translates request problems into
// status codes. It holds no pipeline logic and performs no input validation
// of its own — recipe values are validated by the recipe resolver through
// the app service — and it never returns a secret, because every DTO it
// serves is display-safe by construction.
//
// Every route lives under /api/v1 so responses can evolve without breaking
// existing clients.
package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
)

// APIVersion is the version prefix every route lives under.
const APIVersion = "/api/v1"

// MaxBodyBytes bounds a request body. Recipe input values are short;
// anything larger is malformed or abusive.
const MaxBodyBytes = 64 << 10 // 64 KiB

// recipeIDRe is the conservative recipe identifier vocabulary the loader
// accepts. Rejecting anything else here keeps the endpoint from ever being
// steered outside the recipes tree.
var recipeIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// Service is the slice of the application service the web API needs.
//
// *app.App satisfies it; the narrow interface keeps the transport testable
// without a workspace.
type Service interface {
	// Info describes the configured environment (never secrets).
	Info() (app.Info, error)
	// Profiles lists the selectable profile specs.
	Profiles() ([]app.ProfileOption, error)
	// Recipes lists the recipes of a profile's author layer.
	Recipes(profile string) ([]app.RecipeOption, error)
	// Recipe returns one recipe's full form schema.
	Recipe(id, profile string) (app.RecipeDetail, error)
	// ValidateRecipeInputs validates recipe input values per field.
	ValidateRecipeInputs(id, profile string, values map[string]string) (app.RecipeValidation, error)

	// ListRuns returns the workspace's runs, most recently updated first.
	ListRuns(ctx context.Context) ([]app.RunInfo, error)
	// RunDetail returns the full display state of one run.
	RunDetail(ctx context.Context, id string) (app.RunDetail, error)
	// RunArtifacts reports the viewable artifacts of a run and whether the
	// run produced each one.
	RunArtifacts(id string) ([]app.RunArtifactInfo, error)
	// RunArtifact reads one artifact of a run by kind, confined to the run's
	// own directory.
	RunArtifact(id, kind string) (app.RunArtifact, error)
	// Review returns the review verdict of a run: whether its output is
	// ready to use, why, and the numbers a reviewer reads first.
	Review(id string) (app.ReviewVerdict, error)

	// StartNewRun claims and persists a new run and returns its ID as soon as
	// it is persisted; execution continues in the background.
	StartNewRun(ctx context.Context, intent app.NewRunIntent) (string, error)
	// ResumeRun continues an interrupted or failed run.
	ResumeRun(ctx context.Context, id string) error
	// RetryStage re-runs one stage of a run and continues it.
	RetryStage(ctx context.Context, id, stage string) error
	// Cancel signals the in-flight run to stop; it stays resumable.
	Cancel()
	// InFlight reports the ID of the run currently executing ("" when none).
	InFlight() string
}

// ---------------------------------------------------------------------------
// Wire types
// ---------------------------------------------------------------------------

// InfoResponse is GET /api/v1/info: the environment the app shell shows.
type InfoResponse struct {
	// Workspace is the directory runs are stored in.
	Workspace string `json:"workspace"`
	// LLMConfigured reports whether an LLM endpoint is usable.
	LLMConfigured bool `json:"llm_configured"`
	// LLMBaseURL and LLMModel are the configured endpoint and model
	// (never a credential).
	LLMBaseURL string `json:"llm_base_url,omitempty"`
	LLMModel   string `json:"llm_model,omitempty"`
	// SearchConfigured reports whether search is usable, which gates the
	// follow-up toggle of the run form.
	SearchConfigured bool `json:"search_configured"`
	// SearchBaseURL is the configured search endpoint (never a credential).
	SearchBaseURL string `json:"search_base_url,omitempty"`
	// SearchProvider is the selected search backend (v0.10, issue #184):
	// "searxng" or "scrapping-service".
	SearchProvider string `json:"search_provider,omitempty"`
	// SearchProviders is the ordered fallback chain (v0.10, issue #186), in
	// the order the backends are tried. It has more than one entry only when
	// a chain is configured.
	SearchProviders []string `json:"search_providers,omitempty"`
	// SearchPaid reports whether the chain holds a backend that bills per
	// request (v0.10, issue #191). It is what lets the UI say "this run spends
	// money" instead of leaving the operator to notice on an invoice.
	SearchPaid bool `json:"search_paid,omitempty"`
	// SearchCheck is the outcome of the last "newsroom search check"
	// (v0.10, issue #188), or omitted when no check has been recorded. It is
	// the environment panel's evidence: which backend was checked and whether
	// it could serve a query.
	SearchCheck *SearchCheckResponse `json:"search_check,omitempty"`
	// DefaultFormat is the configured default output format ("" unset).
	DefaultFormat string `json:"default_format,omitempty"`
	// DefaultProfile is the configured profiles.name ("" unset).
	DefaultProfile string `json:"default_profile,omitempty"`
	// ProfilePreset is the publication preset's own profile reference — the
	// preselection a form should use ("" when no preset is selected).
	ProfilePreset string `json:"profile_preset,omitempty"`
	// Profiles is the selectable profile list.
	Profiles []ProfileResponse `json:"profiles"`
	// Recipes is the recipe list of the default author layer.
	Recipes []RecipeResponse `json:"recipes"`
}

// ProfileResponse is one selectable profile.
type ProfileResponse struct {
	// Spec is the profile spec ("author" or "publication/author").
	Spec string `json:"spec"`
	// Detail is a short display note (the directory it was found in).
	Detail string `json:"detail,omitempty"`
}

// RecipeResponse is one recipe summary.
type RecipeResponse struct {
	ID           string          `json:"id"`
	Title        string          `json:"title"`
	Description  string          `json:"description,omitempty"`
	Version      string          `json:"version,omitempty"`
	OutputFormat string          `json:"output_format,omitempty"`
	Layer        string          `json:"layer,omitempty"`
	Inputs       []InputResponse `json:"inputs"`
}

// InputResponse is one declared recipe input: the form contract.
type InputResponse struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Required    bool     `json:"required"`
	Default     string   `json:"default,omitempty"`
	Description string   `json:"description,omitempty"`
	Choices     []string `json:"choices,omitempty"`
	Pattern     string   `json:"pattern,omitempty"`
	Min         *int     `json:"min,omitempty"`
	Max         *int     `json:"max,omitempty"`
}

// ErrorResponse is the single error envelope every non-2xx response uses.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody carries a machine-readable code and a display-safe message.
type ErrorBody struct {
	// Code classifies the failure (bad_request, not_found, internal).
	Code string `json:"code"`
	// Message explains the failure without echoing secrets.
	Message string `json:"message"`
}

// ConflictResponse is the 409 envelope: the standard error object plus the ID
// of the run that is already in flight, which is what a client needs to point
// the operator at it.
type ConflictResponse struct {
	Error    ErrorBody `json:"error"`
	InFlight string    `json:"in_flight"`
}

// validateRequest is the body of POST /api/v1/recipes/{id}/validate.
type validateRequest struct {
	// Inputs maps input names to the values the operator typed.
	Inputs map[string]string `json:"inputs"`
	// Profile optionally selects the author layer (the ?profile= query wins).
	Profile string `json:"profile,omitempty"`
}

// ---------------------------------------------------------------------------
// Routing
// ---------------------------------------------------------------------------

// Handler returns the /api/v1 router for a service, without publication.
func Handler(svc Service) http.Handler {
	return HandlerWith(svc, nil)
}

// HandlerWith returns the /api/v1 router for a service and a publication
// service. A nil publication service leaves the read and lifecycle routes
// working and the publication routes answering 501.
func HandlerWith(svc Service, pub PublicationService) http.Handler {
	mux := http.NewServeMux()
	MountWith(mux, svc, pub)
	return mux
}

// Mount registers the /api/v1 routes on an existing mux without publication.
func Mount(mux *http.ServeMux, svc Service) {
	MountWith(mux, svc, nil)
}

// MountWith registers the /api/v1 routes on an existing mux, so a host command
// can add its own routes (health check, static SPA) around them and wrap the
// whole thing in middleware.
func MountWith(mux *http.ServeMux, svc Service, pub PublicationService) {
	MountSources(mux, svc, pub, nil)
}

// MountSources registers the /api/v1 routes including the source import route
// (issue #248).
//
// A nil importer leaves the route answering 501 rather than disappearing: a
// collector pointed at a newsroom with no archive configured should be told
// so, not left retrying against a route that does not exist.
func MountSources(mux *http.ServeMux, svc Service, pub PublicationService, sources SourceImporter) {
	s := &server{svc: svc, pub: pub, sources: sources, sseInterval: sseInterval}
	s.mount(mux)
}

// server carries the service the handlers call.
type server struct {
	svc Service
	// pub is the publication surface, nil when this server cannot publish.
	pub PublicationService
	// sources is the archive-import surface, nil when this server has no
	// archive to import into.
	sources SourceImporter
	// notify answers the review surface's button presses (issue #250), nil
	// when this newsroom never configured one.
	notify CallbackResponder
	// sseInterval is how often the event stream re-reads a run's manifest.
	sseInterval time.Duration
	// streams holds one slot per open event stream, bounding how many a
	// client can keep open at once (issue #180). It is built on first use so
	// a server assembled by hand in a test gets the default bound too.
	streams   chan struct{}
	streamsMu sync.Mutex
}

// acquireStream takes one event-stream slot, reporting whether one was free.
// The returned function releases it; a stream that could not be opened has
// nothing to release.
func (s *server) acquireStream() (func(), bool) {
	ch := s.streamSlot()
	select {
	case ch <- struct{}{}:
		return sync.OnceFunc(func() { <-ch }), true
	default:
		return nil, false
	}
}

// streamSlot returns the server's stream slots, building them once.
func (s *server) streamSlot() chan struct{} {
	s.streamsMu.Lock()
	defer s.streamsMu.Unlock()
	if s.streams == nil {
		limit := DefaultMaxStreams
		s.streams = make(chan struct{}, limit)
	}
	return s.streams
}

// maxStreams reports the bound this server enforces.
func (s *server) maxStreams() int {
	s.streamsMu.Lock()
	defer s.streamsMu.Unlock()
	if s.streams == nil {
		return DefaultMaxStreams
	}
	return cap(s.streams)
}

// mount registers the routes on mux.
func (s *server) mount(mux *http.ServeMux) {
	mux.HandleFunc("GET "+APIVersion+"/info", s.handleInfo)
	mux.HandleFunc("GET "+APIVersion+"/profiles", s.handleProfiles)
	mux.HandleFunc("GET "+APIVersion+"/recipes", s.handleRecipes)
	mux.HandleFunc("GET "+APIVersion+"/recipes/{id}", s.handleRecipe)
	mux.HandleFunc("POST "+APIVersion+"/recipes/{id}/validate", s.write(s.handleValidate))
	// Material collected elsewhere (issue #248).
	mux.HandleFunc("POST "+APIVersion+"/sources", s.write(s.handleSourceImport))
	mux.HandleFunc(APIVersion+"/runs", s.write(s.handleRuns))
	mux.HandleFunc("GET "+APIVersion+"/runs/{id}", s.handleRunDetail)
	mux.HandleFunc("GET "+APIVersion+"/runs/{id}/artifacts", s.handleRunArtifacts)
	mux.HandleFunc("GET "+APIVersion+"/runs/{id}/artifacts/{kind}", s.handleRunArtifact)
	mux.HandleFunc("POST "+APIVersion+"/runs/{id}/resume", s.write(s.handleRunResume))
	mux.HandleFunc("POST "+APIVersion+"/runs/{id}/cancel", s.write(s.handleRunCancel))
	mux.HandleFunc("POST "+APIVersion+"/runs/{id}/stages/{stage}/retry", s.write(s.handleRunRetry))
	mux.HandleFunc("GET "+APIVersion+"/runs/{id}/events", s.handleRunEvents)
	// Review and publication (issue #179).
	mux.HandleFunc("GET "+APIVersion+"/runs/{id}/review", s.handleRunReview)
	mux.HandleFunc("GET "+APIVersion+"/runs/{id}/publication", s.handlePublicationState)
	mux.HandleFunc("POST "+APIVersion+"/runs/{id}/publication/approve", s.write(s.handlePublicationApprove))
	mux.HandleFunc("POST "+APIVersion+"/runs/{id}/publication/reject", s.write(s.handlePublicationReject))
	mux.HandleFunc("POST "+APIVersion+"/runs/{id}/publication/resume", s.write(s.handlePublicationResume))
	mux.HandleFunc("POST "+APIVersion+"/runs/{id}/publication/cancel", s.write(s.handlePublicationCancel))
}

// write wraps a state-changing handler with the same-origin guard (issue
// #179): every route that changes something — starting a run, approving a
// publication — refuses a request a browser did not send from this server's
// own origin.
//
// Reads are not wrapped: a cross-origin read is protected by the bearer token,
// and blocking it here would break nothing but add a second gate for the same
// attack.
func (s *server) write(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if reason, blocked := crossOriginReason(r); blocked {
			writeError(w, &apiError{status: http.StatusForbidden, code: codeForbidden, err: errors.New(reason)})
			return
		}
		h(w, r)
	}
}

func (s *server) handleInfo(w http.ResponseWriter, _ *http.Request) {
	info, err := s.svc.Info()
	if err != nil {
		writeError(w, err)
		return
	}
	out := InfoResponse{
		Workspace:     info.WorkspaceRoot,
		LLMConfigured: info.LLMConfigured,
		// Every string that came out of the configuration passes the redaction
		// boundary on its way to a browser (issue #180). A base URL is not a
		// secret, but a URL can carry one — `https://user:token@host` — and the
		// app has no reason to hand that to a tab.
		LLMBaseURL:       run.RedactSecrets(info.LLMBaseURL),
		LLMModel:         info.LLMModel,
		SearchConfigured: info.SearchConfigured,
		SearchBaseURL:    run.RedactSecrets(info.SearchBaseURL),
		SearchProvider:   info.SearchProvider,
		SearchProviders:  info.SearchProviders,
		SearchPaid:       info.SearchPaid,
		SearchCheck:      searchCheckResponse(info.SearchCheck),
		DefaultFormat:    info.OutputFormat,
		DefaultProfile:   info.ProfilesDefault,
		ProfilePreset:    info.ProfilePreset,
		Profiles:         profileResponses(info.Profiles),
		Recipes:          recipeResponses(info.Recipes),
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleProfiles(w http.ResponseWriter, _ *http.Request) {
	profiles, err := s.svc.Profiles()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profiles": profileResponses(profiles)})
}

func (s *server) handleRecipes(w http.ResponseWriter, r *http.Request) {
	list, err := s.svc.Recipes(profileParam(r))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"recipes": recipeResponses(list)})
}

func (s *server) handleRecipe(w http.ResponseWriter, r *http.Request) {
	id, err := recipeID(r)
	if err != nil {
		writeError(w, err)
		return
	}
	detail, err := s.svc.Recipe(id, profileParam(r))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *server) handleValidate(w http.ResponseWriter, r *http.Request) {
	id, err := recipeID(r)
	if err != nil {
		writeError(w, err)
		return
	}
	var body validateRequest
	if err := decodeValidateBody(r, &body); err != nil {
		writeError(w, asBadRequest(err))
		return
	}
	// The profile may also travel in the body, which keeps a form POST
	// self-contained; the query parameter wins when both are present.
	profile := profileParam(r)
	if profile == "" {
		profile = strings.TrimSpace(body.Profile)
	}
	result, err := s.svc.ValidateRecipeInputs(id, profile, body.Inputs)
	if err != nil {
		writeError(w, err)
		return
	}
	// A failed validation is still a successful call: the form renders the
	// per-field errors from the body, so the status stays 200.
	writeJSON(w, http.StatusOK, result)
}

// profileParam reads the optional ?profile= selector.
func profileParam(r *http.Request) string { return strings.TrimSpace(r.URL.Query().Get("profile")) }

// recipeID reads and validates the {id} path value.
func recipeID(r *http.Request) (string, error) {
	id := r.PathValue("id")
	if !recipeIDRe.MatchString(id) {
		return "", &apiError{
			status: http.StatusBadRequest,
			code:   codeBadRequest,
			err:    fmt.Errorf("invalid recipe id %q", id),
		}
	}
	return id, nil
}

// ---------------------------------------------------------------------------
// Errors
// ---------------------------------------------------------------------------

// Error codes used by the ErrorResponse envelope.
const (
	codeBadRequest       = "bad_request"
	codeNotFound         = "not_found"
	codeConflict         = "conflict"
	codeMethodNotAllowed = "method_not_allowed"
	codeInternal         = "internal"
)

// apiError carries the status and code a service error maps onto. Application
// errors that are not one of these are classified by writeError.
type apiError struct {
	status int
	code   string
	err    error
}

func (e *apiError) Error() string { return e.err.Error() }
func (e *apiError) Unwrap() error { return e.err }

// writeError serialises err as the error envelope, choosing the status:
//
//   - an explicit *apiError wins;
//   - a run already in flight (app.InFlightError) is a 409 carrying its ID;
//   - a missing recipe or run is a 404;
//   - anything else is a 500: the request was well formed, the server could
//     not satisfy it (a misconfigured or unreadable recipes root).
func writeError(w http.ResponseWriter, err error) {
	var ae *apiError
	var inFlight *app.InFlightError
	switch {
	case err == nil:
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{
			Error: ErrorBody{Code: codeInternal, Message: "unknown error"},
		})
		return
	case errors.As(err, &ae):
		writeJSON(w, ae.status, ErrorResponse{Error: ErrorBody{Code: ae.code, Message: ae.err.Error()}})
		return
	case errors.As(err, &inFlight):
		writeConflict(w, inFlight.RunID, inFlight)
		return
	case errors.Is(err, recipes.ErrNotFound) || isRunNotFound(err) || errors.Is(err, app.ErrArtifactNotFound):
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: ErrorBody{Code: codeNotFound, Message: err.Error()}})
		return
	default:
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: ErrorBody{Code: codeInternal, Message: err.Error()}})
	}
}

// asBadRequest maps a body-decoding failure onto a 400 — unless the decoder
// already gave it a status of its own, which an oversized body has (issue
// #180): a 413 stays a 413.
func asBadRequest(err error) error {
	var ae *apiError
	if errors.As(err, &ae) {
		return err
	}
	return &apiError{status: http.StatusBadRequest, code: codeBadRequest, err: err}
}

// writeMethodNotAllowed answers 405 with the route the method is not allowed
// on, which is what a client that followed the wrong verb needs to see.
func writeMethodNotAllowed(w http.ResponseWriter, r *http.Request, route string) {
	writeError(w, &apiError{
		status: http.StatusMethodNotAllowed,
		code:   codeMethodNotAllowed,
		err:    fmt.Errorf("%s is not allowed on %s", r.Method, route),
	})
}

// decodeValidateBody reads a bounded JSON body. An empty body is allowed and
// means "no inputs", which keeps the endpoint trivial to call.
func decodeValidateBody(r *http.Request, dst *validateRequest) error {
	return decodeJSONBody(r, dst)
}

// ---------------------------------------------------------------------------
// Response helpers
// ---------------------------------------------------------------------------

// writeJSON emits indented JSON with the headers the API always sends.
func writeJSON(w http.ResponseWriter, status int, v any) {
	buf, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{
			Error: ErrorBody{Code: codeInternal, Message: "encoding the response: " + err.Error()},
		})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(append(buf, '\n'))
}

// SearchCheckResponse is the last recorded search check (v0.10, issue #188).
//
// It is the environment panel's evidence that the configured backend was
// reachable and accepted the credential, and when that was last verified. Omitted
// entirely when the workspace has no recorded check, so a browser can tell
// "never checked" from "checked and broken" without a special value.
type SearchCheckResponse struct {
	// CheckedAt is when the check ran (RFC 3339).
	CheckedAt string `json:"checked_at"`
	// Provider is the backend a run would use.
	Provider string `json:"provider,omitempty"`
	// Status is that backend's verdict ("ok", "degraded", "unreachable", ...);
	// empty when the recorded check did not cover it.
	Status string `json:"status,omitempty"`
	// OK reports whether the check found at least one usable backend.
	OK bool `json:"ok"`
}

// searchCheckResponse maps the persisted check onto the wire, or returns nil.
func searchCheckResponse(in *app.SearchCheckInfo) *SearchCheckResponse {
	if in == nil {
		return nil
	}
	return &SearchCheckResponse{
		CheckedAt: in.CheckedAt.UTC().Format(time.RFC3339),
		Provider:  in.Provider,
		Status:    in.Status,
		OK:        in.OK,
	}
}

func profileResponses(in []app.ProfileOption) []ProfileResponse {
	out := make([]ProfileResponse, 0, len(in))
	for _, p := range in {
		out = append(out, ProfileResponse{Spec: p.Spec, Detail: p.Detail})
	}
	return out
}

func recipeResponses(in []app.RecipeOption) []RecipeResponse {
	out := make([]RecipeResponse, 0, len(in))
	for _, rec := range in {
		inputs := make([]InputResponse, 0, len(rec.Inputs))
		for _, in := range rec.Inputs {
			inputs = append(inputs, InputResponse{
				Name:        in.Name,
				Type:        in.Type,
				Required:    in.Required,
				Default:     in.Default,
				Description: in.Description,
				Choices:     in.Choices,
				Pattern:     in.Pattern,
				Min:         in.Min,
				Max:         in.Max,
			})
		}
		out = append(out, RecipeResponse{
			ID:           rec.ID,
			Title:        rec.Title,
			Description:  rec.Description,
			Version:      rec.Version,
			OutputFormat: rec.OutputFormat,
			Layer:        rec.Detail,
			Inputs:       inputs,
		})
	}
	return out
}
