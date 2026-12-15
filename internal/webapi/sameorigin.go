// Same-origin protection for the web API (issue #179).
//
// The server is a local tool: the browser that talks to it belongs to the same
// person, on the same machine. Anything else that can make this server accept
// a *state-changing* request is a third party — another tab, another site,
// another program on the machine guessing the port. Browsers add an
// `Origin` header to every cross-origin request and a `Sec-Fetch-Site` header
// to every fetch, which is enough to tell those apart without a session cookie
// or a CSRF token to manage.
//
// The rule is deliberately narrow and strict:
//
//   - safe methods (GET, HEAD, OPTIONS) are never blocked here — reading is
//     protected by the bearer token, not by origin;
//   - a state-changing request whose `Origin` does not match its own host is
//     refused (403);
//   - a state-changing request that says `Sec-Fetch-Site: cross-site` or
//     `same-site` is refused too. `same-site` matters: a different *port* on
//     the same host is a different origin, and a browser happily sends that
//     request with cookies and headers attached;
//   - a request that carries neither header is not refused: curl, the CLI and
//     other non-browser clients send neither, and they are not what this
//     protects against. The bearer token is their gate.
//
// The check is applied to every state-changing route of the API — which means
// every publication endpoint is covered, including the one that authorizes an
// external write.
package webapi

import (
	"net/http"
	"strings"
)

// codeForbidden is the error code of a request the server refuses on origin
// grounds.
const codeForbidden = "forbidden"

// safeMethods are the methods a browser may send cross-origin without any
// state change. GET and HEAD are idempotent by definition; OPTIONS is a
// preflight, which never carries a body.
var safeMethods = map[string]bool{
	http.MethodGet:     true,
	http.MethodHead:    true,
	http.MethodOptions: true,
}

// crossOriginReason reports whether a request must be refused, and why. The
// reason is written for an operator reading a log, not for an attacker.
func crossOriginReason(r *http.Request) (string, bool) {
	if safeMethods[r.Method] {
		return "", false
	}
	own := requestOrigin(r)

	// "null" is what a sandboxed iframe, a data: URL or a file:// page sends;
	// it is never this server's own origin, so it is refused like any other
	// foreign origin.
	if origin := r.Header.Get("Origin"); origin != "" && (origin == "null" || !strings.EqualFold(origin, own)) {
		return "a state-changing request from " + origin + " was refused: the API accepts requests from its own origin only", true
	}

	switch site := r.Header.Get("Sec-Fetch-Site"); site {
	case "":
		return "", false
	case "same-origin":
		return "", false
	case "none":
		// The user navigated here directly (a bookmark, an address bar). No
		// third party is driving the request.
		return "", false
	default:
		return "a state-changing request marked Sec-Fetch-Site: " + site + " was refused: the API accepts requests from its own origin only", true
	}
}

// requestOrigin is the origin this server was reached at, in the form an
// `Origin` header uses.
func requestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if fwd := r.Header.Get("X-Forwarded-Proto"); fwd != "" && r.TLS == nil {
		// A local reverse proxy is the only realistic source of this header,
		// and it is the operator's own configuration.
		scheme = strings.ToLower(strings.TrimSpace(strings.Split(fwd, ",")[0]))
	}
	if r.Host == "" {
		return scheme + "://" + r.URL.Host
	}
	return scheme + "://" + r.Host
}
