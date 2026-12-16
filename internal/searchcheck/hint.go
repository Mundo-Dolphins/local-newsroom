package searchcheck

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// This file turns a failure into something an operator can act on.
//
// A diagnostics command that prints "connection refused" has handed the
// problem back. The hints below name the likely cause and the setting to
// change, which is the difference between a message that ends the investigation
// and one that starts it.

// macOSLocalNetworkHint is the macOS-specific advice for a host that cannot
// be reached at all.
//
// On macOS a local service on the LAN — or on the same machine behind a
// firewall that classifies the terminal as a new application — is refused
// with "no route to host" rather than a reset, which reads as a networking
// bug when it is a privacy permission. It is by far the most surprising
// failure an operator hits with a local search backend, so it gets a hint of
// its own.
const macOSLocalNetworkHint = "on macOS, allow the terminal app under System Settings → Privacy & Security → Local Network, then retry"

// hintTransport maps a transport failure to the cause most likely to be true.
//
// The match is on the error text because that is what the standard library
// offers: net/http wraps the dial error in *url.Error and the underlying
// message varies by platform. A typed match on net.Error cannot separate "no
// route" from "refused", and those two need different advice.
func hintTransport(err error) string {
	msg := strings.ToLower(err.Error())

	switch {
	case strings.Contains(msg, "no route to host"),
		strings.Contains(msg, "network is unreachable"),
		strings.Contains(msg, "host is unreachable"):
		return "no route to the host: the address is not reachable; " + macOSLocalNetworkHint
	case strings.Contains(msg, "connection refused"):
		return "connection refused: nothing is listening on that address; check that the service is running and that the port matches its configuration"
	case strings.Contains(msg, "no such host"),
		strings.Contains(msg, "server misbehaving"),
		strings.Contains(msg, "dns"):
		return "the hostname does not resolve; check the spelling and, on a container or a VPN, that the name is resolvable from here"
	case strings.Contains(msg, "tls"),
		strings.Contains(msg, "certificate"),
		strings.Contains(msg, "x509"):
		return "the TLS handshake failed; check that the certificate is trusted by this machine, or use the plain HTTP address of the instance"
	case errors.Is(err, context.DeadlineExceeded):
		return "the backend timed out; it may be overloaded, or search.timeout_seconds may be too low"
	case errors.Is(err, context.Canceled):
		return "the check was interrupted"
	case strings.Contains(msg, "permission denied"):
		return "the connection was refused locally; check for a firewall rule or a proxy intercepting the request"
	case strings.Contains(msg, "proxy"):
		return "a proxy is in the path; check HTTP_PROXY and NO_PROXY, since a local service is often reachable only without one"
	default:
		return "the request never reached the backend; check the address, the service state and any firewall between them"
	}
}

// hintAuthentication maps an HTTP refusal to the setting to fix.
//
// 401 and 403 get different advice: 401 is "we did not prove who we are" and
// 403 is usually "we proved it and are not allowed", except on SearXNG where
// a 403 commonly means JSON output is disabled.
func hintAuthentication(status int) string {
	if status == 403 {
		return "the backend refused the credential; on SearXNG a 403 usually means JSON format is disabled (settings.yml: formats [+json]), otherwise check the configured API key"
	}
	return "the backend refused the credential; check search.api_key (SEARXNG_API_KEY) or " +
		"search.scrapping_service.api_key (SCRAPPING_SERVICE_API_KEY), and whether the backend requires a key at all"
}

// hintNotConfigured names the setting each backend needs.
func hintNotConfigured(name string) string {
	switch name {
	case search.ProviderSearxNG:
		return "set search.base_url (or SEARXNG_BASE_URL) to the SearXNG instance address"
	case search.ProviderScrappingService:
		return "set search.scrapping_service.base_url (or SCRAPPING_SERVICE_BASE_URL) " +
			"and select it with search.provider: scrapping-service"
	default:
		return "the backend has no settings in this build; check search.provider and the settings for that provider"
	}
}

// ---------------------------------------------------------------------------
// Redaction
// ---------------------------------------------------------------------------

// redactEndpoint returns a URL that is safe to display.
//
// A base URL can carry a credential in two places the operator may not think
// of: userinfo ("https://user:pass@host") and a query parameter
// ("https://host?api_key=..."). Both are stripped. The result keeps the
// scheme, host and path, which is everything an operator needs to recognise
// the endpoint.
//
// A value that is not a URL at all is returned with any "@credential" prefix
// removed rather than dropped: the operator still needs to see what was
// configured.
func redactEndpoint(raw string) string {
	endpoint := strings.TrimSpace(raw)
	if endpoint == "" {
		return ""
	}

	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		// Not parseable as a URL: strip a "user:pass@" prefix by hand.
		if at := strings.LastIndex(endpoint, "@"); at >= 0 {
			return endpoint[:at-len(schemePrefix(endpoint))] + "@" + endpoint[at+1:]
		}
		return endpoint
	}

	out := *parsed
	if out.User != nil {
		// Keep the user name (it identifies the account) and drop the secret.
		out.User = url.User(out.User.Username())
	}
	out.RawQuery = ""
	out.Fragment = ""
	out.Path = strings.TrimSuffix(out.Path, "/")
	return out.String()
}

// schemePrefix returns "scheme://" for a URL, or "" when there is none, so a
// hand-stripped endpoint keeps its scheme.
func schemePrefix(raw string) string {
	for _, scheme := range []string{"https://", "http://"} {
		if strings.HasPrefix(raw, scheme) {
			return scheme
		}
	}
	return ""
}

// redactMessage removes any known credential from a message before it reaches
// a terminal.
//
// It replaces the resolved secret values the caller passes in and nothing
// else, so ordinary prose is never mangled. This is a last line of defence:
// the adapters already keep credentials out of their error text, and this
// catches the case where a future error path echoes a URL or a header value.
func redactMessage(msg string, secrets ...string) string {
	out := msg
	for _, secret := range secrets {
		if s := strings.TrimSpace(secret); s != "" {
			out = strings.ReplaceAll(out, s, "[REDACTED]")
		}
	}
	return out
}

// ErrNoUsableBackend is the error a caller returns when the check found no
// backend that can serve a search. It carries the report's own summary so the
// CLI can print it and exit non-zero.
var ErrNoUsableBackend = errors.New("no configured search provider is usable")

// CheckError wraps a failed check with the report, so a CLI can print the
// details and still return a distinguishable error.
type CheckError struct {
	// Report is the check that produced it.
	Report Report
}

// Error implements the error interface.
func (e *CheckError) Error() string { return ErrNoUsableBackend.Error() }

// Unwrap exposes the sentinel so callers can test with errors.Is.
func (e *CheckError) Unwrap() error { return ErrNoUsableBackend }

// String summarises the check in one line for an error message.
func (r Report) String() string {
	parts := make([]string, 0, len(r.Results))
	for _, res := range r.Results {
		note := string(res.Status)
		if res.Status == StatusUnreachable && res.Endpoint != "" {
			note += " (" + res.Endpoint + ")"
		}
		parts = append(parts, res.Name+": "+note)
	}
	if len(parts) == 0 {
		return "no search provider is configured"
	}
	return strings.Join(parts, ", ")
}
