// The same-origin guard (issue #179): a browser tab from another site cannot
// make this server change anything — and above all cannot make it publish.
package webapi

import (
	"bytes"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// tlsState is a placeholder TLS state: requestOrigin only needs to know
// whether the request arrived over TLS.
var tlsState = tls.ConnectionState{}

// ownOrigin is the origin a same-origin request from the test server carries.
func ownOrigin(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	return srv.URL
}

// crossOriginPost posts a state-changing request with the given headers.
func crossOriginPost(t *testing.T, srv *httptest.Server, path string, headers map[string]string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(`{"confirm":true}`))
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := srv.Client().Do(req) //nolint:noctx // test client
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(res.Body); err != nil {
		t.Fatalf("reading the response: %v", err)
	}
	return res.StatusCode, buf.String()
}

// TestWriteRoutesRefuseACrossOriginRequest: the approval that authorizes an
// external write is refused when the browser says it came from elsewhere.
func TestWriteRoutesRefuseACrossOriginRequest(t *testing.T) {
	svc, pub := pubFixture(t)
	srv := newPubServer(t, svc, pub)

	cases := []struct {
		name    string
		headers map[string]string
	}{
		{"foreign Origin", map[string]string{"Origin": "https://evil.example"}},
		{"opaque Origin", map[string]string{"Origin": "null"}},
		{"cross-site fetch", map[string]string{"Sec-Fetch-Site": "cross-site"}},
		// A different port on the same host is a different origin.
		{"same-site fetch", map[string]string{"Sec-Fetch-Site": "same-site"}},
	}
	for _, tc := range cases {
		status, body := crossOriginPost(t, srv, "/api/v1/runs/run-1/publication/approve", tc.headers)
		if status != http.StatusForbidden {
			t.Errorf("%s: status = %d, want 403 (%s)", tc.name, status, body)
		}
		if got := decode[ErrorResponse](t, []byte(body)).Error.Code; got != codeForbidden {
			t.Errorf("%s: code = %q, want %q", tc.name, got, codeForbidden)
		}
		if len(pub.approvals) != 0 {
			t.Errorf("%s: a cross-origin request approved a publication", tc.name)
		}
	}
}

// TestWriteRoutesAcceptTheOwnOrigin: the guard must not break the app itself.
func TestWriteRoutesAcceptTheOwnOrigin(t *testing.T) {
	svc, pub := pubFixture(t)
	srv := newPubServer(t, svc, pub)

	status, body := crossOriginPost(t, srv, "/api/v1/runs/run-1/publication/approve", map[string]string{
		"Origin":         ownOrigin(t, srv),
		"Sec-Fetch-Site": "same-origin",
	})
	if status != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", status, body)
	}
	if len(pub.approvals) != 1 {
		t.Error("the same-origin approval did not reach the service")
	}

	// A client that sends neither header (curl, the CLI, a test) is not a
	// cross-origin attack; it still has to pass the bearer token.
	status, body = crossOriginPost(t, srv, "/api/v1/runs/run-1/publication/approve", nil)
	if status != http.StatusAccepted {
		t.Errorf("status without origin headers = %d, want 202 (%s)", status, body)
	}

	// A direct navigation ("none") is the operator in the address bar.
	status, _ = crossOriginPost(t, srv, "/api/v1/runs/run-1/publication/cancel", map[string]string{
		"Sec-Fetch-Site": "none",
	})
	if status != http.StatusConflict {
		// 409, not 403: the guard let it through and the route answered.
		t.Errorf("status for Sec-Fetch-Site: none = %d, want the route's own answer", status)
	}
}

// TestReadsAreNotGuardedByOrigin keeps the guard off the read path: reading a
// run from another origin is the bearer token's problem, not this one's.
func TestReadsAreNotGuardedByOrigin(t *testing.T) {
	svc, pub := pubFixture(t)
	srv := newPubServer(t, svc, pub)

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/runs/run-1/review", nil)
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	res, err := srv.Client().Do(req) //nolint:noctx // test client
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	if res.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200: a read is not a state change", res.StatusCode)
	}
}

// TestCrossOriginReason covers the policy directly, including the cases the
// HTTP tests cannot express.
func TestCrossOriginReason(t *testing.T) {
	req := func(method string, headers map[string]string) *http.Request {
		r := httptest.NewRequest(method, "/api/v1/runs/run-1/publication/approve", nil)
		r.Host = "127.0.0.1:8787"
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		return r
	}

	cases := []struct {
		name    string
		req     *http.Request
		blocked bool
	}{
		{"a safe method is never blocked", req(http.MethodGet, map[string]string{"Origin": "https://evil.example"}), false},
		{"a head request is never blocked", req(http.MethodHead, map[string]string{"Sec-Fetch-Site": "cross-site"}), false},
		{"own origin", req(http.MethodPost, map[string]string{"Origin": "http://127.0.0.1:8787"}), false},
		{"own origin, different case", req(http.MethodPost, map[string]string{"Origin": "HTTP://127.0.0.1:8787"}), false},
		{"no headers", req(http.MethodPost, nil), false},
		{"foreign origin", req(http.MethodPost, map[string]string{"Origin": "https://evil.example"}), true},
		{"opaque origin", req(http.MethodPost, map[string]string{"Origin": "null"}), true},
		{"same-site", req(http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-site"}), true},
		{"cross-site", req(http.MethodPost, map[string]string{"Sec-Fetch-Site": "cross-site"}), true},
		{"same-origin is allowed", req(http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-origin"}), false},
		{"a direct navigation is allowed", req(http.MethodPost, map[string]string{"Sec-Fetch-Site": "none"}), false},
	}
	for _, tc := range cases {
		_, blocked := crossOriginReason(tc.req)
		if blocked != tc.blocked {
			t.Errorf("%s: blocked = %v, want %v", tc.name, blocked, tc.blocked)
		}
	}
}

// TestRequestOriginIsWhatABrowserSends pins the comparison target.
func TestRequestOriginIsWhatABrowserSends(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-1/publication/approve", nil)
	r.Host = "127.0.0.1:8787"
	if got := requestOrigin(r); got != "http://127.0.0.1:8787" {
		t.Errorf("origin = %q", got)
	}

	r = httptest.NewRequest(http.MethodPost, "/", nil)
	r.Host = "localhost:8787"
	r.TLS = &tlsState
	if got := requestOrigin(r); got != "https://localhost:8787" {
		t.Errorf("tls origin = %q", got)
	}

	r = httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	if got := requestOrigin(r); got != "https://example.com" {
		t.Errorf("proxied origin = %q, want the proxy's scheme", got)
	}
}
