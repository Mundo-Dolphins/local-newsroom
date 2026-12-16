// Package searchcheck verifies that the configured search backends work.
//
// # Why a check exists
//
// A run that discovers nothing is a poor way to learn that the search backend
// is down, misconfigured, or refusing the credential: the run fails late, in
// a stage whose error is one of several plausible causes, after the operator
// has already waited. `newsroom search check` asks the questions a run would
// ask, up front, and answers them per backend.
//
// # What a check reports
//
// For each configured backend: the resolved endpoint (never a credential),
// whether it is reachable, whether the credential was accepted, a small test
// query with its result count and latency, and — for a backend that can
// report on itself — its capabilities and health.
//
// The verdicts are a small vocabulary (see Status) because the caller's
// question is narrow: can this backend serve a search, and if not, what
// should the operator do about it? Every failure carries a Hint for exactly
// that second half.
//
// # Secrets
//
// A Result carries an endpoint, a status and a message. The message is the
// adapter's own error text, which the adapters already guarantee never
// contains the credential; the endpoint is passed through redactEndpoint,
// which strips userinfo and query parameters — the two places a URL can carry
// a secret. Nothing in this package ever sees an API key.
package searchcheck

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// Defaults applied when a Config field is left at its zero value.
const (
	// DefaultQuery is the test query used when the operator did not supply
	// one. It is a short, generic phrase: the check is about the backend, not
	// about the topic the operator happened to be researching.
	DefaultQuery = "Miami Dolphins"
	// DefaultLimit bounds the test query. A check should cost the backend as
	// little as possible, so it asks for far fewer results than a run does.
	DefaultLimit = 5
	// DefaultTimeout is how long one backend gets to answer.
	DefaultTimeout = 15 * time.Second
)

// statusCarrier is implemented by the adapters' error types that carry an
// HTTP status. Declaring it here rather than widening the search contract
// keeps the contract small for one consumer; the adapters implement it
// without importing this package.
type statusCarrier interface {
	// HTTPStatus reports the HTTP status behind the error (0 when no
	// response arrived).
	HTTPStatus() int
}

// Backend is one configured search backend to check.
type Backend struct {
	// Name is the provider name (search.ProviderSearxNG, ...).
	Name string

	// Provider is the built backend. A nil Provider makes the check report
	// StatusNotConfigured rather than panicking: an operator who configured
	// a name without the settings it needs should see that named.
	Provider search.Provider

	// Endpoint is the resolved base URL. It is never a credential, and it is
	// redacted again before being displayed.
	Endpoint string

	// BuildErr is why the backend could not be constructed. When it is set,
	// the check reports StatusNotConfigured and surfaces the message instead
	// of probing: "these settings do not build a backend" is a configuration
	// answer, and no request would tell the operator anything new.
	BuildErr error
}

// Status is one backend's verdict.
//
// The vocabulary is deliberately small and operator-facing: it answers "can
// this backend serve a search?" and, through Result.Hint, "what now?".
type Status string

const (
	// StatusOK means the backend answered the test query with results.
	StatusOK Status = "ok"
	// StatusDegraded means the backend answered but something is off: no
	// results, provider warnings, or a self-reported degraded health.
	StatusDegraded Status = "degraded"
	// StatusUnauthenticated means the backend refused the credential.
	StatusUnauthenticated Status = "unauthenticated"
	// StatusUnreachable means the request never reached the backend.
	StatusUnreachable Status = "unreachable"
	// StatusFailed means the backend answered with an error of its own.
	StatusFailed Status = "failed"
	// StatusNotConfigured means the backend has no usable settings.
	StatusNotConfigured Status = "not_configured"
)

// Usable reports whether the backend can serve a search. A degraded backend
// can: it answered, and whether the answer is good enough is the operator's
// call. That distinction is what drives the check's exit code.
func (s Status) Usable() bool { return s == StatusOK || s == StatusDegraded }

// Result is one backend's check outcome.
type Result struct {
	// Name is the provider name.
	Name string `json:"name"`

	// Endpoint is the resolved base URL, redacted of any credential.
	Endpoint string `json:"endpoint,omitempty"`

	// Status is the verdict.
	Status Status `json:"status"`

	// Authenticated reports whether the backend accepted the credential.
	AuthNote string `json:"auth_note,omitempty"`

	// Results is how many results the test query returned.
	Results int `json:"results"`

	// LatencyMS is how long the test query took.
	LatencyMS int64 `json:"latency_ms"`

	// Error is the backend's own failure message. It never contains a
	// credential (the adapters guarantee this) and is redacted again here.
	Error string `json:"error,omitempty"`

	// Hint is the actionable next step for this failure ("" on success).
	Hint string `json:"hint,omitempty"`

	// Failure classifies the failure in the contract's vocabulary
	// ("unavailable", "request", "abandoned"); empty when there was none.
	Failure string `json:"failure,omitempty"`

	// Diagnostics is the backend's self-report, when it offers one.
	Diagnostics *search.Diagnostics `json:"diagnostics,omitempty"`

	// secrets are the credential values this check redacts. They are kept on
	// the result so a renderer can strip them from any text it prints, but
	// they are never marshalled.
	secrets []string `json:"-"`
}

// Passed reports whether this backend can serve a search.
func (r Result) Passed() bool { return r.Status.Usable() }

// Report is the outcome of one check across every configured backend.
type Report struct {
	// CheckedAt is when the check ran.
	CheckedAt time.Time `json:"checked_at"`

	// Query is the test query that was executed.
	Query string `json:"query"`

	// Results holds one entry per configured backend, in configuration
	// order. It is never nil, so a caller can iterate without a nil check.
	Results []Result `json:"results"`
}

// OK reports whether at least one configured backend can serve a search. It
// is the check's exit-code decision: a chain whose every link is unusable is
// a broken environment, while one usable link is a working environment.
func (r Report) OK() bool {
	for _, res := range r.Results {
		if res.Passed() {
			return true
		}
	}
	return false
}

// Usable returns the results that can serve a search, in order.
func (r Report) Usable() []Result {
	var out []Result
	for _, res := range r.Results {
		if res.Passed() {
			out = append(out, res)
		}
	}
	return out
}

// Config configures a Checker.
type Config struct {
	// Query is the test query ("" uses DefaultQuery).
	Query string
	// Limit bounds the results one backend is asked for (0 uses DefaultLimit).
	Limit int
	// Timeout is how long one backend gets (0 uses DefaultTimeout).
	Timeout time.Duration
	// Now stamps the report (nil uses time.Now). Tests pin it.
	Now func() time.Time
}

func (c Config) query() string {
	if q := strings.TrimSpace(c.Query); q != "" {
		return q
	}
	return DefaultQuery
}

func (c Config) limit() int {
	if c.Limit > 0 {
		return c.Limit
	}
	return DefaultLimit
}

func (c Config) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return DefaultTimeout
}

func (c Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Checker runs backend checks from a fixed configuration.
type Checker struct {
	config Config

	// secrets are the resolved credential values to redact from anything the
	// check prints. The Checker never uses them for a request; the adapters
	// read the same values from configuration.
	secrets []string
}

// New builds a Checker. secrets are the resolved credential values whose
// accidental appearance in a message must be stripped before display.
func New(cfg Config, secrets ...string) *Checker {
	return &Checker{config: cfg, secrets: secrets}
}

// Check runs the test query against every backend and reports each outcome.
//
// It never returns an error: a backend that cannot be checked is a result,
// not a failure of the check. The backends are checked in order and one at a
// time because the operator's question is "which of these works?" — a
// parallel check would report the same facts while making the latency numbers
// meaningless.
func (c *Checker) Check(ctx context.Context, backends []Backend) Report {
	report := Report{
		CheckedAt: c.config.now(),
		Query:     c.config.query(),
		Results:   make([]Result, 0, len(backends)),
	}
	for _, b := range backends {
		report.Results = append(report.Results, c.checkOne(ctx, b))
	}
	return report
}

// checkOne checks a single backend.
func (c *Checker) checkOne(ctx context.Context, b Backend) Result {
	res := Result{
		Name:     b.Name,
		Endpoint: redactEndpoint(b.Endpoint),
		Status:   StatusFailed,
	}
	res.secrets = c.secrets

	if b.Provider == nil {
		res.Status = StatusNotConfigured
		res.AuthNote = "no settings resolved for this backend"
		res.Hint = hintNotConfigured(b.Name)
		if b.BuildErr != nil {
			res.Error = res.redact(b.BuildErr.Error())
		}
		return res
	}

	// The self-report is read before the query: when a backend is down, its
	// report is the only evidence left of what it thinks is wrong.
	var diagNotes []string
	if diag, ok := b.Provider.(search.Diagnostician); ok {
		dctx, cancel := context.WithTimeout(ctx, c.config.timeout())
		diags, err := diag.Diagnostics(dctx)
		cancel()
		// A partial self-report is worth showing even when one probe failed:
		// "liveness ok, readiness refused" is more useful than nothing, and the
		// search call below reports the refusal in its own words.
		if diags.Health != nil || diags.Capabilities != nil {
			res.Diagnostics = &diags
		}
		if err != nil {
			diagNotes = append(diagNotes, res.redact(err.Error()))
		}
	}

	req := search.Request{Query: c.config.query(), Limit: c.config.limit()}
	timeoutCtx, cancel := context.WithTimeout(ctx, c.config.timeout())
	defer cancel()

	started := time.Now()
	resp, err := b.Provider.Search(timeoutCtx, req)
	elapsed := time.Since(started)
	res.LatencyMS = elapsed.Milliseconds()

	if err != nil {
		res.Error = res.redact(err.Error())
		res.Failure = search.Classify(err).String()
		res.Status, res.Hint = classifyFailure(err)
		res.AuthNote = authNote(err, res.Status)
		// The self-report explains a failure the search call cannot: a refused
		// credential, a degraded dependency.
		if len(diagNotes) > 0 {
			res.Error = joinNotes(append([]string{res.Error}, diagNotes...))
		}
		return res
	}

	res.Results = len(resp.Results)

	// The backend's own notes about its answer, read with the contract's
	// vocabulary. Only the warnings matter here: the rest of the provenance
	// describes a chain, and this command checks one backend at a time.
	warnings := search.ProvenanceFrom(resp.ProviderInfo, 0).Warnings
	warnings = append(warnings, diagNotes...)
	if res.Diagnostics != nil && res.Diagnostics.Health != nil && res.Diagnostics.Health.Degraded() {
		warnings = append(warnings, "the service reports a degraded health")
	}

	switch {
	case len(resp.Results) == 0:
		res.Status = StatusDegraded
		res.Error = joinNotes(warnings)
		res.Hint = "the backend answered but returned no results; check that it has an index and that the query is not filtered out by its language or time-range settings"
	case len(warnings) > 0:
		res.Status = StatusDegraded
		res.Error = joinNotes(warnings)
		res.Hint = "the backend answered with warnings; the results are usable but something behind it is impaired"
	default:
		res.Status = StatusOK
	}
	return res
}

// joinNotes flattens the notes a degraded backend produced into one line.
func joinNotes(notes []string) string { return strings.Join(notes, "; ") }

// redact strips any known credential from text destined for a terminal.
func (r Result) redact(msg string) string { return redactMessage(msg, r.secrets...) }

// classifyFailure turns an adapter error into a verdict and a hint.
func classifyFailure(err error) (Status, string) {
	var carrier statusCarrier
	if errors.As(err, &carrier) {
		switch status := carrier.HTTPStatus(); status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return StatusUnauthenticated, hintAuthentication(status)
		case http.StatusTooManyRequests:
			return StatusFailed, "the backend is rate limiting this client; wait, or lower the search rate of the run"
		default:
			if status >= 500 {
				return StatusFailed, fmt.Sprintf("the backend is up but answered HTTP %d; its logs will say why", status)
			}
		}
	}
	if search.Classify(err) == search.FailureRequest {
		return StatusFailed, "the backend rejected the request itself; check the configured language, time range and capabilities"
	}
	return StatusUnreachable, hintTransport(err)
}

// authNote explains the authentication outcome in one line for the case the
// operator can act on: a refused credential and a backend that was never
// offered one are both "not authenticated", and saying which matters.
func authNote(err error, status Status) string {
	switch status {
	case StatusUnauthenticated:
		var carrier statusCarrier
		if errors.As(err, &carrier) {
			return fmt.Sprintf("the backend refused the configured credential (HTTP %d)", carrier.HTTPStatus())
		}
		return "the backend refused the request on policy grounds"
	case StatusUnreachable, StatusFailed:
		return "the request was not served"
	default:
		return ""
	}
}
