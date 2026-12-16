package scrappingservice

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Error types reported by the service. They mirror the `error.type` values of
// the service's error envelope, so a caller can branch on the failure class
// without re-parsing a message.
const (
	// TypeValidation means the request itself was wrong (HTTP 400).
	TypeValidation ErrorType = "validation_error"
	// TypeSecurity means the service rejected the request on policy grounds
	// (HTTP 403).
	TypeSecurity ErrorType = "security_error"
	// TypeAuthentication means the credential was missing or wrong
	// (HTTP 401/403).
	TypeAuthentication ErrorType = "authentication_error"
	// TypeBlocked means the target looked blocked or returned nothing
	// (HTTP 403).
	TypeBlocked ErrorType = "blocked_error"
	// TypeRateLimited means too many requests (HTTP 429).
	TypeRateLimited ErrorType = "rate_limited"
	// TypeUnsupportedCapability means no provider supports what was asked for
	// (HTTP 400).
	TypeUnsupportedCapability ErrorType = "unsupported_search_capability"
	// TypeNoProviderAvailable means the service had no provider to serve the
	// request — terminal by definition, never retried by the service.
	TypeNoProviderAvailable ErrorType = "no_provider_available"
	// TypeProviderUnavailable means a backend was unreachable (HTTP 503).
	TypeProviderUnavailable ErrorType = "search_provider_unavailable"
	// TypeProviderTimeout means a backend did not answer in time (HTTP 504).
	TypeProviderTimeout ErrorType = "search_provider_timeout"
	// TypeInvalidProviderResponse means a backend returned an unnormalizable
	// payload (HTTP 502).
	TypeInvalidProviderResponse ErrorType = "invalid_provider_response"
	// TypeTimeout means the service itself exceeded its timeout (HTTP 504).
	TypeTimeout ErrorType = "timeout_error"
	// TypeInternal means an unexpected service failure (HTTP 5xx).
	TypeInternal ErrorType = "internal_error"
	// TypeHTTP is the fallback for a non-2xx response with no error envelope.
	TypeHTTP ErrorType = "http_error"
)

// TypeTransport is raised by the adapter rather than reported by the service:
// the request never reached it, so there is no envelope to read.
const TypeTransport ErrorType = "transport_error"

// ErrorType classifies a service failure.
type ErrorType string

// Sentinel errors the adapter itself raises, distinct from anything the
// service reports.
var (
	// ErrResponseTooLarge is returned when a response body exceeds the
	// configured maximum.
	ErrResponseTooLarge = errors.New("response size exceeds maximum allowed")

	// ErrMalformedJSON is returned when the service answers with a body the
	// contract does not describe.
	ErrMalformedJSON = errors.New("malformed JSON response")

	// ErrCapabilitiesUnavailable is returned when the capabilities endpoint
	// cannot be reached or answered. Callers treat it as "capabilities
	// unknown" and proceed, so an older service without the endpoint does not
	// break discovery.
	ErrCapabilitiesUnavailable = errors.New("search capabilities unavailable")
)

// ServiceError is a failure reported by scrapping-service, or a transport
// failure while talking to it.
//
// The zero value is not useful; build one with the helpers below.
type ServiceError struct {
	// Type classifies the failure.
	Type ErrorType
	// Status is the HTTP status code (0 for a transport failure).
	Status int
	// Message is a human-readable summary. It never contains the API key.
	Message string
	// Retryable reports whether the failure is transient. The client uses it
	// to decide whether another attempt can help.
	Retryable bool
}

// Error implements the error interface.
func (e *ServiceError) Error() string {
	if e.Status > 0 {
		return fmt.Sprintf("scrapping-service %s (HTTP %d): %s", e.Type, e.Status, e.Message)
	}
	return fmt.Sprintf("scrapping-service %s: %s", e.Type, e.Message)
}

// Is allows errors.Is against a ServiceError to match on its type, which is
// the stable part of the contract.
func (e *ServiceError) Is(target error) bool {
	var other *ServiceError
	if errors.As(target, &other) {
		return other.Type == e.Type
	}
	return false
}

// HTTPStatus reports the HTTP status the service answered with (0 for a
// transport failure, where no response arrived).
//
// It lets a caller tell "the service refused our credential" from "the
// service is broken" without re-parsing the message, which is what a
// diagnostics command needs.
func (e *ServiceError) HTTPStatus() int { return e.Status }

// Unavailable reports whether the failure is an availability problem, which
// is the question a caller weighing another backend has to answer
// (see search.Unavailable).
//
// Everything that describes the service rather than the request is an
// availability problem: an unreachable transport, an upstream the service
// could not reach or that answered nonsense, its own timeouts, a 429 telling
// us to slow down, and "no provider available" — the last of those because
// the newsroom may well have a backend the service does not know about.
//
// A 4xx that is not a 429 describes the request or the deployment's policy,
// and a different backend will reach the same wall.
func (e *ServiceError) Unavailable() bool {
	switch e.Type {
	case TypeTransport,
		TypeProviderUnavailable,
		TypeProviderTimeout,
		TypeInvalidProviderResponse,
		TypeTimeout,
		TypeRateLimited,
		TypeNoProviderAvailable:
		return true
	}
	// A status outside the service's own vocabulary still tells us something:
	// any 5xx is the service failing, not the request.
	return e.Status >= 500
}

// IsType reports whether err is a ServiceError of the given type.
func IsType(err error, typ ErrorType) bool {
	var se *ServiceError
	if errors.As(err, &se) {
		return se.Type == typ
	}
	return false
}

// AsServiceError extracts the service error behind err, if any.
func AsServiceError(err error) (*ServiceError, bool) {
	var se *ServiceError
	if errors.As(err, &se) {
		return se, true
	}
	return nil, false
}

// statusToType maps an HTTP status onto the error type the service uses for
// it. Statuses outside the service's vocabulary fall back to TypeHTTP.
func statusToType(status int) ErrorType {
	switch status {
	case http.StatusBadRequest:
		return TypeValidation
	case http.StatusUnauthorized, http.StatusForbidden:
		// 401 is always an authentication problem. 403 is ambiguous — auth,
		// SSRF policy or a blocked target — and the envelope refines it when
		// the service sends one.
		return TypeAuthentication
	case http.StatusNotFound:
		return TypeHTTP
	case http.StatusTooManyRequests:
		return TypeRateLimited
	case http.StatusBadGateway:
		return TypeInvalidProviderResponse
	case http.StatusServiceUnavailable:
		return TypeProviderUnavailable
	case http.StatusGatewayTimeout:
		return TypeTimeout
	}
	if status >= 500 {
		return TypeInternal
	}
	return TypeHTTP
}

// decodeError turns a non-2xx response into a typed error.
//
// The service answers failures with a structured envelope
// ({"error":{"type","message","details"}}); when the body carries one, its
// type wins over the status-derived guess, because the service is more
// precise about what went wrong than the status code is.
func decodeError(status int, body []byte) *ServiceError {
	derived := statusToType(status)
	// Only 5xx is transient. A 429 is the service telling the caller to slow
	// down, and hammering it again would only make it slower.
	retryable := status >= 500

	msg := strings.TrimSpace(string(body))
	if envelope, ok := parseErrorEnvelope(body); ok {
		if envelope.errorType != "" {
			derived = ErrorType(envelope.errorType)
		}
		if envelope.message != "" {
			msg = envelope.message
		}
	}
	if msg == "" {
		msg = httpStatusText(status)
	}

	return &ServiceError{
		Type:      derived,
		Status:    status,
		Message:   msg,
		Retryable: retryable,
	}
}

// errorEnvelope is the service's error body shape:
// {"error":{"type","message","details"}}. Details are deliberately dropped —
// they can carry request context the newsroom has no use for, and this is
// the boundary where a stray credential would otherwise leak into a log.
type errorEnvelope struct {
	errorType string
	message   string
}

// apiErrorEnvelope is the wire shape of the service's error body.
type apiErrorEnvelope struct {
	Error struct {
		Type    string         `json:"type"`
		Message string         `json:"message"`
		Details map[string]any `json:"details"`
	} `json:"error"`
}

// parseErrorEnvelope extracts the typed error from an error response body.
func parseErrorEnvelope(body []byte) (errorEnvelope, bool) {
	if len(body) == 0 {
		return errorEnvelope{}, false
	}
	var raw apiErrorEnvelope
	if err := unmarshalJSON(body, &raw); err != nil {
		return errorEnvelope{}, false
	}
	if raw.Error.Type == "" && raw.Error.Message == "" {
		return errorEnvelope{}, false
	}
	return errorEnvelope{errorType: raw.Error.Type, message: raw.Error.Message}, true
}

// transportError classifies a failure to reach the service. Connection
// resets and similar transport failures are transient; a cancelled context is
// not, and keeps its context error so callers can tell them apart.
func transportError(err error) *ServiceError {
	return &ServiceError{
		Type:      TypeTransport,
		Status:    0,
		Message:   err.Error(),
		Retryable: true,
	}
}

// httpStatusText is a small wrapper so the package does not import net/http
// status text in several places.
func httpStatusText(status int) string {
	text := http.StatusText(status)
	if text == "" {
		return fmt.Sprintf("request failed with status %d", status)
	}
	return text
}
