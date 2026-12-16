package webapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
)

// ---------------------------------------------------------------------------
// Issue #174: the read API transport.
// ---------------------------------------------------------------------------

// fakeService is a Service stub that records the calls the handlers made.
type fakeService struct {
	info         app.Info
	infoErr      error
	profiles     []app.ProfileOption
	profilesErr  error
	list         []app.RecipeOption
	listErr      error
	listProfile  string
	detail       app.RecipeDetail
	detailErr    error
	detailID     string
	detailProf   string
	validation   app.RecipeValidation
	validateErr  error
	validateID   string
	validateProf string
	validateIn   map[string]string

	// Run lifecycle (issue #175).
	runs        []app.RunInfo
	runsErr     error
	runDetail   app.RunDetail
	runErr      error
	runID       string
	startIntent app.NewRunIntent
	startID     string
	startErr    error
	resumed     string
	resumeErr   error
	retried     string
	retriedStg  string
	retryErr    error
	cancelCalls int
	inFlight    string
	// snapshots, when set, are the run details RunDetail returns in order;
	// the last one repeats (it drives the event stream tests).
	snapshots []app.RunDetail
	snapshotN int

	// Review verdict (issue #179).
	review     app.ReviewVerdict
	reviewErr  error
	reviewID   string
	reviewCall int

	// Artifacts (issue #178).
	artifactFiles []app.RunArtifactInfo
	artifactsErr  error
	artifactID    string
	artifact      app.RunArtifact
	artifactKind  string
	artifactErr   error
}

func (f *fakeService) RunArtifacts(id string) ([]app.RunArtifactInfo, error) {
	f.artifactID = id
	return f.artifactFiles, f.artifactsErr
}

func (f *fakeService) RunArtifact(id, kind string) (app.RunArtifact, error) {
	f.artifactID, f.artifactKind = id, kind
	// The real service resolves kinds through its allowlist and refuses
	// anything else; the transport tests mirror that, so a kind the app would
	// never serve cannot be answered here either.
	if kind != f.artifact.Kind {
		return app.RunArtifact{}, fmt.Errorf("%w: unknown artifact kind %q", app.ErrArtifactNotFound, kind)
	}
	return f.artifact, f.artifactErr
}

func (f *fakeService) Review(id string) (app.ReviewVerdict, error) {
	f.reviewID, f.reviewCall = id, f.reviewCall+1
	return f.review, f.reviewErr
}

func (f *fakeService) ListRuns(_ context.Context) ([]app.RunInfo, error) { return f.runs, f.runsErr }

func (f *fakeService) RunDetail(_ context.Context, id string) (app.RunDetail, error) {
	f.runID = id
	if len(f.snapshots) > 0 {
		i := f.snapshotN
		if i >= len(f.snapshots) {
			i = len(f.snapshots) - 1
		}
		f.snapshotN++
		return f.snapshots[i], f.runErr
	}
	return f.runDetail, f.runErr
}

func (f *fakeService) StartNewRun(_ context.Context, intent app.NewRunIntent) (string, error) {
	f.startIntent = intent
	return f.startID, f.startErr
}

func (f *fakeService) ResumeRun(_ context.Context, id string) error {
	f.resumed = id
	return f.resumeErr
}

func (f *fakeService) RetryStage(_ context.Context, id, stage string) error {
	f.retried, f.retriedStg = id, stage
	return f.retryErr
}

func (f *fakeService) Cancel()          { f.cancelCalls++ }
func (f *fakeService) InFlight() string { return f.inFlight }

func (f *fakeService) Info() (app.Info, error) { return f.info, f.infoErr }

func (f *fakeService) Profiles() ([]app.ProfileOption, error) { return f.profiles, f.profilesErr }

func (f *fakeService) Recipes(profile string) ([]app.RecipeOption, error) {
	f.listProfile = profile
	return f.list, f.listErr
}

func (f *fakeService) Recipe(id, profile string) (app.RecipeDetail, error) {
	f.detailID, f.detailProf = id, profile
	return f.detail, f.detailErr
}

func (f *fakeService) ValidateRecipeInputs(id, profile string, values map[string]string) (app.RecipeValidation, error) {
	f.validateID, f.validateProf, f.validateIn = id, profile, values
	return f.validation, f.validateErr
}

func newServer(t *testing.T, svc Service) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(Handler(svc))
	t.Cleanup(srv.Close)
	return srv
}

func intPtr(n int) *int { return &n }

// baseService is a fake with a fully populated info payload.
func baseService() *fakeService {
	return &fakeService{
		info: app.Info{
			WorkspaceRoot:    "/tmp/runs",
			LLMConfigured:    true,
			LLMBaseURL:       "http://127.0.0.1:11434/v1",
			LLMModel:         "llama3",
			SearchConfigured: true,
			SearchBaseURL:    "http://127.0.0.1:7777",
			OutputFormat:     "article",
			ProfilesDefault:  "javi",
			ProfilePreset:    "mundodolphins/javi",
			Profiles:         []app.ProfileOption{{Spec: "ana"}, {Spec: "javi"}},
			Recipes: []app.RecipeOption{{
				ID: "week-recap", Title: "Week Recap", Description: "Weekly", Version: "1.0.0",
				OutputFormat: "thread", Detail: "thread · common",
				Inputs: []app.RecipeInputOption{{Name: "week", Type: "week", Required: true}},
			}},
		},
		profiles: []app.ProfileOption{{Spec: "ana", Detail: "authors/ana"}, {Spec: "javi", Detail: "authors/javi"}},
		list: []app.RecipeOption{{
			ID: "week-recap", Title: "Week Recap", OutputFormat: "thread", Detail: "common",
			Inputs: []app.RecipeInputOption{{Name: "week", Type: "week", Required: true, Pattern: `^\d+$`, Min: intPtr(1), Max: intPtr(17)}},
		}},
		detail: app.RecipeDetail{
			ID: "week-recap", Title: "Week Recap", OutputFormat: "thread", FormatLocked: true,
			DefaultFormat: "article", Author: "ana", Layers: []string{"common/recipes/week-recap.yaml"},
			Hash: "abc123", TopicTemplate: "Week Recap",
			TopicDerivation: "The topic is the recipe title plus every resolved input as name=value.",
			Inputs:          []app.RecipeInputOption{{Name: "week", Type: "week", Required: true, Description: "NFL week."}},
		},
		validation: app.RecipeValidation{Valid: true, Topic: "Week Recap — week=7", Format: "thread"},
	}
}

func decode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
	return v
}

func get(t *testing.T, srv *httptest.Server, path string) (*http.Response, []byte) {
	t.Helper()
	res, err := srv.Client().Get(srv.URL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(res.Body); err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return res, buf.Bytes()
}

func post(t *testing.T, srv *httptest.Server, path, body string) (*http.Response, []byte) {
	t.Helper()
	res, err := srv.Client().Post(srv.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(res.Body); err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return res, buf.Bytes()
}

// TestInfoEndpointServesTheAppShellData covers "workspace, LLM/search
// configured flags, default format, default profile".
func TestInfoEndpointServesTheAppShellData(t *testing.T) {
	svc := baseService()
	srv := newServer(t, svc)

	res, body := get(t, srv, APIVersion+"/info")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", res.StatusCode, body)
	}
	got := decode[InfoResponse](t, body)
	if got.Workspace != "/tmp/runs" || !got.LLMConfigured || got.LLMModel != "llama3" {
		t.Errorf("info = %+v", got)
	}
	if !got.SearchConfigured || got.SearchBaseURL == "" {
		t.Errorf("search = %+v, want configured with a base URL", got)
	}
	if got.DefaultFormat != "article" || got.DefaultProfile != "javi" || got.ProfilePreset != "mundodolphins/javi" {
		t.Errorf("defaults = %+v", got)
	}
	if len(got.Profiles) != 2 || got.Profiles[0].Spec != "ana" {
		t.Errorf("profiles = %+v", got.Profiles)
	}
	if len(got.Recipes) != 1 || got.Recipes[0].Inputs[0].Name != "week" {
		t.Errorf("recipes = %+v", got.Recipes)
	}
	assertNoStoreHeaders(t, res)
}

// TestInfoAnnouncesWhenSearchBillsPerRequest covers the one field the status
// bar needs before an operator starts a run and cannot get anywhere else: a
// chain that includes a paid backend costs money on every search. The field is
// omitted when false, so the free case must be asserted by absence.
func TestInfoAnnouncesWhenSearchBillsPerRequest(t *testing.T) {
	svc := baseService()
	svc.info.SearchPaid = true
	srv := newServer(t, svc)

	_, body := get(t, srv, APIVersion+"/info")
	if !decode[InfoResponse](t, body).SearchPaid {
		t.Errorf("search_paid missing from %s", body)
	}
	// It must be its own field, not something the client infers from the
	// provider names: the status bar has no other way to tell.
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if raw["search_paid"] != true {
		t.Errorf("search_paid = %v, want true", raw["search_paid"])
	}

	// A free chain omits the field rather than sending false: most runs are
	// free, and the status bar reads its label from the absence.
	svc.info.SearchPaid = false
	_, body = get(t, srv, APIVersion+"/info")
	if strings.Contains(string(body), "search_paid") {
		t.Errorf("search_paid should be omitted for a free chain: %s", body)
	}
}

// TestInfoResponseHasNoSecretFields is the structural guard behind "no
// secrets": the response's key set is exactly the documented one, so a
// credential-bearing field cannot be added silently.
func TestInfoResponseHasNoSecretFields(t *testing.T) {
	srv := newServer(t, baseService())
	_, body := get(t, srv, APIVersion+"/info")

	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"default_format", "default_profile", "llm_base_url", "llm_configured", "llm_model",
		"profile_preset", "profiles", "recipes", "search_base_url", "search_configured", "workspace"}
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Errorf("info keys = %v, want exactly %v", keys, want)
	}
	for _, bad := range []string{"token", "key", "secret", "password", "apikey"} {
		if strings.Contains(strings.ToLower(string(body)), bad) {
			t.Errorf("info response mentions %q: %s", bad, body)
		}
	}

	// The paid chain adds exactly one key and removes none. Guarding both
	// shapes means a credential-bearing field cannot hide behind the flag: the
	// flag is computed from the provider names, never from a setting value.
	svc := baseService()
	svc.info.SearchPaid = true
	_, body = get(t, newServer(t, svc), APIVersion+"/info")
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	keys = keys[:0]
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want = append(want, "search_paid")
	sort.Strings(want)
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Errorf("paid info keys = %v, want exactly %v", keys, want)
	}
}

func TestInfoEndpointErrorIsTheErrorEnvelope(t *testing.T) {
	svc := baseService()
	svc.infoErr = errors.New("workspace is gone")
	srv := newServer(t, svc)

	res, body := get(t, srv, APIVersion+"/info")
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", res.StatusCode)
	}
	got := decode[ErrorResponse](t, body)
	if got.Error.Code != "internal" || got.Error.Message == "" {
		t.Errorf("error = %+v, want an internal envelope", got.Error)
	}
}

// TestProfilesEndpointListsSelectableProfiles covers the bundle+root union.
func TestProfilesEndpointListsSelectableProfiles(t *testing.T) {
	srv := newServer(t, baseService())
	res, body := get(t, srv, APIVersion+"/profiles")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	got := decode[struct {
		Profiles []ProfileResponse `json:"profiles"`
	}](t, body)
	if len(got.Profiles) != 2 || got.Profiles[1].Spec != "javi" || got.Profiles[0].Detail == "" {
		t.Errorf("profiles = %+v", got.Profiles)
	}
}

func TestProfilesEndpointEmptyListIsNotNull(t *testing.T) {
	svc := baseService()
	svc.profiles = nil
	srv := newServer(t, svc)
	_, body := get(t, srv, APIVersion+"/profiles")
	if !strings.Contains(string(body), `"profiles": []`) {
		t.Errorf("body = %s, want an empty array (not null)", body)
	}
}

// TestRecipesEndpointPassesTheProfileSelector covers
// "GET /api/v1/recipes?profile=<spec>".
func TestRecipesEndpointPassesTheProfileSelector(t *testing.T) {
	svc := baseService()
	srv := newServer(t, svc)

	res, body := get(t, srv, APIVersion+"/recipes?profile=ana")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	if svc.listProfile != "ana" {
		t.Errorf("service saw profile %q, want ana", svc.listProfile)
	}
	got := decode[struct {
		Recipes []RecipeResponse `json:"recipes"`
	}](t, body)
	if len(got.Recipes) != 1 {
		t.Fatalf("recipes = %+v", got.Recipes)
	}
	in := got.Recipes[0].Inputs[0]
	if in.Name != "week" || in.Type != "week" || !in.Required {
		t.Errorf("input = %+v", in)
	}
	if in.Pattern != `^\d+$` || in.Min == nil || *in.Min != 1 || in.Max == nil || *in.Max != 17 {
		t.Errorf("input constraints = %+v, want pattern and 1..17", in)
	}

	// No selector at all is forwarded as "" (the configured author layer).
	svc.listProfile = "sentinel"
	if _, body := get(t, srv, APIVersion+"/recipes"); body == nil {
		t.Fatal("empty body")
	}
	if svc.listProfile != "" {
		t.Errorf("service saw profile %q, want empty", svc.listProfile)
	}
}

func TestRecipesEndpointForwardsServiceError(t *testing.T) {
	svc := baseService()
	svc.listErr = errors.New("no recipes root")
	srv := newServer(t, svc)
	res, body := get(t, srv, APIVersion+"/recipes")
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", res.StatusCode)
	}
	if decode[ErrorResponse](t, body).Error.Code != "internal" {
		t.Errorf("body = %s", body)
	}
}

// TestRecipeDetailEndpointCarriesTheFormSchema covers "output format, topic
// derivation and the ordered inputs with all constraints and defaults".
func TestRecipeDetailEndpointCarriesTheFormSchema(t *testing.T) {
	svc := baseService()
	srv := newServer(t, svc)

	res, body := get(t, srv, APIVersion+"/recipes/week-recap?profile=ana")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	if svc.detailID != "week-recap" || svc.detailProf != "ana" {
		t.Errorf("service saw (%q,%q)", svc.detailID, svc.detailProf)
	}
	got := decode[app.RecipeDetail](t, body)
	if got.ID != "week-recap" || !got.FormatLocked || got.OutputFormat != "thread" {
		t.Errorf("detail = %+v", got)
	}
	if got.DefaultFormat != "article" || got.Hash == "" || len(got.Layers) != 1 {
		t.Errorf("detail provenance = %+v", got)
	}
	if !strings.Contains(got.TopicDerivation, "name=value") {
		t.Errorf("TopicDerivation = %q", got.TopicDerivation)
	}
	if len(got.Inputs) != 1 || got.Inputs[0].Description == "" {
		t.Errorf("inputs = %+v", got.Inputs)
	}
}

// TestRecipeDetailRejectsUnsafeIDs keeps the endpoint from being steered
// outside the recipes tree: a rejected id never reaches the service.
func TestRecipeDetailRejectsUnsafeIDs(t *testing.T) {
	svc := baseService()
	srv := newServer(t, svc)

	for _, id := range []string{
		"..", "Week-Recap", "a/b", "", "week recap", "week%2Frecap",
		"-leading-dash", strings.Repeat("a", 80),
	} {
		svc.detailID, svc.detailErr = "", nil
		res, body := get(t, srv, APIVersion+"/recipes/"+id)
		if res.StatusCode != http.StatusBadRequest && res.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: status = %d, want 400 or 404 (%s)", id, res.StatusCode, body)
			continue
		}
		if svc.detailID != "" {
			t.Errorf("GET %s reached the service with id %q", id, svc.detailID)
		}
	}
}

// TestRecipeDetailAcceptsTheDocumentedIDShape keeps the rejection rule from
// growing into a blanket refusal: kebab-case and dotted identifiers pass.
func TestRecipeDetailAcceptsTheDocumentedIDShape(t *testing.T) {
	svc := baseService()
	srv := newServer(t, svc)

	for _, id := range []string{"week-recap", "plain.note", "a1"} {
		svc.detailID = ""
		res, body := get(t, srv, APIVersion+"/recipes/"+id)
		if res.StatusCode != http.StatusOK {
			t.Errorf("GET %s: status = %d (%s)", id, res.StatusCode, body)
		}
		if svc.detailID != id {
			t.Errorf("GET %s reached the service with id %q", id, svc.detailID)
		}
	}
}

func TestRecipeDetailMapsNotFound(t *testing.T) {
	svc := baseService()
	svc.detailErr = fmt.Errorf("%w: recipe %q not found", recipes.ErrNotFound, "nope")
	srv := newServer(t, svc)

	res, body := get(t, srv, APIVersion+"/recipes/nope")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (%s)", res.StatusCode, body)
	}
	if got := decode[ErrorResponse](t, body); got.Error.Code != "not_found" {
		t.Errorf("error = %+v", got.Error)
	}
}

// TestValidateEndpointReturnsPerFieldErrors is the acceptance criterion
// "validation errors map to the offending input name".
func TestValidateEndpointReturnsPerFieldErrors(t *testing.T) {
	svc := baseService()
	svc.validation = app.RecipeValidation{
		Valid:  false,
		Format: "thread",
		Errors: []app.RecipeFieldError{
			{Name: "week", Code: "invalid", Message: `input "week": must be between 1 and 17`},
			{Name: "typo", Code: "unknown", Message: `unknown input "typo"`},
		},
	}
	srv := newServer(t, svc)

	res, body := post(t, srv, APIVersion+"/recipes/week-recap/validate", `{"inputs":{"week":"99","typo":"x"}}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (a failed validation is a successful call)", res.StatusCode)
	}
	got := decode[app.RecipeValidation](t, body)
	if got.Valid {
		t.Error("Valid = true, want false")
	}
	if len(got.Errors) != 2 || got.Errors[0].Name != "week" || got.Errors[0].Code != "invalid" {
		t.Errorf("errors = %+v", got.Errors)
	}
	if svc.validateID != "week-recap" || svc.validateIn["week"] != "99" || svc.validateIn["typo"] != "x" {
		t.Errorf("service saw (%q, %v)", svc.validateID, svc.validateIn)
	}
}

// TestValidateEndpointAcceptsEmptyAndBodyProfile keeps the endpoint easy to
// call: no body means no inputs, and the body may carry the profile.
func TestValidateEndpointAcceptsEmptyAndBodyProfile(t *testing.T) {
	svc := baseService()
	srv := newServer(t, svc)

	res, body := post(t, srv, APIVersion+"/recipes/week-recap/validate", ``)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("empty body: status = %d (%s)", res.StatusCode, body)
	}
	if svc.validateIn != nil {
		t.Errorf("inputs = %v, want none", svc.validateIn)
	}

	post(t, srv, APIVersion+"/recipes/week-recap/validate", `{"profile":"ana","inputs":{"week":"3"}}`)
	if svc.validateProf != "ana" {
		t.Errorf("profile = %q, want ana from the body", svc.validateProf)
	}

	// The query parameter wins over the body.
	post(t, srv, APIVersion+"/recipes/week-recap/validate?profile=javi", `{"profile":"ana"}`)
	if svc.validateProf != "javi" {
		t.Errorf("profile = %q, want javi from the query", svc.validateProf)
	}
}

func TestValidateEndpointRejectsMalformedJSON(t *testing.T) {
	svc := baseService()
	srv := newServer(t, svc)

	for _, body := range []string{`{`, `{"inputs":`, `[]`, `{"inputs":{"week":"1"}} {"a":1}`} {
		res, respBody := post(t, srv, APIVersion+"/recipes/week-recap/validate", body)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("POST %s: status = %d, want 400 (%s)", body, res.StatusCode, respBody)
			continue
		}
		if got := decode[ErrorResponse](t, respBody); got.Error.Code != "bad_request" {
			t.Errorf("POST %s: error = %+v", body, got.Error)
		}
	}
}

// TestValidateEndpointBoundsTheBody keeps a huge payload from being buffered,
// and says so with the status that means it: an oversized body is a 413, not
// a malformed document (issue #180).
func TestValidateEndpointBoundsTheBody(t *testing.T) {
	svc := baseService()
	srv := newServer(t, svc)

	huge := `{"inputs":{"week":"` + strings.Repeat("x", MaxBodyBytes+10) + `"}}`
	res, body := post(t, srv, APIVersion+"/recipes/week-recap/validate", huge)
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (%s)", res.StatusCode, body)
	}
	if got := decode[ErrorResponse](t, body).Error.Code; got != "too_large" {
		t.Errorf("code = %q, want %q (%s)", got, "too_large", body)
	}
}

func TestValidateEndpointMapsServiceErrors(t *testing.T) {
	svc := baseService()
	svc.validateErr = fmt.Errorf("%w: recipe %q not found", recipes.ErrNotFound, "nope")
	srv := newServer(t, svc)

	res, _ := post(t, srv, APIVersion+"/recipes/nope/validate", `{"inputs":{}}`)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", res.StatusCode)
	}
}

// TestRoutingCoversOnlyTheVersionedAPI pins the surface: unknown paths and
// wrong methods are rejected, and the endpoints are not reachable unversioned.
func TestRoutingCoversOnlyTheVersionedAPI(t *testing.T) {
	svc := baseService()
	srv := newServer(t, svc)

	for _, path := range []string{"/api/info", "/api/v2/info", "/info", "/"} {
		res, _ := get(t, srv, path)
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: status = %d, want 404", path, res.StatusCode)
		}
	}
	res, _ := srv.Client().Get(srv.URL + APIVersion + "/recipes/week-recap/validate")
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET on the validate endpoint: status = %d, want 405", res.StatusCode)
	}
	res, _ = srv.Client().Post(srv.URL+APIVersion+"/info", "application/json", strings.NewReader(`{}`))
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST on /info: status = %d, want 405", res.StatusCode)
	}
}

// TestResponsesCarryTheAPIHeaders pins the headers every response sends.
func TestResponsesCarryTheAPIHeaders(t *testing.T) {
	svc := baseService()
	svc.listErr = fmt.Errorf("%w: recipe %q not found", recipes.ErrNotFound, "nope")
	srv := newServer(t, svc)

	for _, path := range []string{APIVersion + "/info", APIVersion + "/recipes/nope"} {
		res, _ := get(t, srv, path)
		assertNoStoreHeaders(t, res)
	}
}

func assertNoStoreHeaders(t *testing.T, res *http.Response) {
	t.Helper()
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	if res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", res.Header.Get("X-Content-Type-Options"))
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", res.Header.Get("Cache-Control"))
	}
}

// TestAppSatisfiesService pins the contract the serve command relies on.
func TestAppSatisfiesService(t *testing.T) {
	var _ Service = (*app.App)(nil)
}
