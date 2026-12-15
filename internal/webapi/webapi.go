// Package webapi exposes the newsroom application service over HTTP for the
// web UI (issue #174).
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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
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

// Service is the slice of the application service the read API needs.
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

// Handler returns the /api/v1 router for a service.
func Handler(svc Service) http.Handler {
	mux := http.NewServeMux()
	Mount(mux, svc)
	return mux
}

// Mount registers the /api/v1 routes on an existing mux, so a host command
// can add its own routes (health check, static SPA) around them and wrap the
// whole thing in middleware.
func Mount(mux *http.ServeMux, svc Service) {
	s := &server{svc: svc}
	mux.HandleFunc("GET "+APIVersion+"/info", s.handleInfo)
	mux.HandleFunc("GET "+APIVersion+"/profiles", s.handleProfiles)
	mux.HandleFunc("GET "+APIVersion+"/recipes", s.handleRecipes)
	mux.HandleFunc("GET "+APIVersion+"/recipes/{id}", s.handleRecipe)
	mux.HandleFunc("POST "+APIVersion+"/recipes/{id}/validate", s.handleValidate)
}

// server carries the service the handlers call.
type server struct{ svc Service }

func (s *server) handleInfo(w http.ResponseWriter, _ *http.Request) {
	info, err := s.svc.Info()
	if err != nil {
		writeError(w, err)
		return
	}
	out := InfoResponse{
		Workspace:        info.WorkspaceRoot,
		LLMConfigured:    info.LLMConfigured,
		LLMBaseURL:       info.LLMBaseURL,
		LLMModel:         info.LLMModel,
		SearchConfigured: info.SearchConfigured,
		SearchBaseURL:    info.SearchBaseURL,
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
		writeError(w, &apiError{status: http.StatusBadRequest, code: codeBadRequest, err: err})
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
	codeBadRequest = "bad_request"
	codeNotFound   = "not_found"
	codeInternal   = "internal"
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
//   - a missing recipe (recipes.ErrNotFound) is a 404;
//   - anything else is a 500: the request was well formed, the server could
//     not satisfy it (a misconfigured or unreadable recipes root).
func writeError(w http.ResponseWriter, err error) {
	var ae *apiError
	switch {
	case err == nil:
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{
			Error: ErrorBody{Code: codeInternal, Message: "unknown error"},
		})
		return
	case errors.As(err, &ae):
		writeJSON(w, ae.status, ErrorResponse{Error: ErrorBody{Code: ae.code, Message: ae.err.Error()}})
		return
	case errors.Is(err, recipes.ErrNotFound):
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: ErrorBody{Code: codeNotFound, Message: err.Error()}})
		return
	default:
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: ErrorBody{Code: codeInternal, Message: err.Error()}})
	}
}

// decodeValidateBody reads a bounded JSON body. An empty body is allowed and
// means "no inputs", which keeps the endpoint trivial to call.
func decodeValidateBody(r *http.Request, dst *validateRequest) error {
	defer func() { _ = r.Body.Close() }()
	dec := json.NewDecoder(io.LimitReader(r.Body, MaxBodyBytes+1))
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
