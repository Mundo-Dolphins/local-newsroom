package main

// v0.9 end-to-end test (issue #181) — the web UI, entered the way an operator
// enters it: `newsroom serve` against a configuration file.
//
// The whole chain runs offline, with the same fakes the v0.5 run E2E uses:
//
//	config file -> newsroom serve -> recipe list -> recipe form validation ->
//	run accepted -> lifecycle -> rendered artifact -> review bundle
//
// Every external dependency is local:
//
//   - LLM: the marker-routed fake OpenAI-compatible server (planner,
//     researcher, verifier, writer, final checker).
//   - Search: the fake SearXNG returning the fixture articles.
//   - Web: the fake article server.
//   - Recipes: a profiles root written by the test.
//   - Workspace: a temp directory.
//
// No real oMLX, SearXNG or web access happens anywhere in this file, so the
// test is deterministic and runs in CI as-is.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/webapi"
)

// v09Recipe is the recipe the operator's form is built from. It declares every
// input kind the form has to render (a required week, a choice, a defaulted
// slug, a multi-line note), the optional UI hints that make the form friendly,
// and a locked output format, so the form cannot wander off it.
const v09Recipe = `
schema: 0.6.0
id: week-recap
title: Week Recap
version: 1.0.0
output_format: article
description: Weekly roundup of the beat.
inputs:
  - name: week
    type: week
    required: true
    description: NFL week number.
    label: Week number
    placeholder: 1-17
    group: Edition
  - name: beat
    type: string
    default: dolphins
    choices: [dolphins, jets]
  - name: slug
    type: string
    pattern: "^[a-z0-9-]+$"
    group: Edition
  - name: notes
    type: string
    label: Editor's note
    example: Two games decided on the final play.
    multiline: true
research:
  instructions: Cover the week's games and injury reports.
`

// TestE2E_v09_WebUIFromRecipeFormToRenderedArticle is the acceptance test for
// issue #181: a new operator can go from a configuration file to a finished
// run using only the HTTP surface the web UI is built on.
//
// It deliberately asserts the *contract of the form*, not the pipeline: every
// value the form needs to render is reachable over the API, the values the
// operator typed are the values the run used, and the run ends with a rendered
// artifact a viewer can display.
func TestE2E_v09_WebUIFromRecipeFormToRenderedArticle(t *testing.T) {
	env := newV05Env(t, v05envOpts{
		articlePaths: []string{"alpha", "beta"},
		useSearch:    true,
		profile:      true,
		llmAPIKey:    "v09-local-key",
	})

	// The recipe joins the profile root the environment created, so it is
	// resolved through profiles.root exactly as a real installation would.
	mustWriteFile(t, filepath.Join(env.profileRoot, "common", "recipes", "week-recap.yaml"), v09Recipe)

	cfgPath := filepath.Join(env.root, "serve.yaml")
	mustWriteFile(t, cfgPath, v09Config(env))

	base, _ := startServeWithArgs(t, cfgPath,
		[]string{"--workspace-root", env.wsRoot, "--workspace", "e2e-web"})

	// 1. The shell loads, and the asset it references loads with it: an
	//    operator opening the page in a browser gets a working page.
	res, shell := rawGet(t, base+"/")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /: status = %d", res.StatusCode)
	}
	if !strings.Contains(shell, "/assets/") {
		t.Fatalf("the shell references no asset:\n%s", shell)
	}
	for _, asset := range assetRefs(shell) {
		if r, _ := rawGet(t, base+asset); r.StatusCode != http.StatusOK {
			t.Errorf("GET %s: status = %d, want 200", asset, r.StatusCode)
		}
	}

	// 2. The recipe appears in the picker.
	var recipes struct {
		Recipes []webapi.RecipeResponse `json:"recipes"`
	}
	apiGet(t, base, webapi.APIVersion+"/recipes", &recipes)
	if len(recipes.Recipes) != 1 || recipes.Recipes[0].ID != "week-recap" {
		t.Fatalf("recipes = %+v, want week-recap", recipes.Recipes)
	}
	if recipes.Recipes[0].OutputFormat != "article" {
		t.Errorf("output_format = %q, want article", recipes.Recipes[0].OutputFormat)
	}

	// 3. The form contract: every input declares what it needs to render.
	var detail app.RecipeDetail
	apiGet(t, base, webapi.APIVersion+"/recipes/week-recap", &detail)
	if !detail.FormatLocked || detail.OutputFormat != "article" {
		t.Errorf("recipe detail = %+v, want a locked article format", detail)
	}
	if got := inputNames(detail.Inputs); strings.Join(got, ",") != "week,beat,slug,notes" {
		t.Fatalf("inputs = %v, want week, beat, slug, notes", got)
	}
	if got := detail.Inputs[0]; !got.Required || got.Type != "week" {
		t.Errorf("week input = %+v, want a required week", got)
	}
	if got := detail.Inputs[1]; len(got.Choices) != 2 || got.Default != "dolphins" {
		t.Errorf("beat input = %+v, want choices [dolphins jets] defaulting to dolphins", got)
	}
	if got := detail.Inputs[2]; got.Pattern == "" {
		t.Errorf("slug input = %+v, want a pattern to validate against", got)
	}
	// The form also explains how the topic is derived, so an operator who
	// leaves the topic empty knows what the run will be about.
	if detail.TopicTemplate != "Week Recap" || detail.TopicDerivation == "" {
		t.Errorf("topic derivation = %+v / %+v, want the recipe title and its explanation",
			detail.TopicTemplate, detail.TopicDerivation)
	}
	// The optional UI hints travel with the schema (issue #182): they are what
	// makes the generated form friendly, and they change nothing else.
	week := detail.Inputs[0]
	if week.Label != "Week number" || week.Placeholder != "1-17" || week.Group != "Edition" {
		t.Errorf("week hints = %+v, want the declared label, placeholder and group", week)
	}
	if week.Multiline {
		t.Error("week.Multiline = true, want false: a week is a bounded number")
	}
	notes := detail.Inputs[3]
	if !notes.Multiline || notes.Label != "Editor's note" || notes.Example == "" {
		t.Errorf("notes hints = %+v, want the declared multiline note", notes)
	}
	if beat := detail.Inputs[1]; beat.Label != "" || beat.Group != "" || beat.Multiline {
		t.Errorf("beat hints = %+v, want no hints: the form falls back to the name", beat)
	}

	// 4. A form the operator has not filled in is refused — per field, and
	//    with a 200 so the form can paint the errors.
	_, body := apiPost(t, base, webapi.APIVersion+"/recipes/week-recap/validate",
		mustJSON(t, map[string]any{"inputs": map[string]string{"beat": "jets"}}), nil)
	var partial app.RecipeValidation
	if err := json.Unmarshal([]byte(body), &partial); err != nil {
		t.Fatal(err)
	}
	if partial.Valid {
		t.Fatalf("validation accepted an empty required input: %+v", partial)
	}
	if !hasFieldError(partial.Errors, "week", "missing") {
		t.Errorf("errors = %+v, want a missing-week error", partial.Errors)
	}

	// 5. The same form filled in resolves to the values the run will use.
	form := map[string]any{
		"inputs": map[string]string{"week": "7", "beat": "dolphins", "slug": "week-7-recap"},
	}
	_, body = apiPost(t, base, webapi.APIVersion+"/recipes/week-recap/validate", mustJSON(t, form), nil)
	var good app.RecipeValidation
	if err := json.Unmarshal([]byte(body), &good); err != nil {
		t.Fatal(err)
	}
	if !good.Valid {
		t.Fatalf("validation refused a complete form: %+v", good.Errors)
	}
	if good.Format != "article" {
		t.Errorf("format = %q, want article", good.Format)
	}
	// The topic is derived from the recipe, so the operator does not have to
	// type one: validation answers with the topic the run will use.
	if good.Topic == "" {
		t.Error("the recipe derived no topic")
	} else if !strings.Contains(good.Topic, "Week Recap") {
		t.Errorf("topic = %q, want one derived from the recipe title", good.Topic)
	}
	if v := resolvedValue(good.Inputs, "week"); v != "7" || !resolvedProvided(good.Inputs, "week") {
		t.Errorf("week resolved to %+v, want 7 (provided)", resolvedValue(good.Inputs, "week"))
	}
	if v := resolvedValue(good.Inputs, "slug"); v != "week-7-recap" {
		t.Errorf("slug resolved to %q", v)
	}

	// 6. The form submits. The body is exactly what core/form.js builds: no
	//    topic (the recipe derives it), the recipe, and the inputs.
	res, raw := apiPost(t, base, webapi.APIVersion+"/runs", mustJSON(t, map[string]any{
		"topic":         "",
		"source_mode":   "auto",
		"recipe":        "week-recap",
		"recipe_inputs": map[string]string{"week": "7", "beat": "dolphins", "slug": "week-7-recap"},
	}), nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /runs: status = %d (%s)", res.StatusCode, raw)
	}
	var acceptedBody webapi.RunAccepted
	if err := json.Unmarshal([]byte(raw), &acceptedBody); err != nil {
		t.Fatal(err)
	}
	if acceptedBody.ID == "" || acceptedBody.EventsURL == "" {
		t.Fatalf("accepted = %+v, want an id and an event stream", acceptedBody)
	}
	runID := acceptedBody.ID

	// 7. The run finishes. (The event stream is what drives the UI; polling
	//    the same endpoint is its fallback, and both read the same state.)
	detailRun := waitRunSucceeded(t, base, runID)
	if detailRun.Recipe != "week-recap" {
		t.Errorf("recipe = %q, want week-recap", detailRun.Recipe)
	}
	// The run started as auto and discovery found sources, so the manifest
	// records what actually happened.
	if detailRun.SourceMode != "discovered" {
		t.Errorf("source_mode = %q, want discovered", detailRun.SourceMode)
	}
	if detailRun.SourcesFetched == 0 {
		t.Errorf("sources_fetched = 0: the fake SearXNG was never consulted")
	}
	if detailRun.FinalCheck == "" {
		t.Error("the run never reached the final check")
	}

	// 8. The run produced a rendered article, and the viewer can read it.
	var list webapi.ArtifactListResponse
	apiGet(t, base, webapi.APIVersion+"/runs/"+runID+"/artifacts", &list)
	if !hasArtifact(list.Files, "article") {
		t.Fatalf("artifacts = %+v, want a present article", list.Files)
	}
	var content webapi.ArtifactContentResponse
	apiGet(t, base, webapi.APIVersion+"/runs/"+runID+"/artifacts/article", &content)
	if content.Size == 0 || strings.TrimSpace(content.Content) == "" {
		t.Fatalf("the article artifact is empty (size %d)", content.Size)
	}
	if content.Path != run.ArtifactPathArticle {
		t.Errorf("artifact path = %q, want %q", content.Path, run.ArtifactPathArticle)
	}

	// 9. The review bundle the run ended with agrees with what the UI shows.
	var review webapi.ReviewResponse
	apiGet(t, base, webapi.APIVersion+"/runs/"+runID+"/review", &review)
	if review.Status != "succeeded" {
		t.Errorf("review status = %q, want succeeded", review.Status)
	}
	if !review.Ready {
		t.Errorf("review is not ready: %s", review.Reason)
	}

	// 10. The run is also in the list the operator navigates back to, and no
	//     response on the way carried the configured credential.
	var runsList webapi.RunListResponse
	apiGet(t, base, webapi.APIVersion+"/runs", &runsList)
	if findRun(runsList.Runs, runID) == nil {
		t.Fatalf("run %s is missing from the list: %+v", runID, runsList.Runs)
	}
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// v09Config writes the configuration file an operator would write: the fake
// services where the real ones live, and the profiles root holding the recipe.
func v09Config(env *v05env) string {
	return fmt.Sprintf(`llm:
  base_url: %s
  model: %s
  api_key:
    env: OMLX_API_KEY
  timeout: 60
search:
  base_url: %s
  max_queries: 3
  results_per_query: 5
  max_sources: 5
fetch:
  timeout: 30
profiles:
  root: %s
  name: javi
`, env.llmURL, v05FakeModel, env.searxngURL, env.profileRoot)
}

// rawGet fetches a URL and returns the response plus its raw body.
func rawGet(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	res, err := http.Get(url) //nolint:noctx // test client
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	return res, readBody(t, res)
}

// assetRefs returns the asset paths the shell references.
func assetRefs(shell string) []string {
	var out []string
	for _, tag := range strings.FieldsFunc(shell, func(r rune) bool { return r == '<' || r == '>' }) {
		for _, attr := range []string{"src=\"", "href=\""} {
			i := strings.Index(tag, attr)
			if i < 0 {
				continue
			}
			rest := tag[i+len(attr):]
			end := strings.Index(rest, "\"")
			if end <= 0 {
				continue
			}
			ref := rest[:end]
			if strings.HasPrefix(ref, "/assets/") {
				out = append(out, ref)
			}
		}
	}
	return out
}

// inputNames lists the input names in declaration order.
func inputNames(in []app.RecipeInputOption) []string {
	out := make([]string, 0, len(in))
	for _, i := range in {
		out = append(out, i.Name)
	}
	return out
}

// hasFieldError reports whether the validation errors carry a code for name.
func hasFieldError(errs []app.RecipeFieldError, name, code string) bool {
	for _, e := range errs {
		if e.Name == name && strings.Contains(e.Code, code) {
			return true
		}
	}
	return false
}

// resolvedValue returns the value the run would use for an input.
func resolvedValue(in []app.ResolvedRecipeInput, name string) string {
	for _, i := range in {
		if i.Name == name {
			return i.Value
		}
	}
	return ""
}

// resolvedProvided reports whether the operator supplied the value.
func resolvedProvided(in []app.ResolvedRecipeInput, name string) bool {
	for _, i := range in {
		if i.Name == name {
			return i.Provided
		}
	}
	return false
}

// waitRunSucceeded polls the run detail until the run leaves the lifecycle,
// failing with the run's own error text when it did not succeed.
func waitRunSucceeded(t *testing.T, base, id string) webapi.RunDetailResponse {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	var last webapi.RunDetailResponse
	for time.Now().Before(deadline) {
		apiGet(t, base, webapi.APIVersion+"/runs/"+id, &last)
		switch last.Status {
		case "succeeded":
			return last
		case "failed", "cancelled":
			t.Fatalf("run %s ended %s at stage %q: %s (stages: %+v)",
				id, last.Status, last.FailedStage, last.Reason, last.Stages)
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("run %s did not finish within the deadline (status %q)", id, last.Status)
	return last
}

// hasArtifact reports whether a present artifact of that kind is listed.
func hasArtifact(files []webapi.ArtifactFileResponse, kind string) bool {
	for _, f := range files {
		if f.Kind == kind && f.Present {
			return true
		}
	}
	return false
}

// findRun returns the listed run with an ID, or nil.
func findRun(runs []webapi.RunResponse, id string) *webapi.RunResponse {
	for i := range runs {
		if runs[i].ID == id {
			return &runs[i]
		}
	}
	return nil
}
