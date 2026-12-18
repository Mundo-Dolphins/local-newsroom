// Package config implements persistent configuration for the newsroom CLI
// (v0.5).
//
// # Precedence
//
// Every setting resolves with a single deterministic precedence chain:
//
//	CLI flags  >  environment variables  >  config file  >  built-in defaults
//
// A CLI flag only participates when the user explicitly provided it (an
// explicitly empty flag value is treated as "not provided"). Environment
// variables are only consulted when the corresponding variable is set to a
// non-empty value. Config file fields that are absent fall through; fields
// that are present (including explicit zero values) are honored.
//
// # Config file
//
// The config file is a small YAML document with one section per service:
//
//	llm, search, embedding, rerank, archive, fetch, chunk, profiles, editorial, defaults
//
// Lookup order when no --config flag is given:
//
//  1. $NEWSROOM_CONFIG (when set; an existing file is required)
//  2. ./.newsroom.yaml and ./.newsroom.yml (current directory)
//  3. $XDG_CONFIG_HOME/newsroom/config.yaml (or ~/.config/newsroom/config.yaml)
//  4. ~/.newsroom.yaml
//
// The first existing file wins; when no file exists the CLI runs on built-in
// defaults and environment variables only.
//
// # Secrets
//
// Credentials are never stored in the config file. Secret fields (api_key)
// only accept an environment reference, e.g. `api_key: {env: OMLX_API_KEY}`;
// a literal secret is a load-time error. Any key whose name looks like a
// credential must use the same env-reference form. Resolved/effective output
// (newsroom config show, run-manifest snapshots) always redacts secret
// values using the internal/run redaction rules.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// SchemaVersion is the config file schema version understood by this release.
const SchemaVersion = 1

// EnvConfigPath names the environment variable that points at a specific
// config file. It is checked first during default lookup.
const EnvConfigPath = "NEWSROOM_CONFIG"

// EnvXDGConfigHome is the XDG base directory for user configuration.
const EnvXDGConfigHome = "XDG_CONFIG_HOME"

// Errors returned by config loading.
var (
	// ErrConfigNotFound indicates that an explicitly requested config file
	// (the --config flag or $NEWSROOM_CONFIG) does not exist.
	ErrConfigNotFound = errors.New("config file not found")

	// ErrSecretInConfig indicates that a credential was stored literally in
	// the config file. Secrets must come from environment variables.
	ErrSecretInConfig = errors.New("secrets must not be stored in the config file")
)

// ListSeparator joins the elements of an ordered list setting into the single
// string the resolution chain carries. It is the separator the environment
// layer uses too, so a list has one spelling everywhere.
const ListSeparator = ","

// ---------------------------------------------------------------------------
// File schema
// ---------------------------------------------------------------------------

// File is the on-disk YAML configuration schema.
//
// Every leaf field is a pointer so that "absent" can be distinguished from an
// explicit zero value: an absent field falls through to the next precedence
// layer, while an explicit value (even 0) is honored.
type File struct {
	// SchemaVersion is optional; when set it must equal SchemaVersion.
	SchemaVersion int `yaml:"schema_version"`

	// LLM configures the OpenAI-compatible LLM endpoint (oMLX and friends).
	LLM LLMSection `yaml:"llm"`
	// Search configures the SearXNG discovery endpoint.
	Search SearchSection `yaml:"search"`
	// Embedding configures the embedding endpoint used by the archive.
	Embedding EmbeddingSection `yaml:"embedding"`
	// Rerank configures optional search reranking.
	Rerank RerankSection `yaml:"rerank"`
	// Archive configures the local archive database.
	Archive ArchiveSection `yaml:"archive"`
	// Fetch configures HTTP fetching (research and archive add).
	Fetch FetchSection `yaml:"fetch"`
	// Chunk configures document chunking (archive).
	Chunk ChunkSection `yaml:"chunk"`
	// Profiles configures the editorial profile directory.
	Profiles ProfilesSection `yaml:"profiles"`
	// Editorial configures the external editorial bundle (a local directory
	// with publication presets and optionally editorial profile content).
	Editorial EditorialSection `yaml:"editorial"`
	// Memory configures the editorial-memory hint projection consumed by
	// the planner and researcher (issue #145).
	Memory MemorySection `yaml:"memory"`
	// FactCheck configures the deterministic fact-check gate that runs over
	// the artifact before the final LLM check (issue #247).
	FactCheck FactCheckSection `yaml:"factcheck"`
	// Defaults holds global fallbacks for generation parameters shared by
	// the write, verify, final-check, and research stages.
	Defaults DefaultsSection `yaml:"defaults"`
	// Server configures `newsroom serve`, the local HTTP host for the web
	// UI (issue #173).
	Server ServerSection `yaml:"server"`
	// Notify configures the Telegram review surface that reports a finished
	// run and answers its buttons (issue #250). It is off when unset.
	Notify NotifySection `yaml:"notify"`
	// Telegram configures the chat surface: which chats may ask the newsroom
	// for a run, and under which profile (issue #251). It is off when unset.
	Telegram TelegramSection `yaml:"telegram"`
}

// TelegramSection configures the Telegram chat surface (issue #251).
//
// # Why a list of bindings and not one chat
//
// The review surface of issue #250 has exactly one destination: the chat the
// operator configured. A chat surface has as many destinations as it has
// people who may ask for a run, and each of them must be confined to one
// profile. So the configuration is a table: one row per chat, each row naming
// the profile that chat drives.
//
// The list doubles as the switch. There is no `enabled` key, because an empty
// list already means "no chat may ask" and a second switch would be a second
// thing that could be on while the other was off — a newsroom answering a chat
// nobody bound, or a table of bindings that is silently ignored.
//
// # Why the credential is not here
//
// The bot token lives in the notify section (notify.bot_token). There is one
// bot and one token; a second copy of the credential in a second section would
// be a second thing to leak and would let the two surfaces drift onto two
// different bots without anyone noticing. A newsroom that genuinely wants two
// bots configures two newsrooms.
type TelegramSection struct {
	// Bindings is the chat → profile table. An empty list means the chat
	// surface is off: every chat is refused, and the refusal says what it
	// would need.
	Bindings []TelegramBinding `yaml:"bindings"`

	// PollTimeout is how long the newsroom waits for an update before asking
	// again, in seconds. A long poll is one request that stays open, so it
	// needs its own bound: the notify timeout is sized for a send, which is
	// over in a second.
	PollTimeout *float64 `yaml:"poll_timeout"`

	// AuditRetainDays is how many days of the conversation record are kept
	// (issue #253). Zero means the default.
	//
	// The record is bounded because it holds message text: an unbounded history
	// of a busy group is a growing file of other people's sentences, which is
	// both a disk story and a privacy one.
	AuditRetainDays *int `yaml:"audit_retain_days"`

	// AuditMaxRecords bounds how many records are kept, whatever their age.
	// Zero means the default. It is the bound that holds when a newsroom types
	// far more than the window assumes.
	AuditMaxRecords *int `yaml:"audit_max_records"`

	// FlowTimeoutMinutes is how long a keyboard-driven run waits for its next
	// answer before the conversation is cancelled (issue #254). Zero means the
	// default.
	//
	// It is a bound on a conversation, not on a job: an unanswered question
	// holds a pending state in memory and a keyboard on somebody's screen, and
	// neither should outlive the person asking.
	FlowTimeoutMinutes *int `yaml:"flow_timeout_minutes"`
}

// TelegramBinding is one row of the chat → profile table.
type TelegramBinding struct {
	// ChatID is the Telegram chat this row serves. It is a routing key, not a
	// credential, and is written literally: an operator with four chats should
	// not need four environment variables to say who may talk to the bot.
	ChatID string `yaml:"chat_id"`

	// UserID narrows the row to one person when several people share a chat.
	// A group of ten with one binding would otherwise let any of the ten start
	// runs as that profile; with a user id, only that person's messages match.
	// "" means the whole chat matches.
	UserID string `yaml:"user_id"`

	// Profile is the profile spec every run from this chat carries. It is the
	// whole point of the row: the voice, the curated examples and the recipes
	// come from this profile and from no other.
	Profile string `yaml:"profile"`

	// DefaultRecipe is the recipe used when the chat does not name one.
	DefaultRecipe string `yaml:"default_recipe"`

	// DefaultFormat is the output format used when neither the binding nor
	// the chat names one: "article", "thread" or "hybrid".
	DefaultFormat string `yaml:"default_format"`

	// Language is the output language for runs from this chat. It is used where
	// nothing else named one: defaults.language, an explicit --language, or the
	// publication preset's own language all outrank it. Empty means
	// the newsroom-wide default.
	Language string `yaml:"language"`
}

// Validate checks the structural rules of the binding table that a per-setting
// validator cannot express.
//
// The rules are about ambiguity. A chat that resolves to two profiles is a
// chat whose runs depend on the order of a list, and a row with no profile is
// a row that would start a run under whatever the newsroom's default happens
// to be — which is exactly the isolation this surface exists to prevent.
func (s TelegramSection) Validate() error {
	var errs []error

	// key is the identity of a row. Most rows are identified by the chat alone;
	// a row that narrows to a person is identified by chat and person together,
	// so the same chat may carry several rows without becoming ambiguous.
	type key struct{ chat, user string }
	seen := make(map[key]int, len(s.Bindings))

	for i, b := range s.Bindings {
		where := fmt.Sprintf("telegram.bindings[%d]", i)

		if strings.TrimSpace(b.ChatID) == "" {
			errs = append(errs, fmt.Errorf("%s: chat_id is required; a binding without one matches no chat and could not be reached", where))
			continue
		}
		if strings.TrimSpace(b.Profile) == "" {
			errs = append(errs, fmt.Errorf("%s: profile is required; a chat bound to no profile would run under the newsroom default", where))
			continue
		}
		if f := strings.TrimSpace(b.DefaultFormat); f != "" && !validOutputFormat(f) {
			errs = append(errs, fmt.Errorf("%s: default_format %q is not one of article, thread, hybrid", where, f))
		}

		k := key{chat: strings.TrimSpace(b.ChatID), user: strings.TrimSpace(b.UserID)}
		if n, dup := seen[k]; dup {
			errs = append(errs, fmt.Errorf("%s: repeats the binding of %s #%d; one chat and one person must resolve to exactly one profile — give the second row a user_id or remove one of them", where, describeBinding(k), n+1))
			continue
		}
		seen[k] = i
	}

	// # Why there is no second pass for a chat with two rows
	//
	// Two rows that neither names a person are the same collision as any other:
	// their key is the chat and the empty person, so the check above refuses them
	// first and a pass afterwards looking for a chat with two unqualified rows
	// can never find one.
	//
	// A chat with one row narrowed to a person and one row that is not is not a
	// collision either, and not refusing it is deliberate: Resolve prefers the
	// row narrowed to the person who asked and falls back to the chat's own row
	// for everybody else, which is what a table that says "this chat, and this
	// person separately" means. /profiles lists both rows and marks the one a run
	// would use, so the operator can see what the chat resolves to.

	return errors.Join(errs...)
}

// describeBinding names a binding in an error message without quoting a chat
// id twice.
func describeBinding(k struct{ chat, user string }) string {
	if k.user == "" {
		return fmt.Sprintf("chat %s", k.chat)
	}
	return fmt.Sprintf("chat %s user %s", k.chat, k.user)
}

// validOutputFormat reports whether f is one of the output formats a run
// accepts.
func validOutputFormat(f string) bool {
	switch f {
	case "article", "thread", "hybrid":
		return true
	default:
		return false
	}
}

// NotifySection configures the remote review surface (issue #250).
//
// The surface reads and decides; it never publishes. There is deliberately no
// publication credential here and no field that could become one: approving a
// run from a phone marks the run approved, and another service publishes it
// after reading the approved artifact from this newsroom's own API.
type NotifySection struct {
	// Enabled turns the surface on. Off means no message is sent and no
	// callback is honoured, which is the state a newsroom that never
	// configured Telegram is in.
	Enabled *bool `yaml:"enabled"`

	// BotToken references the environment variable holding the Telegram bot
	// token. Like every secret it is an environment reference only; a literal
	// is rejected with ErrSecretInConfig.
	BotToken *APIKey `yaml:"bot_token"`

	// ChatID references the environment variable holding the chat the
	// messages go to. It is an environment reference for the same reason the
	// bot token is: it identifies an operator's conversation, and a config
	// file is copied around.
	ChatID *APIKey `yaml:"chat_id"`

	// BaseURL is the Bot API root. It is configurable so an operator behind a
	// proxy can point it somewhere else; the default is Telegram's own
	// endpoint.
	BaseURL *string `yaml:"base_url"`

	// Timeout is the Bot API request timeout in seconds. Zero means the
	// notifier's own default.
	Timeout *float64 `yaml:"timeout"`
	// CallbackTTLDays is how long a button stays pressable, in days. Zero
	// means the notifier's own default; a negative value is refused.
	//
	// Days rather than seconds because the question an operator asks is
	// "how long should this button still work", and the answer is measured in
	// shifts, not in requests.
	CallbackTTLDays *float64 `yaml:"callback_ttl_days"`
}

// LLMSection configures the LLM endpoint.
type LLMSection struct {
	// BaseURL is the API base URL (e.g. "http://mac-studio:8000/v1").
	BaseURL *string `yaml:"base_url"`
	// Model is the model name (e.g. "llama3.1:8b").
	Model *string `yaml:"model"`
	// APIKey references the environment variable holding the key.
	APIKey *APIKey `yaml:"api_key"`
	// Timeout is the request timeout in seconds.
	Timeout *float64 `yaml:"timeout"`
	// Providers is the ordered rotation (issue #246): the endpoints tried in
	// order until one answers. When absent, the rotation is the single
	// endpoint described by BaseURL and Model above, which keeps every
	// configuration written before this list existed working unchanged.
	//
	// A config file may not set both: an operator who sets BaseURL and then
	// adds a Providers list would otherwise have a model that is silently
	// ignored, which is the kind of thing that is only discovered when a run
	// produces the wrong text.
	Providers []LLMProvider `yaml:"providers"`
	// ParkMinutes is how long an endpoint is skipped after repeated failures.
	// Zero or absent means the default (30).
	ParkMinutes *float64 `yaml:"park_minutes"`
	// ParkAfter is how many consecutive availability failures park an endpoint.
	// Absent means the default (2).
	ParkAfter *int `yaml:"park_after_failures"`
}

// LLMProvider configures one endpoint in the llm.providers rotation.
//
// It carries the same four fields the single-endpoint configuration already
// had, so adding an endpoint is a matter of appending an entry rather than
// learning a new vocabulary.
type LLMProvider struct {
	// Name identifies the endpoint in logs, in the run manifest and in the
	// parked list. It must be unique within the list.
	Name string `yaml:"name"`
	// BaseURL is the OpenAI-compatible endpoint.
	BaseURL string `yaml:"base_url"`
	// Model is the model this endpoint serves.
	Model string `yaml:"model"`
	// APIKey references the environment variable holding the key. As
	// everywhere else in this package, a literal credential is rejected at
	// parse time.
	APIKey *APIKey `yaml:"api_key"`
	// Timeout is the request timeout in seconds. Absent means the section-level
	// timeout, which is the value an operator already tuned.
	Timeout *float64 `yaml:"timeout"`
	// Quota429MeansExhausted says a 429 from this endpoint means "the daily
	// quota is spent" rather than "slow down", so the endpoint is parked until
	// the quota resets instead of for the ordinary park. OpenRouter's daily
	// credit limit answers 429 and will not recover for hours; a burst limit
	// answers 429 and recovers in seconds. The difference has to be declared
	// per endpoint because the same status code means two different things.
	Quota429MeansExhausted *bool `yaml:"quota_429_means_exhausted"`
}

// Validate checks the structural rules of the rotation that a per-setting
// validator cannot express: the list is ordered, its names are keys, and an
// endpoint without a name or a URL cannot be called.
func (s LLMSection) Validate() error {
	if len(s.Providers) == 0 {
		return nil
	}

	var errs []error
	seen := make(map[string]bool, len(s.Providers))
	for i, p := range s.Providers {
		where := fmt.Sprintf("llm.providers[%d]", i)

		switch {
		case p.Name == "":
			errs = append(errs, fmt.Errorf("%s: every provider needs a name; names identify a provider in the run manifest and in the parked list", where))
		case seen[p.Name]:
			errs = append(errs, fmt.Errorf("%s: repeats the provider %q; names must be unique because a park is recorded under the name", where, p.Name))
		}
		seen[p.Name] = true

		if p.BaseURL == "" {
			errs = append(errs, fmt.Errorf("%s: base_url is required", where))
		}
		if p.Model == "" {
			errs = append(errs, fmt.Errorf("%s: model is required; an endpoint only serves the model it serves", where))
		}
		if p.Timeout != nil && *p.Timeout <= 0 {
			errs = append(errs, fmt.Errorf("%s: timeout must be positive", where))
		}
	}

	// The section-level endpoint and the list are two ways of saying the same
	// thing. Accepting both would leave one of them silently ignored.
	if s.BaseURL != nil || s.Model != nil || s.APIKey != nil || s.Timeout != nil {
		errs = append(errs, errors.New("llm.providers is set, so llm.base_url, llm.model, llm.api_key and llm.timeout are ignored; move them into the list"))
	}

	if s.ParkMinutes != nil && *s.ParkMinutes < 0 {
		errs = append(errs, errors.New("llm.park_minutes must not be negative"))
	}
	if s.ParkAfter != nil && *s.ParkAfter < 1 {
		errs = append(errs, errors.New("llm.park_after_failures must be at least 1"))
	}
	return errors.Join(errs...)
}

// llmProviderSummaries renders the rotation for `newsroom config show` as one
// compact descriptor per endpoint, in order.
//
// The credential is deliberately absent. The environment variable that holds
// it is not a secret, but the summary is copied into shell histories and CI
// logs, and the useful question it answers — "what is the order, and where
// does each one live?" — does not need it.
func llmProviderSummaries(providers []LLMProvider) (string, bool) {
	if len(providers) == 0 {
		return "", false
	}
	out := make([]string, 0, len(providers))
	for _, p := range providers {
		out = append(out, fmt.Sprintf("%s=%s,%s", p.Name, p.BaseURL, p.Model))
	}
	return strings.Join(out, ListSeparator), true
}

// SearchSection configures search discovery (v0.10: provider-selectable).
type SearchSection struct {
	// Provider selects the search backend: "searxng" (default),
	// "scrapping-service", "brave" or "mojeek".
	Provider *string `yaml:"provider"`
	// Providers is the ordered fallback chain (v0.10, issue #186): the
	// backends tried in order until one answers. When absent, the chain is
	// just Provider. A config file may spell it as a YAML sequence or as a
	// single comma-separated string, because the environment variable and the
	// CLI flag have no sequences.
	Providers StringList `yaml:"providers"`
	// FallbackThreshold is how many consecutive availability failures open a
	// backend's circuit breaker.
	FallbackThreshold *int `yaml:"fallback_threshold"`
	// FallbackCoolDown is how long an open circuit stays open, in seconds.
	FallbackCoolDown *float64 `yaml:"fallback_cool_down"`
	// BaseURL is the SearXNG instance URL (e.g. "http://raspberrypi:8080").
	// For provider "searxng" this is the endpoint; other providers read
	// their own section.
	BaseURL *string `yaml:"base_url"`
	// Language is the preferred result language (RFC 5646 tag).
	Language *string `yaml:"language"`
	// TimeRange is the SearXNG time range (e.g. "last_week").
	TimeRange *string `yaml:"time_range"`
	// MaxQueries bounds the number of search queries (1-10).
	MaxQueries *int `yaml:"max_queries"`
	// ResultsPerQuery bounds results consumed per query (1-100).
	ResultsPerQuery *int `yaml:"results_per_query"`
	// MaxSources bounds returned candidates (0 = unlimited).
	MaxSources *int `yaml:"max_sources"`
	// APIKey references the environment variable holding the key.
	APIKey *APIKey `yaml:"api_key"`
	// APIHeader is the header name used to send the API key.
	APIHeader *string `yaml:"api_header"`
	// ScrappingService configures the scrapping-service backend.
	ScrappingService *ScrappingServiceSection `yaml:"scrapping_service"`
	// Brave configures the Brave Search API backend.
	Brave *BraveSection `yaml:"brave"`
	// Mojeek configures the Mojeek Search API backend.
	Mojeek *MojeekSection `yaml:"mojeek"`
}

// BraveSection configures the Brave Search API backend (search.brave.*).
//
// Brave is a hosted, paid service: every request is billed against the
// operator's subscription. It is therefore never in a default chain — an
// operator has to select it — and the credential is required rather than
// optional, so a run cannot silently fail at the first search.
type BraveSection struct {
	// APIKey references the environment variable holding the subscription
	// token.
	APIKey *APIKey `yaml:"api_key"`
	// BaseURL overrides the API host. Only needed to point the adapter at a
	// proxy.
	BaseURL *string `yaml:"base_url"`
	// Timeout is the request timeout in seconds.
	Timeout *float64 `yaml:"timeout"`
	// Country is the two-letter country to target results at (default "US").
	// Brave accepts "ALL" for worldwide.
	Country *string `yaml:"country"`
	// SafeSearch is the moderation level: "off", "moderate" or "strict".
	SafeSearch *string `yaml:"safe_search"`
	// ResultsPerPage is results per billable request (1-20).
	ResultsPerPage *int `yaml:"results_per_page"`
	// MaxPages caps the billable requests one search may make. It is a cost
	// bound: a large results_per_query on Brave costs several requests.
	MaxPages *int `yaml:"max_pages"`
}

// MojeekSection configures the Mojeek Search API backend (search.mojeek.*).
//
// Like Brave, Mojeek is a hosted, paid service that bills per request, and
// is never in a default chain.
type MojeekSection struct {
	// APIKey references the environment variable holding the API key.
	APIKey *APIKey `yaml:"api_key"`
	// BaseURL overrides the API host.
	BaseURL *string `yaml:"base_url"`
	// Timeout is the request timeout in seconds.
	Timeout *float64 `yaml:"timeout"`
	// Language restricts results to an ISO 639-1 language. The run's own
	// language normally governs; this is the fallback for a configuration that
	// sets no per-query language.
	Language *string `yaml:"language"`
	// RestrictLanguage restricts results to Language rather than merely
	// favouring it. It defaults to true: a boost still returns other languages
	// when the restricted set is thin, and a source list containing pages the
	// operator cannot read is worse than a shorter one. Setting it to false
	// restores Mojeek's own recommended behaviour (a strong language boost).
	RestrictLanguage *bool `yaml:"restrict_language"`
	// SafeSearch turns adult filtering on.
	SafeSearch *bool `yaml:"safe_search"`
	// ResultsPerPage is results per billable request (1-100). The default is
	// the cap of Mojeek's lowest plan, because a higher value is rejected
	// rather than truncated on a lower plan.
	ResultsPerPage *int `yaml:"results_per_page"`
	// MaxPages caps the billable requests one search may make.
	MaxPages *int `yaml:"max_pages"`
}

// ScrappingServiceSection configures the scrapping-service search backend
// (search.scrapping_service.*). The section is only consulted when
// search.provider selects it.
type ScrappingServiceSection struct {
	// BaseURL is the service root URL (e.g. "http://localhost:8000").
	BaseURL *string `yaml:"base_url"`
	// Timeout is the request timeout in seconds.
	Timeout *float64 `yaml:"timeout"`
	// APIKey references the environment variable holding the key.
	APIKey *APIKey `yaml:"api_key"`
	// APIHeader is the header name used to send the API key.
	APIHeader *string `yaml:"api_header"`
}

// EmbeddingSection configures the embedding endpoint.
type EmbeddingSection struct {
	// BaseURL is the embedding API base URL.
	BaseURL *string `yaml:"base_url"`
	// Model is the embedding model name.
	Model *string `yaml:"model"`
	// APIKey references the environment variable holding the key.
	APIKey *APIKey `yaml:"api_key"`
	// Timeout is the request timeout in seconds.
	Timeout *float64 `yaml:"timeout"`
}

// RerankSection configures optional reranking.
type RerankSection struct {
	// Enabled turns reranking on.
	Enabled *bool `yaml:"enabled"`
	// Model is the reranker model name.
	Model *string `yaml:"model"`
}

// ArchiveSection configures the local archive.
type ArchiveSection struct {
	// DBPath is the archive SQLite database path.
	DBPath *string `yaml:"db_path"`
	// TopK is the default number of search results.
	TopK *int `yaml:"top_k"`
	// Format is the archive output format ("text" or "json").
	Format *string `yaml:"format"`
}

// FetchSection configures HTTP fetching.
type FetchSection struct {
	// Timeout is the fetch timeout in seconds.
	Timeout *float64 `yaml:"timeout"`
	// MaxSize is the maximum response size in bytes.
	MaxSize *int `yaml:"max_size"`
	// MaxWords is the maximum words per document.
	MaxWords *int `yaml:"max_words"`
	// Parallel is the number of parallel fetch operations (1-64).
	Parallel *int `yaml:"parallel"`
}

// ChunkSection configures document chunking.
type ChunkSection struct {
	// TargetSize is the target chunk size in characters.
	TargetSize *int `yaml:"target_size"`
	// MaxSize is the maximum chunk size in characters.
	MaxSize *int `yaml:"max_size"`
	// OverlapRatio is the fraction of chunk overlap (0.0-0.99).
	OverlapRatio *float64 `yaml:"overlap_ratio"`
}

// ProfilesSection configures the editorial profile directory.
type ProfilesSection struct {
	// Root is the profile root directory (e.g. "./profiles").
	Root *string `yaml:"root"`
	// Name is the profile name within the root directory.
	Name *string `yaml:"name"`
}

// EditorialSection configures the external editorial bundle.
//
// A bundle is a local directory — typically a separately checked-out private
// repository — that supplies publication presets and, optionally, editorial
// profile content. The engine consumes the directory exactly as present: it
// never clones or pulls a Git repository, and it performs no network access.
//
//	<~/some/editorial-bundle>
//	  common/                    optional: publication-wide profile content
//	  authors/<author>/          optional: author profiles
//	  publications/<name>/       optional: one directory per publication
//	    publication.yaml         the publication preset
//	    hugo.yaml                optional: Hugo destination config
//	    bluesky.yaml             optional: Bluesky destination config
//
// Bundle YAML files follow the same secret rule as the config file:
// credential-like keys (api_key, token, ...) must hold an environment
// reference ({env: NAME}), never a literal value.
type EditorialSection struct {
	// BundleRoot is the path of the editorial bundle directory
	// (e.g. "~/edits" or a checked-out private repository).
	BundleRoot *string `yaml:"bundle_root"`
	// Publication selects the publication preset within the bundle
	// (e.g. "mundodolphins").
	Publication *string `yaml:"publication"`
}

// MemorySection configures the editorial-memory hint projection consumed by
// the planner and researcher (issue #145).
//
// The memory is read-only context for the research pipeline: it contributes
// hints (aliases, background, known sources) to the stage prompts and is
// recorded in the run manifest. It is never evidence — claims must still be
// verified against live sources through the normal pipeline.
type MemorySection struct {
	// Enabled turns the hint projection on. Default: off.
	//
	// When enabled and the memory database cannot be opened or read, the run
	// proceeds without hints (degraded, not failed): hints are optional
	// context, never a dependency of the research pipeline.
	Enabled *bool `yaml:"enabled"`

	// DBPath is the memory database path (or its root directory). Default:
	// the memory package's default root ("./.newsroom/memory").
	DBPath *string `yaml:"db_path"`

	// MaxEntities bounds the number of matched entities rendered into a
	// stage prompt (1-10; default 10). The budget only narrows.
	MaxEntities *int `yaml:"max_entities"`
}

// FactCheckSection configures the deterministic fact-check gate (issue #247).
//
// The gate catches what string matching can catch without a model: a number no
// source contains, a quantity stated under a unit no source states, a person
// the sources never mention, a quote they do not say, and a post over its
// ceiling. It never edits the artifact and never calls a model.
//
// A finding is reported, not corrected, and the run fails only when the
// recipe's blueprint policy is "fail". That is deliberate: these checks match
// prose, and failing every run on a heuristic trains the operator to switch
// the gate off.
type FactCheckSection struct {
	// Enabled turns the gate on. Default: on.
	//
	// It is on by default because the gate costs nothing — no model call, no
	// network — and because a fabrication that reaches the manifest warning
	// log is still worth seeing. An operator who does not want the extra
	// artifact and warnings turns it off here.
	Enabled *bool `yaml:"enabled"`

	// MaxPostGraphemes is the per-post ceiling, counted in user-visible
	// characters (a flag counts once, however many code points it took).
	// Unset or zero disables the length check, which is the right default for
	// a newsroom that has not decided what its posts may be.
	MaxPostGraphemes *int `yaml:"max_post_graphemes"`

	// NameExceptions are capitalised phrases the name check should skip, on
	// top of the built-in ones: teams, stadiums, leagues and broadcasts the
	// built-in list does not know.
	NameExceptions []string `yaml:"name_exceptions"`
}

// DefaultsSection holds global fallbacks for generation parameters.
//
// A value here overrides every stage's built-in default (but never an
// explicit CLI flag or environment variable), e.g. `temperature: 0.5` is
// used by write, verify, final-check, and research alike.
type DefaultsSection struct { // Language is the output language (e.g. "en", "es").
	Language *string `yaml:"language"`
	// OutputFormat is the default write format ("article", "thread", "hybrid").
	OutputFormat *string `yaml:"output_format"`
	// Temperature is the default generation temperature (0.0-2.0).
	Temperature *float64 `yaml:"temperature"`
	// MaxTokens is the default maximum output tokens.
	MaxTokens *int `yaml:"max_tokens"`
	// Tone is the default writing tone.
	Tone *string `yaml:"tone"`
}

// ServerSection configures the `newsroom serve` HTTP server (issue #173).
type ServerSection struct {
	// Addr is the listen address ("host:port"); the built-in default binds
	// to the loopback interface only.
	Addr *string `yaml:"addr"`
	// Token references the environment variable holding the bearer token a
	// remote client must present. Like every secret it is an environment
	// reference only, never a literal.
	Token *APIKey `yaml:"token"`
}

// APIKey is a credential reference for a secret setting.
//
// Secrets are never stored in the config file: the mapping may hold exactly
// one key, `env`, naming the environment variable that supplies the value at
// runtime. A literal string is rejected with ErrSecretInConfig.
type APIKey struct {
	// Env is the environment variable name supplying the credential.
	Env string `yaml:"env"`
}

// envNameRe validates environment variable names.
var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// UnmarshalYAML enforces the env-reference-only rule for secret fields.
//
// Several settings share this type — the LLM key, the server token, the review
// surface's bot token — and the YAML decoder gives a custom unmarshaler no
// field path, so this message cannot name the setting. It therefore does not
// guess one either: it says "a secret setting", because naming the wrong one
// sends an operator looking for a key that does not exist. LoadBytes runs the
// raw-document walk first precisely so the settings it can name are named by
// it; this check is the backstop for the ones the name heuristic misses.
func (a *APIKey) UnmarshalYAML(node *yaml.Node) error {
	const field = "a secret setting"
	switch node.Kind {
	case yaml.MappingNode:
		keys := make([]string, 0, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			keys = append(keys, node.Content[i].Value)
		}
		if len(keys) != 1 || keys[0] != "env" {
			return fmt.Errorf("%w: %s must be exactly {env: NAME}, got %v", ErrSecretInConfig, field, keys)
		}
		var ref struct {
			Env string `yaml:"env"`
		}
		if err := node.Decode(&ref); err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
		if !envNameRe.MatchString(ref.Env) {
			return fmt.Errorf("%w: invalid environment variable name %q in %s (want e.g. OMLX_API_KEY)", ErrSecretInConfig, ref.Env, field)
		}
		a.Env = ref.Env
		return nil
	case yaml.ScalarNode:
		return fmt.Errorf("%w: %s must be {env: NAME}, where NAME is the environment variable holding the value; a literal secret is not allowed", ErrSecretInConfig, field)
	default:
		return fmt.Errorf("%w: %s must be `env: NAME`", ErrSecretInConfig, field)
	}
}

// ---------------------------------------------------------------------------
// Loading
// ---------------------------------------------------------------------------

// Load reads, parses, and validates the config file at path.
//
// A missing file returns ErrConfigNotFound (wrapped); a file that exists but
// fails to parse or validate returns a descriptive error.
func Load(path string) (*File, error) {
	// #nosec G304 -- path is operator-supplied (--config flag, $NEWSROOM_CONFIG,
	// or the fixed default lookup locations); reading the local config file
	// is the command's purpose, and this is a single-user local CLI.
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrConfigNotFound, path)
		}
		return nil, fmt.Errorf("reading config file %s: %w", path, err)
	}
	return LoadBytes(data, path)
}

// LoadBytes parses and validates a config document.
//
// source names the document in error messages (a file path or "<bytes>").
func LoadBytes(data []byte, source string) (*File, error) {
	name := source
	if name == "" {
		name = "<bytes>"
	}

	// Keep the raw document for the secret-key walk below.
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("invalid config %s: YAML syntax error: %w", name, err)
	}

	// The secret walk runs before the decode, and that order is deliberate.
	// Decoding first means the refusal comes from APIKey.UnmarshalYAML, which
	// is told nothing about where in the document it was called: several
	// settings share that type, and an operator told "a secret setting must
	// reference an environment variable" while writing notify.bot_token has to
	// go and find out which one. The raw walk knows the path, so it gets the
	// first word on the settings its name heuristic covers; the type-level
	// check below still covers the ones it does not.
	if err := ValidateSecretKeys(&doc); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", name, err)
	}

	var f File
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true) // reject unknown keys at any level (typos, stale sections)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("invalid config %s: %w", name, err)
	}

	if f.SchemaVersion != 0 && f.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("invalid config %s: unsupported schema_version %d (this release understands %d)", name, f.SchemaVersion, SchemaVersion)
	}
	if err := f.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", name, err)
	}
	return &f, nil
}

// ValidateSecretKeys walks a parsed YAML document and returns an error when
// any key whose name looks like a credential does not hold an
// environment-reference mapping.
//
// It accepts a document node (as produced by yaml.Unmarshal into a yaml.Node)
// or any mapping/sequence node. Exported so other local YAML sources
// (editorial bundle files) enforce the same env-reference-only secret rule
// as the config file.
func ValidateSecretKeys(node *yaml.Node) error {
	if node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
		return walkSecretKeys(node.Content[0], "")
	}
	return walkSecretKeys(node, "")
}

// walkSecretKeys walks the raw document and rejects any key whose name looks
// like a credential unless its value is an env-reference mapping. This
// catches secret keys that are not part of the declared schema as well as
// literal secrets in fields that are.
func walkSecretKeys(node *yaml.Node, path string) error {
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i].Value
			val := node.Content[i+1]
			childPath := key
			if path != "" {
				childPath = path + "." + key
			}
			if looksLikeSecretKey(key) && !isEnvReference(val) {
				return fmt.Errorf("%w: %s must be {env: NAME}, where NAME is the environment variable holding the value; a literal secret is not allowed", ErrSecretInConfig, strconv.Quote(childPath))
			}
			if err := walkSecretKeys(val, childPath); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for i, item := range node.Content {
			if err := walkSecretKeys(item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// looksLikeSecretKey reports whether a YAML key name may hold a credential.
// Separators ('_', '-', '.') and camelCase boundaries are treated as word
// boundaries so that "api_key", "api-key", "apiKey" and "api key" all match.
func looksLikeSecretKey(key string) bool {
	normalized := strings.Map(func(r rune) rune {
		switch r {
		case '_', '-', '.':
			return ' '
		default:
			return r
		}
	}, key)
	normalized = camelCaseRe.ReplaceAllString(normalized, "$1 $2")
	return secretNameRe.MatchString(normalized)
}

// isEnvReference reports whether node is a mapping of exactly one `env` key
// with a scalar value.
func isEnvReference(node *yaml.Node) bool {
	if node.Kind != yaml.MappingNode || len(node.Content) != 2 {
		return false
	}
	return node.Content[0].Kind == yaml.ScalarNode && node.Content[0].Value == "env" && node.Content[1].Kind == yaml.ScalarNode
}

// secretNameRe matches credential-like key names in their normalized form.
var secretNameRe = regexp.MustCompile(`(?i)\b(api ?keys?|access ?keys?|auth ?tokens?|tokens?|secrets?|passwords?|passwds?|credentials?|private ?keys?|auths?)\b`)

// camelCaseRe splits camelCase boundaries ("apiKey" -> "api Key").
var camelCaseRe = regexp.MustCompile(`([a-z0-9])([A-Z])`)

// Validate checks every value present in the file.
//
// Absent values are skipped; every present value must satisfy its setting's
// range/enum/URL rules.
func (f File) Validate() error {
	var errs []error
	for i := range Settings {
		s := &Settings[i]
		v, ok := f.fileValue(s)
		if !ok || v == "" {
			continue
		}
		if s.validate == nil {
			continue
		}
		if err := s.validate(v); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.Name, err))
		}
	}

	// Structural rules that a per-setting validator cannot express: the LLM
	// rotation is an ordered list whose entries reference each other, and the
	// chat table is a list whose rows must not collide.
	if err := f.LLM.Validate(); err != nil {
		errs = append(errs, err)
	}
	if err := f.Telegram.Validate(); err != nil {
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

// fileValue returns the raw string form of setting s from the file, if set.
//
// For secret settings the returned string is the referenced environment
// variable name, never a credential.
func (f File) fileValue(s *Setting) (string, bool) {
	if s.file == nil {
		return "", false
	}
	v, ok := s.file(f)
	if !ok || v == "" {
		return "", false
	}
	return v, true
}

// ---------------------------------------------------------------------------
// Default lookup
// ---------------------------------------------------------------------------

// DefaultLocations returns the config file lookup order used when no
// --config flag is given.
func DefaultLocations() []string {
	var locations []string
	if p := os.Getenv(EnvConfigPath); p != "" {
		locations = append(locations, p)
	}
	locations = append(locations, "./.newsroom.yaml", "./.newsroom.yml")
	if home, err := os.UserHomeDir(); err == nil {
		xdg := os.Getenv(EnvXDGConfigHome)
		if xdg == "" {
			xdg = filepath.Join(home, ".config")
		}
		locations = append(locations,
			filepath.Join(xdg, "newsroom", "config.yaml"),
			filepath.Join(home, ".newsroom.yaml"),
		)
	}
	return locations
}

// FindAndLoad walks the default lookup order and returns the first existing
// file together with its path.
//
// When no file exists it returns an empty File, an empty path, and a nil
// error: the caller then operates on environment variables and built-in
// defaults only. A missing file named by $NEWSROOM_CONFIG is an error,
// because that variable is an explicit pointer.
func FindAndLoad() (*File, string, error) {
	explicit := os.Getenv(EnvConfigPath) != ""
	for i, loc := range DefaultLocations() {
		info, err := os.Stat(loc)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if i == 0 && explicit {
					return nil, "", fmt.Errorf("%w: %s (set by $%s)", ErrConfigNotFound, loc, EnvConfigPath)
				}
				continue
			}
			return nil, "", fmt.Errorf("accessing config file %s: %w", loc, err)
		}
		if info.IsDir() {
			return nil, "", fmt.Errorf("%w: %s is a directory", ErrConfigNotFound, loc)
		}
		f, err := Load(loc)
		if err != nil {
			return nil, "", err
		}
		return f, loc, nil
	}
	return &File{}, "", nil
}

// ---------------------------------------------------------------------------
// Typed scalar helpers (pointer leaf -> string)
// ---------------------------------------------------------------------------

// str converts a *string leaf to its string form.
func str(p *string) (string, bool) {
	if p == nil {
		return "", false
	}
	return *p, true
}

// inum converts an *int leaf to its string form.
func inum(p *int) (string, bool) {
	if p == nil {
		return "", false
	}
	return strconv.Itoa(*p), true
}

// fnum converts a *float64 leaf to its shortest string form.
func fnum(p *float64) (string, bool) {
	if p == nil {
		return "", false
	}
	return strconv.FormatFloat(*p, 'f', -1, 64), true
}

// bstr converts a *bool leaf to its string form.
func bstr(p *bool) (string, bool) {
	if p == nil {
		return "", false
	}
	return strconv.FormatBool(*p), true
}

// strs converts an ordered list leaf to its canonical string form: the
// elements joined by the list separator, in order.
//
// The resolution chain carries strings, so an ordered list collapses to the
// same comma-separated spelling the environment layer uses. That keeps one
// spelling for "newsroom config show", the run manifest and the env var, and
// means an operator can read the resolved order without learning a second
// format.
func strs(l StringList) (string, bool) {
	if len(l) == 0 {
		return "", false
	}
	return strings.Join(l, ListSeparator), true
}

// StringList is an ordered list of strings read from the config file.
//
// It accepts either spelling a user might reasonably reach for: a YAML
// sequence, or a single separator-delimited string. Both have to work
// because $SEARCH_PROVIDERS and --search-providers have no sequences, and an
// operator who sets the variable one way and the file the other should not
// get a parse error.
type StringList []string

// UnmarshalYAML accepts a sequence, a scalar, or null.
func (l *StringList) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.SequenceNode:
		var items []string
		if err := node.Decode(&items); err != nil {
			return fmt.Errorf("expected a list of names or a %s-separated string: %w", ListSeparator, err)
		}
		*l = trimList(items)
		return nil
	case yaml.ScalarNode:
		if node.Tag == "!!null" {
			*l = nil
			return nil
		}
		*l = trimList(strings.Split(node.Value, ListSeparator))
		return nil
	default:
		return fmt.Errorf("expected a list of names or a %s-separated string", ListSeparator)
	}
}

// trimList trims each element without dropping any.
//
// Blanks are left in place so the shared validator rejects them exactly as it
// rejects them in $SEARCH_PROVIDERS: a typo the operator should hear about is
// not silently repaired here.
func trimList(items []string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, strings.TrimSpace(item))
	}
	return out
}

// scrappingService returns the search.scrapping_service section as a value,
// yielding the zero section when the config file omits it. The section is an
// optional nested block, so every setting that reads it goes through here
// instead of dereferencing the pointer directly.
func (f File) scrappingService() ScrappingServiceSection {
	if f.Search.ScrappingService == nil {
		return ScrappingServiceSection{}
	}
	return *f.Search.ScrappingService
}

// brave returns the search.brave section as a value, yielding the zero
// section when the config file omits it.
func (f File) brave() BraveSection {
	if f.Search.Brave == nil {
		return BraveSection{}
	}
	return *f.Search.Brave
}

// mojeek returns the search.mojeek section as a value, yielding the zero
// section when the config file omits it.
func (f File) mojeek() MojeekSection {
	if f.Search.Mojeek == nil {
		return MojeekSection{}
	}
	return *f.Search.Mojeek
}
