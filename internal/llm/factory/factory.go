// Package factory builds the LLM client the pipeline holds, from the resolved
// endpoint configuration.
//
// # Why a factory
//
// Four different places in the newsroom construct an LLM client: the CLI's
// research command, the app's run stack, and the workflow's researcher and
// planner. Each of them used to assemble llm.Config by hand, which meant the
// default timeout, the credential handling and the "what do I tell the
// operator when nothing is configured" message were written four times and
// could drift. They now agree, because there is one place that builds a client.
//
// It mirrors internal/search/factory: the factory translates already-resolved
// values into a client, and never reads the config file itself. Deciding where
// a value came from stays with the caller, so a CLI flag override and a config
// file entry cannot be resolved two different ways by two different layers.
package factory

import (
	"fmt"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/llm"
)

// Settings is the resolved LLM endpoint configuration.
type Settings struct {
	// Providers is the ordered rotation. The first entry is the endpoint the
	// pipeline prefers; the rest exist to be used when the earlier ones cannot
	// answer. It is never empty in a working configuration.
	Providers []llm.Provider

	// Park is how long an endpoint is skipped after repeated availability
	// failures. Zero means the llm package default.
	Park time.Duration

	// ParkAfter is how many consecutive availability failures park an
	// endpoint. Zero means the llm package default.
	ParkAfter int

	// Logf receives the rotation's operational lines. Nil means nothing is
	// logged.
	Logf func(format string, args ...any)
}

// Configured reports whether there is an endpoint to call.
//
// "Configured" means an endpoint is reachable in principle, not that the
// credential is present: a local oMLX endpoint needs no key at all, and
// refusing to build a client without one would break the common case.
func (s Settings) Configured() bool {
	return len(s.Providers) > 0
}

// Hint is the actionable message shown when nothing is configured.
//
// It names every way to supply the value — flag, environment variable and
// config file key — because an operator who has been told "no LLM endpoint
// configured" needs to know which of the three they forgot.
func (s Settings) Hint() string {
	if s.Configured() {
		return ""
	}
	return "no LLM endpoint configured: set --llm-base-url and --llm-model, " +
		"or OMLX_BASE_URL and OMLX_MODEL, or llm.base_url and llm.model in the config file"
}

// Build returns the client the pipeline holds.
//
// It returns a single-endpoint client when the rotation has one entry, so the
// overwhelmingly common configuration is unchanged: no park bookkeeping, no
// ordering, and a client that behaves exactly as it did before the rotation
// existed.
func Build(s Settings) (llm.Client, error) {
	if !s.Configured() {
		return nil, fmt.Errorf("%s", s.Hint())
	}

	rotation, err := llm.NewRotatingClient(llm.RotationConfig{
		Providers: s.Providers,
		Park:      s.Park,
		ParkAfter: s.ParkAfter,
		Logf:      s.Logf,
	})
	if err != nil {
		return nil, err
	}
	return rotation, nil
}

// Single returns the settings for one endpoint, built from the values a
// single-endpoint configuration produces.
//
// It exists so the call sites that still resolve one base URL, one model and
// one credential describe their configuration in the same shape as a rotation,
// rather than each inventing a one-element list.
func Single(baseURL, model, apiKey string, timeout time.Duration) Settings {
	if baseURL == "" {
		return Settings{}
	}
	return Settings{
		Providers: []llm.Provider{{
			Name:    ProviderNameFor(baseURL),
			BaseURL: baseURL,
			Model:   model,
			APIKey:  apiKey,
			Timeout: timeout,
		}},
	}
}

// ProviderNameFor names the endpoint described by a base URL, so a
// single-endpoint configuration still gets a name to appear in logs and in the
// run manifest.
//
// The name is derived from the URL's host rather than chosen by the operator
// because there is no operator-chosen name in a single-endpoint configuration,
// and an unnamed provider cannot be recorded.
func ProviderNameFor(baseURL string) string {
	const schemeSep = "://"
	rest := baseURL
	if i := strings.Index(rest, schemeSep); i >= 0 {
		rest = rest[i+len(schemeSep):]
	}
	// Drop any path, query and fragment, leaving authority.
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	// Drop the userinfo. A base URL may carry credentials, and this name is
	// logged after every completion and recorded in the run manifest, so
	// keeping it would put an API key into a file that is diffed and posted.
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	if rest == "" {
		return "llm"
	}
	return rest
}
