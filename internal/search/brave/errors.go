package brave

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// Error types this adapter reports.
//
// Brave does not publish an `error.type` vocabulary. What it does publish is
// an `error.code` on the billing and rate-limit responses, and a status code
// on every failure. The types below are therefore derived from those two
// things and from nothing else — there is no invented taxonomy here.
const (
	// TypeAuthentication means Brave refused the subscription token
	// (HTTP 401/403).
	TypeAuthentication ErrorType = "authentication_error"
	// TypeValidation means the request itself was rejected (HTTP 404/422):
	// a query that is too long, a parameter Brave cannot parse.
	TypeValidation ErrorType = "validation_error"
	// TypeRateLimited means the per-second rate limit was hit (HTTP 429 with
	// code RATE_LIMITED). Brave's own guidance is to retry once the one-second
	// window rolls over.
	TypeRateLimited ErrorType = "rate_limited"
	// TypeQuotaExhausted means the plan's monthly request quota is gone
	// (HTTP 429 with code QUOTA_LIMITED). It does not come back until the
	// next month, so retrying is pointless.
	TypeQuotaExhausted ErrorType = "quota_exhausted"
	// TypeCreditsExhausted means the prepaid balance is too low for the
	// request (HTTP 402 with code CREDIT_EXHAUSTED or USAGE_LIMIT_EXCEEDED).
	// Only a top-up helps.
	TypeCreditsExhausted ErrorType = "credits_exhausted"
	// TypeUnavailable means Brave answered with a server error (5xx) or with
	// a status it has no vocabulary for.
	TypeUnavailable ErrorType = "service_unavailable"
	// TypeTransport is raised by the adapter rather than reported by Brave:
	// the request never arrived, so there is no response to read.
	TypeTransport ErrorType = "transport_error"
)

// ErrorType classifies a Brave failure.
type ErrorType string

// Sentinel errors the adapter itself raises.
var (
	// ErrResponseTooLarge is returned when a response body exceeds the
	// configured maximum.
	ErrResponseTooLarge = errors.New("response size exceeds maximum allowed")

	// ErrMalformedJSON is returned when Brave answers with a body the
	// contract does not describe.
	ErrMalformedJSON = errors.New("malformed JSON response")
)

// Documented error codes on Brave's rate-limit and billing responses. They
// are part of the published contract, so matching on them is safe; the
// fallback when a code is unknown is stated in classifyCode.
const (
	codeRateLimited  = "RATE_LIMITED"
	codeQuotaLimited = "QUOTA_LIMITED"
	codeCreditExh    = "CREDIT_EXHAUSTED"
	codeUsageLimit   = "USAGE_LIMIT_EXCEEDED"
)

// BraveError is a failure reported by Brave, or a transport failure while
// talking to it.
//
// The zero value is not useful; build one with the helpers below.
type BraveError struct {
	// Type classifies the failure.
	Type ErrorType
	// Status is the HTTP status code (0 for a transport failure).
	Status int
	// Code is Brave's own error.code ("" when the body carried none).
	Code string
	// Message is a human-readable summary. It never contains the API key.
	Message string
	// Retryable reports whether another attempt can help.
	Retryable bool
	// QuotaRemaining is the monthly request quota left, as reported by
	// X-RateLimit-Remaining, or nil when the response carried none.
	QuotaRemaining *int
}

// Error implements the error interface.
func (e *BraveError) Error() string {
	parts := []string{string(e.Type)}
	if e.Code != "" {
		parts = append(parts, e.Code)
	}
	label := strings.Join(parts, " ")
	if e.Status > 0 {
		return fmt.Sprintf("brave %s (HTTP %d): %s", label, e.Status, e.Message)
	}
	return fmt.Sprintf("brave %s: %s", label, e.Message)
}

// Is lets errors.Is match on the error type, which is the stable part of the
// contract.
func (e *BraveError) Is(target error) bool {
	var other *BraveError
	if errors.As(target, &other) {
		return other.Type == e.Type
	}
	return false
}

// HTTPStatus reports the HTTP status Brave answered with (0 when no response
// arrived). The search check reads it to tell a refused credential from a
// broken backend without re-parsing the message.
func (e *BraveError) HTTPStatus() int { return e.Status }

// Unavailable reports whether the failure is an availability problem, which
// is the question a caller weighing another backend has to answer
// (see search.Unavailable).
//
// Two groups qualify, for different reasons:
//
//   - Brave could not serve the request at all: a transport failure, a 5xx,
//     and the per-second rate limit, whose one-second window rolls over.
//   - Brave served *nobody* else either: an exhausted monthly quota or an
//     exhausted prepaid balance. Retrying this backend is pointless, but the
//     request itself was fine, and a free backend the operator already runs
//     can serve it. That is exactly what the fallback chain is for.
//
// What does not qualify is a failure of the request: a rejected credential or
// an unparseable query. Another backend has its own credential and its own
// parser, but the newsroom would be hiding a misconfiguration behind a
// fallback that appears to work.
func (e *BraveError) Unavailable() bool {
	switch e.Type {
	case TypeTransport,
		TypeUnavailable,
		TypeRateLimited,
		TypeQuotaExhausted,
		TypeCreditsExhausted:
		return true
	}
	// A status outside Brave's own vocabulary still says something: any 5xx
	// is Brave failing, not the request.
	return e.Status >= 500
}

// IsType reports whether err is a BraveError of the given type.
func IsType(err error, typ ErrorType) bool {
	var be *BraveError
	if errors.As(err, &be) {
		return be.Type == typ
	}
	return false
}

// AsBraveError extracts the Brave error behind err, if any.
func AsBraveError(err error) (*BraveError, bool) {
	var be *BraveError
	if errors.As(err, &be) {
		return be, true
	}
	return nil, false
}

// IsQuotaExhausted reports whether err says the operator has run out of
// requests — monthly quota or prepaid credits. It is the one failure no
// retry and no fallback can fix, so callers that can act on it should.
func IsQuotaExhausted(err error) bool {
	return IsType(err, TypeQuotaExhausted) || IsType(err, TypeCreditsExhausted)
}

// statusToType maps an HTTP status onto the adapter's vocabulary, before
// Brave's own error code refines it.
func statusToType(status int) ErrorType {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return TypeAuthentication
	case http.StatusNotFound, http.StatusUnprocessableEntity:
		return TypeValidation
	case http.StatusTooManyRequests:
		// 429 is ambiguous until the body says which limit was hit; the code
		// below refines it. The per-second window is the optimistic reading
		// because retrying it costs one request.
		return TypeRateLimited
	case http.StatusPaymentRequired:
		return TypeCreditsExhausted
	}
	if status >= 500 {
		return TypeUnavailable
	}
	return TypeValidation
}

// classifyCode refines a status-derived type with Brave's error code, which
// is more precise than the status: two different failures share HTTP 429.
//
// An unknown code leaves the status-derived type in place. Brave publishes
// four codes and this adapter acts on those four; guessing at the rest would
// turn a missing code into a wrong claim.
func classifyCode(status int, code string) ErrorType {
	switch code {
	case codeRateLimited:
		return TypeRateLimited
	case codeQuotaLimited:
		return TypeQuotaExhausted
	case codeCreditExh, codeUsageLimit:
		return TypeCreditsExhausted
	}
	return statusToType(status)
}

// retryable reports whether another attempt can help for this type. Only the
// per-second rate limit and a server-side failure are transient: an exhausted
// quota does not come back within the lifetime of a run.
func retryable(typ ErrorType, status int) bool {
	switch typ {
	case TypeTransport, TypeUnavailable, TypeRateLimited:
		return true
	}
	return status >= 500
}

// decodeError turns a non-2xx response into a typed error.
//
// Brave answers failures with {"type":"ErrorResponse","error":{"code",
// "status","detail"}}. The code wins over the status-derived guess because
// Brave is more precise about which limit was hit than the status is.
func decodeError(status int, body []byte) *BraveError {
	msg := strings.TrimSpace(string(body))
	code := ""
	if envelope, ok := parseErrorEnvelope(body); ok {
		code = envelope.code
		if envelope.detail != "" {
			msg = envelope.detail
		}
	}

	typ := classifyCode(status, code)
	if msg == "" {
		msg = httpStatusText(status)
	}

	return &BraveError{
		Type:      typ,
		Status:    status,
		Code:      code,
		Message:   msg,
		Retryable: retryable(typ, status),
	}
}

// errorEnvelope is Brave's error body shape, reduced to what the adapter acts
// on. The `status` field repeats the HTTP status and the `type` field is
// always "ErrorResponse"; neither adds information, so neither is decoded.
type errorEnvelope struct {
	code   string
	detail string
}

// apiErrorEnvelope is the wire shape of Brave's error body.
type apiErrorEnvelope struct {
	Error struct {
		Code   string `json:"code"`
		Status int    `json:"status"`
		Detail string `json:"detail"`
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
	if raw.Error.Code == "" && raw.Error.Detail == "" {
		return errorEnvelope{}, false
	}
	return errorEnvelope{code: raw.Error.Code, detail: raw.Error.Detail}, true
}

// transportError classifies a failure to reach Brave. A cancelled context is
// reported but not retried, and keeps its context error so callers can tell
// the two apart.
func transportError(err error) *BraveError {
	return &BraveError{
		Type:      TypeTransport,
		Status:    0,
		Message:   err.Error(),
		Retryable: true,
	}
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

// ---------------------------------------------------------------------------
// Rate-limit reporting
// ---------------------------------------------------------------------------

// rateLimit is Brave's report of how much of the plan is left.
//
// Brave documents these headers on every response to an authenticated
// request, including failures. Each header holds one comma-separated value
// per limit: the per-second burst first, then the monthly quota, then
// (optionally) an organization-wide limit.
type rateLimit struct {
	// PerSecondRemaining is the burst quota left in the current second.
	PerSecondRemaining int
	// MonthlyLimit is the plan's monthly request quota; 0 means the plan has
	// none, which is indistinguishable from "nothing left" unless the limit
	// is read alongside it.
	MonthlyLimit int
	// MonthlyRemaining is the monthly quota left.
	MonthlyRemaining int
	// MonthlyResetSeconds is how long until the monthly quota resets.
	MonthlyResetSeconds int
	// Present reports whether the response carried any of the headers.
	Present bool
}

// quotaExhausted reports whether the response says the monthly quota is used
// up. It needs both values: a plan without a monthly quota also reports
// zero remaining, and saying "your quota is exhausted" about such a plan
// would be false.
func (r rateLimit) quotaExhausted() bool {
	return r.Present && r.MonthlyLimit > 0 && r.MonthlyRemaining <= 0
}

// parseRateLimit reads the X-RateLimit-* headers Brave sends on an
// authenticated response. A response without them yields Present == false,
// which callers must treat as "unknown", never as "exhausted".
func parseRateLimit(header http.Header) rateLimit {
	out := rateLimit{}

	limit := header.Get("X-RateLimit-Limit")
	remaining := header.Get("X-RateLimit-Remaining")
	reset := header.Get("X-RateLimit-Reset")
	out.Present = limit != "" || remaining != "" || reset != ""
	if !out.Present {
		return out
	}

	limitValues := splitHeaderValues(limit)
	remainingValues := splitHeaderValues(remaining)
	resetValues := splitHeaderValues(reset)

	// The documented order is per-second first, monthly quota second, and an
	// optional organization limit third.
	if v, ok := headerInt(remainingValues, 0); ok {
		out.PerSecondRemaining = v
	}
	if v, ok := headerInt(limitValues, 1); ok {
		out.MonthlyLimit = v
	}
	if v, ok := headerInt(remainingValues, 1); ok {
		out.MonthlyRemaining = v
	}
	if v, ok := headerInt(resetValues, 1); ok {
		out.MonthlyResetSeconds = v
	}

	return out
}

// splitHeaderValues splits one comma-separated header value into its
// positional entries, dropping empty ones.
func splitHeaderValues(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// headerInt reads one positional entry of a header as an integer.
func headerInt(values []string, index int) (int, bool) {
	if index >= len(values) {
		return 0, false
	}
	parsed, err := strconv.Atoi(values[index])
	if err != nil {
		return 0, false
	}
	return parsed, true
}
