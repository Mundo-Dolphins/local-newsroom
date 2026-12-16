package search

import "context"

// This file extends the search contract with the *self-report* a backend can
// offer about itself.
//
// # Why the contract, not the adapter
//
// Diagnostics is a newsroom-level concern: the CLI check command, the
// environment panel of the TUI and the web UI all ask "is this backend
// healthy?" without knowing which backend is configured. Declaring the
// question here means an adapter answers it in its own vocabulary and the
// consumers never import an adapter to ask.
//
// The interface is optional and discovered by assertion, the same way
// AttemptedReader (provenance.go) is: a backend that cannot report anything
// simply does not implement it, and the caller says "not reported" rather
// than failing the check.

// ProviderEntry describes one search backend a service routes to.
//
// scrapping-service reports the providers behind it; a direct adapter has no
// such notion and reports nothing.
type ProviderEntry struct {
	// Name identifies the backend as the service names it.
	Name string `json:"name"`

	// Available reports whether the service can route to it right now.
	Available bool `json:"available"`

	// Verticals lists the search verticals it supports (news, images, ...).
	Verticals []string `json:"verticals,omitempty"`

	// TimeRanges lists the time-range filters it accepts.
	TimeRanges []string `json:"time_ranges,omitempty"`

	// MaxResults is the backend's hard per-request cap (0 when unreported).
	MaxResults int `json:"max_results,omitempty"`
}

// ProviderCapabilities is what a service reports it can do.
type ProviderCapabilities struct {
	// Providers lists the backends behind the service, in routing order.
	Providers []ProviderEntry `json:"providers,omitempty"`

	// Verticals is the union of verticals the available backends support.
	Verticals []string `json:"verticals,omitempty"`

	// TimeRanges is the union of time-range filters they accept.
	TimeRanges []string `json:"time_ranges,omitempty"`

	// DefaultProvider describes the routing mode for an unspecified provider.
	DefaultProvider string `json:"default_provider,omitempty"`

	// MaxResults is the lowest hard per-request cap among available backends
	// (0 when unreported).
	MaxResults int `json:"max_results,omitempty"`
}

// Health status values used across the contract. They are the scrapping-
// service vocabulary, adopted unchanged so a report reads the same as the
// service's own.
const (
	// HealthOK means the backend is serving.
	HealthOK = "ok"
	// HealthDegraded means the backend is serving with something impaired.
	HealthDegraded = "degraded"
	// HealthUnavailable means the backend is not serving.
	HealthUnavailable = "unavailable"
	// HealthNotLoaded means the backend has not finished initialising.
	HealthNotLoaded = "not_loaded"
)

// BackendHealth is a backend's self-reported liveness and readiness.
type BackendHealth struct {
	// Status is the liveness status (HealthOK, HealthDegraded, ...). Empty
	// when the service exposes no liveness endpoint.
	Status string `json:"status,omitempty"`

	// Readiness is the readiness status, when the service exposes one. Empty
	// when it does not, or when it refuses the probe.
	Readiness string `json:"readiness,omitempty"`

	// Version is the service's reported version ("" when unreported).
	Version string `json:"version,omitempty"`

	// Service is the service's own name ("" when unreported).
	Service string `json:"service,omitempty"`

	// Checks are the individual readiness checks the service reports, as
	// "name": "status" pairs. It is diagnostic text, never a credential.
	Checks map[string]string `json:"checks,omitempty"`
}

// Ready reports whether the backend says it is ready to serve. An unreported
// readiness is not a failure: services that expose none are simply not
// claiming anything.
func (h BackendHealth) Ready() bool {
	switch h.Readiness {
	case HealthOK:
		return true
	case "":
		return false
	default:
		return false
	}
}

// Degraded reports whether the backend is serving but impaired.
func (h BackendHealth) Degraded() bool {
	return h.Status == HealthDegraded || h.Readiness == HealthDegraded
}

// Diagnostics is one backend's self-report.
//
// Every field is optional: a backend may report only its health, only its
// capabilities, or nothing at all.
type Diagnostics struct {
	// Health is the liveness/readiness report (nil when unreported).
	Health *BackendHealth `json:"health,omitempty"`

	// Capabilities is the capability report (nil when unreported or when the
	// service has no capabilities endpoint).
	Capabilities *ProviderCapabilities `json:"capabilities,omitempty"`
}

// Diagnostician is implemented by providers that can report their own health.
//
// It is deliberately separate from Provider: a search provider is not
// obliged to expose diagnostics, and a caller must be able to check a backend
// that cannot answer the question. A caller discovers it by assertion and
// reports "not reported" when the backend stays silent.
type Diagnostician interface {
	// Diagnostics returns the backend's self-report.
	//
	// The returned error means the report could not be obtained; a nil error
	// with a zero Diagnostics means the backend reports nothing.
	Diagnostics(ctx context.Context) (Diagnostics, error)
}
