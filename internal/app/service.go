// Package app is the UI-agnostic application service (issue #172): the
// single implementation of the newsroom application capabilities shared by
// every front end — the TUI today, `newsroom serve` and its web UI next.
//
// The package holds no presentation code: it never imports a UI framework,
// and every value it returns is a plain display-safe DTO. Front ends (such
// as internal/tui) adapt these types to their own rendering; they add no
// pipeline logic of their own.
package app

import (
	"context"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/discovery"
)

// SearchCheckInfo is the persisted outcome of the last search check.
type SearchCheckInfo struct {
	// CheckedAt is when the check ran. A check from long ago is not evidence
	// about today, so a front end shows the age rather than hiding it.
	CheckedAt time.Time
	// Provider is the backend a run would use (the head of the chain).
	Provider string
	// Status is that backend's verdict ("ok", "degraded", "unreachable", ...).
	Status string
	// OK reports whether the check found at least one usable backend.
	OK bool
}

// Service is the application capability a front end may use.
//
// It is the only bridge between a front end and the rest of the system: the
// front end calls these methods and renders their results, and nothing else.
// The implementation (App, in this package) wires the real run, workspace,
// and orchestrator services behind this interface. Front ends therefore
// contain no pipeline business logic — no stage rules, no LLM calls, no
// persistence of their own — only presentation.
//
// Every value crossing this boundary is display-safe: credentials are never
// part of the contract, and free-text fields (topics, warnings, errors) come
// from the already-redacted run manifest, not from raw LLM responses.
type Service interface {
	// Info describes the application environment the UI shows up front:
	// which remote endpoints are configured and which editorial profiles
	// are available. It never contains secrets.
	Info() (Info, error)

	// ListRuns returns the workspace's runs, most recently updated first.
	ListRuns(ctx context.Context) ([]RunInfo, error)

	// RunDetail returns the full display state of one run: stages,
	// warnings, errors, artifacts, and the run summary.
	RunDetail(ctx context.Context, id string) (RunDetail, error)

	// StartNewRun validates the intent, creates and starts a new run, and
	// returns the run ID as soon as the run is claimed and persisted.
	// Execution continues in the background; the UI observes progress by
	// polling RunDetail and Done.
	StartNewRun(ctx context.Context, intent NewRunIntent) (string, error)

	// ResumeRun continues an interrupted or failed run. Like StartNewRun it
	// returns when the cycle is underway; Done and RunDetail track it.
	ResumeRun(ctx context.Context, id string) error

	// RetryStage re-runs one stage of a run (invalidating stale downstream
	// stages) and continues the run.
	RetryStage(ctx context.Context, id, stage string) error

	// Cancel stops the in-flight run (if any). The run is recorded as
	// cancelled and remains resumable.
	Cancel()

	// Done is closed when the in-flight run/resume/retry cycle reaches its
	// terminal state. It may be nil when nothing is in flight.
	Done() <-chan struct{}

	// InFlight reports the ID of the run currently executing in this
	// session ("" when none).
	InFlight() string
}

// Info is the environment summary shown to the user.
type Info struct {
	// WorkspaceRoot is the absolute directory where runs are stored.
	WorkspaceRoot string

	// LLMConfigured reports whether an LLM endpoint is fully configured.
	LLMConfigured bool
	// LLMBaseURL is the configured LLM endpoint (not a secret).
	LLMBaseURL string
	// LLMModel is the configured model name.
	LLMModel string

	// SearchConfigured reports whether a search endpoint is configured.
	SearchConfigured bool
	// SearchBaseURL is the configured search endpoint (not a secret).
	SearchBaseURL string
	// SearchProvider is the selected search backend (v0.10, issue #184):
	// "searxng" or "scrapping-service". "search configured" is derived from
	// this provider's settings, not from search.base_url alone.
	SearchProvider string
	// SearchProviders is the ordered fallback chain (v0.10, issue #186), in
	// the order backends are tried. It always holds at least one name.
	SearchProviders []string
	// SearchPaid reports whether the chain contains a backend that bills per
	// request (v0.10, issue #191). It is what lets a front end say "this run
	// spends money" instead of leaving the operator to notice on their next
	// invoice.
	SearchPaid bool
	// SearchCheck is the outcome of the last "newsroom search check"
	// (v0.10, issue #188), or nil when no check has been recorded in this
	// workspace. It is read from the workspace state, never re-derived: a
	// front end must not reach out to a search backend to answer "did the
	// last check pass?".
	SearchCheck *SearchCheckInfo

	// OutputFormat is the configured default output format
	// ("article", "thread", or "hybrid"; "" when unset).
	OutputFormat string

	// Profiles lists the available editorial profiles, in the form the
	// profile spec uses (<publication>/<author> or <author>). When a
	// publication preset is selected the profiles come from the editorial
	// bundle (issue #172), not only from profiles.root.
	Profiles []ProfileOption

	// ProfilesDefault is the profiles.name value from the configuration
	// chain ("" when none is configured).
	ProfilesDefault string

	// ProfilePreset is the publication preset's own profile reference (the
	// spec a front end should preselect when no profile was chosen; "" when
	// no publication preset is selected or the preset names no profile).
	ProfilePreset string

	// Recipes lists the available editorial recipes (v0.6) for the run
	// wizard ("" when no recipes root is configured). Each option carries
	// the recipe's declared input schema (issue #172) so a front end can
	// build the run form without a second lookup.
	Recipes []RecipeOption
}

// ProfileOption is one selectable editorial profile.
type ProfileOption struct {
	// Spec is the profile spec to pass in NewRunIntent.Profile.
	Spec string
	// Detail is a short display note (e.g. the directory it was found in).
	Detail string
}

// RecipeOption is one selectable editorial recipe (v0.6).
type RecipeOption struct {
	// ID is the recipe identifier to pass in NewRunIntent.Recipe.
	ID string `json:"id"`
	// Title is the human name ("" falls back to the ID for display).
	Title string `json:"title"`
	// Description is the recipe's short summary.
	Description string `json:"description,omitempty"`
	// Version is the recipe's own version string ("" when unset).
	Version string `json:"version,omitempty"`
	// OutputFormat is the format the recipe presets ("" = none).
	OutputFormat string `json:"output_format,omitempty"`
	// Detail is a short display note (e.g. the layer it came from).
	Detail string `json:"detail,omitempty"`
	// Inputs is the recipe's declared input schema (the read API contract
	// the run form renders: name, type, constraints, help text).
	Inputs []RecipeInputOption `json:"inputs"`
}

// RecipeInputOption is one declared input of a recipe option: the display
// form of recipes.Input (issue #172, shared by the TUI and the web UI).
type RecipeInputOption struct {
	// Name is the input name (--input name=value).
	Name string `json:"name"`
	// Type is the input type: string, int, date, week, or url.
	Type string `json:"type"`
	// Required marks the input as mandatory (no default).
	Required bool `json:"required"`
	// Default is the value used when none is provided.
	Default string `json:"default,omitempty"`
	// Description is the human help text.
	Description string `json:"description,omitempty"`
	// Label is the short display name of the field; a form falls back to the
	// input's own name when it is empty (issue #182).
	Label string `json:"label,omitempty"`
	// Placeholder is text shown inside the empty control: the shape of the
	// value, never its answer.
	Placeholder string `json:"placeholder,omitempty"`
	// Example is a sample value, shown as help text under the field.
	Example string `json:"example,omitempty"`
	// Group is the section the field belongs to in a generated form.
	Group string `json:"group,omitempty"`
	// Multiline asks for a multi-line control (string inputs only).
	Multiline bool `json:"multiline,omitempty"`
	// Choices constrains string values to an enum (nil when unconstrained).
	Choices []string `json:"choices,omitempty"`
	// Pattern is the regular expression string values must match ("" when
	// unconstrained); the form uses it as a client-side hint only.
	Pattern string `json:"pattern,omitempty"`
	// Min is the lower bound (nil when unconstrained).
	Min *int `json:"min,omitempty"`
	// Max is the upper bound (nil when unconstrained).
	Max *int `json:"max,omitempty"`
}

// NewRunIntent is the user's specification of a new run. Values mirror the
// `newsroom run` flags; empty strings mean "use the configured default".
type NewRunIntent struct {
	// Topic is the editorial topic (required).
	Topic string

	// Profile is the editorial profile spec ("" = profiles.name default).
	Profile string

	// Format is the output format: "article", "thread", or "hybrid"
	// ("" = configured default).
	Format string

	// Language is the preferred output language ("" = configured default). It
	// is what a chat bound to a language asks for, and it yields to a value
	// given on the command line.
	Language string

	// SourceMode selects how sources are obtained: "auto" (search only),
	// "explicit" (URLs only), or "supplement" (URLs plus search).
	SourceMode string

	// URLs are the explicit source URLs (explicit/supplement modes).
	URLs []string

	// FollowUp enables bounded follow-up research for unresolved claims.
	FollowUp bool

	// Recipe selects an editorial recipe (v0.6) by ID ("" = no recipe; the
	// wizard offers "(none)"). A selected recipe may derive the topic and
	// the output format.
	Recipe string

	// RecipeInputs are the recipe's input values, name → value, as typed in
	// the wizard ("name=value" pairs).
	RecipeInputs map[string]string

	// MaterialRef names the imported material the run reads instead of
	// discovering it (issue #248, driven by the day menu of issue #254). It is
	// a comma-separated list of key=value pairs, for example
	// "origin=phins-news-bot,from=2026-12-15,to=2026-12-15,limit=50".
	//
	// A recipe input of type material wins over it: the recipe is the more
	// specific declaration of what the run is for, and the same rule governs a
	// value typed on a command line and one pressed from a phone.
	MaterialRef string
}

// Valid checks the intent's source-mode specific fields.
func (i NewRunIntent) Valid() ErrorKind {
	if i.Topic == "" && i.Recipe == "" {
		return ErrorTopic
	}
	switch i.SourceMode {
	case ModeExplicit, ModeSupplement:
		if len(i.URLs) == 0 {
			return ErrorURLs
		}
	case ModeAuto:
	default:
		return ErrorMode
	}
	return ""
}

// ErrorKind classifies intent validation failures for display.
type ErrorKind string

const (
	ErrorTopic ErrorKind = "topic"
	ErrorURLs  ErrorKind = "urls"
	ErrorMode  ErrorKind = "mode"
)

// Source mode values accepted in NewRunIntent.SourceMode.
const (
	// ModeAuto discovers sources through search only.
	ModeAuto = "auto"
	// ModeExplicit uses the provided URLs only.
	ModeExplicit = "explicit"
	// ModeSupplement uses the provided URLs plus search discovery.
	ModeSupplement = "supplement"
)

// RunInfo is the one-line display state of a run (list view).
type RunInfo struct {
	// ID is the run identifier.
	ID string
	// Topic is the run's editorial topic.
	Topic string
	// Status is the run status (pending, running, succeeded, failed, cancelled).
	Status string
	// SourceMode is how sources were obtained (explicit, discovered, supplement).
	SourceMode string
	// Profile is the selected profile ID ("" when none).
	Profile string
	// Recipe is the selected editorial recipe ID (v0.6; "" for standard runs).
	Recipe string
	// Model is the LLM model name ("" when unknown).
	Model string
	// StartedAt is when the run was created.
	StartedAt time.Time
	// UpdatedAt is when the run was last persisted.
	UpdatedAt time.Time
	// Warnings counts the run-level warnings recorded so far.
	Warnings int
	// Errors counts the run-level error entries recorded so far.
	Errors int
	// Artifacts counts the artifacts recorded so far.
	Artifacts int
}

// StageInfo is the display state of one stage.
type StageInfo struct {
	// Name is the stage name.
	Name string
	// Status is the stage status (pending, skipped, running, succeeded, failed, cancelled).
	Status string
	// SkipReason explains a skipped stage.
	SkipReason string
	// Error summarizes the stage's last failed attempt ("" when none).
	Error string
	// Attempts is the number of recorded attempts.
	Attempts int
	// StartedAt is when the current or last attempt started (zero when none).
	StartedAt time.Time
	// FinishedAt is when the last attempt finished (zero while running).
	FinishedAt time.Time
}

// ArtifactInfo is the display state of one run artifact.
type ArtifactInfo struct {
	// Kind classifies the artifact (e.g. rendered, sources, dossier).
	Kind string
	// Path is the artifact's path relative to the run's directory.
	Path string
	// Size is the file size in bytes (-1 when unknown, 0 when readable).
	Size int64
}

// RunDetail is the full display state of one run (detail/run view).
type RunDetail struct {
	// RunInfo carries the one-line fields.
	RunInfo

	// Reason is the run-level failure or cancellation reason.
	Reason string
	// FailedStage names the stage that stopped a failed run ("" when none).
	FailedStage string

	// Stages is the stage plan in execution order.
	Stages []StageInfo
	// Warnings are the run-level warning messages, oldest first.
	Warnings []string
	// Errors are the run-level error messages, oldest first.
	Errors []string
	// Artifacts are the recorded artifacts (rendered outputs last).
	Artifacts []ArtifactInfo

	// Resumable reports whether a resume would be accepted.
	Resumable bool
	// ResumeReason explains why a resume would be refused ("" when resumable).
	ResumeReason string

	// Summary numbers (zero when the corresponding stage was not reached).
	SourcesAttempted int
	SourcesFetched   int
	Documents        int
	ClaimsTotal      int
	ClaimsSupported  int
	ClaimsUnresolved int
	// QualityScore is the verification quality score (nil when not reached).
	QualityScore *float64
	// FinalCheck is the final factual check status ("" when not reached).
	FinalCheck string
	// Findings is the number of final-check findings.
	Findings int

	// PublicationStatus mirrors the manifest's publication_state summary
	// (the v0.6 plan status; "" when the run has no plans), alongside its
	// target counts. The run view renders these as a single line.
	PublicationStatus    string
	PublicationTargets   int
	PublicationSucceeded int
	PublicationFailed    int

	// Search records which search providers served the run's discovery: who
	// answered, whether a fallback did, and whether anything was served stale
	// or from a cache (issue #187). Nil when the run did not search or was
	// recorded before provenance existed.
	//
	// It is the persisted record itself rather than a view-specific
	// projection, so both front ends render the same facts without
	// re-deriving them.
	Search *discovery.SearchProvenance
}
