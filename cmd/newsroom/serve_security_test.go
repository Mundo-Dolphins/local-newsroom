package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/webapi"
)

// The security surface of the served command (issue #180): the Host allowlist,
// the response headers, and the rule that no endpoint ever answers with a
// credential.
//
// These drive the real `newsroom serve` — configuration resolution, the bind
// policy, a real listener and a real HTTP client — because the threat under
// test is a browser pointed at the server by something else, and that threat
// only exists end to end.

const (
	// The environment variables the fixture config points at. Their values
	// are what must never reach a response.
	secretEnvLLM      = "NEWSROOM_TEST_LLM_KEY"
	secretEnvSearch   = "NEWSROOM_TEST_SEARCH_KEY"
	secretEnvEmbed    = "NEWSROOM_TEST_EMBED_KEY"
	secretEnvWebToken = "NEWSROOM_TEST_WEB_TOKEN"

	// fixtureLLMPass is a credential hidden inside the LLM base URL: a URL
	// can carry user:password@host, and that must not reach a response either.
	fixtureLLMPass = "fixture-url-password"
)

// securityFixture starts the real serve command over a throwaway workspace and
// a config whose credentials come from the environment. It returns the base
// URL, the bearer token and the values that must never appear in a response.
func securityFixture(t *testing.T) (base, token string, secrets []string) {
	t.Helper()
	port := freePort(t)
	cfgPath := filepath.Join(t.TempDir(), "newsroom.yaml")
	cfg := fmt.Sprintf(`llm:
  base_url: https://fixture-user:%s@llm.example.test/v1
  model: test-model
  api_key:
    env: %s
search:
  api_key:
    env: %s
embedding:
  api_key:
    env: %s
server:
  addr: 127.0.0.1:%d
  token:
    env: %s
`, fixtureLLMPass, secretEnvLLM, secretEnvSearch, secretEnvEmbed, port, secretEnvWebToken)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(secretEnvLLM, "sk-llm-fixture-value")
	t.Setenv(secretEnvSearch, "search-fixture-value")
	t.Setenv(secretEnvEmbed, "embed-fixture-value")
	t.Setenv(secretEnvWebToken, "web-fixture-token")

	base = startServeSecured(t, cfgPath, port)
	return base, "web-fixture-token", []string{
		"sk-llm-fixture-value", "search-fixture-value", "embed-fixture-value",
		"web-fixture-token", fixtureLLMPass, secretEnvLLM, secretEnvSearch, secretEnvEmbed,
	}
}

// startServeSecured starts the serve command in the background against a
// config that already names its own address — the shared helper in
// serve_api_test.go appends a server: block of its own, which these fixtures
// cannot carry — and returns the base URL. The server stops when the test ends.
func startServeSecured(t *testing.T, cfgPath string, port int, extraArgs ...string) string {
	t.Helper()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	resetAllCLIFlags(t)
	args := append([]string{"serve", "--config", cfgPath}, extraArgs...)
	rootCmd.SetArgs(append(args, serveTestArgs(t)...))
	done := make(chan error, 1)
	go func() { done <- rootCmd.ExecuteContext(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("serve did not shut down")
		}
	})

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(base + "/healthz") //nolint:noctx // probe
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			return base
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the server never answered on %s", base)
	return ""
}

// getWithHost performs a GET against url with an explicit Host header.
func getWithHost(t *testing.T, url, host string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", http.MethodGet, url, err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading the body: %v", err)
	}
	_ = resp.Body.Close()
	return resp, string(body)
}

// TestServeRefusesAForeignHost is the DNS-rebinding test: the browser reaches
// the loopback address, but the Host header names a domain the server does not
// own. Answering it would hand that page a same-origin API it can read.
func TestServeRefusesAForeignHost(t *testing.T) {
	base, _, _ := securityFixture(t)

	// The server's own address is answered — with a 401, because the fixture
	// configures a token this request does not carry. The point is that the
	// Host passed the check.
	resp, body := getWithHost(t, base+"/api/v1/info", hostOf(base))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("own host: status = %d, want 401 (%s)", resp.StatusCode, body)
	}

	// A Host the server does not serve is refused, whatever the path, and
	// before the token gate is consulted. An empty Host is refused too, but
	// the Go client rewrites it into the URL's own host, so that case is
	// covered at the middleware (TestHostPolicyNamesAndPorts).
	for _, host := range []string{"evil.example", "127.0.0.1.evil.example", "newsroom.lan"} {
		for _, path := range []string{"/api/v1/info", "/", "/healthz"} {
			resp, body := getWithHost(t, base+path, host)
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("Host %q on %s: status = %d, want 403 (%s)", host, path, resp.StatusCode, body)
				continue
			}
			if !strings.Contains(body, "host") {
				t.Errorf("Host %q on %s: the refusal does not say what was wrong: %s", host, path, body)
			}
		}
	}
}

// TestServeAnswersAnAllowedHost proves --allowed-host widens the allowlist and
// nothing else: the name it lists is answered, a neighbour is not.
func TestServeAnswersAnAllowedHost(t *testing.T) {
	port := freePort(t)
	cfgPath := filepath.Join(t.TempDir(), "newsroom.yaml")
	if err := os.WriteFile(cfgPath, []byte(fmt.Sprintf("server:\n  addr: 127.0.0.1:%d\n", port)), 0o600); err != nil {
		t.Fatal(err)
	}
	base := startServeSecured(t, cfgPath, port, "--allowed-host", "newsroom.local")

	resp, _ := getWithHost(t, base+"/healthz", "newsroom.local")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("an allowed Host: status = %d, want 200", resp.StatusCode)
	}
	resp, _ = getWithHost(t, base+"/healthz", "newsroom.online")
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("a Host that was not allowed: status = %d, want 403", resp.StatusCode)
	}
}

// TestServeSecurityHeadersOnEveryResponse: the health check, the single-page
// application and the API all carry the same policy, and the shell it protects
// has nothing inline in it — a CSP that has to be loosened to work is not a
// CSP.
func TestServeSecurityHeadersOnEveryResponse(t *testing.T) {
	base, token, _ := securityFixture(t)

	for _, path := range []string{"/healthz", "/", "/api/v1/info", "/runs/run-1/review"} {
		req, err := http.NewRequest(http.MethodGet, base+path, nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		_ = resp.Body.Close()

		if got := resp.Header.Get("Content-Security-Policy"); got == "" {
			t.Errorf("%s: no Content-Security-Policy", path)
		}
		if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("%s: Referrer-Policy = %q", path, got)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q", path, got)
		}
		if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s: X-Frame-Options = %q", path, got)
		}
		if path == "/" {
			assertNoInlineCode(t, string(body), "<script")
			assertNoInlineCode(t, string(body), "<style")
		}
	}
}

// assertNoInlineCode fails when the shell carries an inline script or style
// element, either of which would force the CSP to allow inline code.
func assertNoInlineCode(t *testing.T, html, tag string) {
	t.Helper()
	for i, piece := range strings.Split(html, tag) {
		if i == 0 {
			continue // the text before the first occurrence of the tag
		}
		if !strings.Contains(openTag(piece), "src=") {
			t.Errorf("the shell carries inline %s code, which the CSP cannot allow", tag)
			return
		}
	}
}

// openTag returns the text up to the end of the opening tag it starts inside.
func openTag(s string) string {
	if i := strings.Index(s, ">"); i >= 0 {
		return s[:i]
	}
	return s
}

// TestServeNeverReturnsACredential walks the API and asserts that no response
// carries a configured credential — the acceptance criterion of issue #180.
func TestServeNeverReturnsACredential(t *testing.T) {
	base, token, secrets := securityFixture(t)

	paths := []string{
		"/api/v1/info",
		"/api/v1/profiles",
		"/api/v1/recipes",
		"/api/v1/recipes/week-recap",
		"/api/v1/runs",
		"/api/v1/runs/run-1",
		"/api/v1/runs/run-1/artifacts",
		"/api/v1/runs/run-1/artifacts/article",
		"/api/v1/runs/run-1/review",
		"/api/v1/runs/run-1/publication",
		"/no-such-page",
	}
	for _, path := range paths {
		_, body := authorizedGet(t, base+path, token)
		assertNoSecrets(t, path, body, secrets)
	}

	// A write endpoint is covered too: a rejected request says what is wrong
	// with the *request*, never with the configuration.
	req, err := http.NewRequest(http.MethodPost, base+"/api/v1/runs", strings.NewReader(`{"topic":"secrets"}`))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/v1/runs: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading the body: %v", err)
	}
	_ = resp.Body.Close()
	assertNoSecrets(t, "POST /api/v1/runs", string(body), secrets)
}

// authorizedGet performs an authenticated GET and returns the response with its
// body already read.
func authorizedGet(t *testing.T, url, token string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", url, err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading the body: %v", err)
	}
	_ = resp.Body.Close()
	return resp, string(body)
}

// assertNoSecrets fails when a response body carries any of the configured
// credentials, or names the environment variables that hold them.
func assertNoSecrets(t *testing.T, what, body string, secrets []string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(body, secret) {
			t.Errorf("%s returns a configured credential (%q)", what, secret)
		}
	}
}

// TestServeTokenGateCarriesTheSecurityHeaders: even the refusal of an
// unauthorised request is served under the policy.
func TestServeTokenGateCarriesTheSecurityHeaders(t *testing.T) {
	base, _, _ := securityFixture(t)

	resp, err := http.Get(base + "/api/v1/info") // #nosec G107 -- the address under test
	if err != nil {
		t.Fatalf("GET info: %v", err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatalf("reading the body: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Security-Policy"); got == "" {
		t.Error("a 401 carries no Content-Security-Policy")
	}
	if got := resp.Header.Get("WWW-Authenticate"); !strings.HasPrefix(got, "Bearer ") {
		t.Errorf("WWW-Authenticate = %q", got)
	}
}

// TestServeHostPolicy covers the allowlist the command builds: the loopback
// names, the address it bound, the address it was configured to bind and
// whatever --allowed-host named — and nothing an attacker could rebind.
func TestServeHostPolicy(t *testing.T) {
	for _, host := range []string{"127.0.0.1:8787", "localhost:8787", "[::1]:8787"} {
		if !webapi.DefaultHostPolicy().Allows(host) {
			t.Errorf("the default policy refuses %q", host)
		}
	}

	// A wildcard bind contributes no host of its own, so the loopback names
	// and the named extra are what remains.
	p := serveHostPolicy("0.0.0.0:8787", "0.0.0.0:8787", []string{"newsroom.local"})
	if !p.Allows("127.0.0.1:8787") {
		t.Error("a wildcard bind must still answer the loopback names")
	}
	if !p.Allows("newsroom.local") {
		t.Error("--allowed-host did not widen the allowlist")
	}
	if p.Allows("evil.example") {
		t.Error("a wildcard bind answers an arbitrary Host")
	}

	// A bound address answers itself.
	p = serveHostPolicy("192.168.1.5:8787", "192.168.1.5:8787", nil)
	if !p.Allows("192.168.1.5:8787") {
		t.Error("the bound address must be answered")
	}
	if p.Allows("evil.example") {
		t.Error("an unrelated Host is answered")
	}
}

// hostOf returns the host:port part of a base URL.
func hostOf(base string) string {
	return strings.TrimPrefix(base, "http://")
}
