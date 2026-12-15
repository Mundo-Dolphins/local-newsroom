package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/webapi"
)

// ---------------------------------------------------------------------------
// Issue #174: the read API served by `newsroom serve`.
// ---------------------------------------------------------------------------

// serveAPIFixture writes a profiles root with one author and one recipe
// declaring every input constraint, plus a server config pointing at it.
func serveAPIFixture(t *testing.T) (cfgPath string, profilesRoot string) {
	t.Helper()
	dir := t.TempDir()
	profilesRoot = filepath.Join(dir, "profiles")

	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(profilesRoot, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("authors/ana/style.md", "# ana\n")
	write("common/recipes/week-recap.yaml", `
schema: 0.6.0
id: week-recap
title: Week Recap
version: 1.0.0
output_format: thread
description: Weekly roundup.
inputs:
  - name: week
    type: week
    required: true
    description: NFL week number.
  - name: beat
    type: string
    default: dolphins
    choices: [dolphins, jets]
  - name: slug
    type: string
    pattern: "^[a-z0-9-]+$"
`)

	cfgPath = filepath.Join(dir, "newsroom.yaml")
	body := "profiles:\n  root: " + profilesRoot + "\n  name: ana\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgPath, profilesRoot
}

// startServe runs the real serve command against cfgPath with the default
// serve flags and returns the base URL plus a token ("" when none is
// configured). The server is stopped when the test ends.
func startServe(t *testing.T, cfgPath string, extraArgs ...string) (base, token string) {
	t.Helper()
	return startServeWithArgs(t, cfgPath, serveTestArgs(t), extraArgs...)
}

// startServeWithArgs is startServe with an explicit flag list, for the tests
// that need the server to point at a specific workspace or fake service.
func startServeWithArgs(t *testing.T, cfgPath string, flags []string, extraArgs ...string) (base, token string) {
	t.Helper()
	port := freePort(t)
	cfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pinned := filepath.Join(dir, "newsroom.yaml")
	if err := os.WriteFile(pinned, append(cfg, fmt.Sprintf("\nserver:\n  addr: 127.0.0.1:%d\n", port)...), 0o600); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	rootCmd.SetOut(&out)
	t.Cleanup(func() { rootCmd.SetOut(nil) })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	// The startup probe may already have drained done; remember what it saw so
	// the cleanup does not wait for a second send that can never come.
	var exited error
	exitedCh := make(chan struct{})
	go func() {
		exited = <-done
		close(exitedCh)
	}()
	resetAllCLIFlags(t)
	args := append(append([]string{"serve", "--config", pinned}, flags...), extraArgs...)
	rootCmd.SetArgs(args)
	go func() { done <- rootCmd.ExecuteContext(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-exitedCh:
		case <-time.After(15 * time.Second):
			t.Error("serve did not shut down")
		}
	})

	base = fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		res, err := http.Get(base + "/healthz") //nolint:noctx // probe
		if err == nil {
			_ = res.Body.Close()
			return base, token
		}
		select {
		case <-exitedCh:
			cancel()
			t.Fatalf("serve exited before answering: %v\noutput: %s", exited, out.String())
		default:
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	t.Fatalf("serve never answered /healthz on %s\noutput: %s", base, out.String())
	return "", ""
}

// apiGet fetches path and decodes the JSON body into dst.
func apiGet(t *testing.T, base, path string, dst any) *http.Response {
	t.Helper()
	res, err := http.Get(base + path) //nolint:noctx // test client
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(res.Body); err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	if dst != nil {
		if err := json.Unmarshal(buf.Bytes(), dst); err != nil {
			t.Fatalf("decoding %s (%s): %v", path, buf.String(), err)
		}
	}
	return res
}

// apiPost posts a JSON body, decodes the response into dst (when non-nil) and
// returns the response plus its raw body.
func apiPost(t *testing.T, base, path, body string, dst any) (*http.Response, string) {
	t.Helper()
	res, err := http.Post(base+path, "application/json", strings.NewReader(body)) //nolint:noctx // test client
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(res.Body); err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	if dst != nil {
		if err := json.Unmarshal(buf.Bytes(), dst); err != nil {
			t.Fatalf("decoding %s (%s): %v", path, buf.String(), err)
		}
	}
	return res, buf.String()
}

// TestServeReadAPIServesRecipesAndSchema is the end-to-end acceptance test
// for issue #174: the real serve command, a real config chain and a real HTTP
// client, exercising every read endpoint against a real recipe tree.
func TestServeReadAPIServesRecipesAndSchema(t *testing.T) {
	cfgPath, _ := serveAPIFixture(t)
	base, _ := startServe(t, cfgPath)

	// GET /api/v1/info
	var info webapi.InfoResponse
	res := apiGet(t, base, webapi.APIVersion+"/info", &info)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("info: status = %d", res.StatusCode)
	}
	if info.DefaultProfile != "ana" {
		t.Errorf("DefaultProfile = %q, want ana", info.DefaultProfile)
	}
	if len(info.Recipes) != 1 || info.Recipes[0].ID != "week-recap" {
		t.Errorf("Recipes = %+v, want week-recap", info.Recipes)
	}
	if !info.LLMConfigured && info.LLMBaseURL != "" {
		t.Errorf("LLM = %+v", info)
	}

	// GET /api/v1/profiles
	var profiles struct {
		Profiles []webapi.ProfileResponse `json:"profiles"`
	}
	apiGet(t, base, webapi.APIVersion+"/profiles", &profiles)
	if len(profiles.Profiles) != 1 || profiles.Profiles[0].Spec != "ana" {
		t.Errorf("Profiles = %+v, want ana", profiles.Profiles)
	}

	// GET /api/v1/recipes?profile=ana
	var list struct {
		Recipes []webapi.RecipeResponse `json:"recipes"`
	}
	apiGet(t, base, webapi.APIVersion+"/recipes?profile=ana", &list)
	if len(list.Recipes) != 1 || list.Recipes[0].OutputFormat != "thread" {
		t.Fatalf("Recipes = %+v", list.Recipes)
	}

	// GET /api/v1/recipes/week-recap: the ordered form schema.
	var detail struct {
		ID           string                 `json:"id"`
		Title        string                 `json:"title"`
		OutputFormat string                 `json:"output_format"`
		FormatLocked bool                   `json:"format_locked"`
		Author       string                 `json:"author"`
		Hash         string                 `json:"hash"`
		Inputs       []webapi.InputResponse `json:"inputs"`
	}
	apiGet(t, base, webapi.APIVersion+"/recipes/week-recap?profile=ana", &detail)
	if detail.ID != "week-recap" || detail.Title != "Week Recap" || !detail.FormatLocked {
		t.Errorf("detail = %+v", detail)
	}
	if detail.Author != "ana" || detail.Hash == "" {
		t.Errorf("detail provenance = %+v", detail)
	}
	if len(detail.Inputs) != 3 {
		t.Fatalf("Inputs = %+v, want the three declared inputs", detail.Inputs)
	}
	if detail.Inputs[0].Name != "week" || !detail.Inputs[0].Required {
		t.Errorf("Inputs[0] = %+v", detail.Inputs[0])
	}
	if detail.Inputs[1].Default != "dolphins" || len(detail.Inputs[1].Choices) != 2 {
		t.Errorf("Inputs[1] = %+v, want the default and the choices", detail.Inputs[1])
	}
	if detail.Inputs[2].Pattern != "^[a-z0-9-]+$" {
		t.Errorf("Inputs[2].Pattern = %q", detail.Inputs[2].Pattern)
	}

	// POST /api/v1/recipes/week-recap/validate: valid values.
	var ok struct {
		Valid  bool   `json:"valid"`
		Topic  string `json:"topic"`
		Format string `json:"format"`
	}
	res, _ = apiPost(t, base, webapi.APIVersion+"/recipes/week-recap/validate",
		`{"inputs":{"week":"7","beat":"jets","slug":"week-7"}}`, &ok)
	if res.StatusCode != http.StatusOK || !ok.Valid {
		t.Fatalf("validate: status = %d, body = %+v", res.StatusCode, ok)
	}
	if ok.Format != "thread" || !strings.HasPrefix(ok.Topic, "Week Recap") {
		t.Errorf("validate = %+v", ok)
	}

	// Invalid values: per-field errors keyed by input name.
	var bad struct {
		Valid  bool `json:"valid"`
		Errors []struct {
			Name    string `json:"name"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	apiPost(t, base, webapi.APIVersion+"/recipes/week-recap/validate",
		`{"inputs":{"week":"99","beat":"patriots","slug":"NOPE","typo":"x"}}`, &bad)
	if bad.Valid {
		t.Error("validate: Valid = true, want false")
	}
	codes := map[string]string{}
	for _, e := range bad.Errors {
		codes[e.Name] = e.Code
		if e.Message == "" {
			t.Errorf("error for %q has no message", e.Name)
		}
	}
	for name, want := range map[string]string{"week": "invalid", "beat": "invalid", "slug": "invalid", "typo": "unknown"} {
		if codes[name] != want {
			t.Errorf("code for %q = %q, want %q (%v)", name, codes[name], want, codes)
		}
	}

	// A missing recipe is a 404 with the error envelope.
	var missing struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	res = apiGet(t, base, webapi.APIVersion+"/recipes/no-such-recipe", &missing)
	if res.StatusCode != http.StatusNotFound || missing.Error.Code != "not_found" {
		t.Errorf("missing recipe: status = %d, envelope = %+v", res.StatusCode, missing.Error)
	}

	// Unversioned routes do not exist.
	res = apiGet(t, base, "/api/info", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("GET /api/info: status = %d, want 404", res.StatusCode)
	}
}

// TestServeReadAPIRequiresTheTokenWhenConfigured proves the API sits behind
// the same bearer gate as everything else, while /healthz stays open.
func TestServeReadAPIRequiresTheTokenWhenConfigured(t *testing.T) {
	cfgPath, _ := serveAPIFixture(t)
	// The token comes from the environment layer: server.token is an
	// environment reference (NEWSROOM_WEB_TOKEN), never a literal in the file.
	t.Setenv("NEWSROOM_WEB_TOKEN", "s3cr3t-token")

	base, _ := startServe(t, cfgPath)

	res, err := http.Get(base + webapi.APIVersion + "/info") //nolint:noctx // test client
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("GET %s/api/v1/info without a token: status = %d, want 401", base, res.StatusCode)
	}

	req, err := http.NewRequest(http.MethodGet, base+webapi.APIVersion+"/info", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer s3cr3t-token")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var info webapi.InfoResponse
	if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("with token: status = %d", res.StatusCode)
	}
	if info.DefaultProfile != "ana" {
		t.Errorf("DefaultProfile = %q, want ana", info.DefaultProfile)
	}
}
