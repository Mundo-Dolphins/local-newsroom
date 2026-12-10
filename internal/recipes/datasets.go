package recipes

import (
	"fmt"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
)

// Structured research dataset declarations (v0.8, issue #156).
//
// A recipe can declare the structured datasets its research must produce —
// rosters, schedules, transaction lists, precedent collections. The
// declarations reuse the v0.8 dataset contracts ([contracts.DatasetSchema]
// and friends) so the recipe layer stays a THIN declarative surface over a
// domain-agnostic contract.
//
// Everything here is configuration: identifiers, field lists, counts and
// metadata. There are no expressions, templates with logic, or executable
// code — the engine (future extraction/validation work) interprets the
// declarations; the recipe only states them.

// DatasetSpec declares one structured dataset the recipe's research must
// produce. It is translated into a [contracts.DatasetSchema] by
// [DatasetSpec.ToContractSchema] and validated at load time.
type DatasetSpec struct {
	// ID is the dataset identifier (kebab-case, unique within the recipe).
	ID string `yaml:"id" json:"id"`

	// Title is the human name of the dataset.
	Title string `yaml:"title,omitempty" json:"title,omitempty"`

	// Description is a short human summary of what the dataset carries.
	Description string `yaml:"description,omitempty" json:"description,omitempty"`

	// Fields are the declared dataset fields (1..[MaxEntityField]); each
	// one's Type is a v0.8 [contracts.FieldType].
	Fields []DatasetField `yaml:"fields" json:"fields"`

	// UniqueKeys declares composite uniqueness keys over field keys; each
	// entry is one key (a single-element entry mirrors the per-field
	// unique shorthand).
	UniqueKeys [][]string `yaml:"unique_keys,omitempty" json:"unique_keys,omitempty"`

	// Cardinality is the row-count expectation (minimum/exact/derived).
	Cardinality DatasetCardinality `yaml:"cardinality,omitempty" json:"cardinality,omitempty"`

	// Completeness carries per-row completeness expectations (e.g. every
	// row must cite at least N sources).
	Completeness *DatasetCompleteness `yaml:"completeness,omitempty" json:"completeness,omitempty"`

	// OrderBy is a declarative ordering expectation over a declared field.
	OrderBy *DatasetOrder `yaml:"order_by,omitempty" json:"order_by,omitempty"`

	// GroupBy names a declared field the rows are grouped by.
	GroupBy string `yaml:"group_by,omitempty" json:"group_by,omitempty"`

	// Validation sets the severity completeness findings carry: "error"
	// (default; a finding fails the run's dataset validation) or "warning"
	// (a finding is reported but never fails).
	Validation DatasetValidationSpec `yaml:"validation,omitempty" json:"validation,omitempty"`

	// OutputUnit maps the dataset to a blueprint unit role: the writer
	// realizes one unit per row through the named role.
	OutputUnit *DatasetOutputUnit `yaml:"output_unit,omitempty" json:"output_unit,omitempty"`
}

// DatasetField declares one dataset field (type from the v0.8 contracts).
type DatasetField struct {
	// Key is the machine field name (fieldNameRe).
	Key string `yaml:"key" json:"key"`

	// Type is a v0.8 [contracts.FieldType].
	Type contracts.FieldType `yaml:"type" json:"type"`

	// ItemType is the element type of a list field (required for lists;
	// forbidden elsewhere; lists of lists are not allowed).
	ItemType contracts.FieldType `yaml:"item_type,omitempty" json:"item_type,omitempty"`

	// Label is the display name.
	Label string `yaml:"label,omitempty" json:"label,omitempty"`

	// Description is the human summary.
	Description string `yaml:"description,omitempty" json:"description,omitempty"`

	// Required marks the field mandatory in every row (a declaration the
	// completeness engine checks; it is not enforced here).
	Required bool `yaml:"required" json:"required"`

	// Unique is the single-field uniqueness shorthand.
	Unique bool `yaml:"unique" json:"unique"`
}

// DatasetCardinality is the row-count expectation of a dataset.
type DatasetCardinality struct {
	// Mode is "minimum", "exact" or "derived" ("" = no expectation).
	// "derived" means the row count is derived at run time from the
	// GroupBy membership, so it requires a group_by field.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`

	// Count is the count for minimum/exact modes (ignored for derived).
	Count int `yaml:"count,omitempty" json:"count,omitempty"`
}

// DatasetCardinality modes.
const (
	// CardinalityDerived is the run-time-derived row count.
	CardinalityDerived = "derived"
)

// DatasetCompleteness carries per-row completeness expectations.
type DatasetCompleteness struct {
	// MinSourcesPerRow is the minimum number of source references each
	// row must carry (0 = no minimum).
	MinSourcesPerRow int `yaml:"min_sources_per_row,omitempty" json:"min_sources_per_row,omitempty"`
}

// DatasetOrder is a declarative ordering expectation.
type DatasetOrder struct {
	// Field names a declared dataset field.
	Field string `yaml:"field" json:"field"`

	// Direction is "asc" (default) or "desc".
	Direction string `yaml:"direction,omitempty" json:"direction,omitempty"`
}

// DatasetValidationSpec sets the severity of completeness findings.
type DatasetValidationSpec struct {
	// Severity is "error" (default) or "warning".
	Severity string `yaml:"severity,omitempty" json:"severity,omitempty"`
}

// DatasetValidation severities.
const (
	// DatasetSeverityError fails the run's dataset validation.
	DatasetSeverityError = "error"
	// DatasetSeverityWarning reports without failing.
	DatasetSeverityWarning = "warning"
)

// DatasetOutputUnit maps a dataset to a blueprint unit role.
type DatasetOutputUnit struct {
	// Role names a blueprint unit role (or a future one when the recipe
	// has no blueprint yet).
	Role string `yaml:"role" json:"role"`

	// Required marks the mapping mandatory.
	Required bool `yaml:"required" json:"required"`
}

// ToContractSchema translates the declarative spec into a v0.8
// [contracts.DatasetSchema] owned by recipeID. The derived schema is the
// single structural source of truth: validation runs the contract's own
// Validate, so recipe declarations and future dataset engines can never
// disagree about what a well-formed schema looks like.
//
// A "derived" cardinality has no fixed count, so it maps to no contract
// cardinality (the derived row count is engine work, not a declaration).
// now stamps the translated schema's created_at/updated_at (the contract
// requires real timestamps).
func (d *DatasetSpec) ToContractSchema(recipeID string, now time.Time) (*contracts.DatasetSchema, error) {
	if d == nil {
		return nil, invalid("datasets", "dataset spec is nil")
	}
	schema := &contracts.DatasetSchema{
		SchemaVersion: contracts.SchemaVersion,
		ID:            d.ID,
		Title:         d.Title,
		Description:   d.Description,
		Owner: &contracts.SchemaOwner{
			RecipeID: recipeID,
		},
	}
	if len(d.Fields) > 0 {
		schema.Fields = make([]contracts.FieldDefinition, 0, len(d.Fields))
		for _, f := range d.Fields {
			schema.Fields = append(schema.Fields, contracts.FieldDefinition{
				Key:         f.Key,
				Label:       f.Label,
				Description: f.Description,
				Type:        f.Type,
				ItemType:    f.ItemType,
				Required:    f.Required,
				Unique:      f.Unique,
			})
		}
	}
	for i, key := range d.UniqueKeys {
		uk := contracts.UniquenessKey{Name: fmt.Sprintf("key-%d", i), FieldKeys: key}
		schema.UniqueKeys = append(schema.UniqueKeys, uk)
	}
	if d.Cardinality.Mode == string(contracts.CardinalityMinimum) || d.Cardinality.Mode == string(contracts.CardinalityExact) {
		schema.RowCardinality = &contracts.Cardinality{
			Mode:  contracts.CardinalityMode(d.Cardinality.Mode),
			Count: d.Cardinality.Count,
		}
	}
	schema.CreatedAt = now.UTC()
	schema.UpdatedAt = now.UTC()
	// The contract's content-addressed stable ID is derived here so the
	// translated schema is self-validating (and deterministic).
	schema.StableID = contracts.DeriveSchemaID(schema)
	return schema, nil
}

// validateDatasets checks every dataset declaration of a recipe:
// identifiers, field structure (via the v0.8 contract validation),
// cardinality/grouping/ordering coherence, output-unit mapping against the
// blueprint, and validation severity.
func validateDatasets(recipeID string, blueprint *Blueprint, datasets []DatasetSpec) error {
	if len(datasets) > MaxDatasets {
		return invalid("datasets", "declares %d datasets (max %d)", len(datasets), MaxDatasets)
	}
	seen := make(map[string]bool, len(datasets))
	for i, ds := range datasets {
		at := fmt.Sprintf("datasets[%d]", i)
		if !idRe.MatchString(ds.ID) {
			return invalid(at+".id", "must be kebab-case ([a-z0-9][a-z0-9-]*, max 64 chars), got %q", ds.ID)
		}
		if seen[ds.ID] {
			return invalid("datasets", "duplicate dataset id %q", ds.ID)
		}
		seen[ds.ID] = true
		if len(ds.Title) > MaxTitle {
			return invalid(at+".title", "exceeds %d characters", MaxTitle)
		}
		if len(ds.Description) > MaxDescription {
			return invalid(at+".description", "exceeds %d characters", MaxDescription)
		}
		if err := validateDatasetFields(at, ds.Fields); err != nil {
			return err
		}
		if err := validateDatasetCardinality(at, ds); err != nil {
			return err
		}
		if err := validateDatasetGrouping(at, ds); err != nil {
			return err
		}
		if err := validateDatasetOrder(at, ds); err != nil {
			return err
		}
		if err := validateDatasetCompleteness(at, ds); err != nil {
			return err
		}
		if err := validateDatasetOutputUnit(at, blueprint, ds); err != nil {
			return err
		}
		switch ds.Validation.Severity {
		case "", DatasetSeverityError, DatasetSeverityWarning:
		default:
			return invalid(at+".validation.severity", "must be error|warning, got %q", ds.Validation.Severity)
		}
		// The structural contract check runs through the v0.8 contracts so
		// recipe declarations and dataset engines share one definition of
		// a well-formed schema.
		schema, err := ds.ToContractSchema(recipeID, time.Now().UTC())
		if err != nil {
			return invalid(at, "%v", err)
		}
		if err := schema.Validate(); err != nil {
			return invalid(at, "invalid dataset schema: %v", err)
		}
	}
	return nil
}

func validateDatasetFields(at string, fields []DatasetField) error {
	if len(fields) == 0 {
		return invalid(at+".fields", "at least one field is required")
	}
	if len(fields) > MaxEntityField {
		return invalid(at+".fields", "declares %d fields (max %d)", len(fields), MaxEntityField)
	}
	seen := make(map[string]bool, len(fields))
	for i, f := range fields {
		if !fieldNameRe.MatchString(f.Key) {
			return invalid(fmt.Sprintf("%s.fields[%d].key", at, i), "must be a snake_case identifier, got %q", f.Key)
		}
		if seen[f.Key] {
			return invalid(at+".fields", "duplicate field key %q", f.Key)
		}
		seen[f.Key] = true
		if !f.Type.IsValid() {
			return invalid(fmt.Sprintf("%s.fields[%d].type", at, i), "must be one of %v, got %q", contracts.AllFieldTypes, f.Type)
		}
		if f.Type == contracts.FieldTypeList {
			if !f.ItemType.IsValid() {
				return invalid(fmt.Sprintf("%s.fields[%d].item_type", at, i), "list fields must declare a valid item type, got %q", f.ItemType)
			}
			if f.ItemType == contracts.FieldTypeList {
				return invalid(fmt.Sprintf("%s.fields[%d].item_type", at, i), "nested lists are not allowed")
			}
		} else if f.ItemType != "" {
			return invalid(fmt.Sprintf("%s.fields[%d].item_type", at, i), "only list fields may declare an item type")
		}
		if len(f.Label) > MaxTitle {
			return invalid(fmt.Sprintf("%s.fields[%d].label", at, i), "exceeds %d characters", MaxTitle)
		}
		if len(f.Description) > MaxDescription {
			return invalid(fmt.Sprintf("%s.fields[%d].description", at, i), "exceeds %d characters", MaxDescription)
		}
	}
	return nil
}

func validateDatasetCardinality(at string, ds DatasetSpec) error {
	switch ds.Cardinality.Mode {
	case "", string(contracts.CardinalityMinimum), string(contracts.CardinalityExact), CardinalityDerived:
	default:
		return invalid(at+".cardinality.mode", "must be minimum|exact|derived, got %q", ds.Cardinality.Mode)
	}
	if (ds.Cardinality.Mode == string(contracts.CardinalityMinimum) || ds.Cardinality.Mode == string(contracts.CardinalityExact)) && ds.Cardinality.Count <= 0 {
		return invalid(at+".cardinality.count", "must be a positive count for %s cardinality", ds.Cardinality.Mode)
	}
	if ds.Cardinality.Mode == CardinalityDerived && ds.Cardinality.Count > 0 {
		return invalid(at+".cardinality.count", "derived cardinality is computed at run time and takes no count")
	}
	return nil
}

func validateDatasetGrouping(at string, ds DatasetSpec) error {
	if ds.GroupBy != "" {
		if !fieldNameRe.MatchString(ds.GroupBy) {
			return invalid(at+".group_by", "must be a snake_case field key, got %q", ds.GroupBy)
		}
		if !hasDatasetField(ds.Fields, ds.GroupBy) {
			return invalid(at+".group_by", "must reference a declared field, got %q", ds.GroupBy)
		}
	}
	if ds.Cardinality.Mode == CardinalityDerived && ds.GroupBy == "" {
		return invalid(at+".cardinality.mode", "derived cardinality requires a group_by field")
	}
	return nil
}

func validateDatasetCompleteness(at string, ds DatasetSpec) error {
	if ds.Completeness == nil {
		return nil
	}
	if ds.Completeness.MinSourcesPerRow < 0 {
		return invalid(at+".completeness.min_sources_per_row", "must not be negative")
	}
	if ds.Completeness.MinSourcesPerRow > EngineMaxSources {
		return invalid(at+".completeness.min_sources_per_row", "exceeds the engine ceiling %d", EngineMaxSources)
	}
	return nil
}

func validateDatasetOutputUnit(at string, blueprint *Blueprint, ds DatasetSpec) error {
	if ds.OutputUnit == nil {
		return nil
	}
	if !roleRe.MatchString(ds.OutputUnit.Role) {
		return invalid(at+".output_unit.role", "must be a kebab-case role, got %q", ds.OutputUnit.Role)
	}
	if blueprint == nil {
		return nil
	}
	for _, unit := range blueprint.Units {
		if unit.Role == ds.OutputUnit.Role {
			return nil
		}
	}
	return invalid(at+".output_unit.role", "must reference a declared blueprint unit role, got %q", ds.OutputUnit.Role)
}

func hasDatasetField(fields []DatasetField, key string) bool {
	for _, f := range fields {
		if f.Key == key {
			return true
		}
	}
	return false
}

// ordering sanity: order_by must reference a declared field.
func validateDatasetOrder(at string, ds DatasetSpec) error {
	if ds.OrderBy == nil {
		return nil
	}
	switch ds.OrderBy.Direction {
	case "", "asc", "desc":
	default:
		return invalid(at+".order_by.direction", "must be asc|desc, got %q", ds.OrderBy.Direction)
	}
	if !fieldNameRe.MatchString(ds.OrderBy.Field) {
		return invalid(at+".order_by.field", "must be a snake_case field key, got %q", ds.OrderBy.Field)
	}
	if !hasDatasetField(ds.Fields, ds.OrderBy.Field) {
		return invalid(at+".order_by.field", "must reference a declared field, got %q", ds.OrderBy.Field)
	}
	return nil
}
