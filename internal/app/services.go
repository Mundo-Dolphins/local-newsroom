package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
	"github.com/Mundo-Dolphins/local-newsroom/internal/archiverev"
	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/corpus"
	"github.com/Mundo-Dolphins/local-newsroom/internal/discovery"
	"github.com/Mundo-Dolphins/local-newsroom/internal/embedding"
	"github.com/Mundo-Dolphins/local-newsroom/internal/extractor"
	"github.com/Mundo-Dolphins/local-newsroom/internal/extractor/html"
	"github.com/Mundo-Dolphins/local-newsroom/internal/factcheck"
	"github.com/Mundo-Dolphins/local-newsroom/internal/fetcher"
	"github.com/Mundo-Dolphins/local-newsroom/internal/finalchecker"
	"github.com/Mundo-Dolphins/local-newsroom/internal/followup"
	"github.com/Mundo-Dolphins/local-newsroom/internal/llm"
	llmfactory "github.com/Mundo-Dolphins/local-newsroom/internal/llm/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/orchestrator"
	"github.com/Mundo-Dolphins/local-newsroom/internal/planner"
	"github.com/Mundo-Dolphins/local-newsroom/internal/profiles"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
	"github.com/Mundo-Dolphins/local-newsroom/internal/renderers"
	"github.com/Mundo-Dolphins/local-newsroom/internal/researcher"
	"github.com/Mundo-Dolphins/local-newsroom/internal/retrieval"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/verifier"
	"github.com/Mundo-Dolphins/local-newsroom/internal/writer"
)

// The run planning layer is UI-agnostic (issue #172): the CLI, the TUI, and
// any future front end (e.g. `newsroom serve`) share this single wiring of
// configuration resolution and stage-service construction. No pipeline logic
// is duplicated between front ends.

type runResolved struct {
	llmBaseURL string
	llmModel   string
	llmAPIKey  string
	llmTimeout float64
	// llmEndpoints is the resolved rotation (issue #246): the ordered
	// endpoints tried until one answers. A single-endpoint configuration
	// produces a one-entry list, which is what every run looked like before
	// the rotation existed.
	llmEndpoints []config.LLMEndpoint
	// llmPark is how long a failing endpoint is skipped, and llmParkAfter how
	// many consecutive failures it takes to skip it.
	llmPark        time.Duration
	llmParkAfter   int
	searchProvider string
	// searchProviders is the resolved ordered fallback chain as configured
	// (v0.10, issue #186); "" means the chain is just searchProvider.
	searchProviderChain    string
	searchFallbackTry      int
	searchFallbackCoolDown float64
	searchBaseURL          string
	searchLanguage         string
	searchTimeRange        string
	// searchScrapping* are the scrapping-service backend settings
	// (v0.10, issue #184); they are only consulted when searchProvider
	// selects that backend.
	searchScrappingURL     string
	searchScrappingTimeout float64
	searchScrappingAPIKey  string
	searchScrappingHeader  string
	// searchBrave* and searchMojeek* are the hosted search backend settings
	// (v0.10, issue #191). Both bill per request, so both resolve an
	// unconditional credential and are only consulted when the operator has
	// selected them.
	searchBraveAPIKey    string
	searchBraveURL       string
	searchBraveTimeout   float64
	searchBraveCountry   string
	searchBraveSafe      string
	searchBraveResults   int
	searchBraveMaxPages  int
	searchMojeekAPIKey   string
	searchMojeekURL      string
	searchMojeekTimeout  float64
	searchMojeekLanguage string
	// searchMojeekRestrictLanguage restricts Mojeek results to the configured
	// language rather than merely favouring it.
	searchMojeekRestrictLanguage bool
	searchMojeekSafe             bool
	searchMojeekResults          int
	searchMojeekMaxPages         int
	searchMaxQueries             int
	searchResults                int
	maxSources                   int
	fetchTimeout                 float64
	fetchMaxSize                 int
	fetchMaxWords                int
	archiveDB                    string
	archiveSet                   bool
	// embedBaseURL, embedModel, embedAPIKey and embedTimeout are the embedding
	// endpoint settings. A run that reads the corpus has to query with the
	// model that embedded it, so they are resolved like every other setting
	// rather than discovered inside the reader (issue #249).
	embedBaseURL  string
	embedModel    string
	embedAPIKey   string
	embedTimeout  float64
	rerankEnabled bool
	rerankModel   string
	// archiveExplicit reports whether the operator configured an archive path
	// rather than the built-in default applying. A material reference is only
	// honoured against an archive the operator asked for: reading a default
	// path would create an archive file nobody configured.
	archiveExplicit           bool
	archiveTopK               int
	memoryEnabled             bool
	memorySet                 bool
	memoryDBPath              string
	memoryMaxEntities         int
	factCheckEnabled          bool
	factCheckMaxPostGraphemes int
	factCheckNameExceptions   []string
	profilesRoot              string
	profilesName              string
	profilesNameSet           bool
	bundleRoot                string
	publication               string
	language                  string
	languageSource            string
	temperature               float64
	maxTokens                 int
	tone                      string
	format                    string
	formatSource              string
	quality                   float64
}

// embeddingProviderFor builds the embedder a corpus query is answered with.
//
// A nil return means "let the retriever use its own default", which is a fake
// embedder. That is honest here rather than clever: retrieval without a real
// endpoint cannot rank anything, and a reader that silently invented vectors
// would produce confidently wrong passages. An operator who turns corpus
// retrieval on without configuring embeddings is told by the results, not by a
// silent downgrade.
func embeddingProviderFor(r *runResolved) embedding.Embedder {
	if strings.TrimSpace(r.embedBaseURL) == "" {
		return nil
	}
	// A zero timeout is left at zero: the embedding client applies its own
	// default, and a second default here would silently win over it.
	timeout := time.Duration(r.embedTimeout * float64(time.Second))
	return embedding.NewClient(embedding.Config{
		BaseURL:        r.embedBaseURL,
		EmbeddingModel: r.embedModel,
		Timeout:        timeout,
		APIKey:         r.embedAPIKey,
	})
}

// rerankerFor builds the optional second-stage reranker.
//
// It returns nil unless the operator enabled reranking. The reranker is a
// second network call per retrieval, so it is a cost the operator authorises
// in configuration rather than something a recipe can spend per run.
func rerankerFor(r *runResolved) retrieval.Reranker {
	if !r.rerankEnabled {
		return nil
	}
	cfg := retrieval.NewRerankerConfig()
	if r.embedBaseURL != "" {
		cfg = cfg.WithBaseURL(r.embedBaseURL)
	}
	if strings.TrimSpace(r.rerankModel) != "" {
		cfg = cfg.WithModel(r.rerankModel)
	}
	if timeout := time.Duration(r.embedTimeout * float64(time.Second)); timeout > 0 {
		cfg = cfg.WithTimeout(timeout)
	}
	if strings.TrimSpace(r.embedAPIKey) != "" {
		cfg = cfg.WithAPIKey(r.embedAPIKey)
	}
	reranker, err := retrieval.NewReranker(cfg)
	if err != nil {
		// A reranker that cannot be built is not fatal: retrieval still works,
		// just without the second stage. Failing the whole run over an optional
		// ranking refinement would be worse than dropping it.
		return nil
	}
	return reranker
}

// newLLMClient builds the client the pipeline holds from the resolved run
// settings.
//
// It returns llm.Client rather than a concrete client because the stages only
// ever hold the interface, and because with more than one endpoint configured
// what comes back is a rotation, not a single endpoint. The stages must not
// have to know which it is.
func (r *runResolved) newLLMClient() llm.Client {
	client, err := llmfactory.Build(r.llmSettings())
	if err != nil {
		// The run stack builds its client from settings that were resolved and
		// validated before it got here, so a failure here is a configuration
		// error the operator has to fix rather than something to retry.
		fmt.Fprintf(os.Stderr, "newsroom: %v\n", err)
		return nil
	}
	return client
}

// llmSettings maps the resolved run settings onto the LLM factory input.
//
// It is the only place the app layer turns configuration into an endpoint
// selection, so the run stack and `newsroom config show` cannot disagree about
// which endpoint a run would use.
func (r *runResolved) llmSettings() llmfactory.Settings {
	settings := llmfactory.Settings{
		Park:      r.llmPark,
		ParkAfter: r.llmParkAfter,
		Logf:      func(format string, args ...any) { fmt.Fprintf(os.Stderr, format, args...) },
	}
	for _, e := range r.llmEndpoints {
		settings.Providers = append(settings.Providers, llm.Provider{
			Name:                   e.Name,
			BaseURL:                e.BaseURL,
			Model:                  e.Model,
			APIKey:                 e.APIKey,
			Timeout:                e.Timeout,
			Quota429MeansExhausted: e.Quota429MeansExhausted,
		})
	}

	// A caller that resolved the single-endpoint settings directly, rather
	// than through config.LLMRotation, still gets a client. The flat fields are
	// what the run manifest reports, so silently building nothing from them
	// would make the run fail on a configuration that reads fine.
	if len(settings.Providers) == 0 && r.llmBaseURL != "" {
		settings.Providers = append(settings.Providers, llm.Provider{
			Name:    llmfactory.ProviderNameFor(r.llmBaseURL),
			BaseURL: r.llmBaseURL,
			Model:   r.llmModel,
			APIKey:  r.llmAPIKey,
			Timeout: time.Duration(r.llmTimeout * float64(time.Second)),
		})
	}
	return settings
}

// searchSettings maps the resolved run settings onto the search factory
// input. It is the only place the app layer translates configuration into a
// backend selection, so the run stack and `search check` cannot disagree
// about which backend a run would use.
func (r *runResolved) searchSettings() factory.Settings {
	// Mojeek's language restriction is a pointer at the factory boundary so an
	// unset value stays unset rather than resolving to "do not restrict",
	// which is the opposite of the documented default.
	restrictLanguage := r.searchMojeekRestrictLanguage
	return factory.Settings{
		Provider:          r.searchProvider,
		Providers:         config.SplitProviders(r.searchProviderChain),
		FallbackThreshold: r.searchFallbackTry,
		FallbackCoolDown:  time.Duration(r.searchFallbackCoolDown * float64(time.Second)),
		SearxNG: factory.SearxNGSettings{
			BaseURL:   r.searchBaseURL,
			UserAgent: "local-newsroom/0.5",
		},
		ScrappingService: factory.ScrappingServiceSettings{
			BaseURL:     r.searchScrappingURL,
			APIKey:      r.searchScrappingAPIKey,
			APIHeader:   r.searchScrappingHeader,
			HTTPTimeout: time.Duration(r.searchScrappingTimeout * float64(time.Second)),
		},
		Brave: factory.BraveSettings{
			APIKey:         r.searchBraveAPIKey,
			BaseURL:        r.searchBraveURL,
			HTTPTimeout:    time.Duration(r.searchBraveTimeout * float64(time.Second)),
			Country:        r.searchBraveCountry,
			SafeSearch:     r.searchBraveSafe,
			ResultsPerPage: r.searchBraveResults,
			MaxPages:       r.searchBraveMaxPages,
		},
		Mojeek: factory.MojeekSettings{
			APIKey:           r.searchMojeekAPIKey,
			BaseURL:          r.searchMojeekURL,
			HTTPTimeout:      time.Duration(r.searchMojeekTimeout * float64(time.Second)),
			Language:         r.searchMojeekLanguage,
			RestrictLanguage: &restrictLanguage,
			SafeSearch:       r.searchMojeekSafe,
			ResultsPerPage:   r.searchMojeekResults,
			MaxPages:         r.searchMojeekMaxPages,
		},
	}
}

// searchConfigHint names the settings that would make the selected backend
// usable, so a "search is not configured" error points at the right keys
// instead of always blaming search.base_url.
func searchConfigHint(s factory.Settings) string {
	// A chain names every backend it needs, so the hint lists them rather than
	// guessing which one the operator forgot.
	if chain := s.EffectiveProviders(); len(chain) > 1 {
		return "configure every backend in search.providers (" + strings.Join(chain, ", ") + ")"
	}
	switch s.EffectiveProvider() {
	case search.ProviderScrappingService:
		return "set search.scrapping_service.base_url (or SCRAPPING_SERVICE_BASE_URL) " +
			"and select it with search.provider: scrapping-service"
	case search.ProviderBrave:
		return "set search.brave.api_key (or BRAVE_SEARCH_API_KEY) " +
			"and select it with search.provider: brave; Brave bills every search request"
	case search.ProviderMojeek:
		return "set search.mojeek.api_key (or MOJEEK_API_KEY) " +
			"and select it with search.provider: mojeek; Mojeek bills every search request"
	default:
		return "--search-base-url (or SEARXNG_BASE_URL / search.base_url)"
	}
}

// serviceInputs carries the resolved inputs for stage service construction.
type serviceInputs struct {
	llm            llm.Client
	resolved       *runResolved
	followUp       bool
	archiveEnabled bool
	profile        profiles.Injector
	// recipe (v0.6) is the resolved editorial recipe for a recipe run (nil
	// for standard runs); recipeInputs are its resolved input values.
	recipe       *recipes.Resolved
	recipeInputs []recipes.ResolvedInput
	// retrieval is the resolved archive query for a recipe that asked for
	// corpus retrieval (issue #249); nil means the run reads no corpus, which
	// is the default and leaves the run exactly as it was.
	retrieval *corpus.Query
}

// buildRunServices constructs the production stage services and returns the
// completed orchestrator config. followUp and archiveEnabled gate the
// optional services (they mirror what the run's manifest snapshot records,
// so a resumed run builds the same stack).
func buildRunServices(ctx context.Context, cfg orchestrator.Config, in serviceInputs) (orchestrator.Config, error) {
	_ = ctx
	r := in.resolved

	// A corpus request with no archive is refused before anything is built.
	// Plan.go makes the same refusal earlier, while the run can still be
	// corrected; this is the second line, for a caller that got here another
	// way. Checking first means the refusal does not depend on which optional
	// service happened to be constructed before it.
	if in.retrieval != nil && !in.archiveEnabled {
		return cfg, fmt.Errorf("retrieval mode %q was requested but no archive is configured (archive.db_path)", recipes.RetrievalModeCorpus)
	}

	plannerService, err := planner.New(orchestrator.NewPlannerClient(in.llm, r.llmModel), r.llmModel, planner.Config{
		MaxQueries:      r.searchMaxQueries,
		Temperature:     r.temperature,
		MaxOutputTokens: r.maxTokens,
	})
	if err != nil {
		return cfg, fmt.Errorf("planner: %w", err)
	}
	cfg.Planner = plannerService

	settings := r.searchSettings()
	if settings.Configured() {
		provider, err := factory.Build(settings)
		if err != nil {
			return cfg, fmt.Errorf("search provider: %w", err)
		}
		cfg.SearchProvider = provider
		cfg.Discovery = discovery.NewDiscovery(plannerService, provider, discovery.Config{
			MaxSearchQueries:         r.searchMaxQueries,
			ResultsPerQuery:          r.searchResults,
			MaxCandidates:            cfg.MaxSources,
			EnableDuplicateReporting: true,
		})
	}

	cfg.Fetcher = orchestrator.NewFetchAdapter(fetcher.NewClient(fetcher.Config{
		Timeout:   time.Duration(r.fetchTimeout * float64(time.Second)),
		MaxSize:   int64(r.fetchMaxSize),
		UserAgent: "local-newsroom/0.5",
	}))
	cfg.Extractor = orchestrator.NewExtractAdapter(html.New(extractor.Config{
		MaxWordCount:       r.fetchMaxWords,
		MaxPlainTextLength: 1024 * 1024,
		MaxTitleLength:     1000,
	}))

	// Editorial memory (v0.7, issue #145): the memory is opt-in. When
	// enabled, the orchestrator's MemoryService projects bounded hints from
	// the memory database into the planner and researcher prompts; the
	// final-check no-bypass guard (finalchecker) applies regardless, so a
	// hinted value can never enter the artifact as a verified claim.
	//
	// A missing or unreadable database degrades to pre-memory behavior:
	// the run continues without hints and a warning is recorded (the run's
	// stage warning mechanism carries it through the manifest). The memory
	// service is the single reader of the database for the run, so its
	// Close (deferred by the caller) releases the SQLite handle.
	if r.memoryDBPath == "" {
		r.memoryDBPath = "./.newsroom/memory"
	}
	// The deterministic fact-check gate (issue #247) reads its options here
	// rather than in the orchestrator so the run's config snapshot stays the
	// single place its behaviour is decided.
	cfg.FactCheck = factCheckOptions(r)

	if r.memoryEnabled {
		mc := orchestrator.MemoryConfig{
			Enabled:     r.memoryEnabled,
			DBPath:      r.memoryDBPath,
			MaxEntities: r.memoryMaxEntities,
		}
		svc, err := orchestrator.NewMemoryService(ctx, mc)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: editorial memory could not be opened (%s); continuing without memory hints\n", err.Error())
		} else {
			cfg.Memory = svc
			cfg.MemoryClose = svc.Close
		}
	}

	// The researcher's memory-hint block is projected per call (the
	// orchestrator's research stage), not baked into the client config:
	// this keeps a config-level MemoryHints empty so a bare Generate (e.g.
	// from follow-up research) never carries hints silently.
	cfg.Research, err = researcher.New(in.llm, r.llmModel, researcher.ClientConfig{
		Temperature:     r.temperature,
		MaxOutputTokens: r.maxTokens,
		Instructions:    recipeResearchInstructions(in.recipe),
	})
	if err != nil {
		return cfg, fmt.Errorf("researcher: %w", err)
	}

	// The content planner for a recipe run (nil for standard runs): it
	// turns the recipe's blueprint into the content plan the write stage
	// persists and enforces.
	cfg.ContentPlanner, err = buildContentPlanner(in.llm, r.llmModel, in.recipe)
	if err != nil {
		return cfg, fmt.Errorf("content planner: %w", err)
	}
	_ = in.recipeInputs

	cfg.Verify, err = verifier.New(in.llm, r.llmModel, verifier.VerifierConfig{
		Temperature:     0,
		MaxOutputTokens: r.maxTokens,
		// The deterministic check runs over the claim statements too, and
		// reports through the verification notes rather than failing: a claim
		// the sources do not back is one the writer qualifies, and the
		// enforcing gate is the artifact-level one in the orchestrator.
		FactCheck: r.factCheckEnabled,
	})
	if err != nil {
		return cfg, fmt.Errorf("verifier: %w", err)
	}

	writerConfig := writer.WriterConfig{
		Temperature:        r.temperature,
		MaxOutputTokens:    r.maxTokens,
		Language:           r.language,
		Tone:               r.tone,
		RecipeInstructions: recipeWriterInstructions(in.recipe),
	}
	if in.profile != nil {
		writerConfig.ProfileInjector = in.profile
	}
	// The writer produces the artifact shape the render stage expects: the
	// run's output format maps directly onto the artifact type, so a
	// --format thread run gets a thread artifact (with posts) and --format
	// hybrid gets both body and posts. cfg.Format carries the run's format:
	// the current configuration for a new run, and the run's recorded
	// snapshot for a resume (see formatForResume), which keeps the writer
	// and the render stage in agreement across a format change.
	switch cfg.Format {
	case orchestrator.FormatThread:
		writerConfig.ArtifactType = string(contracts.ArtifactTypeThread)
	case orchestrator.FormatHybrid:
		writerConfig.ArtifactType = string(contracts.ArtifactTypeHybrid)
	default:
		writerConfig.ArtifactType = string(contracts.ArtifactTypeArticle)
	}
	writeService, err := writer.New(in.llm, r.llmModel, writerConfig)
	if err != nil {
		return cfg, fmt.Errorf("writer: %w", err)
	}
	cfg.Write = orchestrator.NewWriteAdapter(writeService)

	cfg.Check, err = finalchecker.New(in.llm, r.llmModel, finalchecker.CheckerConfig{
		Temperature: 0,
		Language:    r.language,
	})
	if err != nil {
		return cfg, fmt.Errorf("final checker: %w", err)
	}

	cfg.Markdown = renderers.NewMarkdownRenderer()
	cfg.Thread = renderers.NewThreadRenderer()

	if in.archiveEnabled {
		if r.archiveDB == "" {
			return cfg, errors.New("archive retrieval is enabled for this run but no archive database is configured (archive.db_path)")
		}
		sqliteStore, err := archive.NewSQLiteStore(r.archiveDB)
		if err != nil {
			return cfg, fmt.Errorf("opening archive: %w", err)
		}
		avCfg := archiverev.Config{
			ArchiveStore:       sqliteStore,
			MaxArchivedSources: cfg.ArchiveTopK,
		}
		if in.retrieval != nil {
			// A recipe that asked for corpus retrieval reads the archive
			// through the scoped semantic path instead of the keyword search.
			// The reader replaces, it does not supplement: both would return
			// passages for the same topic under different ranking rules, and
			// the run only asked for one of them.
			reader, err := corpus.NewReader(sqliteStore, corpus.Options{
				TopK:     in.retrieval.TopKOrDefault(),
				Reranker: rerankerFor(r),
				Embedder: embeddingProviderFor(r),
			})
			if err != nil {
				return cfg, fmt.Errorf("corpus reader: %w", err)
			}
			avCfg.Corpus = reader
			avCfg.CorpusQuery = *in.retrieval
		}
		cfg.Archive = orchestrator.NewArchiveAdapter(archiverev.New(avCfg))
	}

	if in.followUp {
		if cfg.SearchProvider == nil {
			return cfg, fmt.Errorf("follow-up is enabled for this run but no search provider is configured (%s)", searchConfigHint(in.resolved.searchSettings()))
		}
		cfg.FollowUp = orchestrator.NewFollowUpService(
			followup.New(followup.FollowUpConfig{TimeNow: time.Now}),
			cfg.Planner,
			cfg.SearchProvider,
			cfg.Fetcher,
			cfg.Extractor,
			cfg.Research,
		)
	}

	// Editorial memory (v0.7, issue #145): the memory is opt-in. When
	// enabled, the orchestrator's MemoryService projects bounded hints from
	// the memory database into the planner and researcher prompts; the
	// final-check no-bypass guard (finalchecker) applies regardless, so a
	// hinted value can never enter the artifact as a verified claim.
	//
	// A missing or unreadable database degrades to pre-memory behavior:
	// the run continues without hints and a warning records the reason. The
	// memory service is also the single reader of the database for the run,
	// so its Close (deferred by the caller) releases the SQLite handle.
	if r.memoryDBPath == "" {
		r.memoryDBPath = "./.newsroom/memory"
	}
	mc := orchestrator.MemoryConfig{
		Enabled:     r.memoryEnabled,
		DBPath:      r.memoryDBPath,
		MaxEntities: r.memoryMaxEntities,
	}
	if r.memoryEnabled {
		svc, err := orchestrator.NewMemoryService(ctx, mc)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: editorial memory could not be opened (%s); continuing without memory hints\n", err.Error())
		} else {
			cfg.Memory = svc
			cfg.MemoryClose = svc.Close
		}
	}
	return cfg, nil
}

// dedupeURLs removes duplicate and empty URLs, preserving order.
func dedupeURLs(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, u := range in {
		u = strings.TrimSpace(u)
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
	}
	return out
}

// maxSourcesOrDefault applies the default source bound.
func maxSourcesOrDefault(n int) int {
	if n <= 0 {
		return orchestrator.DefaultMaxSources
	}
	return n
}

// factCheckOptions converts the resolved settings into the gate's options.
// A nil result disables the gate.
func factCheckOptions(r *runResolved) *factcheck.Options {
	if !r.factCheckEnabled {
		return nil
	}
	if r.factCheckMaxPostGraphemes < 0 {
		// The config validator already rejects a negative ceiling; this is the
		// second line of defence for a caller that built the settings by hand.
		r.factCheckMaxPostGraphemes = 0
	}
	return &factcheck.Options{
		MaxPostGraphemes: r.factCheckMaxPostGraphemes,
		NameExceptions:   r.factCheckNameExceptions,
	}
}
