package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/discovery"
	"github.com/Mundo-Dolphins/local-newsroom/internal/extractor"
	"github.com/Mundo-Dolphins/local-newsroom/internal/fetcher"
	"github.com/Mundo-Dolphins/local-newsroom/internal/llm"
	"github.com/Mundo-Dolphins/local-newsroom/internal/researcher"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workflow"
	"github.com/spf13/cobra"
)

// researchCmd is the "newsroom research" subcommand.
var researchCmd = &cobra.Command{
	Use:   "research",
	Short: "Research a topic from URLs or automatic discovery",
	Long: `Research a topic by fetching, extracting, and analyzing content from URLs.

This command implements the research pipeline:
  fetch -> extract -> research -> validate -> write

It takes a required topic and one or more source inputs:
  - Explicit URLs (--url): URL-only mode (v0.1 behavior)
  - SearXNG discovery (--search-base-url): automatic source discovery
  - Both: supplement mode (explicit URLs + discovered sources)

Automatic discovery uses SearXNG to search the web for sources related to
the topic, then fetches and analyzes those sources.

Examples:

  # URL-only mode (v0.1)
  newsroom research --topic "Miami Dolphins changes" \\
    --url https://example.com/article1 \\
    --url https://example.com/article2 \\
    --output dossier.json

  # Automatic discovery via SearXNG
  newsroom research --topic "Miami Dolphins injury report Week 5" \\
    --search-base-url http://raspberrypi:8080 \\
    --output dossier.json

  # Supplement mode: explicit URLs + discovered sources
  newsroom research --topic "Sports news" \\
    --url https://example.com/sports \\
    --search-base-url http://raspberrypi:8080 \\
    --search-max-queries 3 \\
    --output report.json

  # Using environment variables for SearXNG configuration
  export SEARXNG_BASE_URL="http://raspberrypi:8080"
  newsroom research --topic "Research topic" --output dossier.json`,
	RunE: doResearch,
}

// researchFlags holds the flags for the research command.
type researchFlags struct {
	topic                 string
	urls                  []string
	outputPath            string
	searchBaseURL         string
	searchLanguage        string
	searchTimeRange       string
	searchMaxQueries      int
	searchResultsPerQuery int
	searchMaxSources      int
	llmBaseURL            string
	llmModel              string
	llmAPIKey             string
	llmTimeout            float64

	// llmProviders is the ordered endpoint rotation, resolved from the same
	// chain as the flat values above. It is empty for a configuration that
	// names a single endpoint, which the workflow then reads as before.
	llmProviders []llm.Provider
	llmPark      time.Duration
	llmParkAfter int
	fetchTimeout float64
	maxSize      int64
	maxWords     int
	promptFile   string

	// Search credentials resolved from the configuration chain. There are
	// deliberately no CLI flags for them: secrets come from environment
	// variables (and environment references in the config file), never from
	// the command line.
	searchAPIKey    string
	searchAPIHeader string

	// Search provider selection (v0.10, issue #184). The scrapping-service
	// credential follows the same env-reference-only rule as the rest.
	searchProvider string
	// searchProviders is the ordered fallback chain (v0.10, issue #186).
	searchProviders        string
	searchFallbackTry      int
	searchFallbackCoolDown float64
	searchScrappingURL     string
	searchScrappingTimeout float64
	searchScrappingAPIKey  string
	searchScrappingHeader  string
	// searchBrave* and searchMojeek* are the hosted search backend settings
	// (v0.10, issue #191). Both bill per request, so both need their own
	// credential before the backend is "configured", and both carry the
	// bounds that limit how much one search may spend.
	searchBraveAPIKey    string
	searchBraveURL       string
	searchBraveCountry   string
	searchBraveSafe      string
	searchBraveTimeout   float64
	searchBraveResults   int
	searchBraveMaxPages  int
	searchMojeekAPIKey   string
	searchMojeekURL      string
	searchMojeekLanguage string
	searchMojeekSafe     bool
	searchMojeekTimeout  float64
	searchMojeekResults  int
	searchMojeekMaxPages int
	searchMojeekRestrict *bool
}

// flags are the research command flags.
var rFlags researchFlags

func init() {
	// Required flags
	researchCmd.Flags().StringVarP(&rFlags.topic, "topic", "t", "", "Research topic (required)")

	// URL flags
	researchCmd.Flags().StringSliceVarP(&rFlags.urls, "url", "u", nil, "URL to fetch (can be specified multiple times)")

	// Output flag
	researchCmd.Flags().StringVarP(&rFlags.outputPath, "output", "o", "dossier.json", "Output path for dossier JSON")

	// LLM configuration flags
	researchCmd.Flags().StringVar(&rFlags.llmBaseURL, "llm-base-url", "", "LLM API base URL (default: OMLX_BASE_URL env var)")
	researchCmd.Flags().StringVar(&rFlags.llmModel, "llm-model", "", "LLM model name (default: OMLX_MODEL env var)")
	researchCmd.Flags().StringVar(&rFlags.llmAPIKey, "llm-api-key", "", "LLM API key for authentication (default: OMLX_API_KEY env var)")
	researchCmd.Flags().Float64Var(&rFlags.llmTimeout, "llm-timeout", 120, "LLM request timeout in seconds")
	researchCmd.Flags().Float64Var(&rFlags.fetchTimeout, "fetch-timeout", 30, "HTTP fetch timeout in seconds")
	researchCmd.Flags().Int64Var(&rFlags.maxSize, "max-size", 10*1024*1024, "Maximum response size in bytes")
	researchCmd.Flags().IntVar(&rFlags.maxWords, "max-words", 50000, "Maximum words per document")
	researchCmd.Flags().StringVar(&rFlags.promptFile, "prompt-file", "", "Path to custom prompt file")

	// Search configuration flags
	researchCmd.Flags().StringVar(&rFlags.searchProvider, "search-provider", "", "search backend: searxng, scrapping-service, brave or mojeek (default: SEARCH_PROVIDER env or search.provider)")
	researchCmd.Flags().StringVar(&rFlags.searchProviders, "search-providers", "", "ordered fallback chain, tried in order until one answers (default: SEARCH_PROVIDERS env or search.providers)")
	researchCmd.Flags().StringVar(&rFlags.searchBaseURL, "search-base-url", "", "search backend base URL; applies to the selected provider (default: SEARXNG_BASE_URL env var)")
	researchCmd.Flags().StringVar(&rFlags.searchLanguage, "search-language", "", "Search language (RFC 5646 tag, e.g., 'en', 'en-US')")
	researchCmd.Flags().StringVar(&rFlags.searchTimeRange, "search-time-range", "", "Search time range (e.g., 'last_week', 'last_month', 'last_year')")
	researchCmd.Flags().IntVar(&rFlags.searchMaxQueries, "search-max-queries", 5, "Maximum search queries to execute (1-10)")
	researchCmd.Flags().IntVar(&rFlags.searchResultsPerQuery, "search-results-per-query", 10, "Maximum results per search query (1-100)")
	researchCmd.Flags().IntVar(&rFlags.searchMaxSources, "search-max-sources", 0, "Maximum candidate sources to return (0 = unlimited)")

	// Mark topic as required
	_ = researchCmd.MarkFlagRequired("topic")

	// Add help information about source modes
	researchCmd.HelpTemplate()

	rootCmd.AddCommand(researchCmd)
}

func doResearch(cmd *cobra.Command, args []string) error {
	// Validate inputs
	if rFlags.topic == "" {
		return errors.New("--topic is required")
	}

	// Resolve every setting through the full precedence chain
	// (CLI flags > environment variables > config file > built-in defaults)
	// and materialize the winners into the flag struct, which the workflow
	// config builders below read from.
	llmBaseURL, _, err := appConfig.GetString(config.SettingLLMBaseURL, flagOverride(cmd, "llm-base-url"))
	if err != nil {
		return err
	}
	llmModel, _, err := appConfig.GetString(config.SettingLLMModel, flagOverride(cmd, "llm-model"))
	if err != nil {
		return err
	}
	llmAPIKey, _, err := appConfig.GetString(config.SettingLLMAPIKey, flagOverride(cmd, "llm-api-key"))
	if err != nil {
		return err
	}
	llmTimeout, _, err := appConfig.GetFloat(config.SettingLLMTimeout, flagOverride(cmd, "llm-timeout"))
	if err != nil {
		return err
	}

	searchBaseURL, _, err := appConfig.GetString(config.SettingSearchBaseURL, flagOverride(cmd, "search-base-url"))
	if err != nil {
		return err
	}
	searchLanguage, _, err := appConfig.GetString(config.SettingSearchLanguage, flagOverride(cmd, "search-language"))
	if err != nil {
		return err
	}
	searchTimeRange, _, err := appConfig.GetString(config.SettingSearchTimeRange, flagOverride(cmd, "search-time-range"))
	if err != nil {
		return err
	}
	searchMaxQueries, _, err := appConfig.GetInt(config.SettingSearchMaxQueries, flagOverride(cmd, "search-max-queries"))
	if err != nil {
		return err
	}
	searchResultsPerQuery, _, err := appConfig.GetInt(config.SettingSearchResults, flagOverride(cmd, "search-results-per-query"))
	if err != nil {
		return err
	}
	searchMaxSources, _, err := appConfig.GetInt(config.SettingSearchMaxSources, flagOverride(cmd, "search-max-sources"))
	if err != nil {
		return err
	}
	searchAPIKey, _, err := appConfig.GetString(config.SettingSearchAPIKey, config.Override{})
	if err != nil {
		return err
	}
	searchAPIHeader, _, err := appConfig.GetString(config.SettingSearchAPIHeader, config.Override{})
	if err != nil {
		return err
	}
	searchProvider, _, err := appConfig.GetString(config.SettingSearchProvider, flagOverride(cmd, "search-provider"))
	if err != nil {
		return err
	}
	searchProviders, _, err := appConfig.GetString(config.SettingSearchProviders, flagOverride(cmd, "search-providers"))
	if err != nil {
		return err
	}
	// The breaker settings are resolved unconditionally so `research` and
	// `run` honour the same chain behaviour.
	fallbackTry, _, err := appConfig.GetInt(config.SettingSearchFallbackTry, config.Override{})
	if err != nil {
		return err
	}
	fallbackCoolDown, _, err := appConfig.GetFloat(config.SettingSearchFallbackCoolDown, config.Override{})
	if err != nil {
		return err
	}
	searchScrappingURL, _, err := appConfig.GetString(config.SettingSearchScrappingURL, config.Override{})
	if err != nil {
		return err
	}
	searchScrappingTimeout, _, err := appConfig.GetFloat(config.SettingSearchScrappingTimeout, config.Override{})
	if err != nil {
		return err
	}
	searchScrappingAPIKey, _, err := appConfig.GetString(config.SettingSearchScrappingAPIKey, config.Override{})
	if err != nil {
		return err
	}
	searchScrappingHeader, _, err := appConfig.GetString(config.SettingSearchScrappingAPIHeader, config.Override{})
	if err != nil {
		return err
	}
	searchBraveAPIKey, _, err := appConfig.GetString(config.SettingSearchBraveAPIKey, config.Override{})
	if err != nil {
		return err
	}
	searchBraveURL, _, err := appConfig.GetString(config.SettingSearchBraveURL, config.Override{})
	if err != nil {
		return err
	}
	searchBraveCountry, _, err := appConfig.GetString(config.SettingSearchBraveCountry, config.Override{})
	if err != nil {
		return err
	}
	searchBraveSafe, _, err := appConfig.GetString(config.SettingSearchBraveSafe, config.Override{})
	if err != nil {
		return err
	}
	searchBraveTimeout, _, err := appConfig.GetFloat(config.SettingSearchBraveTimeout, config.Override{})
	if err != nil {
		return err
	}
	searchBraveResults, _, err := appConfig.GetInt(config.SettingSearchBraveResults, config.Override{})
	if err != nil {
		return err
	}
	// max_pages is the setting that bounds spend on a backend that bills per
	// request. It resolves here for the same reason it does in the run path:
	// an operator who lowered it to save money must not have it silently
	// ignored by this command.
	searchBraveMaxPages, _, err := appConfig.GetInt(config.SettingSearchBraveMaxPages, config.Override{})
	if err != nil {
		return err
	}
	searchMojeekAPIKey, _, err := appConfig.GetString(config.SettingSearchMojeekAPIKey, config.Override{})
	if err != nil {
		return err
	}
	searchMojeekURL, _, err := appConfig.GetString(config.SettingSearchMojeekURL, config.Override{})
	if err != nil {
		return err
	}
	searchMojeekLanguage, _, err := appConfig.GetString(config.SettingSearchMojeekLanguage, config.Override{})
	if err != nil {
		return err
	}
	searchMojeekSafe, _, err := appConfig.GetBool(config.SettingSearchMojeekSafe, config.Override{})
	if err != nil {
		return err
	}
	searchMojeekTimeout, _, err := appConfig.GetFloat(config.SettingSearchMojeekTimeout, config.Override{})
	if err != nil {
		return err
	}
	searchMojeekResults, _, err := appConfig.GetInt(config.SettingSearchMojeekResults, config.Override{})
	if err != nil {
		return err
	}
	searchMojeekMaxPages, _, err := appConfig.GetInt(config.SettingSearchMojeekMaxPages, config.Override{})
	if err != nil {
		return err
	}
	// Restricting language is a tri-state at this boundary: the setting has a
	// default of true, so an unresolved value must stay nil rather than become
	// false, which would switch the restriction off.
	searchMojeekRestrict, _, err := appConfig.GetBool(config.SettingSearchMojeekRestrictLanguage, config.Override{})
	if err != nil {
		return err
	}

	fetchTimeout, _, err := appConfig.GetFloat(config.SettingFetchTimeout, flagOverride(cmd, "fetch-timeout"))
	if err != nil {
		return err
	}
	fetchMaxSize, _, err := appConfig.GetInt(config.SettingFetchMaxSize, flagOverride(cmd, "max-size"))
	if err != nil {
		return err
	}
	fetchMaxWords, _, err := appConfig.GetInt(config.SettingFetchMaxWords, flagOverride(cmd, "max-words"))
	if err != nil {
		return err
	}

	researchTemperature, tempSet, err := appConfig.GetFloat(config.SettingTemperature, config.Override{})
	if err != nil {
		return err
	}
	if !tempSet {
		researchTemperature = 0.3
	}
	researchMaxTokens, tokensSet, err := appConfig.GetInt(config.SettingMaxTokens, config.Override{})
	if err != nil {
		return err
	}
	if !tokensSet {
		researchMaxTokens = 50000
	}

	// Materialize resolved values into the flag struct.
	rFlags.llmBaseURL = llmBaseURL
	rFlags.llmModel = llmModel
	rFlags.llmAPIKey = llmAPIKey
	rFlags.llmTimeout = llmTimeout

	// The rotation is resolved through the same chain as everything else, so
	// `newsroom research` honours llm.providers exactly as `newsroom run` does.
	// A configuration that names one endpoint leaves this empty and the
	// workflow falls back to the flat values above.
	if settings, err := resolveLLMSettings(cmd); err == nil && len(settings.Providers) > 1 {
		rFlags.llmProviders = settings.Providers
		rFlags.llmPark = settings.Park
		rFlags.llmParkAfter = settings.ParkAfter
	}
	rFlags.searchBaseURL = searchBaseURL
	rFlags.searchLanguage = searchLanguage
	rFlags.searchTimeRange = searchTimeRange
	rFlags.searchMaxQueries = searchMaxQueries
	rFlags.searchResultsPerQuery = searchResultsPerQuery
	rFlags.searchMaxSources = searchMaxSources
	rFlags.searchAPIKey = searchAPIKey
	rFlags.searchAPIHeader = searchAPIHeader
	rFlags.searchProvider = searchProvider
	rFlags.searchProviders = searchProviders
	rFlags.searchFallbackTry = fallbackTry
	rFlags.searchFallbackCoolDown = fallbackCoolDown
	rFlags.searchScrappingURL = searchScrappingURL
	rFlags.searchScrappingTimeout = searchScrappingTimeout
	rFlags.searchScrappingAPIKey = searchScrappingAPIKey
	rFlags.searchScrappingHeader = searchScrappingHeader
	rFlags.searchBraveAPIKey = searchBraveAPIKey
	rFlags.searchBraveURL = searchBraveURL
	rFlags.searchBraveCountry = searchBraveCountry
	rFlags.searchBraveSafe = searchBraveSafe
	rFlags.searchBraveTimeout = searchBraveTimeout
	rFlags.searchBraveResults = searchBraveResults
	rFlags.searchBraveMaxPages = searchBraveMaxPages
	rFlags.searchMojeekAPIKey = searchMojeekAPIKey
	rFlags.searchMojeekURL = searchMojeekURL
	rFlags.searchMojeekLanguage = searchMojeekLanguage
	rFlags.searchMojeekSafe = searchMojeekSafe
	rFlags.searchMojeekTimeout = searchMojeekTimeout
	rFlags.searchMojeekResults = searchMojeekResults
	rFlags.searchMojeekMaxPages = searchMojeekMaxPages
	rFlags.searchMojeekRestrict = &searchMojeekRestrict
	rFlags.fetchTimeout = fetchTimeout
	rFlags.maxSize = int64(fetchMaxSize)
	rFlags.maxWords = fetchMaxWords

	// Validate URL-only mode configuration (when URLs are provided without search)
	urlsProvided := len(rFlags.urls) > 0
	// "Search configured" is provider-aware (v0.10, issue #184): the selected
	// backend must have the endpoint it needs.
	searchSettings := factory.Settings{
		Provider:          rFlags.searchProvider,
		Providers:         config.SplitProviders(rFlags.searchProviders),
		FallbackThreshold: rFlags.searchFallbackTry,
		FallbackCoolDown:  time.Duration(rFlags.searchFallbackCoolDown * float64(time.Second)),
		SearxNG:           factory.SearxNGSettings{BaseURL: rFlags.searchBaseURL},
		ScrappingService:  factory.ScrappingServiceSettings{BaseURL: rFlags.searchScrappingURL},
		// A hosted backend is configured by credential, not endpoint: both
		// publish a default host.
		Brave:  factory.BraveSettings{APIKey: rFlags.searchBraveAPIKey, BaseURL: rFlags.searchBraveURL},
		Mojeek: factory.MojeekSettings{APIKey: rFlags.searchMojeekAPIKey, BaseURL: rFlags.searchMojeekURL},
	}
	searchConfigured := searchSettings.Configured()

	// Validate at least one source mode is configured
	if !urlsProvided && !searchConfigured {
		hint := "--search-base-url, SEARXNG_BASE_URL, or search.base_url in the config file"
		if chain := searchSettings.EffectiveProviders(); len(chain) > 1 {
			hint = "every backend in the chain: " + strings.Join(chain, ", ")
		} else if searchSettings.EffectiveProvider() == search.ProviderScrappingService {
			hint = "search.scrapping_service.base_url, SCRAPPING_SERVICE_BASE_URL, or --search-provider scrapping-service in the config file"
		} else if searchSettings.EffectiveProvider() == search.ProviderBrave {
			hint = "search.brave.api_key, or BRAVE_SEARCH_API_KEY in the environment"
		} else if searchSettings.EffectiveProvider() == search.ProviderMojeek {
			hint = "search.mojeek.api_key, or MOJEEK_API_KEY in the environment"
		}
		return fmt.Errorf("at least one source mode required: provide --url(s) or configure %s", hint)
	}

	// Set up fetcher config
	fetchConfig := fetcher.Config{
		Timeout:   time.Duration(rFlags.fetchTimeout) * time.Second,
		MaxSize:   rFlags.maxSize,
		UserAgent: "local-newsroom/0.0.1",
	}

	// Set up extractor config
	extractorConfig := extractor.Config{
		MaxWordCount:       rFlags.maxWords,
		MaxPlainTextLength: 1024 * 1024,
		MaxTitleLength:     1000,
	}
	extractorConfig.Validate()

	// Set up researcher config
	researcherConfig := researcher.ClientConfig{
		Temperature:     researchTemperature,
		MaxOutputTokens: researchMaxTokens,
	}

	if rFlags.promptFile != "" {
		promptBytes, err := os.ReadFile(rFlags.promptFile)
		if err != nil {
			return fmt.Errorf("failed to read prompt file: %w", err)
		}
		researcherConfig.PromptOverride = string(promptBytes)
	}

	// Determine mode and build workflow config
	var workflowConfig workflow.Config

	if !searchConfigured {
		// URL-only mode (v0.1)
		workflowConfig = workflow.Config{
			Topic:            rFlags.topic,
			URLs:             rFlags.urls,
			OutputPath:       rFlags.outputPath,
			FetcherConfig:    fetchConfig,
			ExtractorConfig:  extractorConfig,
			ResearcherConfig: researcherConfig,
			LLMBaseURL:       rFlags.llmBaseURL,
			LLMModel:         rFlags.llmModel,
			LLMAPIKey:        rFlags.llmAPIKey,
			LLMTimeout:       rFlags.llmTimeout,
			LLMProviders:     rFlags.llmProviders,
			LLMPark:          rFlags.llmPark,
			LLMParkAfter:     rFlags.llmParkAfter,
			AutoDiscover:     false,
		}
	} else if urlsProvided {
		// Supplement mode: explicit URLs + discovered sources
		workflowConfig = buildSupplementConfig()
	} else {
		// Automatic discovery mode: search only
		workflowConfig = buildDiscoveryConfig()
	}

	// Create workflow
	w := workflow.New(workflowConfig)

	// Set up context with cancellation on interrupt
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigChan
		fmt.Fprintf(os.Stderr, "\nInterrupted, cancelling...\n")
		cancel()
	}()

	// Run the workflow
	if err := w.Run(ctx); err != nil {
		// ResearchFailure already prints detailed messages
		return err
	}

	return nil
}

// buildSupplementConfig builds workflow config for supplement mode.
func buildSupplementConfig() workflow.Config {
	return workflow.Config{
		Topic:                   rFlags.topic,
		URLs:                    rFlags.urls,
		OutputPath:              rFlags.outputPath,
		FetcherConfig:           buildFetcherConfig(),
		ExtractorConfig:         buildExtractorConfig(),
		ResearcherConfig:        buildResearcherConfig(),
		LLMBaseURL:              rFlags.llmBaseURL,
		LLMModel:                rFlags.llmModel,
		LLMAPIKey:               rFlags.llmAPIKey,
		LLMTimeout:              rFlags.llmTimeout,
		AutoDiscover:            true,
		SupplementMode:          true,
		DiscoveryConfig:         buildDiscoveryConfigInternal(),
		SearchBaseURL:           rFlags.searchBaseURL,
		SearchLanguage:          rFlags.searchLanguage,
		SearchTimeRange:         rFlags.searchTimeRange,
		SearchAPIKey:            rFlags.searchAPIKey,
		SearchAPIHeader:         rFlags.searchAPIHeader,
		SearchProvider:          rFlags.searchProvider,
		SearchProviders:         config.SplitProviders(rFlags.searchProviders),
		SearchFallbackThreshold: rFlags.searchFallbackTry,
		SearchFallbackCoolDown:  rFlags.searchFallbackCoolDown,

		SearchScrappingURL:       rFlags.searchScrappingURL,
		SearchScrappingTimeout:   rFlags.searchScrappingTimeout,
		SearchScrappingAPIKey:    rFlags.searchScrappingAPIKey,
		SearchScrappingAPIHeader: rFlags.searchScrappingHeader,

		SearchBraveAPIKey:            rFlags.searchBraveAPIKey,
		SearchBraveURL:               rFlags.searchBraveURL,
		SearchBraveCountry:           rFlags.searchBraveCountry,
		SearchBraveSafe:              rFlags.searchBraveSafe,
		SearchBraveTimeout:           rFlags.searchBraveTimeout,
		SearchBraveResults:           rFlags.searchBraveResults,
		SearchBraveMaxPages:          rFlags.searchBraveMaxPages,
		SearchMojeekAPIKey:           rFlags.searchMojeekAPIKey,
		SearchMojeekURL:              rFlags.searchMojeekURL,
		SearchMojeekLanguage:         rFlags.searchMojeekLanguage,
		SearchMojeekRestrictLanguage: rFlags.searchMojeekRestrict,
		SearchMojeekSafe:             rFlags.searchMojeekSafe,
		SearchMojeekTimeout:          rFlags.searchMojeekTimeout,
		SearchMojeekResults:          rFlags.searchMojeekResults,
		SearchMojeekMaxPages:         rFlags.searchMojeekMaxPages,
	}
}

// buildDiscoveryConfig builds workflow config for automatic discovery mode.
func buildDiscoveryConfig() workflow.Config {
	return workflow.Config{
		Topic:                   rFlags.topic,
		URLs:                    []string{},
		OutputPath:              rFlags.outputPath,
		FetcherConfig:           buildFetcherConfig(),
		ExtractorConfig:         buildExtractorConfig(),
		ResearcherConfig:        buildResearcherConfig(),
		LLMBaseURL:              rFlags.llmBaseURL,
		LLMModel:                rFlags.llmModel,
		LLMAPIKey:               rFlags.llmAPIKey,
		LLMTimeout:              rFlags.llmTimeout,
		AutoDiscover:            true,
		SupplementMode:          false,
		DiscoveryConfig:         buildDiscoveryConfigInternal(),
		SearchBaseURL:           rFlags.searchBaseURL,
		SearchLanguage:          rFlags.searchLanguage,
		SearchTimeRange:         rFlags.searchTimeRange,
		SearchAPIKey:            rFlags.searchAPIKey,
		SearchAPIHeader:         rFlags.searchAPIHeader,
		SearchProvider:          rFlags.searchProvider,
		SearchProviders:         config.SplitProviders(rFlags.searchProviders),
		SearchFallbackThreshold: rFlags.searchFallbackTry,
		SearchFallbackCoolDown:  rFlags.searchFallbackCoolDown,

		SearchScrappingURL:       rFlags.searchScrappingURL,
		SearchScrappingTimeout:   rFlags.searchScrappingTimeout,
		SearchScrappingAPIKey:    rFlags.searchScrappingAPIKey,
		SearchScrappingAPIHeader: rFlags.searchScrappingHeader,

		SearchBraveAPIKey:            rFlags.searchBraveAPIKey,
		SearchBraveURL:               rFlags.searchBraveURL,
		SearchBraveCountry:           rFlags.searchBraveCountry,
		SearchBraveSafe:              rFlags.searchBraveSafe,
		SearchBraveTimeout:           rFlags.searchBraveTimeout,
		SearchBraveResults:           rFlags.searchBraveResults,
		SearchBraveMaxPages:          rFlags.searchBraveMaxPages,
		SearchMojeekAPIKey:           rFlags.searchMojeekAPIKey,
		SearchMojeekURL:              rFlags.searchMojeekURL,
		SearchMojeekLanguage:         rFlags.searchMojeekLanguage,
		SearchMojeekRestrictLanguage: rFlags.searchMojeekRestrict,
		SearchMojeekSafe:             rFlags.searchMojeekSafe,
		SearchMojeekTimeout:          rFlags.searchMojeekTimeout,
		SearchMojeekResults:          rFlags.searchMojeekResults,
		SearchMojeekMaxPages:         rFlags.searchMojeekMaxPages,
	}
}

// buildFetcherConfig returns fetcher.Config.
func buildFetcherConfig() fetcher.Config {
	return fetcher.Config{
		Timeout:   time.Duration(rFlags.fetchTimeout) * time.Second,
		MaxSize:   rFlags.maxSize,
		UserAgent: "local-newsroom/0.0.1",
	}
}

// buildExtractorConfig returns extractor.Config.
func buildExtractorConfig() extractor.Config {
	return extractor.Config{
		MaxWordCount:       rFlags.maxWords,
		MaxPlainTextLength: 1024 * 1024,
		MaxTitleLength:     1000,
	}
}

// buildResearcherConfig returns researcher.ClientConfig.
func buildResearcherConfig() researcher.ClientConfig {
	return researcher.ClientConfig{
		Temperature:     0.3,
		MaxOutputTokens: 50000,
	}
}

// buildDiscoveryConfigInternal builds discovery.Config from flags.
func buildDiscoveryConfigInternal() discovery.Config {
	cfg := discovery.Config{
		MaxSearchQueries:         rFlags.searchMaxQueries,
		ResultsPerQuery:          rFlags.searchResultsPerQuery,
		MaxCandidates:            rFlags.searchMaxSources,
		EnableDuplicateReporting: true,
	}

	// Validate config
	if err := cfg.Validate(); err != nil {
		// Use defaults if config is invalid
		cfg = discovery.DefaultConfig()
	}

	return cfg
}
