package mojeek

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Error types this adapter reports.
//
// Mojeek publishes no error taxonomy: failures arrive as free text inside a
// successful response (`status: "ERROR: <message>"`), and the documentation
// states plainly that there are no documented HTTP status codes. The types
// below are therefore built from the two things Mojeek *does* publish — the
// status field and the HTTP status — plus one deliberately small heuristic
// over the message text, documented at credentialMessage below.
const (
	// TypeAuthentication means Mojeek refused the credential.
	TypeAuthentication ErrorType = "authentication_error"
	// TypeProviderError is a failure Mojeek reported inside its response
	// body. It is the type an `ERROR: ...` status produces.
	TypeProviderError ErrorType = "provider_error"
	// TypeRateLimited means too many requests (HTTP 429), or a body that says
	// the daily limit was reached.
	TypeRateLimited ErrorType = "rate_limited"
	// TypeUnavailable means Mojeek answered with a server error (5xx), or
	// with a status the adapter cannot classify.
	TypeUnavailable ErrorType = "service_unavailable"
	// TypeTransport is raised by the adapter rather than reported by Mojeek:
	// the request never arrived, so there is no response to read.
	TypeTransport ErrorType = "transport_error"
)

// ErrorType classifies a Mojeek failure.
type ErrorType string

// Sentinel errors the adapter itself raises.
var (
	// ErrResponseTooLarge is returned when a response body exceeds the
	// configured maximum.
	ErrResponseTooLarge = errors.New("response size exceeds maximum allowed")

	// ErrMalformedJSON is returned when Mojeek answers with a body the
	// contract does not describe — for instance the XML default, which
	// happens when fmt=json is lost.
	ErrMalformedJSON = errors.New("malformed JSON response")
)

// MojeekError is a failure reported by Mojeek, or a transport failure while
// talking to it.
//
// The zero value is not useful; build one with the helpers below.
type MojeekError struct {
	// Type classifies the failure.
	Type ErrorType
	// Status is the HTTP status code (0 for a transport failure).
	Status int
	// Message is the failure text: Mojeek's `ERROR: ...` message when the
	// failure came from the body, otherwise the HTTP status text. It never
	// contains the API key, even though Mojeek's own error text could echo
	// back part of the request URL.
	Message string
	// Retryable reports whether another attempt can help.
	Retryable bool
}

// Error implements the error interface.
func (e *MojeekError) Error() string {
	if e.Status > 0 {
		return fmt.Sprintf("mojeek %s (HTTP %d): %s", e.Type, e.Status, e.Message)
	}
	return fmt.Sprintf("mojeek %s: %s", e.Type, e.Message)
}

// Is lets errors.Is match on the error type, which is the stable part of the
// contract.
func (e *MojeekError) Is(target error) bool {
	var other *MojeekError
	if errors.As(target, &other) {
		return other.Type == e.Type
	}
	return false
}

// HTTPStatus reports the HTTP status Mojeek answered with (0 when no response
// arrived).
//
// A body-level failure arrives inside a 200, so a non-zero status here always
// means a genuine HTTP-level refusal, which is what the search check needs to
// tell a bad credential from a broken backend.
func (e *MojeekError) HTTPStatus() int { return e.Status }

// Unavailable reports whether the failure is an availability problem, which
// is the question a caller weighing another backend has to answer
// (see search.Unavailable).
//
// # Why an unclassifiable body error falls here
//
// Mojeek publishes no error codes, so `ERROR: <message>` is free text and the
// adapter cannot know for certain whether another backend would help. The
// contract's own guidance settles it: an unanticipated error shape defaults to
// an availability failure, because a needless fallback costs one extra
// request while a missed one silently disables resilience during an outage
// whose error shape nobody anticipated.
//
// The exception is a message that is unmistakably about the credential or the
// request. Those describe the deployment rather than the moment, and a
// fallback would hide a misconfiguration behind an answer that looks like it
// worked. The detection is a heuristic and its blind spot is stated at
// credentialMessage.
func (e *MojeekError) Unavailable() bool {
	switch e.Type {
	case TypeTransport, TypeUnavailable, TypeRateLimited, TypeProviderError:
		return true
	case TypeAuthentication:
		return false
	}
	// Mojeek reports failures as free text rather than codes, so almost
	// nothing it says can be attributed. The contract's rule settles it: an
	// unanticipated shape defaults to an availability failure, because a
	// needless fallback costs one request while a missed one silently
	// disables resilience for the rest of the run. The one exception is a
	// refused credential, which describes the deployment rather than the
	// moment: falling back would hide a misconfiguration behind a chain that
	// appears to work.
	return false
}

// IsType reports whether err is a MojeekError of the given type.
func IsType(err error, typ ErrorType) bool {
	var me *MojeekError
	if errors.As(err, &me) {
		return me.Type == typ
	}
	return false
}

// AsMojeekError extracts the Mojeek error behind err, if any.
func AsMojeekError(err error) (*MojeekError, bool) {
	var me *MojeekError
	if errors.As(err, &me) {
		return me, true
	}
	return nil, false
}

// statusToType maps an HTTP status onto the adapter's vocabulary. Mojeek
// documents none of these, so the mapping is the ordinary one every HTTP
// client makes; a 200 carrying an ERROR status is handled by decodeBodyError
// instead.
func statusToType(status int) ErrorType {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return TypeAuthentication
	case http.StatusTooManyRequests:
		return TypeRateLimited
	}
	if status >= 500 {
		return TypeUnavailable
	}
	return TypeProviderError
}

// retryable reports whether another attempt can help. Only a transport
// failure, a server error and a rate limit are transient; a 429 is included
// because Mojeek's daily limit resets on a day boundary that a run does not
// outlive, but the per-second limit does not, and the two are
// indistinguishable from the outside.
func retryable(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}

// transportError classifies a failure to reach Mojeek. The message is
// redacted because a transport failure from net/http quotes back the request
// URL, and the key travels in that URL.
func transportError(err error, key string) *MojeekError {
	return &MojeekError{
		Type:      TypeTransport,
		Status:    0,
		Message:   redact(err.Error(), key),
		Retryable: true,
	}
}

// decodeStatus turns a non-2xx response into a typed error.
func decodeStatus(status int, body []byte, key string) *MojeekError {
	typ := statusToType(status)
	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = httpStatusText(status)
	}
	return &MojeekError{
		Type:      typ,
		Status:    status,
		Message:   redact(msg, key),
		Retryable: retryable(status),
	}
}

// decodeBodyError turns an in-body `ERROR: ...` status into a typed error.
//
// This is the case Mojeek actually uses: its documentation instructs callers
// to check `status` because errors are not reported through HTTP status
// codes.
func decodeBodyError(message, key string) *MojeekError {
	message = redact(message, key)
	lowered := strings.ToLower(message)

	switch {
	case credentialMessage(lowered):
		return &MojeekError{
			Type:      TypeAuthentication,
			Status:    0,
			Message:   message,
			Retryable: false,
		}
	case strings.Contains(lowered, "limit"):
		// The documented example is "ERROR: Daily Limit Reached". Mojeek
		// publishes no way to tell a daily quota from a per-second one, and
		// both mean "this backend cannot serve you now".
		return &MojeekError{
			Type:      TypeRateLimited,
			Status:    0,
			Message:   message,
			Retryable: false,
		}
	}

	// Everything else is a provider error, which the Unavailable method
	// reports as an availability problem: the adapter cannot tell from free
	// text whether another backend would help, and the contract says an
	// unanticipated shape must not disable the fallback.
	return &MojeekError{
		Type:      TypeProviderError,
		Status:    0,
		Message:   message,
		Retryable: false,
	}
}

// credentialMessage reports whether Mojeek's free-text failure is about the
// credential.
//
// # The heuristic, stated plainly
//
// Mojeek publishes no error codes, so the only way to tell "your key is
// wrong" from "Mojeek had a bad day" is to read the message. This matcher is
// deliberately narrow: it fires on the words a credential refusal actually
// uses, and nothing else.
//
// Its blind spot is a credential refusal phrased in some other way. That
// failure then classifies as an availability problem, the chain falls through
// to the next backend, and the run succeeds — which hides the misconfiguration
// until someone runs `newsroom search check --provider mojeek`, where the
// message is printed verbatim. Reading the message is the answer; guessing a
// wider vocabulary would be a guess about a vendor's prose.
func credentialMessage(lowered string) bool {
	for _, needle := range []string{
		"api key",
		"api_key",
		"apikey",
		"invalid key",
		"unauthor",
		"forbidden",
		"not authorized",
		"authentication",
	} {
		if strings.Contains(lowered, needle) {
			return true
		}
	}
	return false
}

// redact replaces every occurrence of the API key in a string with a marker.
//
// Mojeek sends the key as a query parameter, so the key can turn up in a URL
// that net/http quotes back in a transport error, or in an error body that
// echoes the request. Every string this package can produce passes through
// here before it is stored.
func redact(msg, key string) string {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" {
		return msg
	}
	return strings.ReplaceAll(msg, trimmed, "[redacted]")
}

// httpStatusText is a small wrapper so the package reads one status text in
// one place.
func httpStatusText(status int) string {
	text := http.StatusText(status)
	if text == "" {
		return fmt.Sprintf("request failed with status %d", status)
	}
	return text
}
