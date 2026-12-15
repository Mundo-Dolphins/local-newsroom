package webapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The security policy of issue #180: the Host allowlist, the response headers
// and the request-body bound. Each test here names the threat it stands
// against.

func TestForeignHostIsRefused(t *testing.T) {
	// DNS rebinding: the victim's browser reaches 127.0.0.1, but the Host
	// header still names the attacker's domain because that is the page they
	// were on. Answering it would hand that page a same-origin API.
	srv := httptest.NewServer(Security(SecurityPolicy{Hosts: DefaultHostPolicy()}, Handler(baseService())))
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + APIVersion + "/info")
	if err != nil {
		t.Fatalf("GET info: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("own host: status = %d, want 200", resp.StatusCode)
	}

	req, err := http.NewRequest(http.MethodGet, srv.URL+APIVersion+"/info", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Host = "evil.example"
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET info with a foreign Host: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("foreign host: status = %d, want 403", resp.StatusCode)
	}
	if got := decode[ErrorResponse](t, mustBody(t, resp)).Error.Code; got != codeForbidden {
		t.Errorf("code = %q, want %q", got, codeForbidden)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("a refused request must still carry the security headers, got %q", got)
	}
}

func TestHostPolicyNamesAndPorts(t *testing.T) {
	p := NewHostPolicy("127.0.0.1", "::1", "LocalHost", "newsroom.local:8787")
	for _, host := range []string{
		"127.0.0.1:8787", "localhost:8787", "LOCALHOST", "[::1]:8787", "newsroom.local", "newsroom.local:8787",
	} {
		if !p.Allows(host) {
			t.Errorf("Allows(%q) = false, want true", host)
		}
	}
	for _, host := range []string{"evil.example", "127.0.0.1.evil.example", "", "newsroom.lan"} {
		if p.Allows(host) {
			t.Errorf("Allows(%q) = true, want false", host)
		}
	}
	// A request with no Host at all cannot be told apart from a rebind.
	r := httptest.NewRequest(http.MethodGet, APIVersion+"/info", nil)
	r.Host = ""
	if p.allowsRequest(r) {
		t.Error("an empty Host must be refused")
	}
}

func TestHostPolicyWithoutHostsIsOpen(t *testing.T) {
	// An empty policy means the caller has said the surface is open; the
	// zero value must not refuse everything by accident.
	open := HostPolicy{}
	if !open.Allows("anything.example") {
		t.Error("an empty policy must allow any Host")
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	srv := httptest.NewServer(Security(SecurityPolicy{Hosts: DefaultHostPolicy()}, Handler(baseService())))
	t.Cleanup(srv.Close)

	for _, path := range []string{APIVersion + "/info", APIVersion + "/runs", "/no-such-page"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()

		if got := resp.Header.Get("Content-Security-Policy"); got != contentSecurityPolicy {
			t.Errorf("%s: CSP = %q", path, got)
		}
		if got := resp.Header.Get("Referrer-Policy"); got != referrerPolicy {
			t.Errorf("%s: Referrer-Policy = %q", path, got)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q", path, got)
		}
		if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s: X-Frame-Options = %q", path, got)
		}
		// The policy must not ask for anything off-origin, and must not open
		// the door to inline script.
		for _, forbidden := range []string{"unsafe-inline", "unsafe-eval", "http://", "https://", "//cdn"} {
			if strings.Contains(contentSecurityPolicy, forbidden) {
				t.Errorf("the CSP contains %q", forbidden)
			}
		}
	}
}

func TestOverlongBodyIsRefused(t *testing.T) {
	// A declared Content-Length over the bound is refused before a handler
	// runs, so the server never reads it.
	var reached bool
	h := Security(SecurityPolicy{Hosts: DefaultHostPolicy()}, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			reached = true
			w.WriteHeader(http.StatusOK)
		},
	))
	req := httptest.NewRequest(http.MethodPost, APIVersion+"/runs", strings.NewReader(`{"topic":"x"}`))
	req.Host = "127.0.0.1:8787"
	req.ContentLength = DefaultMaxBodyBytes + 1
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if reached {
		t.Error("an overlong body reached the handler")
	}
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want 413", rec.Code)
	}
	if got := decode[ErrorResponse](t, rec.Body.Bytes()).Error.Code; got != codeTooLarge {
		t.Errorf("code = %q, want %q", got, codeTooLarge)
	}
}

func TestOversizedBodyIsRefusedByTheDecoder(t *testing.T) {
	// No declared length: the bound still holds. The handler reports it,
	// because only the handler knows it read the whole body.
	srv := newServer(t, baseService())
	body := strings.Repeat("x", DefaultMaxBodyBytes+4096)
	res, err := srv.Client().Post(srv.URL+APIVersion+"/recipes/week-recap/validate", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want 413", res.StatusCode)
	}
	if got := decode[ErrorResponse](t, mustBody(t, res)).Error.Code; got != codeTooLarge {
		t.Errorf("code = %q, want %q", got, codeTooLarge)
	}
}

func TestStreamBoundIsEnforced(t *testing.T) {
	s := &server{svc: baseService(), sseInterval: time.Millisecond}
	s.streams = make(chan struct{}, 1)

	release, ok := s.acquireStream()
	if !ok {
		t.Fatal("the first stream was refused")
	}
	if _, ok := s.acquireStream(); ok {
		t.Error("the second stream was admitted past the bound of 1")
	}
	release()
	release() // releasing twice must not free a slot that was never taken
	if _, ok := s.acquireStream(); !ok {
		t.Error("a released slot was not reused")
	}
}

// TestEventStreamBoundAnswersTooManyRequests: a server holds a bounded number
// of streams, so a client that opens connections and never reads cannot pin
// it. The refusal says when to come back.
func TestEventStreamBoundAnswersTooManyRequests(t *testing.T) {
	s := &server{svc: baseService(), sseInterval: 5 * time.Millisecond}
	mux := http.NewServeMux()
	s.mount(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// Occupy every slot the server has.
	slots := s.streamSlot()
	for i := 0; i < cap(slots); i++ {
		slots <- struct{}{}
	}

	res, body := get(t, srv, APIVersion+"/runs/run-20250615T120000Z-aabbccddeeff/events")
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 (%s)", res.StatusCode, body)
	}
	if got := decode[ErrorResponse](t, body).Error.Code; got != codeTooManyRequests {
		t.Errorf("code = %q, want %q", got, codeTooManyRequests)
	}
	if got := res.Header.Get("Retry-After"); got == "" {
		t.Error("the refusal carries no Retry-After")
	}
}

func TestDefaultStreamBound(t *testing.T) {
	s := &server{}
	if got := s.maxStreams(); got != DefaultMaxStreams {
		t.Errorf("maxStreams() = %d, want %d", got, DefaultMaxStreams)
	}
}

// mustBody reads a response body, failing the test when it cannot be read.
func mustBody(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading the body: %v", err)
	}
	return body
}
