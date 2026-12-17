// Package workflow implements the research pipeline: fetch -> extract -> research -> validate -> write.
//
// It wires together the fetcher, extractor, and researcher components to produce
// a validated dossier from user-provided URLs and a research topic.
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archiverev"
	"github.com/Mundo-Dolphins/local-newsroom/internal/discovery"
	"github.com/Mundo-Dolphins/local-newsroom/internal/extractor"
	"github.com/Mundo-Dolphins/local-newsroom/internal/extractor/html"
	"github.com/Mundo-Dolphins/local-newsroom/internal/fetcher"
	"github.com/Mundo-Dolphins/local-newsroom/internal/llm"
	llmfactory "github.com/Mundo-Dolphins/local-newsroom/internal/llm/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/planner"
	"github.com/Mundo-Dolphins/local-newsroom/internal/researcher"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/types"
)

// Config holds configuration for the research workflow.
type Config struct {
	// Topic is the research topic (required).
	Topic string

	// URLs to fetch and research.
	// When AutoDiscover is false (default), at least one URL is required.
	// When AutoDiscover is true and URLs is empty, URLs will be discovered.
	// When AutoDiscover is true and URLs is provided, supplement mode is enabled.
	URLs []string

	// OutputPath is the path to write the dossier JSON.
	OutputPath string

	// FetcherConfig configures the HTTP fetcher.
	FetcherConfig fetcher.Config

	// ExtractorConfig configures the content extractor.
	ExtractorConfig extractor.Config

	// ResearcherConfig configures the Researcher.
	ResearcherConfig researcher.ClientConfig

	// LLMBaseURL is the base URL for the OpenAI-compatible LLM endpoint.
	// Can also be set via OMLX_BASE_URL environment variable.
	LLMBaseURL string

	// LLMModel is the model name to use.
	// Can also be set via OMLX_MODEL environment variable.
	LLMModel string

	// LLMAPIKey is the API key for LLM authentication.
	// Can also be set via OMLX_API_KEY environment variable.
	LLMAPIKey string

	// LLMTimeout is the timeout for LLM requests in seconds.
	LLMTimeout float64

	// LLMProviders is the ordered rotation of LLM endpoints to try (issue
	// #246). When empty, the workflow falls back to the single endpoint
	// described by LLMBaseURL, LLMModel and LLMAPIKey, which is what every
	// caller that predates the rotation supplies.
	LLMProviders []llm.Provider

	// LLMPark is how long an endpoint is skipped after repeated availability
	// failures. Zero means the llm package default.
	LLMPark time.Duration

	// LLMParkAfter is how many consecutive availability failures park an
	// endpoint. Zero means the llm package default.
	LLMParkAfter int

	// FetchTimeout is the timeout for HTTP fetch requests in seconds.
	FetchTimeout float64

	// AutoDiscover enables automatic source discovery from the topic.
	// When true and URLs is empty, discovery is performed before fetching.
	// When true and URLs is provided, supplement mode merges discovered URLs.
	// When false (default), requires explicit URLs.
	AutoDiscover bool

	// DiscoveryConfig configures the source discovery process.
	// Only used when AutoDiscover is true.
	DiscoveryConfig discovery.Config

	// PlannersPromptOverride is an optional prompt override for the Search Query Planner.
	// If empty, uses the search-planner.prompt file from prompts/search-planner.prompt.
	PlannerPromptOverride string

	// DiscoveryService is an optional discovery service instance.
	// If nil, a new Discovery instance is created with DiscoveryConfig.
	// This allows dependency injection for testing.
	DiscoveryService discoveryService

	// SupplementMode enables supplement mode when AutoDiscover is true.
	// In supplement mode, explicit URLs are fetched first, then discovered
	// URLs are appended (with deduplication). When false, discovered URLs
	// only (no explicit URLs) are used.
	SupplementMode bool

	// SearchProvider selects the search backend (v0.10, issue #184): "searxng"
	// (the default, and the only value before v0.10) or "scrapping-service".
	// An empty value means "searxng", so pre-v0.10 configurations are
	// unaffected.
	SearchProvider string

	// SearchProviders is the ordered fallback chain (v0.10, issue #186): the
	// backends tried in order until one answers. Can also be set via
	// SEARCH_PROVIDERS. An empty value means the chain is SearchProvider
	// alone.
	SearchProviders []string

	// SearchFallbackThreshold is how many consecutive availability failures
	// open a backend's circuit breaker (0 uses the default).
	SearchFallbackThreshold int
	// SearchFallbackCoolDown is how long an open circuit stays open, in
	// seconds (0 uses the default).
	SearchFallbackCoolDown float64

	// SearchBaseURL is the base URL for the SearXNG search instance.
	// Required when AutoDiscover is true. Can also be set via SEARXNG_BASE_URL.
	SearchBaseURL string

	// SearchLanguage is the preferred language for search results.
	// RFC 5646 language tag (e.g., "en", "en-US", "es").
	// Can also be set via SEARXNG_SEARCH_LANGUAGE.
	SearchLanguage string

	// SearchTimeRange specifies time range for search results.
	// SearXNG-specific values like "last_week", "last_month", "last_year".
	// Can also be set via SEARXNG_SEARCH_TIME_RANGE.
	SearchTimeRange string

	// SearchAPIHeader is the header name for SearXNG API key.
	// Can also be set via SEARXNG_API_HEADER.
	SearchAPIKey string

	// SearchAPIHeader is the header name for SearXNG API key.
	// Can also be set via SEARXNG_API_HEADER.
	SearchAPIHeader string

	// SearchScrappingURL is the scrapping-service root URL. Only read when
	// SearchProvider selects that backend.
	SearchScrappingURL string
	// SearchScrappingTimeout is the scrapping-service request timeout in
	// seconds (0 uses the factory default).
	SearchScrappingTimeout float64
	// SearchScrappingAPIKey is the resolved scrapping-service credential.
	SearchScrappingAPIKey string
	// SearchScrappingAPIHeader is the header carrying SearchScrappingAPIKey.
	SearchScrappingAPIHeader string

	// SearchBraveAPIKey is the resolved Brave subscription token. Only read
	// when SearchProvider selects that backend (v0.10, issue #191).
	SearchBraveAPIKey string
	// SearchBraveURL overrides Brave's published host.
	// Can also be set via BRAVE_SEARCH_BASE_URL.
	SearchBraveURL string
	// SearchBraveCountry targets results at a country.
	// Can also be set via BRAVE_SEARCH_COUNTRY.
	SearchBraveCountry string
	// SearchBraveSafe is the adult-content filter ("off", "moderate",
	// "strict"). Empty uses Brave's own default.
	// Can also be set via BRAVE_SEARCH_SAFE_SEARCH.
	SearchBraveSafe string
	// SearchBraveTimeout is the Brave request timeout in seconds (0 uses the
	// factory default).
	SearchBraveTimeout float64
	// SearchBraveResults is results per billable request (0 uses the
	// adapter's default).
	SearchBraveResults int
	// SearchBraveMaxPages caps the billable requests one search may make (0
	// uses the adapter's default). This is the setting that bounds spend, so
	// it resolves like every other cost setting rather than being dropped.
	SearchBraveMaxPages int

	// SearchMojeekAPIKey is the resolved Mojeek API key. Only read when
	// SearchProvider selects that backend (v0.10, issue #191).
	SearchMojeekAPIKey string
	// SearchMojeekURL overrides Mojeek's published host.
	// Can also be set via MOJEEK_BASE_URL.
	SearchMojeekURL string
	// SearchMojeekLanguage restricts results to an ISO 639-1 language.
	// Can also be set via MOJEEK_SEARCH_LANGUAGE.
	SearchMojeekLanguage string
	// SearchMojeekRestrictLanguage restricts results to the language instead
	// of merely favouring it. Nil leaves the adapter's default in place, which
	// is what keeps "unset" distinguishable from "off".
	SearchMojeekRestrictLanguage *bool
	// SearchMojeekSafe filters adult content.
	// Can also be set via MOJEEK_SAFE_SEARCH.
	SearchMojeekSafe bool
	// SearchMojeekTimeout is the Mojeek request timeout in seconds (0 uses the
	// factory default).
	SearchMojeekTimeout float64
	// SearchMojeekResults is results per billable request (0 uses the
	// adapter's default).
	SearchMojeekResults int
	// SearchMojeekMaxPages caps the billable requests one search may make (0
	// uses the adapter's default).
	SearchMojeekMaxPages int

	// ArchiveConfig enables optional archive retrieval to supplement
	// live web sources with historical archive chunks.
	// When enabled, the workflow will query the archive for relevant
	// chunks based on the research topic.
	ArchiveConfig archiverev.Config
}

// Workflow performs the research pipeline.
type Workflow struct {
	config Config
}

// New creates a new Workflow with the given configuration.
func New(cfg Config) *Workflow {
	return &Workflow{config: cfg}
}

// Run executes the research pipeline.
//
// It performs these steps:
// 1. If AutoDiscover is enabled and no URLs provided, discover source candidates
// 2. If SupplementMode is enabled, merge explicit URLs with discovered candidates
// 3. Fetch all URLs concurrently
// 4. Extract documents from successful fetches
// 5. Send normalized documents to the Researcher
// 6. Validate the generated dossier
// 7. Write the dossier to the output path
//
// Returns an error if any step fails. Invalid output (malformed JSON, invalid
// references, missing required fields) causes a clear non-zero exit.
func (w *Workflow) Run(ctx context.Context) error {
	// Validate inputs
	if w.config.Topic == "" {
		return fmt.Errorf("topic is required")
	}

	// Determine the final URLs to fetch
	var finalURLs []string

	if w.config.AutoDiscover {
		// Discovery mode: either discover only or supplement mode
		if w.config.SupplementMode && len(w.config.URLs) > 0 {
			// Supplement mode: fetch explicit URLs first, then discovered
			// Step 1a: Fetch explicit URLs
			fetchClient := fetcher.NewClient(w.config.FetcherConfig)
			explicitFetchResults := fetchClient.FetchMany(ctx, w.config.URLs)

			// Collect successful fetches from explicit URLs
			var explicitSuccesses []fetcher.FetchItem
			var fetchErrors []fetchFailure
			for _, result := range explicitFetchResults {
				if result.Success {
					explicitSuccesses = append(explicitSuccesses, result)
				} else {
					fetchErrors = append(fetchErrors, fetchFailure{
						URL: result.URL,
						Err: result.Error,
					})
				}
			}

			// If all explicit URL fetches failed, fail clearly
			if len(explicitSuccesses) == 0 && len(fetchErrors) > 0 {
				return &ResearchFailure{
					Type:          "fetch_failure",
					Message:       "All explicit URL fetches failed",
					FetchFailures: convertToFetchFailures(fetchErrors),
				}
			}

			// Report partial failures
			if len(fetchErrors) > 0 {
				fmt.Fprintf(os.Stderr, "Warning: %d of %d explicit URLs failed to fetch:\n", len(fetchErrors), len(w.config.URLs))
				for _, failure := range convertToFetchFailures(fetchErrors) {
					fmt.Fprintf(os.Stderr, "  %s: %s\n", failure.String(), failure.Err.Error())
				}
				fmt.Fprintf(os.Stderr, "Proceeding with %d successful explicit fetches and discovery...\n", len(explicitSuccesses))
			}

			// Collect explicit URLs for deduplication
			explicitURLs := make([]string, 0, len(explicitSuccesses))
			for _, ex := range explicitSuccesses {
				explicitURLs = append(explicitURLs, ex.Result.FinalURL)
			}

			// Step 1b: Discover additional sources
			discService, discErr := w.getDiscoveryService()
			if discErr != nil {
				// Discovery service not configured - fail with clear error
				return &ResearchFailure{
					Type:    "config_error",
					Message: "discovery service not configured: " + discErr.Error(),
				}
			}
			candidates, err := discService.Discover(ctx, w.config.Topic, "", nil)
			if err != nil {
				// Discovery failure in supplement mode - continue with explicit URLs
				fmt.Fprintf(os.Stderr, "Warning: discovery failed: %v. Proceeding with explicit URLs only.\n", err)
				finalURLs = explicitURLs
			} else if len(candidates.Candidates) == 0 {
				// No candidates discovered - continue with explicit URLs
				fmt.Fprintf(os.Stderr, "Warning: no candidates discovered. Proceeding with explicit URLs only.\n")
				finalURLs = explicitURLs
			} else {
				// Merge explicit and discovered URLs with deduplication
				finalURLs = mergeURLs(explicitURLs, extractCandidateURLs(candidates.Candidates))
			}

			// Continue to extraction with explicit success results
			return w.continueFromFetches(ctx, explicitSuccesses, finalURLs)
		} else if len(w.config.URLs) == 0 {
			// Discovery only: discover URLs first
			// Step 1: Discover sources
			discService, discErr := w.getDiscoveryService()
			if discErr != nil {
				// Discovery service not configured - fail with clear error
				return &ResearchFailure{
					Type:    "config_error",
					Message: "discovery service not configured: " + discErr.Error(),
				}
			}
			candidates, err := discService.Discover(ctx, w.config.Topic, "", nil)
			if err != nil {
				// Discovery failure - return structured error
				var de *discovery.DiscoveryError
				if discovery.IsDiscoveryError(err) != nil {
					de = discovery.IsDiscoveryError(err)
					return &ResearchFailure{
						Type:              "discovery_failure",
						Message:           de.Message,
						DiscoveryQueryErr: de.QueryResults,
					}
				}
				return &ResearchFailure{
					Type:    "discovery_failure",
					Message: "source discovery failed: " + err.Error(),
				}
			}

			if len(candidates.Candidates) == 0 {
				return &ResearchFailure{
					Type:    "discovery_failure",
					Message: "no source candidates discovered",
				}
			}

			// Extract URLs from candidates
			finalURLs = extractCandidateURLs(candidates.Candidates)

			// Step 2: Fetch discovered URLs
			return w.continueFromFetches(ctx, nil, finalURLs)
		} else {
			// AutoDiscover true but URLs provided - this is not a valid combination
			// unless SupplementMode is enabled
			return &ResearchFailure{
				Type:    "config_error",
				Message: "AutoDiscover=true with URLs provided requires SupplementMode=true",
			}
		}
	} else {
		// Explicit mode (v0.1): URLs must be provided
		if len(w.config.URLs) == 0 {
			return fmt.Errorf("at least one URL is required")
		}

		// Step 1: Fetch all URLs
		fetchClient := fetcher.NewClient(w.config.FetcherConfig)
		fetchResults := fetchClient.FetchMany(ctx, w.config.URLs)

		// Continue to extraction with explicit URLs
		return w.continueFromFetches(ctx, fetchResults, w.config.URLs)
	}
}

// continueFromFetches continues the pipeline from fetch results, supporting
// both explicit fetches (when SupplementMode is enabled) and discovered URLs.
func (w *Workflow) continueFromFetches(ctx context.Context, explicitSuccesses []fetcher.FetchItem, finalURLs []string) error {
	var fetchResults []fetcher.FetchItem

	if explicitSuccesses != nil {
		// In supplement mode, we already have successful fetches
		fetchResults = explicitSuccesses
	} else {
		// Fetch discovered URLs
		fetchClient := fetcher.NewClient(w.config.FetcherConfig)
		fetchResults = fetchClient.FetchMany(ctx, finalURLs)
	}

	// Collect successful fetches and report failures
	var successfulURLs []string
	var fetchErrors []fetchFailure
	for _, result := range fetchResults {
		if result.Success {
			successfulURLs = append(successfulURLs, result.Result.FinalURL)
		} else {
			fetchErrors = append(fetchErrors, fetchFailure{
				URL: result.URL,
				Err: result.Error,
			})
		}
	}

	// If all fetches failed, report and fail
	if len(fetchErrors) == len(fetchResults) {
		return &ResearchFailure{
			Type:          "fetch_failure",
			Message:       "All URL fetches failed",
			FetchFailures: convertToFetchFailures(fetchErrors),
		}
	}

	// Report partial fetch failures
	if len(fetchErrors) > 0 {
		fmt.Fprintf(os.Stderr, "Warning: %d of %d URLs failed to fetch:\n", len(fetchErrors), len(fetchResults))
		for _, failure := range convertToFetchFailures(fetchErrors) {
			fmt.Fprintf(os.Stderr, "  %s: %s\n", failure.String(), failure.Err.Error())
		}
		fmt.Fprintf(os.Stderr, "Proceeding with %d successful fetches...\n", len(successfulURLs))
	}

	// Step: Extract documents from successful fetches
	extractorConfig := w.config.ExtractorConfig
	extractorConfig.Validate()
	hex := html.New(extractorConfig)

	var documents []types.Document
	var extractionErrors []extractionFailure
	for _, result := range fetchResults {
		if !result.Success {
			continue
		}

		doc, err := hex.Extract(extractor.Input{
			Source:  fetchResultToSource(result.Result),
			Content: result.Result.Body,
		})

		if err != nil {
			extractionErr := err.(*extractor.ExtractionError)
			extractionErrors = append(extractionErrors, extractionFailure{
				URL:      result.URL,
				FinalURL: result.Result.FinalURL,
				Err:      extractionErr,
			})
			continue
		}

		documents = append(documents, *doc)
	}

	// If all extractions failed, report and fail
	if len(documents) == 0 {
		return &ResearchFailure{
			Type:               "extraction_failure",
			Message:            "All extractions failed",
			FetchFailures:      convertToFetchFailures(fetchErrors),
			ExtractionFailures: convertToExtractionFailures(extractionErrors),
		}
	}

	// Report partial extraction failures
	if len(extractionErrors) > 0 {
		fmt.Fprintf(os.Stderr, "Warning: %d of %d URLs failed extraction:\n", len(extractionErrors), len(successfulURLs))
		for _, failure := range convertToExtractionFailures(extractionErrors) {
			fmt.Fprintf(os.Stderr, "  %s: %s\n", failure.String(), failure.Err.Error())
		}
		fmt.Fprintf(os.Stderr, "Proceeding with %d successfully extracted documents...\n", len(documents))
	}

	// Step: Retrieve archive chunks to supplement live sources
	var allDocuments []types.Document
	var archiveResult *archiverev.RetrieveResult
	var archiveErr error

	if w.config.ArchiveConfig.ArchiveStore != nil {
		// Perform archive retrieval
		archiveClient := archiverev.New(w.config.ArchiveConfig)
		archiveResult, archiveErr = archiveClient.Retrieve(ctx, w.config.Topic, w.config.URLs)
		if archiveErr != nil {
			// Archive retrieval failure - warn but continue if we have live sources
			// This is not a fail-fast error
			fmt.Fprintf(os.Stderr, "Warning: archive retrieval failed: %v. Proceeding with live sources only.\n", archiveErr)
			archiveResult = nil
		}
	}

	// Combine live and archive documents
	if archiveResult != nil && len(archiveResult.Documents) > 0 {
		// Prepend archive documents to live documents
		// This gives them prominence in the prompt
		allDocuments = append(archiveResult.Documents, documents...)
		fmt.Fprintf(os.Stderr, "Supplementing with %d archive document(s) from %d source(s).\n",
			len(archiveResult.Documents), len(archiveResult.SourceIDs))
	}
	if archiveResult == nil || len(archiveResult.Documents) == 0 {
		// No archive supplementation
		allDocuments = documents
	}

	// Step: Generate dossier using the Researcher
	llmModel := w.config.LLMModel
	if llmModel == "" {
		llmModel = os.Getenv("OMLX_MODEL")
	}

	// If no model is configured, use a sensible default
	if llmModel == "" {
		llmModel = DefaultLLMModel
	}

	// Set up LLM client
	llmClient, err := w.buildLLMClient()
	if err != nil {
		return &ResearchFailure{
			Type:    "llm_config",
			Message: err.Error(),
		}
	}

	resConfig := w.config.ResearcherConfig
	resConfig.TimeNow = nil // Will be set by New if not already
	r, err := researcher.New(llmClient, llmModel, resConfig)
	if err != nil {
		return &ResearchFailure{
			Type:    "researcher_init",
			Message: fmt.Sprintf("failed to initialize researcher: %v", err),
		}
	}

	dossier, err := r.Generate(ctx, w.config.Topic, allDocuments)
	if err != nil {
		return &ResearchFailure{
			Type:    "researcher_error",
			Message: fmt.Sprintf("research failed: %v", err),
		}
	}

	// Step: Validate the dossier
	if err := dossier.Validate(); err != nil {
		return &ResearchFailure{
			Type:    "dossier_validation",
			Message: fmt.Sprintf("dossier validation failed: %v", err),
		}
	}

	// Step: Write the dossier to output path
	if err := writeDossier(w.config.OutputPath, dossier); err != nil {
		return &ResearchFailure{
			Type:    "output_error",
			Message: fmt.Sprintf("failed to write dossier: %v", err),
		}
	}

	if _, err := fmt.Fprintf(os.Stdout, "Dossier written to %s\n", w.config.OutputPath); err != nil {
		return err
	}
	return nil
}

// getDiscoveryService returns the configured discovery service.
// When AutoDiscover is enabled, it constructs a discovery.Discovery instance
// from DiscoveryConfig if DiscoveryService is not explicitly set.
func (w *Workflow) getDiscoveryService() (discoveryService, error) {
	if w.config.DiscoveryService != nil {
		return w.config.DiscoveryService, nil
	}

	// Construct discovery service from DiscoveryConfig
	if w.config.DiscoveryConfig.MaxSearchQueries == 0 {
		w.config.DiscoveryConfig = discovery.DefaultConfig()
	}

	// Build SearXNG provider from discovery config
	// The discovery.Config should contain search provider info
	discService, err := w.buildDiscoveryServiceFromConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to build discovery service: %w", err)
	}

	return discService, nil
}

// buildDiscoveryServiceFromConfig constructs a discovery.Discovery from the config.
func (w *Workflow) buildDiscoveryServiceFromConfig() (*discovery.Discovery, error) {
	settings := w.searchSettings()
	if !settings.Configured() {
		return nil, fmt.Errorf("no search base URL configured. %s", settingsHint(settings))
	}

	// Build LLM client for planner
	_, llmModel, _ := w.getLLMConfig()

	llmClient, err := w.buildLLMClient()
	if err != nil {
		return nil, err
	}

	// Build planner
	plannerConfig := planner.Config{
		MinQueries:      2,
		MaxQueries:      w.config.DiscoveryConfig.MaxSearchQueries,
		Temperature:     0.5,
		MaxOutputTokens: 4000,
		PromptOverride:  w.config.PlannerPromptOverride,
	}

	// Adapt llmClient to planner.Client interface
	adapter := &llmToPlannerClientAdapter{
		client: llmClient,
		model:  llmModel,
	}

	plg, err := planner.New(adapter, llmModel, plannerConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create planner: %w", err)
	}

	// Validate and create the search provider through the factory: the
	// workflow layer no longer knows which backend it is talking to.
	provider, err := factory.Build(settings)
	if err != nil {
		return nil, fmt.Errorf("failed to create search provider: %w", err)
	}

	// Create discovery service
	discService := discovery.NewDiscovery(plg, provider, w.config.DiscoveryConfig)

	return discService, nil
}

// searchSettings maps the workflow configuration onto the search factory
// input, applying the workflow's own environment fallbacks
// (SEARXNG_BASE_URL and friends). It is the single place this layer turns
// configuration into a backend selection (v0.10, issue #184).
func (w *Workflow) searchSettings() factory.Settings {
	provider := w.config.SearchProvider
	if provider == "" {
		if env := os.Getenv("SEARCH_PROVIDER"); env != "" {
			provider = env
		}
	}

	providers := w.config.SearchProviders
	if len(providers) == 0 {
		if env := os.Getenv("SEARCH_PROVIDERS"); env != "" {
			providers = splitList(env)
		}
	}

	baseURL := w.config.SearchBaseURL
	if baseURL == "" {
		baseURL = os.Getenv("SEARXNG_BASE_URL")
	}
	apiHeader := w.config.SearchAPIHeader
	if apiHeader == "" {
		apiHeader = os.Getenv("SEARXNG_API_HEADER")
	}

	scrappingURL := w.config.SearchScrappingURL
	if scrappingURL == "" {
		scrappingURL = os.Getenv("SCRAPPING_SERVICE_BASE_URL")
	}
	scrappingHeader := w.config.SearchScrappingAPIHeader
	if scrappingHeader == "" {
		scrappingHeader = os.Getenv("SCRAPPING_SERVICE_API_HEADER")
	}

	// The hosted backends (v0.10, issue #191) read their own environment
	// names rather than the SearXNG ones: a hosted API has no operator-hosted
	// endpoint to override, so what remains to fall back on is the credential
	// and its tuning.
	braveURL := w.config.SearchBraveURL
	if braveURL == "" {
		braveURL = os.Getenv("BRAVE_SEARCH_BASE_URL")
	}
	braveCountry := w.config.SearchBraveCountry
	if braveCountry == "" {
		braveCountry = os.Getenv("BRAVE_SEARCH_COUNTRY")
	}
	braveSafe := w.config.SearchBraveSafe
	if braveSafe == "" {
		braveSafe = os.Getenv("BRAVE_SEARCH_SAFE_SEARCH")
	}

	mojeekURL := w.config.SearchMojeekURL
	if mojeekURL == "" {
		mojeekURL = os.Getenv("MOJEEK_BASE_URL")
	}
	mojeekLanguage := w.config.SearchMojeekLanguage
	if mojeekLanguage == "" {
		mojeekLanguage = os.Getenv("MOJEEK_SEARCH_LANGUAGE")
	}
	mojeekSafe := w.config.SearchMojeekSafe
	if !mojeekSafe {
		if raw := os.Getenv("MOJEEK_SAFE_SEARCH"); raw != "" {
			if on, err := strconv.ParseBool(raw); err == nil {
				mojeekSafe = on
			}
		}
	}

	timeout := searchTimeout(w.config.SearchScrappingTimeout, "SCRAPPING_SERVICE_TIMEOUT")

	return factory.Settings{
		Provider:          provider,
		Providers:         providers,
		FallbackThreshold: w.config.SearchFallbackThreshold,
		FallbackCoolDown:  time.Duration(w.config.SearchFallbackCoolDown * float64(time.Second)),
		SearxNG: factory.SearxNGSettings{
			BaseURL:         baseURL,
			HTTPTimeout:     30 * time.Second,
			MaxResponseSize: 1024 * 1024,
			UserAgent:       "local-newsroom/0.0.1",
			APIKey:          w.config.SearchAPIKey,
			APIHeader:       apiHeader,
		},
		ScrappingService: factory.ScrappingServiceSettings{
			BaseURL:     scrappingURL,
			APIKey:      w.config.SearchScrappingAPIKey,
			APIHeader:   scrappingHeader,
			HTTPTimeout: timeout,
		},
		Brave: factory.BraveSettings{
			APIKey:         w.config.SearchBraveAPIKey,
			BaseURL:        braveURL,
			Country:        braveCountry,
			SafeSearch:     braveSafe,
			HTTPTimeout:    searchTimeout(w.config.SearchBraveTimeout, "BRAVE_SEARCH_TIMEOUT"),
			ResultsPerPage: w.config.SearchBraveResults,
			MaxPages:       w.config.SearchBraveMaxPages,
		},
		Mojeek: factory.MojeekSettings{
			APIKey:           w.config.SearchMojeekAPIKey,
			BaseURL:          mojeekURL,
			Language:         mojeekLanguage,
			RestrictLanguage: w.config.SearchMojeekRestrictLanguage,
			SafeSearch:       mojeekSafe,
			HTTPTimeout:      searchTimeout(w.config.SearchMojeekTimeout, "MOJEEK_TIMEOUT"),
			ResultsPerPage:   w.config.SearchMojeekResults,
			MaxPages:         w.config.SearchMojeekMaxPages,
		},
	}
}

// searchTimeout resolves one backend's request timeout from the config value,
// falling back to its environment variable. Every backend has its own name
// because a hosted API's timeout is a property of that vendor's latency, not of
// the operator's deployment.
func searchTimeout(seconds float64, envName string) time.Duration {
	if seconds <= 0 {
		if raw := os.Getenv(envName); raw != "" {
			if secs, err := strconv.ParseFloat(raw, 64); err == nil {
				seconds = secs
			}
		}
	}
	return time.Duration(seconds * float64(time.Second))
}

// settingsHint names the settings that would make the selected backend
// usable, keeping the "no search base URL configured" error actionable per
// provider.
func settingsHint(s factory.Settings) string {
	// A configured chain needs every link, so the hint names them all rather
	// than guessing which one is missing.
	if chain := s.EffectiveProviders(); len(chain) > 1 {
		return "Configure every backend in search.providers (" + strings.Join(chain, ", ") + "), " +
			"or SEARCH_PROVIDERS."
	}
	if s.EffectiveProvider() == search.ProviderScrappingService {
		return "Set SCRAPPING_SERVICE_BASE_URL (or search.scrapping_service.base_url)."
	}
	if s.EffectiveProvider() == search.ProviderBrave {
		return "Set BRAVE_SEARCH_API_KEY (or search.brave.api_key)."
	}
	if s.EffectiveProvider() == search.ProviderMojeek {
		return "Set MOJEEK_API_KEY (or search.mojeek.api_key)."
	}
	return "Set SEARXNG_BASE_URL or use --search-base-url."
}

// splitList splits a comma-separated list setting into trimmed, non-empty
// elements. It mirrors the spelling internal/config gives the same value.
func splitList(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if item := strings.TrimSpace(part); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// getLLMConfig returns LLM configuration from workflow config or environment.
func (w *Workflow) getLLMConfig() (string, string, string) {
	// Precedence: workflow config -> environment variables
	baseURL := w.config.LLMBaseURL
	if baseURL == "" {
		baseURL = os.Getenv("OMLX_BASE_URL")
	}

	model := w.config.LLMModel
	if model == "" {
		model = os.Getenv("OMLX_MODEL")
	}

	apiKey := w.config.LLMAPIKey
	if apiKey == "" {
		apiKey = os.Getenv("OMLX_API_KEY")
	}

	return baseURL, model, apiKey
}

// buildLLMClient builds the client the researcher and the planner talk to.
//
// Both used to assemble llm.Config by hand from the same four values, which
// meant the default timeout and the "nothing is configured" message were
// written twice. They go through the factory now, so a workflow with a
// rotation behaves like the run stack with one.
func (w *Workflow) buildLLMClient() (llm.Client, error) {
	settings := llmfactory.Settings{
		Park:      w.config.LLMPark,
		ParkAfter: w.config.LLMParkAfter,
		// The workflow writes its operational warnings to standard error
		// throughout, so the rotation reports here rather than somewhere the
		// rest of the package does not look.
		Logf: func(format string, args ...any) { fmt.Fprintf(os.Stderr, format, args...) },
	}

	if len(w.config.LLMProviders) > 0 {
		settings.Providers = append(settings.Providers, w.config.LLMProviders...)
	} else {
		baseURL, model, apiKey := w.getLLMConfig()
		if baseURL == "" {
			return nil, errors.New("no LLM endpoint configured. Set OMLX_BASE_URL or use --llm-base-url")
		}
		if model == "" {
			model = DefaultLLMModel
		}
		settings.Providers = append(settings.Providers, llm.Provider{
			Name:    llmfactory.ProviderNameFor(baseURL),
			BaseURL: baseURL,
			Model:   model,
			APIKey:  apiKey,
			Timeout: defaultDuration(w.config.LLMTimeout),
		})
	}

	return llmfactory.Build(settings)
}

// llmToPlannerClientAdapter adapts llm.Client to planner.Client.
// This is needed because llm.Client and planner.Client use different
// request/response types (llm.Request/Response vs planner.Request/Response).
type llmToPlannerClientAdapter struct {
	client llm.Client
	model  string
}

// Complete implements planner.Client by converting between types.
func (a *llmToPlannerClientAdapter) Complete(ctx context.Context, req planner.Request) (planner.Response, error) {
	// Convert planner.Request to llm.Request
	llmReq := llm.Request{
		SystemPrompt:    req.SystemPrompt,
		UserPrompt:      req.UserPrompt,
		Model:           req.Model,
		Temperature:     req.Temperature,
		MaxOutputTokens: req.MaxOutputTokens,
	}

	// Call the underlying llm client
	llmResp, err := a.client.Complete(ctx, llmReq)
	if err != nil {
		return planner.Response{}, err
	}

	// Convert llm.Response to planner.Response
	return planner.Response{Content: llmResp.Content}, nil
}

// discoveryService is an interface for source discovery services.
// This abstraction allows dependency injection and testing without
// coupling the workflow to specific discovery implementations.
type discoveryService interface {
	// Discover performs source discovery and returns candidates.
	// The candidates can then be used as URLs for fetching.
	// The variadic options (v0.6 editorial recipes) allow a run to narrow
	// discovery (seed queries); callers that pass none get the standard
	// planner-driven behavior.
	Discover(ctx context.Context, topic string, language string, timeRangeHint *planner.TimeRangeHint, opts ...discovery.Option) (*discovery.DiscoveryResult, error)
}

// fetchFailure represents a failed URL fetch (internal type).
type fetchFailure struct {
	URL      string
	FinalURL string
	Err      *fetcher.FetchError
}

// FetchFailure represents a failed URL fetch.
type FetchFailure struct {
	URL      string
	FinalURL string
	Err      *fetcher.FetchError
}

func (f FetchFailure) String() string {
	if f.URL != "" {
		return f.URL
	}
	return f.FinalURL
}

// extractionFailure represents a failed document extraction (internal type).
type extractionFailure struct {
	URL      string
	FinalURL string
	Err      *extractor.ExtractionError
}

// ExtractionFailure represents a failed document extraction.
type ExtractionFailure struct {
	URL      string
	FinalURL string
	Err      *extractor.ExtractionError
}

func (e ExtractionFailure) String() string {
	if e.URL != "" {
		return e.URL
	}
	return e.FinalURL
}

// convertToFetchFailures converts internal fetchFailures to public FetchFailures.
func convertToFetchFailures(internal []fetchFailure) []FetchFailure {
	result := make([]FetchFailure, 0, len(internal))
	for _, f := range internal {
		result = append(result, FetchFailure(f))
	}
	return result
}

// convertToExtractionFailures converts internal extractionFailures to public ExtractionFailures.
func convertToExtractionFailures(internal []extractionFailure) []ExtractionFailure {
	result := make([]ExtractionFailure, 0, len(internal))
	for _, f := range internal {
		result = append(result, ExtractionFailure(f))
	}
	return result
}

// extractCandidateURLs extracts URLs from a list of discovery candidates.
func extractCandidateURLs(candidates []discovery.Candidate) []string {
	result := make([]string, 0, len(candidates))
	for _, c := range candidates {
		result = append(result, c.CandidateURL)
	}
	return result
}

// mergeURLs merges two URL lists with deduplication, preserving explicit URLs first.
// Explicit URLs appear first in the result, followed by discovered URLs that are not duplicates.
func mergeURLs(explicitURLs, discoveredURLs []string) []string {
	seen := make(map[string]bool)
	result := make([]string, 0, len(explicitURLs)+len(discoveredURLs))

	// Add explicit URLs first
	for _, url := range explicitURLs {
		normalized := strings.ToLower(strings.TrimSpace(url))
		if !seen[normalized] {
			seen[normalized] = true
			result = append(result, url)
		}
	}

	// Add discovered URLs that are not duplicates
	for _, url := range discoveredURLs {
		normalized := strings.ToLower(strings.TrimSpace(url))
		if !seen[normalized] {
			seen[normalized] = true
			result = append(result, url)
		}
	}

	return result
}

// ResearchFailure is a structured error for research pipeline failures.
type ResearchFailure struct {
	Type               string
	Message            string
	FetchFailures      []FetchFailure
	ExtractionFailures []ExtractionFailure
	DiscoveryQueryErr  []discovery.QueryResult
}

func (r *ResearchFailure) Error() string {
	if r.Message != "" {
		return r.Message
	}
	return "research failed"
}

// IsFailFast returns true if the failure type indicates the entire pipeline should stop.
func (r *ResearchFailure) IsFailFast() bool {
	switch r.Type {
	case "llm_config", "researcher_init", "researcher_error", "dossier_validation", "discovery_failure", "config_error":
		return true
	default:
		return false
	}
}

// writeDossier marshals the dossier to JSON and writes it to the output path.
func writeDossier(outputPath string, dossier *researcher.ResearchDossier) error {
	jsonBytes, err := json.MarshalIndent(dossier, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal dossier: %w", err)
	}

	// Write atomically: write to temp file, then rename
	tempPath := outputPath + ".tmp." + fmt.Sprintf("%d", os.Getpid())
	// 0600: dossiers contain fetched content and unpublished claims.
	// #nosec G703 -- tempPath derives from the operator-supplied --output path;
	// writing where the local single-user CLI's operator asked is its purpose.
	if err := os.WriteFile(tempPath, jsonBytes, 0600); err != nil {
		return fmt.Errorf("failed to write temp file: %w", err)
	}

	// Atomic rename
	if err := os.Rename(tempPath, outputPath); err != nil {
		// Clean up temp file on failure
		_ = os.Remove(tempPath)
		return fmt.Errorf("failed to rename temp file: %w", err)
	}

	return nil
}

// fetchResultToSource converts a fetcher.FetchResult to a types.Source.
func fetchResultToSource(result *fetcher.FetchResult) types.Source {
	source := types.Source{
		StableID:    fetchResultStableID(result),
		OriginalURL: result.FinalURL,
		SourceType:  types.SourceTypeWeb,
		RetrievedAt: result.RetrievedAt,
		FetchStatus: fetcher.FetchStatusFromResult(result),
		Metadata:    fetchResultMetadata(result),
	}
	return source
}

// fetchResultStableID generates a deterministic stable ID for a fetch result.
func fetchResultStableID(result *fetcher.FetchResult) string {
	// Use the final URL and retrieved time to create a stable ID
	// In production, you might want to use a hash of the URL + timestamp
	now := result.RetrievedAt.Format("2006-01-02T15:04:05Z")
	return strings.ReplaceAll(result.FinalURL, ":", "-") + "-" + now
}

// fetchResultMetadata extracts metadata from the fetch result.
func fetchResultMetadata(result *fetcher.FetchResult) map[string]string {
	meta := make(map[string]string)

	if result.ContentType != "" {
		meta["content_type"] = result.ContentType
	}

	if result.ContentLength > 0 {
		meta["content_length"] = fmt.Sprintf("%d", result.ContentLength)
	}

	if result.HTTPStatus > 0 {
		meta["http_status"] = fmt.Sprintf("%d", result.HTTPStatus)
	}

	// Include relevant headers
	headerKeys := []string{"x-request-id", "server", "date"}
	for _, key := range headerKeys {
		if val := result.Headers.Get(key); val != "" {
			meta[key] = val
		}
	}

	return meta
}

// defaultDuration converts seconds to time.Duration, defaulting to 60 seconds.
// DefaultLLMModel is the model the workflow assumes when nothing is
// configured. It is a common default for a local oMLX endpoint, chosen so a
// workflow started without a model still produces something rather than
// failing on an empty model name.
const DefaultLLMModel = "llama3.1:8b"

func defaultDuration(seconds float64) time.Duration {
	if seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return 60 * time.Second // 60 seconds
}

// NewDiscoveryService creates a new discovery service from configuration.
// This is a convenience function for production use when you want to use
// discovery.Discovery with default dependencies.
//
// To use this function, you must provide:
//   - planner: A discovery.Planner implementation
//   - provider: A search.Provider implementation
//
// Example:
//
//	discCfg := workflow.DefaultDiscoveryConfig()
//	discService := workflow.NewDiscoveryService(
//		planner.New(plannerClient, "local-llm", plannerCfg),
//		searchProvider,
//		discCfg,
//	)
//	wfConfig := workflow.Config{
//		Topic:            "European AI regulations",
//		AutoDiscover:     true,
//		DiscoveryService: discService,
//	}
func NewDiscoveryService(planner discovery.Planner, provider search.Provider, cfg discovery.Config) *discovery.Discovery {
	return discovery.NewDiscovery(planner, provider, cfg)
}
