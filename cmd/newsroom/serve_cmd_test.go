package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/webapi"
)

func TestValidateServePolicy(t *testing.T) {
	tests := []struct {
		name        string
		addr        string
		allowRemote bool
		hasToken    bool
		wantErr     bool
	}{
		{name: "default loopback", addr: "127.0.0.1:8787"},
		{name: "localhost", addr: "localhost:8787"},
		{name: "ipv6 loopback", addr: "[::1]:8787"},
		{name: "loopback ignores allow-remote", addr: "127.0.0.1:9", allowRemote: true, hasToken: true},
		{name: "wildcard needs allow-remote", addr: "0.0.0.0:8787", wantErr: true},
		{name: "empty host needs allow-remote", addr: ":8787", wantErr: true},
		{name: "lan address needs allow-remote", addr: "192.168.1.10:8787", wantErr: true},
		{name: "allow-remote without token refused", addr: "0.0.0.0:8787", allowRemote: true, wantErr: true},
		{name: "allow-remote with token accepted", addr: "0.0.0.0:8787", allowRemote: true, hasToken: true},
		{name: "invalid address is not loopback", addr: "not-an-address", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateServePolicy(tc.addr, tc.allowRemote, tc.hasToken)
			if tc.wantErr && err == nil {
				t.Errorf("validateServePolicy(%q, allowRemote=%v, token=%v) = nil, want error", tc.addr, tc.allowRemote, tc.hasToken)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("validateServePolicy(%q, ...) = %v, want nil", tc.addr, err)
			}
		})
	}
}

func TestIsLoopbackAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8787": true,
		"127.9.0.1:80":   true,
		"[::1]:80":       true,
		"localhost:80":   true,
		"0.0.0.0:80":     false,
		":80":            false,
		"192.168.0.5:80": false,
		"garbage":        false,
	} {
		if got := isLoopbackAddr(addr); got != want {
			t.Errorf("isLoopbackAddr(%q) = %v, want %v", addr, got, want)
		}
	}
}

// serveTestApp builds an app service over a throwaway workspace root.
// mustServeHandler builds the HTTP surface, failing the test when the embedded
// web UI cannot be loaded (it is embedded, so that is a build-time problem).
func mustServeHandler(t *testing.T, a *app.App, token string) http.Handler {
	t.Helper()
	return mustServeSessionHandler(t, &tuiApp{App: a}, token)
}

// mustServeSessionHandler builds the HTTP surface over an existing session. A
// test that has to observe the session's own state (an in-flight publication
// cycle, above all) must hand the handler the same session it holds.
func mustServeSessionHandler(t *testing.T, session *tuiApp, token string) http.Handler {
	t.Helper()
	h, err := serveHandler(session, token, webapi.DefaultHostPolicy())
	if err != nil {
		t.Fatalf("serveHandler: %v", err)
	}
	return h
}

func serveTestApp(t *testing.T) *app.App {
	t.Helper()
	a, err := app.New(app.Options{Config: appConfig, WorkspaceRoot: t.TempDir(), WorkspaceName: "serve-test"})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	return a
}

func TestServeHandlerHealthz(t *testing.T) {
	h := mustServeHandler(t, serveTestApp(t), "")
	ln := mustListen(t)
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	resp, err := http.Get("http://" + ln.Addr().String() + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decoding body: %v", err)
	}
	if body["status"] != "ok" {
		t.Errorf("body = %v, want {status: ok}", body)
	}
}

func TestServeHandlerTokenGate(t *testing.T) {
	h := mustServeHandler(t, serveTestApp(t), "s3cret-token")
	ln := mustListen(t)
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	base := "http://" + ln.Addr().String()

	// /healthz stays open (liveness probes carry no credentials).
	resp, err := http.Get(base + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("unauthenticated /healthz = %d, want 200", resp.StatusCode)
	}

	// Other paths require the bearer token.
	resp, err = http.Get(base + "/api/anything")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("unauthenticated /api/anything = %d, want 401", resp.StatusCode)
	}

	// A wrong token is refused too (constant-time compare, same 401).
	req, _ := http.NewRequest(http.MethodGet, base+"/api/anything", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong-token /api/anything = %d, want 401", resp.StatusCode)
	}

	// A bare scheme without the "Bearer " prefix is refused.
	req, _ = http.NewRequest(http.MethodGet, base+"/api/anything", nil)
	req.Header.Set("Authorization", "s3cret-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("scheme-less /api/anything = %d, want 401", resp.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodGet, base+"/api/anything", nil)
	req.Header.Set("Authorization", "Bearer s3cret-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		// The route does not exist yet (#174 adds the API), but it must not
		// be a 401: the token gate let it through.
		t.Errorf("authorized /api/anything = %d, want the mux's own answer (not 401)", resp.StatusCode)
	}
}

// TestServeUntilSignal covers the SIGINT/SIGTERM path: the server answers
// while running, then a cancelled context drains HTTP and stops the service
// without an error.
func TestServeUntilSignal(t *testing.T) {
	a := serveTestApp(t)
	h := mustServeHandler(t, a, "")
	ln := mustListen(t)
	base := "http://" + ln.Addr().String()

	ctx, cancel := context.WithCancel(context.Background())
	var logs strings.Builder
	done := make(chan error, 1)
	go func() { done <- serveUntilSignal(ctx, ln, h, &tuiApp{App: a}, &logs) }()

	// The server answers while running.
	resp, err := http.Get(base + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}

	// Shutdown mirrors doServe's SIGINT/SIGTERM path: drain HTTP, cancel any
	// in-flight run, wait for it to record as cancelled.
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serveUntilSignal: %v", err)
	}

	if _, err := http.Get(base + "/healthz"); err == nil {
		t.Error("server still answers after shutdown")
	}
	if strings.Contains(logs.String(), "warning") {
		t.Errorf("unexpected warnings: %s", logs.String())
	}
}

// mustListen binds an ephemeral loopback port for the tests.
func mustListen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	return ln
}

// serveTestArgs returns the serve flags every test passes on the command
// line, pointed at a throwaway workspace root. The listen address is passed
// separately: resetAllCLIFlags clears every flag before each Execute, so the
// bound variables must not be set directly.
func serveTestArgs(t *testing.T) []string {
	t.Helper()
	return []string{"--workspace-root", t.TempDir(), "--workspace", "serve-cli-test"}
}

// freePort binds an ephemeral loopback port and returns its number, closing
// the listener again so the caller can hand the port to the server under
// test.
func freePort(t *testing.T) int {
	t.Helper()
	ln := mustListen(t)
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("closing probe listener: %v", err)
	}
	return port
}

// TestServeCommandEndToEnd drives the real serve path — configuration
// resolution, the bind policy, the shared application service, a real
// listener and a real HTTP client — and asserts that /healthz answers while
// the server runs and stops after the shutdown signal.
func TestServeCommandEndToEnd(t *testing.T) {
	port := freePort(t)
	dir := t.TempDir()
	cfgPath := dir + "/newsroom.yaml"
	if err := os.WriteFile(cfgPath, []byte(fmt.Sprintf("server:\n  addr: 127.0.0.1:%d\n", port)), 0o600); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	rootCmd.SetOut(&out)
	t.Cleanup(func() { rootCmd.SetOut(nil) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resetAllCLIFlags(t)
	rootCmd.SetArgs(append([]string{"serve", "--config", cfgPath}, serveTestArgs(t)...))

	done := make(chan error, 1)
	go func() { done <- rootCmd.ExecuteContext(ctx) }()

	// The server must answer /healthz on the configured address.
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	var resp *http.Response
	var err error
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err = http.Get(base + "/healthz")
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		cancel()
		t.Fatalf("GET %s/healthz: %v", base, err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		t.Errorf("status = %d, want 200", resp.StatusCode)
	} else {
		var body map[string]string
		if derr := json.NewDecoder(resp.Body).Decode(&body); derr != nil {
			t.Errorf("decoding /healthz: %v", derr)
		}
		_ = resp.Body.Close()
		if body["status"] != "ok" {
			t.Errorf("body = %v, want {status: ok}", body)
		}
	}

	// SIGINT/SIGTERM equivalent: cancel and expect a clean shutdown.
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serve: %v", err)
	}
	if !strings.Contains(out.String(), "/healthz") && !strings.Contains(out.String(), "listening") {
		t.Errorf("startup output = %q, want it to report the listening address", out.String())
	}
	if strings.Contains(out.String(), "newsroom serve: stopped") == false {
		t.Errorf("startup output = %q, want a stop line", out.String())
	}
	if _, err := http.Get(base + "/healthz"); err == nil {
		t.Error("server still answers after shutdown")
	}
}

// TestDoServeRefusesNonLoopbackWithoutAllowRemote proves the bind policy is
// enforced before anything is opened: a non-loopback address is refused
// without --allow-remote, and still refused with it when no token exists.
func TestDoServeRefusesNonLoopbackWithoutAllowRemote(t *testing.T) {
	err := runCommand(t, append([]string{"serve", "--addr", "0.0.0.0:8790"}, serveTestArgs(t)...)...)
	if err == nil {
		t.Fatal("serve on 0.0.0.0 without --allow-remote succeeded, want an error")
	}
	if !strings.Contains(err.Error(), "--allow-remote") {
		t.Errorf("error = %v, want it to mention --allow-remote", err)
	}

	// With the flag but no token configured, the bind is still refused.
	sf.allowRemote = true
	err = runCommand(t, append([]string{"serve", "--addr", "0.0.0.0:8790"}, serveTestArgs(t)...)...)
	if err == nil {
		t.Fatal("serve on 0.0.0.0 with --allow-remote and no token succeeded, want an error")
	}
	if !strings.Contains(err.Error(), "token") {
		t.Errorf("error = %v, want it to mention the token requirement", err)
	}
}

// TestDoServeRefusesLiteralToken proves a secret written literally into the
// config file never reaches the server: loading fails at config time.
func TestDoServeRefusesLiteralToken(t *testing.T) {
	dir := t.TempDir()
	cfgPath := dir + "/newsroom.yaml"
	if err := os.WriteFile(cfgPath, []byte("server:\n  token: literal-web-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := runCommand(t, append([]string{"serve", "--config", cfgPath, "--addr", "127.0.0.1:0"}, serveTestArgs(t)...)...)
	if err == nil {
		t.Fatal("serve with a literal server.token succeeded, want an error")
	}
	if strings.Contains(err.Error(), "literal-web-token") {
		t.Errorf("error leaks the secret: %v", err)
	}
}

func TestServerSettingsResolution(t *testing.T) {
	dir := t.TempDir()
	cfgPath := dir + "/newsroom.yaml"
	writeFileForServeTest(t, cfgPath, "server:\n  addr: 127.0.0.1:9100\n  token:\n    env: NEWSROOM_WEB_TOKEN\n")

	f, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("loading config: %v", err)
	}
	cfg := config.New(f, cfgPath)
	t.Setenv("NEWSROOM_WEB_TOKEN", "file-token")

	addr, src, err := cfg.Resolve(config.SettingServerAddr, config.Override{})
	if err != nil {
		t.Fatalf("resolving server.addr: %v", err)
	}
	if addr != "127.0.0.1:9100" || src != "config" {
		t.Errorf("server.addr = %q (%s), want 127.0.0.1:9100 (config)", addr, src)
	}
	token, src, err := cfg.Resolve(config.SettingServerToken, config.Override{})
	if err != nil {
		t.Fatalf("resolving server.token: %v", err)
	}
	if token != "file-token" || !strings.Contains(src, "NEWSROOM_WEB_TOKEN") {
		t.Errorf("server.token = %q (%s), want the referenced env value", token, src)
	}
	// The effective output must never print the secret.
	for _, e := range cfg.Effective(nil) {
		if e.Key == config.SettingServerToken {
			if strings.Contains(e.Value, "file-token") {
				t.Errorf("effective server.token leaks the secret: %q", e.Value)
			}
		}
	}
}

func TestServeAddrDefault(t *testing.T) {
	cfg := config.New(nil, "")
	addr, src, err := cfg.Resolve(config.SettingServerAddr, config.Override{})
	if err != nil {
		t.Fatalf("resolving: %v", err)
	}
	if addr != "127.0.0.1:8787" || src != "default" {
		t.Errorf("default server.addr = %q (%s), want 127.0.0.1:8787 (default)", addr, src)
	}
}

func writeFileForServeTest(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
}
