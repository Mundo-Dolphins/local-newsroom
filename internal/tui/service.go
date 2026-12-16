package tui

// The TUI's service contract (issue #172) lives in internal/app so any
// front end — the TUI today, `newsroom serve` and its web UI next — shares
// one UI-agnostic implementation. This file keeps internal/tui compiling as
// a thin presentation layer: the aliases below are the same types, not
// copies, so the application service and the TUI can never drift apart.

import (
	"context"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
)

// context and time keep the DTO fields of the aliased contract explicit
// where this package documents them.
var (
	_ context.Context
	_ time.Time
)

// Service is the application capability the TUI may use.
//
// It is the only bridge between this package and the rest of the system: the
// TUI calls these methods and renders their results, and nothing else. The
// implementation (internal/app) wires the real run, workspace, and
// orchestrator services behind this interface. This package therefore
// contains no pipeline business logic — no stage rules, no LLM calls, no
// persistence of its own — only presentation:
//
//   - the interface below (what the UI can ask for);
//   - plain data-transfer types (what the UI displays);
//   - the Model state machine and its rendering (how the UI behaves).
//
// Every value crossing this boundary is display-safe: credentials are never
// part of the contract, and free-text fields (topics, warnings, errors) come
// from the already-redacted run manifest, not from raw LLM responses.
type Service = app.Service

// Info is the environment summary shown to the user.
type Info = app.Info

// SearchCheckInfo is the persisted outcome of the last search check
// (v0.10, issue #188).
type SearchCheckInfo = app.SearchCheckInfo

// ProfileOption is one selectable editorial profile.
type ProfileOption = app.ProfileOption

// RecipeOption is one selectable editorial recipe (v0.6).
type RecipeOption = app.RecipeOption

// RecipeInputOption is one declared input of a recipe option.
type RecipeInputOption = app.RecipeInputOption

// NewRunIntent is the user's specification of a new run.
type NewRunIntent = app.NewRunIntent

// errorKind classifies intent validation failures for display.
type errorKind = app.ErrorKind

const (
	errKindTopic = app.ErrorTopic
	errKindURLs  = app.ErrorURLs
	errKindMode  = app.ErrorMode
)

// Source mode values accepted in NewRunIntent.SourceMode.
const (
	// ModeAuto discovers sources through search only.
	ModeAuto = app.ModeAuto
	// ModeExplicit uses the provided URLs only.
	ModeExplicit = app.ModeExplicit
	// ModeSupplement uses the provided URLs plus search discovery.
	ModeSupplement = app.ModeSupplement
)

// RunInfo is the one-line display state of a run (list view).
type RunInfo = app.RunInfo

// StageInfo is the display state of one stage.
type StageInfo = app.StageInfo

// ArtifactInfo is the display state of one run artifact.
type ArtifactInfo = app.ArtifactInfo

// RunDetail is the full display state of one run (detail/run view).
type RunDetail = app.RunDetail

// compile-time proof that the aliases keep the imports honest
var (
	_ = context.Background
	_ = time.Time{}
)
