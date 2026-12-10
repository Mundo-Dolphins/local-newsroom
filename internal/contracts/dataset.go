package contracts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

// This file defines the v0.8 structured research dataset contracts: a
// generic, versioned, provenance-aware representation for collections that
// research produces before writing (rosters, schedules, transaction lists,
// precedent collections, ...).
//
// The contracts are deliberately domain-agnostic: fields are named keys with
// typed values, entities are kind/name pairs, references point at run
// sources and claims. Nothing here knows about any particular newsroom
// domain, and nothing here performs extraction or validation — the
// DatasetValidationResult is the SHAPE of a future validation report, not
// the validation itself.
//
// Two invariants run through every structure:
//
//   - Traceability: every row keeps its source/claim references, and every
//     field value may carry its own source/claim references, so a dataset
//     is as auditable as the dossier it grew from.
//   - Explicitness: a value's state is unknown, empty or present — the
//     contract never conflates "we do not know", "the value is empty" and
//     "the value is false/zero".

// ---------------------------------------------------------------------------
// Field types
// ---------------------------------------------------------------------------

// FieldType is the typed-value domain of a dataset field.
type FieldType string

const (
	// FieldTypeString is a text value.
	FieldTypeString FieldType = "string"

	// FieldTypeNumber is a numeric value (integers and floats alike).
	FieldTypeNumber FieldType = "number"

	// FieldTypeBool is a boolean value. A present false is distinct from
	// empty and unknown.
	FieldTypeBool FieldType = "bool"

	// FieldTypeDate is a calendar date/timestamp value.
	FieldTypeDate FieldType = "date"

	// FieldTypeList is an ordered list of scalar or reference values.
	// The item type is declared on the field definition (ItemType); lists
	// of lists are not part of the contract.
	FieldTypeList FieldType = "list"

	// FieldTypeEntity is a domain-agnostic entity reference (a kind/name
	// pair — a person, team, club, organization or anything else).
	FieldTypeEntity FieldType = "entity"

	// FieldTypeRef is a reference into the run's evidence graph: a source
	// or a verified claim.
	FieldTypeRef FieldType = "ref"
)

// AllFieldTypes lists every recognized FieldType.
var AllFieldTypes = []FieldType{
	FieldTypeString, FieldTypeNumber, FieldTypeBool, FieldTypeDate,
	FieldTypeList, FieldTypeEntity, FieldTypeRef,
}

// IsValid reports whether the field type is recognized.
func (t FieldType) IsValid() bool {
	for _, known := range AllFieldTypes {
		if t == known {
			return true
		}
	}
	return false
}

// IsScalar reports whether the type holds a single value (as opposed to
// list, which holds items).
func (t FieldType) IsScalar() bool {
	return t != FieldTypeList
}

// ---------------------------------------------------------------------------
// Field values
// ---------------------------------------------------------------------------

// FieldValueState is the explicit state of a field value.
type FieldValueState string

const (
	// FieldValueStateUnknown means the research could not determine the
	// value. It is NOT the same as empty: unknown is a gap in knowledge.
	FieldValueStateUnknown FieldValueState = "unknown"

	// FieldValueStateEmpty means the value is deliberately empty (the
	// research established that there is none).
	FieldValueStateEmpty FieldValueState = "empty"

	// FieldValueStatePresent means a value was established. A present
	// false, 0 or "" is a present value, never an unknown one.
	FieldValueStatePresent FieldValueState = "present"
)

// IsValid reports whether the value state is recognized.
func (s FieldValueState) IsValid() bool {
	switch s {
	case FieldValueStateUnknown, FieldValueStateEmpty, FieldValueStatePresent:
		return true
	}
	return false
}

// EntityValue is a domain-agnostic entity carried by an entity field: a
// kind label ("player", "team", "club", ...) plus a display name, and an
// optional stable identifier when the newsroom memory resolved one.
type EntityValue struct {
	// Kind is the entity kind label.
	Kind string `json:"kind"`

	// Name is the entity's display name.
	Name string `json:"name"`

	// StableID is an optional resolved identifier (e.g. a memory entity).
	StableID string `json:"stable_id,omitempty"`
}

// RefKind discriminates the evidence graph a RefValue points into.
type RefKind string

const (
	// RefKindSource points at a research source.
	RefKindSource RefKind = "source"

	// RefKindClaim points at a verified claim.
	RefKindClaim RefKind = "claim"

	// RefKindDocument points at an extracted document.
	RefKindDocument RefKind = "document"
)

// RefValue is a reference into the run's evidence graph.
type RefValue struct {
	// Kind discriminates the target (source, claim, document).
	Kind RefKind `json:"kind"`

	// ID is the referenced object's identifier within the run.
	ID string `json:"id"`

	// Note is optional free text explaining the reference.
	Note string `json:"note,omitempty"`
}

// FieldValue is one typed value in a dataset row.
//
// Exactly one payload member is set for the field's type: Text for string,
// Number for number, Boolean for bool, Date for date, Items for list,
// Entity for entity and Ref for ref. The State member is always set and is
// the only authority on whether the value is unknown, empty or present:
// callers must not infer state from nil payloads (a present false and an
// unknown both leave Boolean nil-free distinctions to State alone).
type FieldValue struct {
	// State is the explicit unknown/empty/present state of the value.
	State FieldValueState `json:"state"`

	// Text carries a string-typed value (State must be present).
	Text *string `json:"text,omitempty"`

	// Number carries a number-typed value (State must be present).
	Number *float64 `json:"number,omitempty"`

	// Boolean carries a bool-typed value (State must be present).
	Boolean *bool `json:"boolean,omitempty"`

	// Date carries a date-typed value (State must be present).
	Date *time.Time `json:"date,omitempty"`

	// Items carries a list-typed value's items (State present or empty).
	Items []FieldValue `json:"items,omitempty"`

	// Entity carries an entity-typed value (State must be present).
	Entity *EntityValue `json:"entity,omitempty"`

	// Ref carries a ref-typed value (State must be present).
	Ref *RefValue `json:"ref,omitempty"`

	// SourceIDs are the run sources this specific value was drawn from
	// (field-level provenance; the row may aggregate more).
	SourceIDs []string `json:"source_ids,omitempty"`

	// ClaimIDs are the verified claims this specific value was drawn from.
	ClaimIDs []string `json:"claim_ids,omitempty"`

	// Note is optional free text about the value (e.g. why it is unknown).
	Note string `json:"note,omitempty"`
}

// ---------------------------------------------------------------------------
// Field definitions and schema
// ---------------------------------------------------------------------------

// FieldDefinition declares one field of a dataset schema.
type FieldDefinition struct {
	// Key is the field's machine name, unique within the schema.
	Key string `json:"key"`

	// Label is the human-readable display name.
	Label string `json:"label,omitempty"`

	// Description explains the field's meaning.
	Description string `json:"description,omitempty"`

	// Type is the field's value type.
	Type FieldType `json:"type"`

	// ItemType declares the element type for list fields; it must be
	// absent for every other type.
	ItemType FieldType `json:"item_type,omitempty"`

	// Required marks fields that must be present (established) in every
	// row; the completeness check is future engine work — this is the
	// declaration only.
	Required bool `json:"required,omitempty"`

	// Unique marks fields that must hold a distinct value across rows
	// (shorthand for a single-field uniqueness key).
	Unique bool `json:"unique,omitempty"`
}

// UniquenessKey declares that no two rows may share the same combination
// of field values across the listed keys.
type UniquenessKey struct {
	// Name optionally labels the constraint (for readable findings).
	Name string `json:"name,omitempty"`

	// FieldKeys are the field keys forming the constraint (1..n).
	FieldKeys []string `json:"field_keys"`
}

// CardinalityMode discriminates minimum from exact row-count expectations.
type CardinalityMode string

const (
	// CardinalityMinimum expects at least Count rows.
	CardinalityMinimum CardinalityMode = "minimum"

	// CardinalityExact expects exactly Count rows.
	CardinalityExact CardinalityMode = "exact"
)

// IsValid reports whether the cardinality mode is recognized.
func (m CardinalityMode) IsValid() bool {
	return m == CardinalityMinimum || m == CardinalityExact
}

// Cardinality is a row-count expectation.
type Cardinality struct {
	// Mode discriminates minimum from exact.
	Mode CardinalityMode `json:"mode"`

	// Count is the expected number of rows (>= 0).
	Count int `json:"count"`

	// Rationale explains the expectation (e.g. "one row per known group
	// member"). It is documentation for humans and future checks.
	Rationale string `json:"rationale,omitempty"`
}

// SchemaOwner optionally attributes a schema to the recipe that declared
// it. It is metadata only: the contract never executes or loads recipes.
type SchemaOwner struct {
	// RecipeID is the owning recipe's identifier.
	RecipeID string `json:"recipe_id"`

	// RecipeAuthor is the owning recipe's author layer, when resolved.
	RecipeAuthor string `json:"recipe_author,omitempty"`

	// RecipeVersion is the owning recipe's version, when resolved.
	RecipeVersion string `json:"recipe_version,omitempty"`
}

// SchemaVersion is the current dataset schema contract version.
const SchemaVersion = "1"

// DatasetSchema is the versioned declaration of a dataset's shape.
type DatasetSchema struct {
	// StableID uniquely identifies this schema.
	StableID string `json:"stable_id"`

	// SchemaVersion is the contract version this schema was written for.
	SchemaVersion string `json:"schema_version"`

	// ID is the schema's newsroom-facing identifier.
	ID string `json:"id"`

	// Title is the human-readable schema name.
	Title string `json:"title,omitempty"`

	// Description explains what the dataset collects.
	Description string `json:"description,omitempty"`

	// Owner optionally attributes the schema to its declaring recipe.
	Owner *SchemaOwner `json:"owner,omitempty"`

	// Fields are the declared fields (1..n, unique keys).
	Fields []FieldDefinition `json:"fields"`

	// UniqueKeys are the multi-field uniqueness constraints.
	UniqueKeys []UniquenessKey `json:"unique_keys,omitempty"`

	// RowCardinality optionally declares the expected row count.
	RowCardinality *Cardinality `json:"row_cardinality,omitempty"`

	// CreatedAt is the UTC creation timestamp.
	CreatedAt time.Time `json:"created_at"`

	// UpdatedAt is the UTC last-modification timestamp.
	UpdatedAt time.Time `json:"updated_at"`
}

// ---------------------------------------------------------------------------
// Dataset rows and datasets
// ---------------------------------------------------------------------------

// DatasetRow is one record in a dataset: typed field values plus the
// provenance that keeps the row traceable to the run's evidence.
type DatasetRow struct {
	// RowID uniquely identifies the row within its dataset.
	RowID string `json:"row_id"`

	// Values maps field keys (declared by the schema) to typed values.
	Values map[string]FieldValue `json:"values"`

	// SourceIDs are the run sources this row was drawn from (row-level
	// provenance; individual values may narrow it further).
	SourceIDs []string `json:"source_ids,omitempty"`

	// ClaimIDs are the verified claims backing this row.
	ClaimIDs []string `json:"claim_ids,omitempty"`

	// Note is optional free text about the row.
	Note string `json:"note,omitempty"`
}

// Dataset is a structured collection of rows conforming to a schema — the
// artifact that sits between research and writing for completeness-sensitive
// workflows.
type Dataset struct {
	// StableID uniquely identifies this dataset.
	StableID string `json:"stable_id"`

	// SchemaID is the schema this dataset conforms to.
	SchemaID string `json:"schema_id"`

	// SchemaVersion is the contract version of the schema in effect.
	SchemaVersion string `json:"schema_version"`

	// Title is the human-readable dataset name.
	Title string `json:"title,omitempty"`

	// Topic is the editorial topic the dataset was collected for.
	Topic string `json:"topic,omitempty"`

	// InputResearchID references the research dossier this dataset grew
	// from (provenance back into the run's evidence chain).
	InputResearchID string `json:"input_research_id,omitempty"`

	// Rows are the collected records (may be empty; the row-count
	// expectation lives in the schema's cardinality and is future
	// engine work to check).
	Rows []DatasetRow `json:"rows"`

	// GeneratedAt is the UTC collection timestamp.
	GeneratedAt time.Time `json:"generated_at"`
}

// ---------------------------------------------------------------------------
// Validation result
// ---------------------------------------------------------------------------

// ValidationSeverity grades a dataset validation finding.
type ValidationSeverity string

const (
	// ValidationSeverityError marks a finding that fails validation.
	ValidationSeverityError ValidationSeverity = "error"

	// ValidationSeverityWarning marks a finding that does not fail
	// validation but demands attention.
	ValidationSeverityWarning ValidationSeverity = "warning"

	// ValidationSeverityInfo marks an informational finding.
	ValidationSeverityInfo ValidationSeverity = "info"
)

// DatasetValidationStatus is the overall status of a validation.
type DatasetValidationStatus string

const (
	// DatasetValidationPass means no error-severity findings.
	DatasetValidationPass DatasetValidationStatus = "pass"

	// DatasetValidationFail means at least one error-severity finding.
	DatasetValidationFail DatasetValidationStatus = "fail"
)

// DatasetValidationFinding is one problem (or observation) found when
// checking a dataset against its schema.
type DatasetValidationFinding struct {
	// FindingID uniquely identifies the finding within its result.
	FindingID string `json:"finding_id"`

	// Code is the machine-readable finding code (e.g. "missing_required",
	// "duplicate_key", "unknown_field", "cardinality_mismatch").
	Code string `json:"code"`

	// Severity grades the finding.
	Severity ValidationSeverity `json:"severity"`

	// RowID narrows the finding to one row, when applicable.
	RowID string `json:"row_id,omitempty"`

	// FieldKey narrows the finding to one field, when applicable.
	FieldKey string `json:"field_key,omitempty"`

	// Message is the human-readable explanation.
	Message string `json:"message"`
}

// DatasetValidationResult is the SHAPE of a dataset completeness check's
// report. Computing the report is future engine work; this contract fixes
// its structure so recipes, artifacts and audits can all read it.
type DatasetValidationResult struct {
	// StableID uniquely identifies this validation result.
	StableID string `json:"stable_id"`

	// DatasetID is the validated dataset's identifier.
	DatasetID string `json:"dataset_id"`

	// SchemaID is the schema the dataset was validated against.
	SchemaID string `json:"schema_id"`

	// ValidatedAt is the UTC validation timestamp.
	ValidatedAt time.Time `json:"validated_at"`

	// OverallStatus is pass (no error findings) or fail.
	OverallStatus DatasetValidationStatus `json:"overall_status"`

	// ExpectedRows echoes the schema's row-count expectation, when it had
	// one.
	ExpectedRows *Cardinality `json:"expected_rows,omitempty"`

	// ActualCount is the number of rows examined.
	ActualCount int `json:"actual_count"`

	// Findings are the individual problems/observations.
	Findings []DatasetValidationFinding `json:"findings"`

	// Summary is the human-readable validation summary.
	Summary string `json:"summary,omitempty"`
}

// ---------------------------------------------------------------------------
// Stable IDs
// ---------------------------------------------------------------------------

// DeriveDatasetID derives a deterministic, content-addressed identifier for
// a dataset (the same content always yields the same ID). The derivation
// hashes the canonical JSON form, so map ordering cannot perturb it.
func DeriveDatasetID(d *Dataset) string {
	if d == nil {
		return ""
	}
	// The derived ID must not depend on itself: hash a copy with the ID
	// field cleared, so re-deriving is stable and identical content always
	// yields the same ID.
	copy := *d
	copy.StableID = ""
	return "dataset-" + contentHashString(&copy)
}

// DeriveSchemaID derives a deterministic, content-addressed identifier for
// a dataset schema.
func DeriveSchemaID(s *DatasetSchema) string {
	if s == nil {
		return ""
	}
	// See DeriveDatasetID: the hash excludes the derived ID field itself.
	copy := *s
	copy.StableID = ""
	return "schema-" + contentHashString(&copy)
}

// contentHashString hashes the canonical JSON encoding of v.
func contentHashString(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		// Every contract type here is plain JSON-serializable data; a
		// marshal failure means a programming error, and the caller gets
		// an empty ID rather than a panic.
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:16]
}

// ---------------------------------------------------------------------------
// Structural validation
// ---------------------------------------------------------------------------

// Validate checks the structural contract of a dataset schema:
//   - non-empty stable ID, contract version and identifier;
//   - at least one field, with unique, non-empty keys;
//   - every field type valid; list fields declare a non-list item type;
//   - uniqueness keys reference declared fields;
//   - cardinality mode valid with a non-negative count;
//   - a declared owner must name its recipe;
//   - non-zero created/updated timestamps.
func (s *DatasetSchema) Validate() error {
	if s == nil {
		return fmt.Errorf("dataset schema is nil")
	}
	if s.StableID == "" {
		return fmt.Errorf("dataset schema: stable_id is required")
	}
	if s.SchemaVersion == "" {
		return fmt.Errorf("dataset schema %s: schema_version is required", s.StableID)
	}
	if s.ID == "" {
		return fmt.Errorf("dataset schema %s: id is required", s.StableID)
	}
	if len(s.Fields) == 0 {
		return fmt.Errorf("dataset schema %s: at least one field is required", s.StableID)
	}
	seen := make(map[string]bool, len(s.Fields))
	for i, f := range s.Fields {
		if f.Key == "" {
			return fmt.Errorf("dataset schema %s: field %d has an empty key", s.StableID, i)
		}
		if seen[f.Key] {
			return fmt.Errorf("dataset schema %s: duplicate field key %q", s.StableID, f.Key)
		}
		seen[f.Key] = true
		if !f.Type.IsValid() {
			return fmt.Errorf("dataset schema %s: field %q has unknown type %q", s.StableID, f.Key, f.Type)
		}
		if f.Type == FieldTypeList {
			if !f.ItemType.IsValid() {
				return fmt.Errorf("dataset schema %s: list field %q must declare a valid item_type", s.StableID, f.Key)
			}
			if f.ItemType == FieldTypeList {
				return fmt.Errorf("dataset schema %s: list field %q cannot nest lists", s.StableID, f.Key)
			}
		} else if f.ItemType != "" {
			return fmt.Errorf("dataset schema %s: non-list field %q must not declare item_type", s.StableID, f.Key)
		}
	}
	for i, key := range s.UniqueKeys {
		if len(key.FieldKeys) == 0 {
			return fmt.Errorf("dataset schema %s: unique key %d lists no fields", s.StableID, i)
		}
		for _, fk := range key.FieldKeys {
			if !seen[fk] {
				return fmt.Errorf("dataset schema %s: unique key %d references undeclared field %q", s.StableID, i, fk)
			}
		}
	}
	if s.RowCardinality != nil {
		if !s.RowCardinality.Mode.IsValid() {
			return fmt.Errorf("dataset schema %s: row_cardinality has unknown mode %q", s.StableID, s.RowCardinality.Mode)
		}
		if s.RowCardinality.Count < 0 {
			return fmt.Errorf("dataset schema %s: row_cardinality count must be >= 0", s.StableID)
		}
	}
	if s.Owner != nil && s.Owner.RecipeID == "" {
		return fmt.Errorf("dataset schema %s: owner must name its recipe", s.StableID)
	}
	if s.CreatedAt.IsZero() || s.UpdatedAt.IsZero() {
		return fmt.Errorf("dataset schema %s: created_at and updated_at are required", s.StableID)
	}
	return nil
}

// Validate checks the structural contract of a dataset:
//   - non-empty stable ID, schema reference and contract version;
//   - non-nil rows with unique, non-empty row IDs;
//   - every value's state valid, and every present value carries the
//     payload matching its declared state (no value without a payload,
//     no payload on unknown/empty);
//   - field-level provenance references use the canonical claim shape.
func (d *Dataset) Validate() error {
	if d == nil {
		return fmt.Errorf("dataset is nil")
	}
	if d.StableID == "" {
		return fmt.Errorf("dataset: stable_id is required")
	}
	if d.SchemaID == "" {
		return fmt.Errorf("dataset %s: schema_id is required", d.StableID)
	}
	if d.SchemaVersion == "" {
		return fmt.Errorf("dataset %s: schema_version is required", d.StableID)
	}
	if d.Rows == nil {
		return fmt.Errorf("dataset %s: rows must be a list (possibly empty)", d.StableID)
	}
	seen := make(map[string]bool, len(d.Rows))
	for i, row := range d.Rows {
		if row.RowID == "" {
			return fmt.Errorf("dataset %s: row %d has an empty row_id", d.StableID, i)
		}
		if seen[row.RowID] {
			return fmt.Errorf("dataset %s: duplicate row_id %q", d.StableID, row.RowID)
		}
		seen[row.RowID] = true
		for key, val := range row.Values {
			if err := validateFieldValue(d.StableID, row.RowID, key, val); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateFieldValue checks one value's state/payload consistency.
func validateFieldValue(datasetID, rowID, key string, val FieldValue) error {
	at := fmt.Sprintf("dataset %s row %s field %q", datasetID, rowID, key)
	if !val.State.IsValid() {
		return fmt.Errorf("%s: unknown state %q", at, val.State)
	}
	switch val.State {
	case FieldValueStateUnknown, FieldValueStateEmpty:
		if val.Text != nil || val.Number != nil || val.Boolean != nil || val.Date != nil ||
			val.Items != nil || val.Entity != nil || val.Ref != nil {
			return fmt.Errorf("%s: state %q must not carry a value payload", at, val.State)
		}
	case FieldValueStatePresent:
		hasPayload := val.Text != nil || val.Number != nil || val.Boolean != nil ||
			val.Date != nil || val.Items != nil || val.Entity != nil || val.Ref != nil
		if !hasPayload {
			return fmt.Errorf("%s: state %q requires a value payload", at, val.State)
		}
	}
	for _, claimID := range val.ClaimIDs {
		if !claimIDRe.MatchString(claimID) {
			return fmt.Errorf("%s: claim id %q does not match the canonical claim shape", at, claimID)
		}
	}
	return nil
}

// Validate checks the structural contract of a dataset validation result:
//   - non-empty stable ID, dataset and schema references;
//   - a recognized overall status consistent with the findings' severities
//     (fail iff an error-severity finding exists);
//   - non-negative actual count;
//   - every finding has an ID, code, severity and message.
func (r *DatasetValidationResult) Validate() error {
	if r == nil {
		return fmt.Errorf("dataset validation result is nil")
	}
	if r.StableID == "" {
		return fmt.Errorf("dataset validation result: stable_id is required")
	}
	if r.DatasetID == "" {
		return fmt.Errorf("dataset validation result %s: dataset_id is required", r.StableID)
	}
	if r.SchemaID == "" {
		return fmt.Errorf("dataset validation result %s: schema_id is required", r.StableID)
	}
	switch r.OverallStatus {
	case DatasetValidationPass, DatasetValidationFail:
	default:
		return fmt.Errorf("dataset validation result %s: unknown overall_status %q", r.StableID, r.OverallStatus)
	}
	if r.ActualCount < 0 {
		return fmt.Errorf("dataset validation result %s: actual_count must be >= 0", r.StableID)
	}
	hasError := false
	for i, f := range r.Findings {
		if f.FindingID == "" {
			return fmt.Errorf("dataset validation result %s: finding %d has an empty finding_id", r.StableID, i)
		}
		if f.Code == "" {
			return fmt.Errorf("dataset validation result %s: finding %s has an empty code", r.StableID, f.FindingID)
		}
		if f.Message == "" {
			return fmt.Errorf("dataset validation result %s: finding %s has an empty message", r.StableID, f.FindingID)
		}
		switch f.Severity {
		case ValidationSeverityError, ValidationSeverityWarning, ValidationSeverityInfo:
		default:
			return fmt.Errorf("dataset validation result %s: finding %s has unknown severity %q", r.StableID, f.FindingID, f.Severity)
		}
		if f.Severity == ValidationSeverityError {
			hasError = true
		}
	}
	if hasError && r.OverallStatus != DatasetValidationFail {
		return fmt.Errorf("dataset validation result %s: an error finding requires overall_status fail", r.StableID)
	}
	if !hasError && r.OverallStatus != DatasetValidationPass {
		return fmt.Errorf("dataset validation result %s: without error findings overall_status must be pass", r.StableID)
	}
	return nil
}
