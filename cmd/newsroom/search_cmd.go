package main

// This file implements "newsroom search" and "newsroom search check"
// (v0.10, issue #188): a diagnostics command for the search backends.
//
// # Why this is not part of a run
//
// A run discovers sources, and when discovery finds nothing the operator
// cannot tell whether the topic was quiet or the backend was down. This
// command separates the two: it asks each configured backend a small
// question and reports the answer, so the failure is attributed before a run
// is started rather than after one has been waited for.
//
// # What it reuses
//
// The command builds its backends through internal/search/factory — the same
// factory a run uses — so "the check passed" and "the run will work" cannot
// disagree about which backend is selected or which settings it reads. Only
// the per-backend construction differs (factory.BuildSingle rather than
// Build), because the question here is about each backend on its own, not
// about the chain wrapped around them.
//
// # Secrets
//
// Configuration is printed as endpoints only. Every message that leaves this
// command passes through the resolved secret values (appConfig.SecretValues),
// so a credential that somehow reached an error string is replaced before it
// reaches a terminal.

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/searchcheck"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// searchProviderCmd is the "newsroom search" command group. It holds the diagnostics
// that do not start a pipeline.
var searchProviderCmd = &cobra.Command{
	Use:   "search",
	Short: "Inspect and check the configured search backends",
	Long: `Search diagnostics.

'newsroom search check' verifies that the configured search backends actually
work before a run depends on them.`,
	Example: `  newsroom search check
  newsroom search check --provider scrapping-service
  newsroom search check --query "Miami Dolphins" --json`,
}

// searchCheckCmd is the "newsroom search check" subcommand (issue #188).
var searchCheckCmd = &cobra.Command{
	Use:   "check",
	Short: "Verify that the configured search providers work",
	Long: `Check the configured search providers and report what each one does.

For every configured backend the check reports the resolved endpoint (never a
credential), whether it is reachable, whether the credential was accepted, and
a small test query with its result count and latency. A backend that can
report on itself — scrapping-service — also reports its capabilities
(enabled backends, verticals, time ranges) and its health and readiness.

The command exits 6 when no configured provider can serve a query, so it is
usable as a gate in a script or a CI job (a usage error exits 2).

The outcome of the last check is recorded in the workspace
(<workspace>/state/search-check.json) and shown by the TUI and web UI
environment panel.`,
	Example: `  newsroom search check
  newsroom search check --provider searxng --query "best smartphones 2026"
  newsroom search check --provider scrapping-service --json`,
	RunE: doSearchCheck,
	// A check that finds nothing usable is a result, not a usage error: the
	// report is already on stdout, so dumping the command's help on top of it
	// would bury the answer in boilerplate.
	SilenceUsage: true,
}

// searchCheckFlags holds the flags for "newsroom search check".
type searchCheckFlags struct {
	provider      string
	query         string
	workspaceRoot string
	asJSON        bool
}

// flSearchCheck are the search check command flags.
var flSearchCheck searchCheckFlags

func init() {
	f := searchCheckCmd.Flags()
	f.StringVar(&flSearchCheck.provider, "provider", "",
		"check only this provider (searxng, scrapping-service, brave, mojeek); default: every configured provider")
	f.StringVar(&flSearchCheck.query, "query", searchcheck.DefaultQuery,
		"test query used by the check")
	f.StringVar(&flSearchCheck.workspaceRoot, "workspace-root", ".newsroom",
		"workspace root directory (where the last check is recorded)")
	f.BoolVar(&flSearchCheck.asJSON, "json", false, "print the report as JSON")

	searchProviderCmd.AddCommand(searchCheckCmd)
	rootCmd.AddCommand(searchProviderCmd)
}

// doSearchCheck implements "newsroom search check".
func doSearchCheck(cmd *cobra.Command, _ []string) error {
	out := cmd.OutOrStdout()

	provider, _, err := appConfig.GetString(config.SettingSearchProvider,
		flagOverride(cmd, "provider"))
	if err != nil {
		return err
	}
	providers, _, err := appConfig.GetString(config.SettingSearchProviders, config.Override{})
	if err != nil {
		return err
	}
	baseURL, _, err := appConfig.GetString(config.SettingSearchBaseURL,
		flagOverride(cmd, "search-base-url"))
	if err != nil {
		return err
	}
	apiKey, _, err := appConfig.GetString(config.SettingSearchAPIKey, config.Override{})
	if err != nil {
		return err
	}
	apiHeader, _, err := appConfig.GetString(config.SettingSearchAPIHeader, config.Override{})
	if err != nil {
		return err
	}
	ssURL, _, err := appConfig.GetString(config.SettingSearchScrappingURL, config.Override{})
	if err != nil {
		return err
	}
	ssTimeout, _, err := appConfig.GetFloat(config.SettingSearchScrappingTimeout, config.Override{})
	if err != nil {
		return err
	}
	ssAPIKey, _, err := appConfig.GetString(config.SettingSearchScrappingAPIKey, config.Override{})
	if err != nil {
		return err
	}
	ssHeader, _, err := appConfig.GetString(config.SettingSearchScrappingAPIHeader, config.Override{})
	if err != nil {
		return err
	}
	braveAPIKey, _, err := appConfig.GetString(config.SettingSearchBraveAPIKey, config.Override{})
	if err != nil {
		return err
	}
	braveURL, _, err := appConfig.GetString(config.SettingSearchBraveURL, config.Override{})
	if err != nil {
		return err
	}
	braveTimeout, _, err := appConfig.GetFloat(config.SettingSearchBraveTimeout, config.Override{})
	if err != nil {
		return err
	}
	mojeekAPIKey, _, err := appConfig.GetString(config.SettingSearchMojeekAPIKey, config.Override{})
	if err != nil {
		return err
	}
	mojeekURL, _, err := appConfig.GetString(config.SettingSearchMojeekURL, config.Override{})
	if err != nil {
		return err
	}
	mojeekTimeout, _, err := appConfig.GetFloat(config.SettingSearchMojeekTimeout, config.Override{})
	if err != nil {
		return err
	}
	mojeekLanguage, _, err := appConfig.GetString(config.SettingSearchMojeekLanguage, config.Override{})
	if err != nil {
		return err
	}

	// The backend selection mirrors what a run would use: one provider, or
	// the ordered chain when several are configured. --provider narrows the
	// check to a single link of that chain.
	settings := factory.Settings{
		Provider:  provider,
		Providers: config.SplitProviders(providers),
		SearxNG: factory.SearxNGSettings{
			BaseURL: baseURL,
			APIKey:  apiKey,
			// The adapter's own default header carries the key; an operator
			// who renamed it configured that deliberately.
			APIHeader: apiHeader,
		},
		ScrappingService: factory.ScrappingServiceSettings{
			BaseURL:     ssURL,
			APIKey:      ssAPIKey,
			APIHeader:   ssHeader,
			HTTPTimeout: time.Duration(ssTimeout * float64(time.Second)),
		},
		// The hosted backends carry their credential here. A check with no key
		// fails to build that backend, which is the honest report: the operator
		// asked about a backend they have not configured, and "not configured"
		// is more useful than a 401 from a vendor.
		Brave: factory.BraveSettings{
			APIKey:      braveAPIKey,
			BaseURL:     braveURL,
			HTTPTimeout: time.Duration(braveTimeout * float64(time.Second)),
		},
		Mojeek: factory.MojeekSettings{
			APIKey:      mojeekAPIKey,
			BaseURL:     mojeekURL,
			Language:    mojeekLanguage,
			HTTPTimeout: time.Duration(mojeekTimeout * float64(time.Second)),
		},
	}

	wanted := strings.TrimSpace(flSearchCheck.provider)
	chain := settings.EffectiveProviders()
	if wanted != "" {
		// --provider narrows the check to one backend: the operator is debugging
		// that one, and a report about the others is noise. A name outside the
		// configured chain still has settings worth checking, so it is checked
		// too; only an unknown name is refused.
		known := false
		for _, name := range search.ProviderNames() {
			if name == wanted {
				known = true
				break
			}
		}
		if !known {
			// The vocabulary is split into free and billable rather than listed
			// flat: an operator who does not know brave bills per request should
			// not have to look that up from a typo.
			return exitf(2, "unknown --provider %q: use one of %s (free, self-hosted) or %s (paid, bills per request)",
				wanted, strings.Join(freeProviders(), ", "), strings.Join(search.PaidProviders(), ", "))
		}
		chain = []string{wanted}
	}

	backends := make([]searchcheck.Backend, 0, len(chain))
	// A check runs a real query, and a billable backend charges for it. Say so
	// before spending rather than after: the operator asked to diagnose an
	// environment, not to buy a request, and a surprise on the invoice is the
	// kind of thing that makes people stop using the diagnostic.
	var billable []string
	for _, name := range chain {
		if search.IsPaid(name) {
			billable = append(billable, name)
		}
	}
	if len(billable) > 0 {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(),
			"newsroom search check: %s bills per request; this check spends one request per backend\n",
			strings.Join(billable, ", "))
	}
	for _, name := range chain {
		backend := searchcheck.Backend{Name: name, Endpoint: endpointFor(settings, name)}
		built, err := factory.BuildSingle(settings, name)
		if err != nil {
			backend.BuildErr = err
		} else {
			backend.Provider = built
		}
		backends = append(backends, backend)
	}

	checker := searchcheck.New(searchcheck.Config{
		Query:   flSearchCheck.query,
		Timeout: searchcheck.DefaultTimeout,
	}, appConfig.SecretValues(nil)...)

	report := checker.Check(cmd.Context(), backends)

	// Record the outcome so the environment panels can show it. A workspace
	// that cannot be written is not a failure of the check: the operator still
	// has the report in front of them.
	store, storeErr := searchCheckStore(flSearchCheck.workspaceRoot)
	if storeErr == nil {
		if _, err := searchcheck.Save(store, searchcheck.RecordFrom(report, provider, chain)); err != nil {
			// The report is already in front of the operator, so a workspace
			// that cannot be written is a warning, not a failure.
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(),
				"newsroom search check: could not record the result: %v\n", err)
		}
	}

	if flSearchCheck.asJSON {
		if err := searchcheck.RenderJSON(out, report); err != nil {
			return fmt.Errorf("writing report: %w", err)
		}
	} else if err := searchcheck.Render(out, report); err != nil {
		return fmt.Errorf("writing report: %w", err)
	}

	if !report.OK() {
		// Exit non-zero when no configured provider is usable: this is the
		// signal a script or CI gate reads.
		return &exitError{
			code: exitCodeSearchUnusable,
			err:  &searchCheckError{report: report},
		}
	}
	return nil
}

// endpointFor returns the configured endpoint of one backend. It is never a
// credential; the checker redacts it again before display.
func endpointFor(settings factory.Settings, name string) string {
	switch name {
	case search.ProviderScrappingService:
		return settings.ScrappingService.BaseURL
	case search.ProviderBrave:
		// Empty means the adapter's own published host, which is the normal
		// case: an operator selecting Brave does not configure an endpoint.
		return settings.Brave.BaseURL
	case search.ProviderMojeek:
		return settings.Mojeek.BaseURL
	default:
		return settings.SearxNG.BaseURL
	}
}

// freeProviders lists the known backends that do not bill per request.
//
// It is the complement of search.PaidProviders() rather than a second list,
// so a provider added to the contract lands in exactly one of the two groups
// without this file having to know which.
func freeProviders() []string {
	var free []string
	for _, name := range search.ProviderNames() {
		if !search.IsPaid(name) {
			free = append(free, name)
		}
	}
	return free
}

// searchCheckStore opens the workspace that records the last check.
func searchCheckStore(root string) (*workspace.Store, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolving workspace root: %w", err)
	}
	return workspace.NewStoreWithSanitizer(abs, run.NewSanitizer(appConfig.SecretValues(nil)...))
}

// exitCodeSearchUnusable is the exit code of a check in which no configured
// provider could serve a query. It is distinct from the generic failure code
// so a script can tell "your search environment is broken" from "the command
// failed".
const exitCodeSearchUnusable = 6

// searchCheckError reports a check in which no provider was usable. It carries
// the report so main can print the summary line while exiting non-zero.
type searchCheckError struct{ report searchcheck.Report }

// Error implements the error interface.
func (e *searchCheckError) Error() string {
	return fmt.Sprintf("no configured search provider is usable (%s)", e.report.String())
}

// Is lets callers test for the sentinel with errors.Is.
func (e *searchCheckError) Is(target error) bool {
	return errors.Is(target, searchcheck.ErrNoUsableBackend)
}
