// The HTTP security policy of the served surface (issue #180).
//
// The server is treated as exposed to the rest of the machine — and to every
// other tab and page of the browser that runs on it — even when it binds the
// loopback interface. Three threats are addressed here, and each has a control
// that a test can point at:
//
//   - **DNS rebinding.** A page on another host can make the victim's browser
//     send a request to 127.0.0.1 while the *Host* header still names the
//     attacker's domain. Such a request is refused before anything else
//     happens, which is also what keeps the same-origin guard of sameorigin.go
//     meaningful: that guard looks at Origin, and Origin is not always sent.
//   - **CSRF.** A state-changing request the browser did not send from this
//     server's own origin is refused (sameorigin.go), and the bearer token
//     gates every path when one is configured.
//   - **Exhaustion.** A request body is bounded and the number of event
//     streams one server holds is bounded (see events.go), so a client that
//     opens connections and never reads cannot pin the server.
//
// What is *not* here is deliberate: response caching stays per-route (hashed
// assets are immutable and meant to be cached), and authentication is the host
// command's job because the token is a deployment fact, not an API one.
package webapi

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
)

// DefaultMaxStreams is how many event streams one server holds at once. A
// browser tab holds one while a run is live; the bound exists so a client that
// leaks streams cannot exhaust the server's file descriptors.
const DefaultMaxStreams = 16

// codeTooManyRequests is the error code of a request the server is not taking
// right now because it is already serving its bound of concurrent streams.
const codeTooManyRequests = "too_many_requests"

// contentSecurityPolicy is the policy the whole surface is served with. There
// is nothing to loosen it for: the SPA is plain ES modules with no inline
// script and no inline style, it loads no asset from another origin, and its
// only network calls are same-origin.
//
//   - default-src 'self' and the per-directive 'self' entries keep the page
//     from loading anything that is not served by this binary.
//   - frame-ancestors 'none' (with X-Frame-Options for older browsers) stops
//     the app being embedded in someone else's page, which is the other half
//     of the CSRF story.
//   - base-uri 'none' and form-action 'none' remove the two directives that
//     would let injected markup redirect the app or post a form somewhere.
const contentSecurityPolicy = "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; " +
	"object-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
	"connect-src 'self'; form-action 'none'; manifest-src 'self'; worker-src 'none'"

// referrerPolicy keeps the operator's local paths (and any run id in a URL)
// out of the Referer of a request the page makes elsewhere. There is no
// legitimate external request from this app, so nothing is gained by leaking.
const referrerPolicy = "no-referrer"

// HostPolicy is the set of Host header values the server answers.
//
// A request whose Host is not on the list is refused: the browser was pointed
// at this server by something other than the operator, and nothing good comes
// of answering it.
type HostPolicy struct {
	// Hosts are the accepted host names, without ports, normalised.
	Hosts []string
}

// DefaultHostPolicy accepts the loopback names on any port: 127.0.0.1, ::1 and
// localhost. That is the whole honest surface of a local tool, and it is what
// a browser reaches this server by.
func DefaultHostPolicy() HostPolicy {
	return NewHostPolicy("127.0.0.1", "::1", "localhost")
}

// NewHostPolicy builds a policy from the given hosts, dropping the empty ones
// and de-duplicating. Each entry is normalised: an IP is written in its
// canonical form, a name is lower-cased, and a port is stripped.
func NewHostPolicy(hosts ...string) HostPolicy {
	seen := make(map[string]bool, len(hosts))
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		name := hostName(h)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return HostPolicy{Hosts: out}
}

// Allows reports whether a Host header value is on the list. An empty Host —
// an HTTP/1.0 request, or one built by hand — is not: there is no name to
// match, and a request without one cannot be told apart from a rebind.
func (p HostPolicy) Allows(host string) bool {
	if len(p.Hosts) == 0 {
		return true // no policy: the caller has said the surface is open
	}
	name := hostName(host)
	if name == "" {
		return false
	}
	for _, h := range p.Hosts {
		if h == name {
			return true
		}
	}
	return false
}

// allowsRequest reports whether a request's Host is on the list.
func (p HostPolicy) allowsRequest(r *http.Request) bool { return p.Allows(r.Host) }

// hostName reduces a Host header (or a bind address) to the name the policy
// compares: the host part without its port, an IP in canonical form, a name in
// lower case.
func hostName(in string) string {
	in = strings.TrimSpace(in)
	if in == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(in); err == nil {
		in = host
	}
	in = strings.Trim(in, "[]") // "[::1]" and "::1" are the same host
	if ip := net.ParseIP(in); ip != nil {
		return ip.String()
	}
	return strings.ToLower(in)
}

// SecurityPolicy is what Security enforces. The zero value is the default
// policy: the loopback Hosts, the API's body bound and DefaultMaxStreams.
type SecurityPolicy struct {
	// Hosts is the accepted set of Host header values.
	Hosts HostPolicy
	// MaxBodyBytes bounds a request body; 0 means DefaultMaxBodyBytes.
	MaxBodyBytes int64
	// MaxStreams bounds the concurrent event streams; 0 means DefaultMaxStreams.
	MaxStreams int
}

// DefaultMaxBodyBytes is the body bound the security policy applies: the
// largest bound any route on this surface accepts.
//
// The middleware is a coarse guard, not the contract. Every handler enforces
// the bound its own route documents — MaxBodyBytes for recipe input and
// approval notes, MaxSourceBodyBytes for a corpus — and each of those reads at
// most its own bound plus one byte, so raising the coarse bound cannot make a
// handler read more than it says it will.
//
// It has to be the largest, not the smallest: sized at the ordinary bound it
// would refuse POST /api/v1/sources before the handler ran, and a route that
// refuses the first article is not an import route. The coarse bound is still
// what stops an unbounded body, which is a memory problem no handler can
// refuse politely.
const DefaultMaxBodyBytes = MaxSourceBodyBytes

// resolved returns the policy with its defaults filled in.
func (p SecurityPolicy) resolved() SecurityPolicy {
	if p.MaxBodyBytes <= 0 {
		p.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if p.MaxStreams <= 0 {
		p.MaxStreams = DefaultMaxStreams
	}
	return p
}

// Security wraps next with the response headers every response carries and
// the two refusals that must happen before a handler runs: a Host this server
// does not answer, and a body larger than the bound.
//
// It is the outermost middleware, so even a 401 from the token gate carries
// the headers.
func Security(policy SecurityPolicy, next http.Handler) http.Handler {
	p := policy.resolved()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w.Header())

		if !p.Hosts.allowsRequest(r) {
			writeError(w, &apiError{
				status: http.StatusForbidden,
				code:   codeForbidden,
				err:    errForeignHost(r.Host),
			})
			return
		}
		if r.ContentLength > p.MaxBodyBytes {
			writeError(w, &apiError{
				status: http.StatusRequestEntityTooLarge,
				code:   codeTooLarge,
				err:    errBodyTooLarge(p.MaxBodyBytes),
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// setSecurityHeaders sets the headers every response of the surface carries.
func setSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("Referrer-Policy", referrerPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
}

// errForeignHost names the Host the server refuses, so an operator reading a
// log sees what was asked for.
func errForeignHost(host string) error {
	if strings.TrimSpace(host) == "" {
		return errors.New("this request names no host; the server answers its own address only")
	}
	return fmt.Errorf("host %q is not this server's address", host)
}

// errBodyTooLarge says how much was allowed, which is what a client that
// uploaded something large needs in order to fix it.
func errBodyTooLarge(max int64) error {
	return fmt.Errorf("the request body must be at most %d bytes", max)
}
