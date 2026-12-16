package scrappingservice

// This file implements the search contract's optional Diagnostician: the
// self-report the `newsroom search check` command and the environment panels
// show.
//
// # What it probes
//
// Three endpoints, each of which the service may or may not expose:
//
//	GET /health                 liveness (public; no credential is sent)
//	GET /ready                  readiness (authenticated)
//	GET /v1/search/capabilities capabilities (authenticated)
//
// A missing endpoint is reported as "not reported", never as a failure: an
// older service is still a service that can search. A refusal (401/403) or an
// unreachable host is reported as an error, because those *are* facts an
// operator needs — the search call would meet the same answer.
//
// The probes share the adapter's client, so they inherit its timeout,
// User-Agent, response-size bound and credential handling; nothing here
// opens a second HTTP stack or leaks the key into a message.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
)

// healthResponse is the wire shape of GET /health.
type healthResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
	Service string `json:"service"`
}

// readinessResponse is the wire shape of GET /ready. The checks map carries
// strings on the service side; anything else is reduced to its text so the
// report stays a flat diagnostic.
type readinessResponse struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks"`
}

// Diagnostics reports the service's liveness, readiness and capabilities.
//
// It implements search.Diagnostician. Each probe is independent: a service
// that answers liveness but refuses readiness still yields a useful report.
//
// The returned error is non-nil only when a probe *failed* rather than when a
// probe found nothing: a service that exposes no health endpoint is reported
// as unreported, while a service that cannot be reached is reported as an
// error, because that is a fact the operator needs before reading the rest.
func (p *Provider) Diagnostics(ctx context.Context) (search.Diagnostics, error) {
	var out search.Diagnostics

	health, healthErr := p.probeHealth(ctx)
	switch {
	case healthErr == nil:
		out.Health = health
	case errors.Is(healthErr, errHealthUnavailable):
		// No health endpoint: nothing to report, and nothing broken.
	default:
		return out, fmt.Errorf("%s: %w", errPrefix, healthErr)
	}

	caps, capsErr := p.probeCapabilities(ctx)
	if capsErr != nil && !errors.Is(capsErr, ErrCapabilitiesUnavailable) {
		return out, fmt.Errorf("%s: %w", errPrefix, capsErr)
	}
	out.Capabilities = caps

	return out, nil
}

// probeHealth reads liveness and readiness. Liveness is public; readiness is
// authenticated, and a refusal there is reported rather than hidden.
func (p *Provider) probeHealth(ctx context.Context) (*search.BackendHealth, error) {
	out := &search.BackendHealth{}
	got := false

	liveURL, err := p.serviceEndpoint("/health")
	if err != nil {
		return nil, err
	}
	var live healthResponse
	switch err := p.getJSON(ctx, liveURL, false, &live); {
	case err == nil:
		out.Status = strings.TrimSpace(live.Status)
		out.Version = strings.TrimSpace(live.Version)
		out.Service = strings.TrimSpace(live.Service)
		got = true
	case !errors.Is(err, errHealthUnavailable):
		return nil, err
	}

	readyURL, err := p.serviceEndpoint("/ready")
	if err != nil {
		return nil, err
	}
	var ready readinessResponse
	switch err := p.getJSON(ctx, readyURL, true, &ready); {
	case err == nil:
		out.Readiness = strings.TrimSpace(ready.Status)
		out.Checks = ready.Checks
		got = true
	case !errors.Is(err, errHealthUnavailable):
		return nil, err
	}

	if !got {
		// Neither endpoint answered: say so rather than reporting an empty
		// health that reads as "healthy".
		return nil, errHealthUnavailable
	}
	return out, nil
}

// probeCapabilities reads the capability report. An older service without the
// endpoint yields nil and no error: capabilities are an optimisation, and a
// missing report is not a broken service.
func (p *Provider) probeCapabilities(ctx context.Context) (*search.ProviderCapabilities, error) {
	caps, err := p.capabilities(ctx)
	if err != nil {
		return nil, err
	}
	if caps == nil {
		return nil, nil
	}
	return &search.ProviderCapabilities{
		Providers:       caps.Providers,
		Verticals:       caps.Verticals,
		TimeRanges:      caps.TimeRanges,
		DefaultProvider: caps.DefaultProvider,
		MaxResults:      caps.MaxResults,
	}, nil
}

// errPrefix names the adapter in a diagnostic error, matching the way the
// service's own failures are reported.
const errPrefix = "scrapping-service"

// errHealthUnavailable marks "this service exposes no health endpoint".
var errHealthUnavailable = errors.New("health endpoint unavailable")

// errHealthUnreachable marks "the service could not be probed at all". It is
// distinct from an absent endpoint: an operator needs to know the difference
// between a service that does not report and one that is not answering.
var errHealthUnreachable = errors.New("health endpoint unreachable")

// serviceEndpoint resolves a service-root path (not under /v1). A configured
// base that already carries /v1 keeps it stripped for these root-level
// probes, since the service mounts health outside the version prefix.
func (p *Provider) serviceEndpoint(path string) (string, error) {
	base := strings.TrimSuffix(p.config.BaseURL, "/")
	base = strings.TrimSuffix(base, "/v1")
	if base == "" {
		return "", fmt.Errorf("%w: base_url is required", ErrInvalidConfig)
	}
	return base + path, nil
}

// getJSON performs a bounded GET and decodes the body into out.
//
// authenticated selects whether the credential is attached: /health is
// public, and sending a key to an endpoint that does not need it would put a
// secret on the wire for no reason.
func (p *Provider) getJSON(ctx context.Context, url string, authenticated bool, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("%w: %w", errHealthUnavailable, err)
	}
	req.Header.Set("Accept", "application/json")
	if authenticated {
		p.applyAuth(req)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", errHealthUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()

	// An absent endpoint is a graceful "not reported", matching how the
	// capabilities probe treats an older service.
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusNotImplemented ||
		resp.StatusCode == http.StatusMethodNotAllowed {
		return errHealthUnavailable
	}

	body, err := p.readBounded(resp.Body)
	if err != nil {
		return fmt.Errorf("%w: %v", errHealthUnreachable, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// A refusal or a server error is a fact about the service, not a
		// missing endpoint: the search call would meet the same answer.
		return fmt.Errorf("%w: HTTP %d", errHealthUnreachable, resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%w: malformed body: %v", errHealthUnreachable, err)
	}
	return nil
}
