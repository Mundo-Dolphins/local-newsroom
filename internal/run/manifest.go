// Package run defines the v0.5/v0.6 persistence model for newsroom runs.
//
// A Manifest is a machine-readable, versioned record of one editorial job:
// from its topic and effective configuration, through every stage attempt,
// to its artifacts and final completion state. A single manifest represents
// partial, failed, and successful runs alike, so every execution is
// reproducible, inspectable, and resumable by future tooling.
//
// Design principles:
//   - Versioned: the schema_version field enables future migrations.
//   - Deterministic: stable RunIDs, explicit enums, UTC RFC 3339 timestamps.
//   - Secret-free: model names and endpoints are recorded; credentials are
//     never part of the contract, and free-text values are redacted before
//     recording.
//   - JSON-first: every contract is JSON-serializable.
//   - Stage-agnostic: a run does NOT execute every standard stage; stages
//     may be absent from the plan, skipped, or retried, and the plan order
//     must respect the explicit stage dependency graph (dependencies.go).
//
// This package is a contract layer: it performs no filesystem I/O, no LLM
// calls, and implements no CLI/TUI behavior. It does define the primitives
// that make runs resumable: the explicit stage dependency graph
// (dependencies.go), run reactivation (Manifest.Reopen), downstream
// invalidation (Manifest.InvalidateStage), and bounded attempt/error history.
// The runner (internal/runner) and resume (internal/resume) packages build
// execution and recovery behavior on top of these primitives.
package run

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// SchemaVersion is the version of the run manifest schema implemented by this
// package.
//
// The version is semantic (MAJOR.MINOR.PATCH). Consumers must reject
// manifests whose MAJOR version they do not understand; MINOR/PATCH changes
// are backward compatible.
//
// Schema lineage: 0.5.0 introduced the manifest. 0.6.0 adds the optional
// publication_state summary field (v0.6 controlled publication) and the
// optional recipe field (v0.6 editorial recipes); nothing else changes:
// manifests written by 0.5.0 load unchanged (both fields absent), and every
// 0.5.0 rule still applies.
const SchemaVersion = "0.6.0"

// SchemaMajorCurrent is the schema major version understood by this package.
const SchemaMajorCurrent = 0

// ---------------------------------------------------------------------------
// Bounded history
// ---------------------------------------------------------------------------

// MaxAttemptsPerStage bounds the per-stage attempt history.
//
// A stage may be retried indefinitely across resumes, but the manifest keeps
// only the most recent attempts: when the bound is exceeded, the oldest
// attempt is dropped and the history renumbered 1..N. Older history stays
// inspectable through the run-level error log (also bounded).
const MaxAttemptsPerStage = 32

// MaxRunErrors bounds the run-level error summary log (oldest entries are
// dropped first when the bound is exceeded).
const MaxRunErrors = 64

// MaxRunWarnings bounds the run-level warning log (oldest entries are dropped
// first when the bound is exceeded).
const MaxRunWarnings = 64

// ErrUnsupportedSchemaVersion indicates that a manifest was written with a
// schema major version this package cannot read.
var ErrUnsupportedSchemaVersion = errors.New("unsupported manifest schema version")

// ---------------------------------------------------------------------------
// RunID
// ---------------------------------------------------------------------------

// RunID is the stable identifier of a newsroom run.
//
// A run ID is fixed for the lifetime of the run: it never changes as the
// run progresses, is filesystem-safe, and is deterministic — the same
// workspace, topic, and start time always derive the same ID, so IDs can be
// re-derived (e.g. during resume) without storing them.
type RunID string

// RunIDPrefix is the required prefix of every run ID.
const RunIDPrefix = "run-"

// maxRunIDLen bounds the length of a run ID body (after the prefix).
const maxRunIDLen = 128

// NewRunID derives a stable run ID from the workspace name, the run topic,
// and its start time.
//
// Format: "run-<start-time>-<12 hex chars>", where the hash is the SHA-256
// of the workspace name, topic, and start time. The explicit timestamp
// component keeps IDs human-inspectable; the hash keeps them unique and
// unguessable.
func NewRunID(workspace, topic string, startedAt time.Time) RunID {
	at := startedAt.UTC()
	sum := sha256.Sum256([]byte(strings.Join([]string{workspace, topic, at.Format(time.RFC3339Nano)}, "\x00")))
	return RunID(RunIDPrefix + at.Format("20060102T150405Z") + "-" + hex.EncodeToString(sum[:6]))
}

// runIDBodyRe validates the conservative filesystem-safe character set of a
// run ID body: letters, digits, dot, dash, underscore.
var runIDBodyRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,128}$`)

// Validate checks that the run ID is well-formed.
func (id RunID) Validate() error {
	s := string(id)
	if !strings.HasPrefix(s, RunIDPrefix) {
		return fmt.Errorf("run id %q must start with %q", s, RunIDPrefix)
	}
	body := s[len(RunIDPrefix):]
	if body == "" || len(body) > maxRunIDLen {
		return fmt.Errorf("run id %q: body must be 1-%d characters", s, maxRunIDLen)
	}
	if !runIDBodyRe.MatchString(body) {
		return fmt.Errorf("run id %q: contains invalid characters (allowed: letters, digits, '.', '-', '_')", s)
	}
	return nil
}

// String returns the string representation of the run ID.
func (id RunID) String() string {
	return string(id)
}

// ---------------------------------------------------------------------------
// Workspace
// ---------------------------------------------------------------------------

// Workspace identifies the workspace that owns a run.
//
// A workspace is the named context in which runs are executed (its
// publications, profiles, and archives). Only its identity is recorded here;
// v0.5 performs no filesystem persistence.
type Workspace struct {
	// Name is the workspace name (required).
	Name string `json:"name"`

	// Path is an optional reference to the workspace directory.
	// It is recorded for traceability only; v0.5 does not read or write it.
	Path string `json:"path,omitempty"`
}

// workspaceNameRe allows a conservative filesystem-safe name.
var workspaceNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// Validate checks the workspace identity.
func (w Workspace) Validate() error {
	if w.Name == "" {
		return errors.New("workspace name is required")
	}
	if !workspaceNameRe.MatchString(w.Name) {
		return fmt.Errorf("workspace name %q is invalid: use letters, digits, '.', '-', '_' (1-64 chars, must not start with a separator)", w.Name)
	}
	if w.Path != "" && containsTraversal(w.Path) {
		return fmt.Errorf("workspace path %q must not contain '..' path segments", w.Path)
	}
	return nil
}

// containsTraversal reports whether p contains a ".." path segment.
func containsTraversal(p string) bool {
	for _, segment := range strings.FieldsFunc(p, func(r rune) bool {
		return r == '/' || r == '\\'
	}) {
		if segment == ".." {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// SourceMode
// ---------------------------------------------------------------------------

// SourceMode records how the sources for a run were selected.
type SourceMode string

// Source mode values.
const (
	// SourceModeExplicit means sources came from user-provided URLs only.
	SourceModeExplicit SourceMode = "explicit"

	// SourceModeDiscovered means sources were discovered from the topic.
	SourceModeDiscovered SourceMode = "discovered"

	// SourceModeSupplement means explicit URLs were supplemented with
	// discovered sources.
	SourceModeSupplement SourceMode = "supplement"

	// SourceModeUnknown means the source mode could not be determined
	// (e.g. the manifest was rehydrated from a partial record).
	SourceModeUnknown SourceMode = "unknown"
)

// AllSourceModes lists every valid source mode.
var AllSourceModes = []SourceMode{
	SourceModeExplicit,
	SourceModeDiscovered,
	SourceModeSupplement,
	SourceModeUnknown,
}

// Valid reports whether the source mode is a known value.
func (m SourceMode) Valid() bool {
	for _, v := range AllSourceModes {
		if m == v {
			return true
		}
	}
	return false
}

// String returns the string representation of the source mode.
func (m SourceMode) String() string {
	return string(m)
}

// ---------------------------------------------------------------------------
// Profile
// ---------------------------------------------------------------------------

// Profile identifies the editorial profile selected for a run (style, facts
// policy, vocabulary, examples).
//
// Only identity and provenance are recorded — profile *content* is never
// part of the manifest. The optional content hash makes profile-sensitive
// runs reproducible.
type Profile struct {
	// ID is the selected profile name (e.g. an author profile name).
	ID string `json:"id"`

	// SourcePath is the optional directory the profile was loaded from.
	SourcePath string `json:"source_path,omitempty"`

	// Hash is an optional digest of the merged profile content, for
	// reproducibility (lowercase hex).
	Hash string `json:"hash,omitempty"`
}

// profileIDRe allows a conservative filesystem-safe profile identifier.
var profileIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$`)

// profileHashRe allows lowercase hex digests of 8-128 characters.
var profileHashRe = regexp.MustCompile(`^[0-9a-f]{8,128}$`)

// Validate checks the profile reference.
func (p Profile) Validate() error {
	if p.ID == "" {
		return errors.New("profile id is required")
	}
	if !profileIDRe.MatchString(p.ID) {
		return fmt.Errorf("profile id %q is invalid: use letters, digits, '.', '-', '_' (1-100 chars)", p.ID)
	}
	if p.Hash != "" && !profileHashRe.MatchString(p.Hash) {
		return fmt.Errorf("profile hash %q is invalid: use lowercase hex (8-128 chars)", p.Hash)
	}
	if p.SourcePath != "" && containsTraversal(p.SourcePath) {
		return fmt.Errorf("profile source path %q must not contain '..' path segments", p.SourcePath)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Publication
// ---------------------------------------------------------------------------

// Publication identifies the publication preset selected for a run — the
// resolved preset of an external editorial bundle (style/preset source, not
// content).
//
// SECURITY: like Profile, only identity and provenance are recorded. The
// bundle's private content (profile text, destination handles and URLs) is
// never part of the manifest; the hash digests the resolved non-secret preset
// values so a bundle that changed on disk is detectable, and a resumed run
// can re-derive the same preset from the recorded bundle path.
type Publication struct {
	// ID is the publication preset name (e.g. "mundodolphins").
	ID string `json:"id"`

	// BundlePath is the directory the preset was loaded from.
	BundlePath string `json:"bundle_path,omitempty"`

	// Hash is the digest of the resolved non-secret preset content
	// (lowercase hex).
	Hash string `json:"hash,omitempty"`
}

// publicationIDRe allows a conservative publication preset identifier.
var publicationIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// publicationHashRe allows lowercase hex digests of 8-128 characters.
var publicationHashRe = regexp.MustCompile(`^[0-9a-f]{8,128}$`)

// Validate checks the publication reference.
//
// Like Profile, the reference is identity and provenance: the ID is a
// conservative identifier and the bundle path is a local directory (the
// traversal gate mirrors Profile; the path is recorded as-is, like the
// profile source path). The private content of the bundle never lands here.
func (p Publication) Validate() error {
	if p.ID == "" {
		return errors.New("publication id is required")
	}
	if !publicationIDRe.MatchString(p.ID) {
		return fmt.Errorf("publication id %q is invalid: use letters, digits, '.', '-', '_' (1-64 chars)", p.ID)
	}
	if p.BundlePath != "" && containsTraversal(p.BundlePath) {
		return fmt.Errorf("publication bundle path %q must not contain '..' path segments", p.BundlePath)
	}
	if p.Hash != "" && !publicationHashRe.MatchString(p.Hash) {
		return fmt.Errorf("publication hash %q is invalid: use lowercase hex (8-128 chars)", p.Hash)
	}
	return nil
}

// ---------------------------------------------------------------------------
// PublicationState
// ---------------------------------------------------------------------------

// PublicationState is the manifest's summary of the run's publication state
// (v0.6, schema 0.6.0): a reference to the run's latest persisted
// publication plan plus a small status roll-up.
//
// The full plan — its targets, approval, gate evidence, attempts, and
// receipts — is a separate versioned document in the run directory
// (publication/plans/<plan-id>.json, schema 0.6.0 of internal/publication);
// this summary never embeds it. The manifest records only where the latest
// plan lives, its persisted-bytes digest (tamper detection), and the status
// counts a dashboard needs without loading the plan.
//
// The field is nil for every run without publication state: all manifests
// written before v0.6 (schema 0.5.0) load with a nil PublicationState, and a
// v0.6 run keeps it nil until a plan is first persisted.
type PublicationState struct {
	// PlanID is the ID of the latest publication plan
	// ("pub-<timestamp>-<12 hex chars>").
	PlanID string `json:"plan_id"`

	// PlanPath is the run-relative path of the plan document
	// (publication/plans/<plan-id>.json).
	PlanPath string `json:"plan_path"`

	// PlanHash is the digest of the persisted plan document bytes, in the
	// canonical "sha256:<64 hex>" form.
	PlanHash string `json:"plan_hash"`

	// Status is the plan status, using the v0.6 publication vocabulary
	// (mirrored constants; see publication_status.go).
	Status string `json:"status"`

	// Targets is the plan's target count.
	Targets int `json:"targets"`

	// Succeeded counts targets with status "succeeded".
	Succeeded int `json:"succeeded"`

	// Failed counts targets with status "failed".
	Failed int `json:"failed"`

	// UpdatedAt is the plan's last state transition time (UTC).
	UpdatedAt Timestamp `json:"updated_at"`
}

// publicationPlanIDRe validates a publication plan ID in the manifest summary:
// the "pub-" prefix plus the conservative ID body.
var publicationPlanIDRe = regexp.MustCompile(`^pub-[a-zA-Z0-9._-]{1,128}$`)

// Validate checks the publication state summary.
func (p *PublicationState) Validate() error {
	if p.PlanID == "" || !publicationPlanIDRe.MatchString(p.PlanID) {
		return fmt.Errorf("publication_state.plan_id %q is required and must be a 'pub-' plan ID", p.PlanID)
	}
	if p.PlanPath == "" || containsTraversal(p.PlanPath) {
		return fmt.Errorf("publication_state.plan_path %q must be a run-relative path without '..' segments", p.PlanPath)
	}
	if !strings.HasPrefix(p.PlanPath, PublicationPlansDir+"/") {
		return fmt.Errorf("publication_state.plan_path %q must live in %s/", p.PlanPath, PublicationPlansDir)
	}
	if !sha256DigestRe.MatchString(p.PlanHash) {
		return fmt.Errorf("publication_state.plan_hash %q must be a 'sha256:<64 hex>' digest", p.PlanHash)
	}
	if !ValidPublicationStatus(p.Status) {
		return fmt.Errorf("publication_state.status %q is not a known publication status", p.Status)
	}
	if p.Targets < 0 || p.Succeeded < 0 || p.Failed < 0 {
		return fmt.Errorf("publication_state counts must not be negative")
	}
	if p.Succeeded > p.Targets || p.Failed > p.Targets {
		return fmt.Errorf("publication_state counts exceed the target count")
	}
	// Terminal statuses carry count invariants of the plan state machine
	// (RefreshStatus): a summary that breaks them is corrupt and fails
	// closed. In-flight statuses (planned/approved/publishing) and
	// cancelled plans impose no further rule.
	switch p.Status {
	case PublicationStatusSucceeded:
		if p.Succeeded != p.Targets || p.Failed != 0 {
			return fmt.Errorf("publication_state is succeeded but %d/%d targets succeeded and %d failed", p.Succeeded, p.Targets, p.Failed)
		}
	case PublicationStatusFailed:
		if p.Succeeded == p.Targets {
			return fmt.Errorf("publication_state is failed but every target succeeded")
		}
	case PublicationStatusSkipped:
		if p.Succeeded != 0 || p.Failed != 0 {
			return fmt.Errorf("publication_state is skipped but %d succeeded and %d failed", p.Succeeded, p.Failed)
		}
	}
	if p.UpdatedAt.IsZero() {
		return fmt.Errorf("publication_state.updated_at is required")
	}
	return nil
}

// ---------------------------------------------------------------------------
// FinalState
// ---------------------------------------------------------------------------

// FinalState is the manifest's summary of the run's generated-vs-human-
// edited final artifact pair (v0.7, issue #146).
//
// After a run completes, a human may edit the generated output (the rendered
// article or thread) before publication. FinalState is the explicit, durable
// record of both halves of that editorial loop. The two *content files*
// (final/generated/*.md|txt) are separate documents in the run directory,
// baselined by content digest: this summary never embeds their bytes. The
// manifest records where both files live, what their persisted bytes digest
// to, who edited them, and the optional outcome of their publication.
//
// The field is nil for every run that has not recorded a final state. The
// generated artifact is always re-read back from disk and hashed at record
// time, so the pair is baselined to exactly the bytes the store persists —
// including any secret redaction the sanitization boundary performed (the
// workspace store is the only boundary guaranteed to exist in every store
// implementation).
//
// Edits are never inferred automatically from publication state: FinalState
// is written only through Manifest.RecordFinalState, which requires an
// explicit timestamp and an explicit editor.
type FinalState struct {
	// GeneratedPath is the run-relative path of the original generated
	// artifact document (final/generated/<name>).
	GeneratedPath string `json:"generated_path"`

	// GeneratedHash is the digest of the persisted generated artifact bytes
	// in the canonical "sha256:<64 hex>" form.
	GeneratedHash string `json:"generated_hash"`

	// FinalPath is the run-relative path of the human-edited final artifact
	// document (final/<name>).
	FinalPath string `json:"final_path"`

	// FinalHash is the digest of the persisted final artifact bytes in the
	// canonical "sha256:<64 hex>" form.
	FinalHash string `json:"final_hash"`

	// Editor identifies the human who produced the final version (an author
	// or contributor identifier). It is redacted and must not look like a
	// secret.
	Editor string `json:"editor"`

	// EditedAt is when the final version was recorded (UTC).
	EditedAt Timestamp `json:"edited_at"`

	// PublishedURI is the optional external reference of the publication
	// result, when one is known (e.g. the published page or post URL).
	PublishedURI string `json:"published_uri,omitempty"`
}

// maxFinalStateFieldLen bounds the editor and publication reference field
// length.
const maxFinalStateFieldLen = 2048

// maxFinalStateURILen bounds the publication URI field length.
const maxFinalStateURILen = 2048

// Validate checks the final state summary.
func (f *FinalState) Validate() error {
	for _, field := range []struct {
		name string
		path string
		hash string
	}{
		{"generated", f.GeneratedPath, f.GeneratedHash},
		{"final", f.FinalPath, f.FinalHash},
	} {
		if field.path == "" || containsTraversal(field.path) {
			return fmt.Errorf("final_state.%s_path %q must be a run-relative path without '..' segments", field.name, field.path)
		}
		if !strings.HasPrefix(field.path, FinalArtifactsDir+"/") {
			return fmt.Errorf("final_state.%s_path %q must live in %s/", field.name, field.path, FinalArtifactsDir)
		}
		if !ValidSHA256Digest(field.hash) {
			return fmt.Errorf("final_state.%s_hash %q must be a 'sha256:<64 hex>' digest", field.name, field.hash)
		}
	}
	if f.FinalPath == f.GeneratedPath {
		return fmt.Errorf("final_state: final and generated must reference different documents")
	}
	if f.Editor == "" || f.Editor == RedactedPlaceholder {
		return fmt.Errorf("final_state.editor is required")
	}
	if strings.TrimSpace(f.Editor) == "" {
		return fmt.Errorf("final_state.editor is blank")
	}
	if len(f.Editor) > maxFinalStateFieldLen {
		return fmt.Errorf("final_state.editor exceeds %d characters", maxFinalStateFieldLen)
	}
	if f.Editor != "" && f.Editor != RedactedPlaceholder && LooksLikeSecret(f.Editor) {
		return fmt.Errorf("final_state.editor contains secret-looking material; redact it before recording")
	}
	if f.EditedAt.IsZero() {
		return fmt.Errorf("final_state.edited_at is required")
	}
	if len(f.PublishedURI) > maxFinalStateURILen {
		return fmt.Errorf("final_state.published_uri exceeds %d characters", maxFinalStateURILen)
	}
	if f.PublishedURI != "" {
		// Re-parse with the redaction placeholder swapped for a parse-safe
		// marker, exactly like ModelMetadata.Validate: redacted reference
		// URIs must still validate as http(s) URLs.
		redacted := strings.Contains(f.PublishedURI, RedactedPlaceholder)
		toParse := f.PublishedURI
		if redacted {
			toParse = strings.ReplaceAll(f.PublishedURI, RedactedPlaceholder, "redacted")
		}
		u, err := url.Parse(toParse)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("final_state.published_uri %q is not a valid http(s) URL", f.PublishedURI)
		}
		if u.User != nil {
			password, hasPassword := u.User.Password()
			if hasPassword && (!redacted || password != "redacted") {
				return fmt.Errorf("final_state.published_uri must not contain credentials")
			}
		}
		if LooksLikeSecret(f.PublishedURI) {
			return fmt.Errorf("final_state.published_uri contains secret-looking material; redact it before recording")
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// ModelMetadata
// ---------------------------------------------------------------------------

// ModelMetadata records the LLM model and endpoint used by a run.
//
// SECURITY: credentials are deliberately NOT part of this contract. The
// struct has no field for API keys, tokens, or other secrets, and endpoints
// are validated to be credential-free. This makes it structurally impossible
// for a manifest to record an API key in this field.
type ModelMetadata struct {
	// Provider is the provider identifier (e.g. "omlx", "openai-compat").
	Provider string `json:"provider,omitempty"`

	// Model is the model name (e.g. "llama3.1:8b").
	Model string `json:"model,omitempty"`

	// Endpoint is the API base URL (e.g. "http://localhost:8000/v1").
	Endpoint string `json:"endpoint,omitempty"`
}

// maxModelFieldLen bounds provider/model/endpoint field length.
const maxModelFieldLen = 128

// NewModelMetadata builds model metadata, redacting anything secret-looking
// in the endpoint (defence in depth; the contract stores no credentials).
func NewModelMetadata(provider, model, endpoint string) ModelMetadata {
	return ModelMetadata{
		Provider: provider,
		Model:    model,
		Endpoint: RedactSecrets(endpoint),
	}
}

// Validate checks the model metadata.
func (m ModelMetadata) Validate() error {
	if m.Provider != "" && len(m.Provider) > maxModelFieldLen {
		return fmt.Errorf("model provider %q exceeds %d characters", m.Provider, maxModelFieldLen)
	}
	if m.Model != "" && len(m.Model) > maxModelFieldLen {
		return fmt.Errorf("model name %q exceeds %d characters", m.Model, maxModelFieldLen)
	}
	if m.Provider != "" && LooksLikeSecret(m.Provider) {
		return fmt.Errorf("model provider %q contains secret-looking material", m.Provider)
	}
	if m.Model != "" && LooksLikeSecret(m.Model) {
		return fmt.Errorf("model name %q contains secret-looking material", m.Model)
	}
	if m.Endpoint != "" {
		if len(m.Endpoint) > maxModelFieldLen {
			return fmt.Errorf("model endpoint %q exceeds %d characters", m.Endpoint, maxModelFieldLen)
		}
		// url.Parse rejects the "[REDACTED]" placeholder in userinfo (square
		// brackets are not valid userinfo syntax), so redacted endpoints are
		// re-parsed with the placeholder swapped for a parse-safe marker.
		redacted := strings.Contains(m.Endpoint, RedactedPlaceholder)
		toParse := m.Endpoint
		if redacted {
			toParse = strings.ReplaceAll(m.Endpoint, RedactedPlaceholder, "redacted")
		}
		u, err := url.Parse(toParse)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("model endpoint %q is not a valid http(s) URL", m.Endpoint)
		}
		if u.User != nil {
			password, hasPassword := u.User.Password()
			// Any real password is a credential. The parse marker is only
			// accepted when it stands for a redacted password.
			if hasPassword && (!redacted || password != "redacted") {
				return fmt.Errorf("model endpoint must not contain credentials")
			}
		}
		if LooksLikeSecret(m.Endpoint) {
			return fmt.Errorf("model endpoint contains secret-looking material; redact it before recording")
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// ConfigSnapshot
// ---------------------------------------------------------------------------

// ConfigSnapshot records the effective configuration in force when the run
// executed — the values after all precedence (CLI, environment, defaults)
// was resolved.
//
// The snapshot is a generic name/value map so the manifest never hard-codes
// specific configuration keys. SECURITY: values for secret-like keys are
// stored as RedactedPlaceholder, and every stored value is checked for
// secret-looking material on validation.
type ConfigSnapshot struct {
	// Values maps effective configuration keys to their (redacted) string
	// values.
	Values map[string]string `json:"values,omitempty"`
}

// maxConfigKeyLen bounds configuration key length.
const maxConfigKeyLen = 128

// maxConfigValueLen bounds configuration value length.
const maxConfigValueLen = 8192

// configKeyRe allows conservative configuration key names.
var configKeyRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

// Set records an effective configuration value.
//
// The value is always stored redacted: values under secret-like keys are
// replaced with RedactedPlaceholder, and every other value is passed through
// RedactSecrets. An empty value removes the key.
func (s *ConfigSnapshot) Set(key, value string) error {
	if key == "" || len(key) > maxConfigKeyLen || !configKeyRe.MatchString(key) {
		return fmt.Errorf("invalid config key %q: use letters, digits, '.', '-', '_' (1-%d chars)", key, maxConfigKeyLen)
	}
	if s.Values == nil {
		s.Values = make(map[string]string)
	}
	if value == "" {
		delete(s.Values, key)
		return nil
	}
	if IsSecretKey(key) {
		s.Values[key] = RedactedPlaceholder
		return nil
	}
	s.Values[key] = RedactSecrets(value)
	return nil
}

// Get returns the recorded value for a key.
func (s ConfigSnapshot) Get(key string) (string, bool) {
	v, ok := s.Values[key]
	return v, ok
}

// Keys returns the configuration keys in sorted order (deterministic).
func (s ConfigSnapshot) Keys() []string {
	keys := make([]string, 0, len(s.Values))
	for k := range s.Values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Validate checks the snapshot, rejecting any value that appears to be a raw
// credential.
func (s ConfigSnapshot) Validate() error {
	var errs []error
	for _, key := range s.Keys() {
		value := s.Values[key]
		if key == "" || len(key) > maxConfigKeyLen || !configKeyRe.MatchString(key) {
			errs = append(errs, fmt.Errorf("invalid config key %q", key))
			continue
		}
		if len(value) > maxConfigValueLen {
			errs = append(errs, fmt.Errorf("config value for %q exceeds %d characters", key, maxConfigValueLen))
			continue
		}
		if IsSecretKey(key) {
			if value != RedactedPlaceholder {
				errs = append(errs, fmt.Errorf("config value for secret-like key %q must be redacted", key))
			}
			continue
		}
		if LooksLikeSecret(value) {
			errs = append(errs, fmt.Errorf("config value for %q contains secret-looking material", key))
		}
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Warning / ErrorSummary
// ---------------------------------------------------------------------------

// Warning is a non-fatal note recorded against a run.
type Warning struct {
	// Code is an optional machine-readable category (e.g. "partial_fetch").
	Code string `json:"code,omitempty"`

	// Message is the human-readable warning text. Always redacted.
	Message string `json:"message"`

	// OccurredAt is when the warning was recorded (UTC).
	OccurredAt Timestamp `json:"occurred_at"`
}

// NewWarning builds a warning with its message redacted.
func NewWarning(code, message string, at time.Time) Warning {
	return Warning{
		Code:       code,
		Message:    RedactSecrets(message),
		OccurredAt: NewTimestamp(at),
	}
}

// codeRe allows conservative machine-readable warning/error codes.
var codeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// maxNoteLen bounds warning/error message length.
const maxNoteLen = 8192

// validateNote performs the checks shared by warnings and error summaries.
func validateNote(kind, code, message string, at Timestamp) error {
	if message == "" {
		return fmt.Errorf("%s message is required", kind)
	}
	if len(message) > maxNoteLen {
		return fmt.Errorf("%s message exceeds %d characters", kind, maxNoteLen)
	}
	if code != "" && !codeRe.MatchString(code) {
		return fmt.Errorf("%s code %q is invalid: use lowercase letters, digits, '.', '-', '_' (1-64 chars)", kind, code)
	}
	if at.IsZero() {
		return fmt.Errorf("%s timestamp is required", kind)
	}
	if LooksLikeSecret(message) {
		return fmt.Errorf("%s message contains secret-looking material; redact it before recording", kind)
	}
	return nil
}

// Validate checks the warning.
func (w Warning) Validate() error {
	return validateNote("warning", w.Code, w.Message, w.OccurredAt)
}

// ErrorSummary is a recorded, secret-free summary of a failure.
//
// Only a short summary is persisted: enough to understand what failed and
// where, without raw provider responses, request bodies, or credentials.
type ErrorSummary struct {
	// Code is an optional machine-readable category (e.g. "llm_config").
	Code string `json:"code,omitempty"`

	// Message is the human-readable failure summary. Always redacted.
	Message string `json:"message"`

	// OccurredAt is when the error was recorded (UTC).
	OccurredAt Timestamp `json:"occurred_at"`
}

// NewErrorSummary builds an error summary, redacting the message.
func NewErrorSummary(code, message string, at time.Time) ErrorSummary {
	return ErrorSummary{
		Code:       code,
		Message:    RedactSecrets(message),
		OccurredAt: NewTimestamp(at),
	}
}

// ErrorSummaryFrom builds an error summary from an error value, redacting its
// text.
func ErrorSummaryFrom(code string, err error, at time.Time) ErrorSummary {
	if err == nil {
		return ErrorSummary{}
	}
	return NewErrorSummary(code, err.Error(), at)
}

// Validate checks the error summary.
func (e ErrorSummary) Validate() error {
	return validateNote("error", e.Code, e.Message, e.OccurredAt)
}

// ---------------------------------------------------------------------------
// ArtifactRef
// ---------------------------------------------------------------------------

// ArtifactKind enumerates the kinds of artifacts a run can reference.
type ArtifactKind string

// Artifact kind values.
const (
	// ArtifactKindSource references fetched source material (fetch output).
	ArtifactKindSource ArtifactKind = "source"

	// ArtifactKindDocument references a normalized document (extract output).
	ArtifactKindDocument ArtifactKind = "document"

	// ArtifactKindDossier references the research dossier (research output).
	ArtifactKindDossier ArtifactKind = "dossier"

	// ArtifactKindVerification references the verification result.
	ArtifactKindVerification ArtifactKind = "verification"

	// ArtifactKindEditorial references the editorial artifact (write output).
	ArtifactKindEditorial ArtifactKind = "editorial"

	// ArtifactKindFactualCheck references the final factual check result.
	ArtifactKindFactualCheck ArtifactKind = "factual_check"

	// ArtifactKindRendered references a rendered output (render output).
	ArtifactKindRendered ArtifactKind = "rendered"

	// ArtifactKindCustom references an extension artifact kind.
	ArtifactKindCustom ArtifactKind = "custom"
)

// AllArtifactKinds lists every valid artifact kind.
var AllArtifactKinds = []ArtifactKind{
	ArtifactKindSource,
	ArtifactKindDocument,
	ArtifactKindDossier,
	ArtifactKindVerification,
	ArtifactKindEditorial,
	ArtifactKindFactualCheck,
	ArtifactKindRendered,
	ArtifactKindCustom,
}

// Valid reports whether the artifact kind is a known value.
func (k ArtifactKind) Valid() bool {
	for _, v := range AllArtifactKinds {
		if k == v {
			return true
		}
	}
	return false
}

// String returns the string representation of the artifact kind.
func (k ArtifactKind) String() string {
	return string(k)
}

// ArtifactRef references an artifact produced (or consumed) by a run.
//
// References, not content: the manifest points at artifacts by stable ID and
// optional storage path so a run can be re-attached to its outputs without
// embedding them.
type ArtifactRef struct {
	// Kind classifies the referenced artifact.
	Kind ArtifactKind `json:"kind"`

	// ID is the stable identifier of the artifact.
	ID string `json:"id"`

	// Stage is the stage that produced the artifact, when known.
	// Must refer to a stage planned in the run.
	Stage StageName `json:"stage,omitempty"`

	// Path is an optional reference to where the artifact is stored.
	// Recorded for traceability; v0.5 performs no filesystem persistence.
	Path string `json:"path,omitempty"`

	// ProducedAt is when the artifact was produced (UTC).
	ProducedAt Timestamp `json:"produced_at"`
}

// artifactIDRe allows conservative artifact identifiers.
var artifactIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

// Validate checks the artifact reference.
func (a ArtifactRef) Validate() error {
	if !a.Kind.Valid() {
		return fmt.Errorf("artifact %q: unknown kind %q", a.ID, a.Kind)
	}
	if a.ID == "" || !artifactIDRe.MatchString(a.ID) {
		return fmt.Errorf("artifact id is required and must use letters, digits, '.', '-', '_' (1-128 chars)")
	}
	if a.Stage != "" && !a.Stage.Valid() {
		return fmt.Errorf("artifact %q: references unknown stage %q", a.ID, a.Stage)
	}
	if a.Path != "" && containsTraversal(a.Path) {
		return fmt.Errorf("artifact %q: path must not contain '..' path segments", a.ID)
	}
	if a.ProducedAt.IsZero() {
		return fmt.Errorf("artifact %q: produced_at is required", a.ID)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Result
// ---------------------------------------------------------------------------

// Outcome enumerates the terminal outcomes of a run.
//
// The zero value "" means the run has not reached a terminal state; it is a
// valid in-progress value, not an error.
type Outcome string

// Outcome values.
const (
	// OutcomeSucceeded means the run completed its editorial job.
	OutcomeSucceeded Outcome = "succeeded"

	// OutcomeFailed means the run stopped on a blocking failure.
	OutcomeFailed Outcome = "failed"

	// OutcomeCancelled means the run was stopped on request.
	OutcomeCancelled Outcome = "cancelled"
)

// AllOutcomes lists every terminal outcome.
var AllOutcomes = []Outcome{
	OutcomeSucceeded,
	OutcomeFailed,
	OutcomeCancelled,
}

// Valid reports whether the outcome is known, including the in-progress
// zero value.
func (o Outcome) Valid() bool {
	if o == "" {
		return true
	}
	for _, v := range AllOutcomes {
		if o == v {
			return true
		}
	}
	return false
}

// Terminal reports whether the outcome is a terminal one.
func (o Outcome) Terminal() bool {
	return o != ""
}

// String returns the string representation of the outcome.
func (o Outcome) String() string {
	return string(o)
}

// Result records the completion/failure state of a run.
type Result struct {
	// Outcome is the terminal outcome, or "" while the run is in progress.
	Outcome Outcome `json:"outcome,omitempty"`

	// Reason explains the failure or cancellation (redacted).
	Reason string `json:"reason,omitempty"`

	// FailedStage names the stage whose failure stopped the run, when
	// applicable. Only set for failed runs, and must refer to a stage that
	// actually failed.
	FailedStage *StageName `json:"failed_stage,omitempty"`
}

// maxReasonLen bounds the result reason length.
const maxReasonLen = 8192

// Validate checks the result.
func (r Result) Validate() error {
	if !r.Outcome.Valid() {
		return fmt.Errorf("unknown outcome %q", r.Outcome)
	}
	if len(r.Reason) > maxReasonLen {
		return fmt.Errorf("result reason exceeds %d characters", maxReasonLen)
	}
	if r.Reason != "" && LooksLikeSecret(r.Reason) {
		return fmt.Errorf("result reason contains secret-looking material; redact it before recording")
	}
	if r.Outcome == OutcomeFailed && r.Reason == "" {
		return fmt.Errorf("failed result requires a reason")
	}
	if r.FailedStage != nil {
		if !r.FailedStage.Valid() {
			return fmt.Errorf("failed_stage %q is unknown", *r.FailedStage)
		}
		if r.Outcome != OutcomeFailed {
			return fmt.Errorf("failed_stage is only valid on failed results")
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Manifest
// ---------------------------------------------------------------------------

// LLMProvenance records which LLM endpoint answered the run's completions,
// and in what order the endpoints were tried (issue #246).
//
// # Why this is recorded
//
// The manifest's model section records the endpoint the run was *configured*
// with, decided before any request was sent. When a rotation is configured,
// that is not the endpoint that wrote the article: a local box that was
// rebooting, a cloud provider that was rate limited, or a daily quota that was
// spent all mean the text came from somewhere else. An operator reading a run
// whose article came out short needs to know whose model wrote it, and the
// order the endpoints were tried tells them whether the preferred endpoint was
// ever reachable.
//
// This is the LLM counterpart of the search provenance recorded for a run's
// sources.
//
// SECURITY: no credential is recorded. Like ModelMetadata, this struct has no
// field for an API key, and the provider name, model and endpoint are validated
// to be credential-free.
type LLMProvenance struct {
	// Provider is the endpoint that answered, by its configured name.
	Provider string `json:"provider,omitempty"`

	// Model is the model that answered.
	Model string `json:"model,omitempty"`

	// DurationMS is how long the answering request took.
	DurationMS int64 `json:"duration_ms,omitempty"`

	// Fallback reports whether the answer did not come from the first endpoint
	// in the configured rotation.
	Fallback bool `json:"fallback,omitempty"`

	// Attempts is the order the endpoints were tried for the answering call,
	// including the ones that were skipped because they were parked.
	Attempts []LLMAttempt `json:"attempts,omitempty"`
}

// Material records the material a run started from when it came from the
// local archive rather than from discovery (issue #248).
//
// A run that reads imported material is answering a different question from
// one that searches the open web, and the difference is visible only in the
// sources. Recording the selection here means a reader of the manifest can tell
// which service supplied the material, over which day, and how much of it the
// run was allowed to take — without opening the archive.
//
// SECURITY: the reference carries no credential, and every string field is
// checked for secret-looking material before it is recorded. A material
// reference names a service and a date range; anything else in it belongs in
// the URL list, not here.
type Material struct {
	// Ref is the material reference the run was given, in canonical form.
	Ref string `json:"ref,omitempty"`

	// Origin names the collecting service the material came from.
	Origin string `json:"origin,omitempty"`

	// Count is how many imported sources the run used.
	Count int `json:"count"`

	// From and To are the inclusive day bounds, in YYYY-MM-DD.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

// Validate checks the material section.
func (m Material) Validate() error {
	var errs []error
	addf := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}

	if m.Ref == "" {
		addf("material records no reference")
	}
	if len(m.Ref) > maxMaterialRefLen {
		addf("material reference %q exceeds %d characters", m.Ref, maxMaterialRefLen)
	}
	if m.Ref != "" && LooksLikeSecret(m.Ref) {
		addf("material reference %q contains secret-looking material", m.Ref)
	}
	if len(m.Origin) > maxMaterialFieldLen {
		addf("material origin %q exceeds %d characters", m.Origin, maxMaterialFieldLen)
	}
	if m.Origin != "" && LooksLikeSecret(m.Origin) {
		addf("material origin %q contains secret-looking material", m.Origin)
	}
	if m.Count < 0 {
		addf("material records a negative count (%d)", m.Count)
	}
	for name, v := range map[string]string{"from": m.From, "to": m.To} {
		if v == "" {
			continue
		}
		if _, err := time.Parse("2006-01-02", v); err != nil {
			addf("material %s %q is not a date (YYYY-MM-DD)", name, v)
		}
	}
	return errors.Join(errs...)
}

// maxMaterialRefLen bounds the recorded material reference.
const maxMaterialRefLen = 512

// maxMaterialFieldLen bounds the recorded origin service name.
const maxMaterialFieldLen = 128

// LLMAttempt is one endpoint tried during a completion, in order.
type LLMAttempt struct {
	// Provider is the endpoint's configured name.
	Provider string `json:"provider,omitempty"`

	// Outcome is what happened: "answered", "failed" or "parked".
	Outcome string `json:"outcome"`

	// DurationMS is how long the call took, zero when it was not called.
	DurationMS int64 `json:"duration_ms,omitempty"`
}

// LLM attempt outcomes.
const (
	// LLMAttemptAnswered means the endpoint served the completion.
	LLMAttemptAnswered = "answered"
	// LLMAttemptFailed means the endpoint was called and could not answer.
	LLMAttemptFailed = "failed"
	// LLMAttemptParked means the endpoint was skipped because it was parked.
	LLMAttemptParked = "parked"
)

// maxLLMProvenanceFieldLen bounds the provider, model and outcome fields.
const maxLLMProvenanceFieldLen = maxModelFieldLen

// maxLLMProvenanceAttempts bounds how many endpoints one call may record.
const maxLLMProvenanceAttempts = 32

// Validate checks the LLM provenance section.
//
// The credential rules are the same as for ModelMetadata: nothing here may
// look like a secret, because a manifest is copied, diffed and posted.
func (p LLMProvenance) Validate() error {
	var errs []error
	addf := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}

	if p.Provider == "" {
		addf("llm provenance records no answering provider")
	}
	if len(p.Provider) > maxLLMProvenanceFieldLen {
		addf("llm provider %q exceeds %d characters", p.Provider, maxLLMProvenanceFieldLen)
	}
	if p.Provider != "" && LooksLikeSecret(p.Provider) {
		addf("llm provider %q contains secret-looking material", p.Provider)
	}
	if len(p.Model) > maxLLMProvenanceFieldLen {
		addf("llm model %q exceeds %d characters", p.Model, maxLLMProvenanceFieldLen)
	}
	if p.Model != "" && LooksLikeSecret(p.Model) {
		addf("llm model %q contains secret-looking material", p.Model)
	}
	if p.DurationMS < 0 {
		addf("llm duration %d is negative", p.DurationMS)
	}
	if len(p.Attempts) > maxLLMProvenanceAttempts {
		addf("llm provenance records %d attempts, at most %d", len(p.Attempts), maxLLMProvenanceAttempts)
	}

	for i, a := range p.Attempts {
		where := fmt.Sprintf("llm attempt %d", i)
		if a.Provider == "" {
			addf("%s records no provider", where)
		}
		if len(a.Provider) > maxLLMProvenanceFieldLen {
			addf("%s provider %q exceeds %d characters", where, a.Provider, maxLLMProvenanceFieldLen)
		}
		if a.Provider != "" && LooksLikeSecret(a.Provider) {
			addf("%s provider %q contains secret-looking material", where, a.Provider)
		}
		switch a.Outcome {
		case LLMAttemptAnswered, LLMAttemptFailed, LLMAttemptParked:
		default:
			addf("%s has outcome %q, want answered, failed or parked", where, a.Outcome)
		}
		if a.DurationMS < 0 {
			addf("%s duration %d is negative", where, a.DurationMS)
		}
	}

	return errors.Join(errs...)
}

// Manifest is the machine-readable, versioned record of one newsroom run.
//
// It is the unit of persistence: one editorial job from topic/configuration
// through final rendered artifacts. Manifests are JSON documents whose
// schema is versioned by SchemaVersion.
type Manifest struct {
	// SchemaVersion is the manifest schema version (see SchemaVersion).
	SchemaVersion string `json:"schema_version"`

	// ID uniquely and stably identifies this run.
	ID RunID `json:"id"`

	// Workspace is the workspace that owns this run.
	Workspace Workspace `json:"workspace"`

	// Status is the run lifecycle status.
	Status RunStatus `json:"status"`

	// Topic is the editorial topic of the run (required).
	Topic string `json:"topic"`

	// SourceMode records how sources were selected for this run.
	SourceMode SourceMode `json:"source_mode"`

	// Profile is the selected editorial profile, when one was selected.
	Profile *Profile `json:"profile,omitempty"`

	// Publication is the selected publication preset, when one was selected.
	Publication *Publication `json:"publication,omitempty"`

	// Recipe is the selected editorial recipe, when one was selected (v0.6).
	Recipe *Recipe `json:"recipe,omitempty"`

	// PublicationState summarizes the run's latest persisted publication
	// plan (v0.6). Nil when the run has no publication state yet.
	PublicationState *PublicationState `json:"publication_state,omitempty"`

	// FinalState summarizes the run's generated vs human-edited final
	// artifact pair (v0.7, issue #146): the two content documents in
	// final/, baselined by content digest, plus the editor identity and the
	// optional publication result. Nil when the run has not recorded a
	// final state.
	FinalState *FinalState `json:"final_state,omitempty"`

	// Model records the LLM model and endpoint used by the run.
	// Credentials are never recorded (see ModelMetadata).
	Model ModelMetadata `json:"model"`

	// LLMProvenance records which endpoint actually answered the run's
	// completions and in what order the endpoints were tried (v0.10,
	// issue #246). Nil when the run made no recorded completion, which is
	// also the case for a run that never reached a stage that writes.
	LLMProvenance *LLMProvenance `json:"llm_provenance,omitempty"`

	// Material records the imported material the run started from (issue
	// #248). Nil for a run that discovered its sources: only a run whose
	// material came from the archive carries this.
	Material *Material `json:"material,omitempty"`

	// Config is the effective configuration snapshot.
	Config ConfigSnapshot `json:"config"`

	// Stages is the run's stage plan with per-stage status and attempt
	// history. A run may plan any subset of the standard stages, and every
	// planned stage may be skipped.
	Stages []StageRecord `json:"stages"`

	// Artifacts references the artifacts produced by the run.
	Artifacts []ArtifactRef `json:"artifacts,omitempty"`

	// Warnings is the run-level warning log (redacted).
	Warnings []Warning `json:"warnings,omitempty"`

	// Errors is the run-level error summary log (redacted).
	Errors []ErrorSummary `json:"errors,omitempty"`

	// Result is the completion/failure state of the run.
	Result Result `json:"result"`

	// StartedAt is when the run was created (UTC).
	StartedAt Timestamp `json:"started_at"`

	// UpdatedAt is when the manifest was last modified (UTC).
	UpdatedAt Timestamp `json:"updated_at"`

	// FinishedAt is when the run reached a terminal state.
	// Nil while the run is in progress.
	FinishedAt *Timestamp `json:"finished_at,omitempty"`
}

// maxTopicLen bounds the topic length.
const maxTopicLen = 1000

// NewManifestParams configures NewManifest.
type NewManifestParams struct {
	// ID is optional; derived via NewRunID when empty.
	ID RunID

	// Workspace identifies the owning workspace (name required).
	Workspace Workspace

	// Topic is the editorial topic (required).
	Topic string

	// SourceMode is optional; defaults to SourceModeUnknown.
	SourceMode SourceMode

	// Profile is optional.
	Profile *Profile

	// Publication is optional.
	Publication *Publication

	// Recipe is optional.
	Recipe *Recipe

	// Model is optional; credentials must not be included (see ModelMetadata).
	Model ModelMetadata

	// Config is optional; when nil, an empty snapshot is used.
	Config *ConfigSnapshot

	// Stages is the planned stage list. When empty, the canonical pipeline
	// (CanonicalStages) is planned. Every planned stage starts pending;
	// none is required to run.
	Stages []StageName

	// StartedAt is optional; defaults to the current time.
	StartedAt time.Time
}

// NewManifest creates a new, fully valid manifest for a run that has not
// started yet: the run is pending, every planned stage is pending, and no
// attempts, artifacts, or results exist.
//
// It returns an error if the parameters would produce an invalid manifest.
func NewManifest(p NewManifestParams) (*Manifest, error) {
	if p.SourceMode == "" {
		p.SourceMode = SourceModeUnknown
	}
	if !p.SourceMode.Valid() {
		return nil, fmt.Errorf("invalid source mode %q", p.SourceMode)
	}
	if p.Topic == "" {
		return nil, errors.New("topic is required")
	}
	if len(p.Topic) > maxTopicLen {
		return nil, fmt.Errorf("topic exceeds %d characters", maxTopicLen)
	}
	// Redact the topic at the door, exactly like every other free-text value
	// (config values, error messages, skip reasons): a detected secret in
	// the topic must never be recorded. The run ID derives from the redacted
	// form so re-derivation stays stable.
	p.Topic = RedactSecrets(p.Topic)
	if len(p.Stages) == 0 {
		p.Stages = CanonicalStages()
	}
	plan := make([]StageRecord, 0, len(p.Stages))
	seen := make(map[StageName]bool, len(p.Stages))
	for _, name := range p.Stages {
		if !name.Valid() {
			return nil, fmt.Errorf("invalid stage name %q in run plan", name)
		}
		if seen[name] {
			return nil, fmt.Errorf("duplicate stage %q in run plan", name)
		}
		seen[name] = true
		plan = append(plan, StageRecord{
			Name:   name,
			Status: StageStatusPending,
		})
	}

	startedAt := p.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	id := p.ID
	if id == "" {
		id = NewRunID(p.Workspace.Name, p.Topic, startedAt)
	}

	ts := NewTimestamp(startedAt)
	m := &Manifest{
		SchemaVersion: SchemaVersion,
		ID:            id,
		Workspace:     p.Workspace,
		Status:        RunStatusPending,
		Topic:         p.Topic,
		SourceMode:    p.SourceMode,
		Profile:       p.Profile,
		Publication:   p.Publication,
		Recipe:        p.Recipe,
		Model:         p.Model,
		Stages:        plan,
		StartedAt:     ts,
		UpdatedAt:     ts,
	}
	if p.Config != nil {
		m.Config = *p.Config
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("invalid manifest: %w", err)
	}
	return m, nil
}

// stageIndex returns the index of the record for name, or -1.
func (m *Manifest) stageIndex(name StageName) int {
	for i := range m.Stages {
		if m.Stages[i].Name == name {
			return i
		}
	}
	return -1
}

// stageNames returns the planned stage names in plan order.
func stageNames(stages []StageRecord) []StageName {
	names := make([]StageName, len(stages))
	for i, s := range stages {
		names[i] = s.Name
	}
	return names
}

// touch validates the timestamp against the manifest clock and advances
// updated_at. It rejects timestamps earlier than the last update so manifests
// can never record a backwards-moving history.
func (m *Manifest) touch(at time.Time) error {
	ts := NewTimestamp(at)
	if ts.IsZero() {
		return errors.New("timestamp is required")
	}
	if ts.Before(m.UpdatedAt) {
		return fmt.Errorf("timestamp regression: %s is earlier than last update %s", ts, m.UpdatedAt)
	}
	m.UpdatedAt = ts
	return nil
}

// assertActive rejects mutation of terminal runs: a finished manifest is a
// historical record and must not be silently rewritten. The single exception
// is Manifest.Reopen, which deliberately reactivates a terminal run for
// resume or explicit retry (it does not go through assertActive).
func (m *Manifest) assertActive() error {
	if m.Status.Terminal() {
		return fmt.Errorf("run %s is %s; terminal runs are immutable (use Reopen to resume or retry)", m.ID, m.Status)
	}
	return nil
}

// Validate performs full structural validation of the manifest, including all
// cross-field invariants:
//
//   - schema version, IDs, and every sub-contract
//   - run status <-> stage status consistency
//   - run status <-> result outcome consistency
//   - result failed_stage refers to an actually failed stage
//   - artifact references refer to planned stages
//   - timestamp ordering (started <= updated, terminal runs finished)
func (m *Manifest) Validate() error {
	if m == nil {
		return errors.New("manifest is nil")
	}
	var errs []error
	addf := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}

	if m.SchemaVersion == "" {
		addf("schema_version is required")
	} else {
		major, err := SchemaMajor(m.SchemaVersion)
		if err != nil {
			addf("schema_version %q is not a semantic version: %v", m.SchemaVersion, err)
		} else if major != SchemaMajorCurrent {
			addf("%w: manifest is %s, this version understands major %d", ErrUnsupportedSchemaVersion, m.SchemaVersion, SchemaMajorCurrent)
		}
	}

	if err := m.ID.Validate(); err != nil {
		errs = append(errs, err)
	}
	if err := m.Workspace.Validate(); err != nil {
		errs = append(errs, err)
	}
	if !m.Status.Valid() {
		addf("invalid run status %q", m.Status)
	}
	if m.Topic == "" {
		addf("topic is required")
	}
	if len(m.Topic) > maxTopicLen {
		addf("topic exceeds %d characters", maxTopicLen)
	}
	if m.Topic != "" && LooksLikeSecret(m.Topic) {
		addf("topic contains secret-looking material; redact it before recording")
	}
	if !m.SourceMode.Valid() {
		addf("invalid source mode %q", m.SourceMode)
	}
	if m.Profile != nil {
		if err := m.Profile.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	if m.Publication != nil {
		if err := m.Publication.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	if m.Recipe != nil {
		if err := m.Recipe.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	if m.PublicationState != nil {
		if err := m.PublicationState.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	if m.LLMProvenance != nil {
		if err := m.LLMProvenance.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	if m.Material != nil {
		if err := m.Material.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	if m.FinalState != nil {
		if err := m.FinalState.Validate(); err != nil {
			errs = append(errs, err)
		}
		if !m.Status.Terminal() {
			addf("final_state is recorded but the run is %s; only terminal runs can record a final artifact pair", m.Status)
		}
		if m.Status == RunStatusSucceeded {
			for _, s := range m.Stages {
				if s.Name == StageRender && s.Status != StageStatusSucceeded {
					addf("final_state is recorded but the render stage is %s; the generated artifact cannot be baselined", s.Status)
					break
				}
			}
		}
	}
	if err := m.Model.Validate(); err != nil {
		errs = append(errs, err)
	}
	if err := m.Config.Validate(); err != nil {
		errs = append(errs, err)
	}

	// Stages: names, records, duplicates.
	planned := make(map[StageName]bool, len(m.Stages))
	for _, s := range m.Stages {
		if !s.Name.Valid() {
			addf("stage %q: unknown stage name", s.Name)
			continue
		}
		if planned[s.Name] {
			addf("duplicate stage %q in manifest", s.Name)
			continue
		}
		planned[s.Name] = true
		if err := s.Validate(); err != nil {
			errs = append(errs, err)
		}
	}

	// Plan order must respect the explicit stage dependencies (a stage never
	// runs before the stages it consumes); an inconsistent plan cannot be
	// executed safely and is therefore unstoreable and unloadable.
	if len(planned) == len(m.Stages) {
		if err := ValidateStagePlanOrder(stageNames(m.Stages)); err != nil {
			errs = append(errs, err)
		}
	}

	// Bounded history.
	if len(m.Errors) > MaxRunErrors {
		addf("run error log holds %d entries, exceeding the bound of %d", len(m.Errors), MaxRunErrors)
	}
	if len(m.Warnings) > MaxRunWarnings {
		addf("run warning log holds %d entries, exceeding the bound of %d", len(m.Warnings), MaxRunWarnings)
	}

	// Run status <-> stage status consistency.
	switch m.Status {
	case RunStatusPending:
		for _, s := range m.Stages {
			if s.Status != StageStatusPending && s.Status != StageStatusSkipped {
				addf("run is pending but stage %q is %q", s.Name, s.Status)
			}
		}
	case RunStatusRunning:
		anyActive := false
		for _, s := range m.Stages {
			if s.Status == StageStatusPending || s.Status == StageStatusRunning {
				anyActive = true
				break
			}
		}
		if !anyActive && len(m.Stages) > 0 {
			addf("run is running but no stage is pending or running")
		}
	case RunStatusSucceeded:
		for _, s := range m.Stages {
			if s.Status != StageStatusSucceeded && s.Status != StageStatusSkipped {
				addf("run is succeeded but stage %q is %q", s.Name, s.Status)
			}
		}
	case RunStatusFailed, RunStatusCancelled:
		for _, s := range m.Stages {
			if s.Status == StageStatusRunning {
				addf("run is %s but stage %q is still running", m.Status, s.Name)
			}
		}
	}

	// Artifacts.
	artifactIDs := make(map[string]bool, len(m.Artifacts))
	for _, a := range m.Artifacts {
		if err := a.Validate(); err != nil {
			errs = append(errs, err)
			continue
		}
		if artifactIDs[a.ID] {
			addf("duplicate artifact id %q", a.ID)
			continue
		}
		artifactIDs[a.ID] = true
		if a.Stage != "" && !planned[a.Stage] {
			addf("artifact %q references stage %q which is not part of this run", a.ID, a.Stage)
		}
	}

	// Warnings and errors.
	for i, w := range m.Warnings {
		if err := w.Validate(); err != nil {
			addf("warnings[%d]: %v", i, err)
		}
	}
	for i, e := range m.Errors {
		if err := e.Validate(); err != nil {
			addf("errors[%d]: %v", i, err)
		}
	}

	// Result.
	if err := m.Result.Validate(); err != nil {
		errs = append(errs, err)
	}
	switch m.Status {
	case RunStatusPending, RunStatusRunning:
		if m.Result.Outcome != "" {
			addf("run is %s but result outcome is %q; terminal outcomes are only valid on terminal runs", m.Status, m.Result.Outcome)
		}
	case RunStatusSucceeded:
		if m.Result.Outcome != OutcomeSucceeded {
			addf("run is succeeded but result outcome is %q", m.Result.Outcome)
		}
	case RunStatusFailed:
		if m.Result.Outcome != OutcomeFailed {
			addf("run is failed but result outcome is %q", m.Result.Outcome)
		}
	case RunStatusCancelled:
		if m.Result.Outcome != OutcomeCancelled {
			addf("run is cancelled but result outcome is %q", m.Result.Outcome)
		}
	}
	if m.Result.FailedStage != nil {
		found := false
		for _, s := range m.Stages {
			if s.Name == *m.Result.FailedStage && s.Status == StageStatusFailed {
				found = true
				break
			}
		}
		if !found {
			addf("result failed_stage %q does not refer to a failed stage", *m.Result.FailedStage)
		}
	}

	// Timestamps.
	if m.StartedAt.IsZero() {
		addf("started_at is required")
	}
	if m.UpdatedAt.IsZero() {
		addf("updated_at is required")
	} else if !m.StartedAt.IsZero() && m.UpdatedAt.Before(m.StartedAt) {
		addf("updated_at is earlier than started_at")
	}
	if m.FinishedAt != nil {
		if m.FinishedAt.IsZero() {
			addf("finished_at must not be zero when set")
		} else if !m.Status.Terminal() {
			addf("finished_at is set but run is still %s", m.Status)
		} else if !m.StartedAt.IsZero() && m.FinishedAt.Before(m.StartedAt) {
			addf("finished_at is earlier than started_at")
		}
	} else if m.Status.Terminal() {
		addf("terminal run requires finished_at")
	}

	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Manifest mutators (state machine)
// ---------------------------------------------------------------------------

// transitionRun moves the run to a new status when the transition is valid,
// advancing updated_at and, for terminal states, recording finished_at.
//
// Terminal result fields (outcome, reason, failed_stage) are set by the
// specific mutators (Succeed/Fail/Cancel).
func (m *Manifest) transitionRun(to RunStatus, at time.Time) error {
	if !ValidRunTransition(m.Status, to) {
		return fmt.Errorf("invalid run transition: %q -> %q", m.Status, to)
	}
	if err := m.touch(at); err != nil {
		return err
	}
	m.Status = to
	if to.Terminal() {
		ts := NewTimestamp(at)
		m.FinishedAt = &ts
	}
	return nil
}

// Start marks the run as running.
//
// Valid only from the pending state. Reactivating a TERMINAL run is not a
// start — that is Manifest.Reopen, which additionally clears the terminal
// result and records why the run is running again.
func (m *Manifest) Start(at time.Time) error {
	if m.Status.Terminal() {
		return fmt.Errorf("run %s is %s; terminal runs cannot be started (use Reopen to resume or retry)", m.ID, m.Status)
	}
	if m.Status != RunStatusPending {
		return fmt.Errorf("invalid run transition: %q -> %q", m.Status, RunStatusRunning)
	}
	return m.transitionRun(RunStatusRunning, at)
}

// Succeed completes the run successfully.
//
// Valid only from the running state, and only when every planned stage is
// succeeded or skipped. Stages that are still pending (planned but never
// started or skipped) block success: a successful run has fully executed its
// plan.
func (m *Manifest) Succeed(at time.Time) error {
	for _, s := range m.Stages {
		if s.Status != StageStatusSucceeded && s.Status != StageStatusSkipped {
			return fmt.Errorf("cannot succeed run: stage %q is %q; every planned stage must be succeeded or skipped", s.Name, s.Status)
		}
	}
	if err := m.transitionRun(RunStatusSucceeded, at); err != nil {
		return err
	}
	m.Result.Outcome = OutcomeSucceeded
	return nil
}

// Fail terminates the run with a blocking failure.
//
// Valid only from the running state. Stages still running are failed with the
// same summary (the run failure terminated them); stages that never started
// remain pending. The result records the reason and, when a stage failed,
// the last failed stage as the failure origin.
func (m *Manifest) Fail(at time.Time, code, message string) error {
	if message == "" {
		return errors.New("failure message is required")
	}
	if err := m.transitionRun(RunStatusFailed, at); err != nil {
		return err
	}
	ts := NewTimestamp(at)
	summary := NewErrorSummary(code, message, at)
	if err := summary.Validate(); err != nil {
		return fmt.Errorf("invalid failure summary: %w", err)
	}
	for i := range m.Stages {
		s := &m.Stages[i]
		if s.Status != StageStatusRunning {
			continue
		}
		if len(s.Attempts) == 0 {
			continue
		}
		last := &s.Attempts[len(s.Attempts)-1]
		last.Status = StageStatusFailed
		last.FinishedAt = &ts
		last.Error = &summary
		s.Status = StageStatusFailed
		m.Errors = append(m.Errors, summary)
	}
	m.Result.Outcome = OutcomeFailed
	m.Result.Reason = summary.Message
	for i := len(m.Stages) - 1; i >= 0; i-- {
		if m.Stages[i].Status == StageStatusFailed {
			name := m.Stages[i].Name
			m.Result.FailedStage = &name
			break
		}
	}
	return nil
}

// Cancel stops the run on request.
//
// Valid from pending or running. Stages still running are cancelled; stages
// that never started remain pending.
func (m *Manifest) Cancel(at time.Time, reason string) error {
	if err := m.transitionRun(RunStatusCancelled, at); err != nil {
		return err
	}
	ts := NewTimestamp(at)
	for i := range m.Stages {
		s := &m.Stages[i]
		if s.Status != StageStatusRunning {
			continue
		}
		if len(s.Attempts) == 0 {
			continue
		}
		last := &s.Attempts[len(s.Attempts)-1]
		last.Status = StageStatusCancelled
		last.FinishedAt = &ts
		s.Status = StageStatusCancelled
	}
	m.Result.Outcome = OutcomeCancelled
	m.Result.Reason = RedactSecrets(reason)
	return nil
}

// Reopen reactivates a terminal run so it can be resumed, or a stage retried
// on explicit request.
//
// Valid only from a terminal state (failed, cancelled, or succeeded). The run
// returns to running with its terminal result cleared (outcome, reason,
// failed stage, and finished_at all reset) and a run-level warning recorded.
// Everything else — every stage record, attempt history, artifact reference,
// and error/warning log — is preserved, so the durable record of what already
// happened remains intact.
//
// Reopen is the only path out of a terminal state (see
// ValidRunTransition): it is the deliberate act behind `resume` and
// `retry --stage`, and it never re-runs anything by itself. The caller (the
// resume layer) decides which stages are invalidated and which run next.
//
// A caller resuming a run that has nothing left to do (a succeeded run whose
// plan is fully complete) should not reopen it at all: such a resume is a
// no-op.
func (m *Manifest) Reopen(at time.Time) error {
	if !m.Status.Terminal() {
		return fmt.Errorf("run %s is %s; only terminal runs can be reopened", m.ID, m.Status)
	}
	if !ValidRunTransition(m.Status, RunStatusRunning) {
		return fmt.Errorf("invalid run transition: %q -> %q", m.Status, RunStatusRunning)
	}
	if err := m.touch(at); err != nil {
		return err
	}
	m.Status = RunStatusRunning
	m.FinishedAt = nil
	m.Result = Result{}
	return m.AddWarning("reopened", "run reopened for resume or explicit stage retry", at)
}

// RecordLLMProvenance records which LLM endpoint answered the run's
// completions, and in what order the endpoints were tried (issue #246).
//
// Unlike RecordFinalState this is valid for a run in any state, because the
// record is a running log of what the model layer did rather than a
// post-run artifact pair: a run that failed halfway still wants to record
// that its text came from the fallback endpoint and not from the one that
// was configured.
//
// It replaces any previously recorded provenance, advances updated_at, and
// promotes a fallback answer to a run-level warning — the same promotion the
// search provenance gets, because "the article was written by a different
// model than you configured" is something an operator wants to see without
// reading the manifest.
func (m *Manifest) RecordLLMProvenance(p LLMProvenance, at time.Time) error {
	if err := p.Validate(); err != nil {
		return fmt.Errorf("invalid llm provenance: %w", err)
	}
	if err := m.touch(at); err != nil {
		return err
	}
	m.LLMProvenance = &p

	if p.Fallback {
		// The run is usually terminal by the time the model layer is asked
		// what answered, and AddWarning only accepts an active run, so the
		// note is appended directly in the same bounded shape — exactly as
		// RecordFinalState does for its own post-run note.
		w := NewWarning("llm.fallback_used",
			fmt.Sprintf("the completion was answered by %s, not by the first configured endpoint", p.Provider), at)
		if err := w.Validate(); err != nil {
			return fmt.Errorf("invalid llm provenance warning: %w", err)
		}
		m.Warnings = append(m.Warnings, w)
		trimWarningLog(&m.Warnings)
	}
	return nil
}

// RecordMaterial records the imported material a run started from (issue
// #248).
//
// Valid for a run in any state: the selection is known when the run is
// planned, long before it finishes, and a run that fails halfway through still
// wants to say what material it was reading.
//
// It replaces any previously recorded selection and advances updated_at. A run
// that used no imported material records nothing at all — an empty section
// would read as "material was used and none of it counted".
func (m *Manifest) RecordMaterial(mat Material, at time.Time) error {
	if mat.Count == 0 {
		return nil
	}
	if err := mat.Validate(); err != nil {
		return fmt.Errorf("invalid material record: %w", err)
	}
	if err := m.touch(at); err != nil {
		return err
	}
	m.Material = &mat
	return nil
}

// RecordFinalState records the generated vs human-edited final artifact pair
// (v0.7, issue #146).
//
// Valid only for a terminal run: the pair is a post-run record, not a
// pipeline stage, and the generated half can only be baselined to output
// that is final. This is the only mutation path that may touch a terminal
// manifest (alongside Reopen, the deliberate act behind resume and retry).
//
// The state replaces any previously recorded final state (re-editing
// replaces the record; re-recording the identical pair is a no-op),
// advances updated_at, and records a run-level note. It never touches the
// generated artifact, the run's stage records, or the result, so the
// historical record of what the run produced stays intact.
func (m *Manifest) RecordFinalState(fs *FinalState, at time.Time) error {
	if fs == nil {
		return errors.New("final state is nil")
	}
	if err := fs.Validate(); err != nil {
		return fmt.Errorf("invalid final state: %w", err)
	}
	if !m.Status.Terminal() {
		return fmt.Errorf("run %s is %s; only terminal runs can record a final artifact pair", m.ID, m.Status)
	}
	if err := m.touch(at); err != nil {
		return err
	}
	m.FinalState = fs
	// The run is terminal, so AddWarning (active runs only) cannot record
	// the note; it is appended directly, in the same bounded shape.
	w := NewWarning("final_recorded", "generated vs human-edited final artifact pair recorded", at)
	if err := w.Validate(); err != nil {
		return fmt.Errorf("invalid final-state warning: %w", err)
	}
	m.Warnings = append(m.Warnings, w)
	trimWarningLog(&m.Warnings)
	return nil
}

// RedactFinalStateField replaces the final-state field that still equals
// value with the redaction placeholder after the workspace redaction
// boundary rewrote it (the store is the sole point of truth for what may be
// written). The method re-validates the state: an editor that only consists
// of redaction placeholders is no longer a valid identifier and is rejected,
// which makes a double-redacted final state impossible to construct.
func (f *FinalState) RedactField(value string) error {
	if f.Editor == value {
		f.Editor = RedactedPlaceholder
	}
	if f.PublishedURI == value {
		f.PublishedURI = RedactedPlaceholder
	}
	return f.Validate()
}

// StartStage starts (or restarts after failure or cancellation) a stage,
// appending a new attempt.
//
// Valid from pending, failed (retry), or cancelled (retry of an interrupted
// or deliberately cancelled attempt) — never for a stage that is already
// running (a restart must wait for the attempt to end). Starting the first
// stage of a pending run also moves the run to running.
//
// The attempt history is bounded: when the bound (MaxAttemptsPerStage) is
// reached, the oldest attempt is dropped and the history renumbered 1..N.
func (m *Manifest) StartStage(name StageName, at time.Time) error {
	if err := m.assertActive(); err != nil {
		return err
	}
	idx := m.stageIndex(name)
	if idx < 0 {
		return fmt.Errorf("stage %q is not part of this run", name)
	}
	rec := &m.Stages[idx]
	if !ValidStageTransition(rec.Status, StageStatusRunning) {
		return fmt.Errorf("invalid stage transition for %q: %q -> %q", name, rec.Status, StageStatusRunning)
	}
	if err := m.touch(at); err != nil {
		return err
	}
	ts := NewTimestamp(at)
	rec.Status = StageStatusRunning
	rec.Attempts = append(rec.Attempts, StageAttempt{
		Number:    len(rec.Attempts) + 1,
		Status:    StageStatusRunning,
		StartedAt: ts,
	})
	trimAttempts(&rec.Attempts)
	if m.Status == RunStatusPending {
		m.Status = RunStatusRunning
	}
	return nil
}

// trimAttempts enforces the per-stage attempt-history bound in place: the
// oldest attempts are dropped and the survivors renumbered 1..N, so the
// history always holds the most recent MaxAttemptsPerStage attempts.
func trimAttempts(attempts *[]StageAttempt) {
	if len(*attempts) <= MaxAttemptsPerStage {
		return
	}
	drop := len(*attempts) - MaxAttemptsPerStage
	survivors := (*attempts)[drop:]
	for i := range survivors {
		survivors[i].Number = i + 1
	}
	*attempts = survivors
}

// trimErrorLog enforces the run-level error log bound in place (oldest first).
func trimErrorLog(ess *[]ErrorSummary) {
	if len(*ess) <= MaxRunErrors {
		return
	}
	*ess = (*ess)[len(*ess)-MaxRunErrors:]
}

// trimWarningLog enforces the run-level warning log bound in place (oldest
// first).
func trimWarningLog(ws *[]Warning) {
	if len(*ws) <= MaxRunWarnings {
		return
	}
	*ws = (*ws)[len(*ws)-MaxRunWarnings:]
}

// SkipStage marks a stage as skipped.
//
// Valid only from pending: skipping is a planning decision made before the
// stage runs. A skip reason is required.
func (m *Manifest) SkipStage(name StageName, at time.Time, reason string) error {
	if reason == "" {
		return fmt.Errorf("skip reason is required for stage %q", name)
	}
	if err := m.assertActive(); err != nil {
		return err
	}
	idx := m.stageIndex(name)
	if idx < 0 {
		return fmt.Errorf("stage %q is not part of this run", name)
	}
	rec := &m.Stages[idx]
	if !ValidStageTransition(rec.Status, StageStatusSkipped) {
		return fmt.Errorf("invalid stage transition for %q: %q -> %q", name, rec.Status, StageStatusSkipped)
	}
	if err := m.touch(at); err != nil {
		return err
	}
	rec.Status = StageStatusSkipped
	rec.SkipReason = RedactSecrets(reason)
	return nil
}

// SucceedStage completes the stage's current attempt successfully.
//
// Valid only while the stage is running.
func (m *Manifest) SucceedStage(name StageName, at time.Time) error {
	return m.finishStageAttempt(name, StageStatusSucceeded, at, nil)
}

// FailStage fails the stage's current attempt.
//
// Valid only while the stage is running. The failure is recorded as a new
// attempt summary, on the stage, and in the run-level error log (redacted,
// bounded). The stage status becomes failed; a retry via StartStage is still
// possible.
func (m *Manifest) FailStage(name StageName, at time.Time, code, message string) error {
	if message == "" {
		return fmt.Errorf("failure message is required for stage %q", name)
	}
	summary := NewErrorSummary(code, message, at)
	if err := summary.Validate(); err != nil {
		return fmt.Errorf("invalid failure summary for stage %q: %w", name, err)
	}
	if err := m.finishStageAttempt(name, StageStatusFailed, at, &summary); err != nil {
		return err
	}
	m.Errors = append(m.Errors, summary)
	trimErrorLog(&m.Errors)
	return nil
}

// CancelStage cancels the stage's current attempt.
//
// Valid only while the stage is running. It covers two cases: the run was
// cancelled on request, and a resume recovering from a crash — a stage whose
// process died mid-attempt is interrupted (its dangling running attempt is
// ended as cancelled) before the resume retries it via StartStage.
func (m *Manifest) CancelStage(name StageName, at time.Time) error {
	return m.finishStageAttempt(name, StageStatusCancelled, at, nil)
}

// finishStageAttempt moves the stage's current running attempt to a terminal
// status and syncs the stage status. Shared by SucceedStage/FailStage/CancelStage.
func (m *Manifest) finishStageAttempt(name StageName, to StageStatus, at time.Time, summary *ErrorSummary) error {
	if err := m.assertActive(); err != nil {
		return err
	}
	idx := m.stageIndex(name)
	if idx < 0 {
		return fmt.Errorf("stage %q is not part of this run", name)
	}
	rec := &m.Stages[idx]
	if !ValidStageTransition(rec.Status, to) {
		return fmt.Errorf("invalid stage transition for %q: %q -> %q", name, rec.Status, to)
	}
	if len(rec.Attempts) == 0 {
		return fmt.Errorf("stage %q has no running attempt", name)
	}
	if err := m.touch(at); err != nil {
		return err
	}
	last := &rec.Attempts[len(rec.Attempts)-1]
	if last.Status != StageStatusRunning {
		return fmt.Errorf("stage %q: current attempt is %q, not running", name, last.Status)
	}
	ts := NewTimestamp(at)
	last.Status = to
	last.FinishedAt = &ts
	if summary != nil {
		last.Error = summary
	}
	rec.Status = to
	return nil
}

// InvalidateStage resets a stage and every planned stage that depends on it
// (transitively, per the explicit stage dependency graph) to pending, in
// preparation for a re-run.
//
// This is the manifest-level rule behind "an upstream stage that re-runs must
// not leave stale downstream output behind": after invalidation, no stage
// that consumed the target's outputs — directly or through intermediate
// stages — still presents its previous output as current, and the artifact
// references of every reset stage are removed from the run.
//
// Behavior for each affected stage (the target and each transitive
// downstream stage that is part of the plan):
//
//   - succeeded or skipped: status is reset to pending and the skip reason
//     cleared; the attempt history is PRESERVED (a pending stage may carry
//     terminal attempts) so previous attempts remain inspectable;
//   - running: the dangling attempt is interrupted (ended as cancelled) and
//     the stage is then reset as above — an invalidation never strands an
//     open attempt;
//   - failed or pending: left as-is (they already re-run; they hold no
//     artifact references to drop).
//
// InvalidateStage is an out-of-band reset, not a lifecycle transition:
// succeeded and skipped stages are terminal in ValidStageTransition, and only
// this mutator pulls them back to pending. It requires an active run (a
// terminal run must be Reopened first), and it may be called from any stage
// status.
func (m *Manifest) InvalidateStage(name StageName, at time.Time) error {
	if err := m.assertActive(); err != nil {
		return err
	}
	if m.stageIndex(name) < 0 {
		return fmt.Errorf("stage %q is not part of this run", name)
	}
	closure := map[StageName]bool{}
	for _, s := range DownstreamClosure(name) {
		closure[s] = true
	}
	kept := m.Artifacts[:0]
	for i, a := range m.Artifacts {
		if a.Stage != "" && closure[a.Stage] {
			continue
		}
		kept = append(kept, m.Artifacts[i])
	}
	m.Artifacts = kept
	for i := range m.Stages {
		rec := &m.Stages[i]
		if !closure[rec.Name] {
			continue
		}
		switch rec.Status {
		case StageStatusPending, StageStatusFailed:
			continue
		case StageStatusRunning:
			if err := m.CancelStage(rec.Name, at); err != nil {
				return fmt.Errorf("interrupting stage %q during invalidation: %w", rec.Name, err)
			}
		}
		rec.Status = StageStatusPending
		rec.SkipReason = ""
	}
	if err := m.touch(at); err != nil {
		return err
	}
	return nil
}

// AddArtifact references an artifact produced by the run.
//
// The artifact ID must be unique within the run; its stage (when set) must
// be a planned stage that is not pending or skipped; and the reference must
// be internally valid.
func (m *Manifest) AddArtifact(ref ArtifactRef) error {
	if err := m.assertActive(); err != nil {
		return err
	}
	if err := ref.Validate(); err != nil {
		return fmt.Errorf("invalid artifact: %w", err)
	}
	for _, a := range m.Artifacts {
		if a.ID == ref.ID {
			return fmt.Errorf("duplicate artifact id %q", ref.ID)
		}
	}
	if ref.Stage != "" {
		idx := m.stageIndex(ref.Stage)
		if idx < 0 {
			return fmt.Errorf("artifact %q references stage %q which is not part of this run", ref.ID, ref.Stage)
		}
		status := m.Stages[idx].Status
		if status == StageStatusPending || status == StageStatusSkipped {
			return fmt.Errorf("artifact %q references stage %q which is %q; stages that did not run produce no artifacts", ref.ID, ref.Stage, status)
		}
	}
	if err := m.touch(ref.ProducedAt.Time()); err != nil {
		return err
	}
	m.Artifacts = append(m.Artifacts, ref)
	return nil
}

// AddWarning records a run-level warning (redacted, log bounded).
func (m *Manifest) AddWarning(code, message string, at time.Time) error {
	if err := m.assertActive(); err != nil {
		return err
	}
	w := NewWarning(code, message, at)
	if err := w.Validate(); err != nil {
		return fmt.Errorf("invalid warning: %w", err)
	}
	if err := m.touch(at); err != nil {
		return err
	}
	m.Warnings = append(m.Warnings, w)
	trimWarningLog(&m.Warnings)
	return nil
}

// AddError records a run-level error summary (redacted, log bounded).
func (m *Manifest) AddError(code, message string, at time.Time) error {
	if err := m.assertActive(); err != nil {
		return err
	}
	e := NewErrorSummary(code, message, at)
	if err := e.Validate(); err != nil {
		return fmt.Errorf("invalid error summary: %w", err)
	}
	if err := m.touch(at); err != nil {
		return err
	}
	m.Errors = append(m.Errors, e)
	trimErrorLog(&m.Errors)
	return nil
}

// StageStatusOf returns the current status of a planned stage, or an error if
// the stage is not part of the run.
func (m *Manifest) StageStatusOf(name StageName) (StageStatus, error) {
	idx := m.stageIndex(name)
	if idx < 0 {
		return "", fmt.Errorf("stage %q is not part of this run", name)
	}
	return m.Stages[idx].Status, nil
}

// ---------------------------------------------------------------------------
// Schema version helpers and JSON I/O
// ---------------------------------------------------------------------------

// SchemaMajor extracts the major version from a semantic version string.
//
// A valid version has exactly three non-negative integer components,
// e.g. "0.5.0".
func SchemaMajor(version string) (int, error) {
	parts := strings.Split(strings.TrimSpace(version), ".")
	if len(parts) != 3 {
		return 0, fmt.Errorf("%q must have MAJOR.MINOR.PATCH form", version)
	}
	major := 0
	for i, part := range parts {
		if part == "" {
			return 0, fmt.Errorf("version %q has an empty component", version)
		}
		var n int
		for _, c := range part {
			if c < '0' || c > '9' {
				return 0, fmt.Errorf("version %q has a non-numeric component", version)
			}
			n = n*10 + int(c-'0')
		}
		if i == 0 {
			major = n
		}
	}
	return major, nil
}

// MarshalManifest serializes a manifest to indented JSON.
func MarshalManifest(m *Manifest) ([]byte, error) {
	if m == nil {
		return nil, errors.New("manifest is nil")
	}
	return json.MarshalIndent(m, "", "  ")
}

// UnmarshalManifest parses a manifest from JSON and validates it.
//
// It rejects documents whose schema major version is not understood
// (ErrUnsupportedSchemaVersion) and any document that fails structural
// validation, including unknown enum values. Fields this version does not
// know about are ignored (forward compatibility with future 0.x schemas);
// all fields it does know must be present and valid.
func UnmarshalManifest(data []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("invalid manifest JSON: %w", err)
	}
	if m.SchemaVersion == "" {
		return nil, fmt.Errorf("%w: schema_version is required", ErrUnsupportedSchemaVersion)
	}
	major, err := SchemaMajor(m.SchemaVersion)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupportedSchemaVersion, err)
	}
	if major != SchemaMajorCurrent {
		return nil, fmt.Errorf("%w: manifest is %s, this version understands major %d", ErrUnsupportedSchemaVersion, m.SchemaVersion, SchemaMajorCurrent)
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("invalid manifest: %w", err)
	}
	return &m, nil
}
