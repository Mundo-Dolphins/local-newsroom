package contracts

import (
	"encoding/json"
	"testing"
	"time"
)

// The tests in this file cover the v0.8 dataset contracts: round-trip
// serialization, the explicit unknown/empty/present distinction, per-row and
// per-field provenance, stable content-addressed IDs, and the structural
// validation rules.

func testSchema() *DatasetSchema {
	str := "string"
	return &DatasetSchema{
		StableID:      "schema-1",
		SchemaVersion: SchemaVersion,
		ID:            "workout-list",
		Title:         "Workout list participants",
		Description:   "one row per discovered participant",
		Owner: &SchemaOwner{
			RecipeID:      "weekly-recap",
			RecipeAuthor:  "javi",
			RecipeVersion: "3",
		},
		Fields: []FieldDefinition{
			{Key: str, Label: "Name", Type: FieldTypeString, Required: true, Unique: true},
			{Key: "sessions", Type: FieldTypeNumber},
			{Key: "verified", Type: FieldTypeBool},
			{Key: "first_seen", Type: FieldTypeDate},
			{Key: "tags", Type: FieldTypeList, ItemType: FieldTypeString},
			{Key: "club", Type: FieldTypeEntity},
			{Key: "announcement", Type: FieldTypeRef},
		},
		UniqueKeys: []UniquenessKey{
			{Name: "unique-name", FieldKeys: []string{str}},
		},
		RowCardinality: &Cardinality{
			Mode:      CardinalityMinimum,
			Count:     1,
			Rationale: "at least one participant",
		},
		CreatedAt: TimeReference,
		UpdatedAt: TimeReference,
	}
}

func testDataset() *Dataset {
	name := "Ada"
	num := 3.0
	yes := true
	entity := &EntityValue{Kind: "club", Name: "Springfield FC", StableID: "entity-1"}
	ref := &RefValue{Kind: RefKindSource, ID: "src-1"}
	return &Dataset{
		StableID:        "dataset-1",
		SchemaID:        "schema-1",
		SchemaVersion:   SchemaVersion,
		Title:           "This week's participants",
		Topic:           "local football workout",
		InputResearchID: "dossier-1",
		Rows: []DatasetRow{
			{
				RowID: "row-1",
				Values: map[string]FieldValue{
					// present, with field-level provenance
					"name":     {State: FieldValueStatePresent, Text: &name, SourceIDs: []string{"src-1"}, ClaimIDs: []string{"claim-1"}},
					"sessions": {State: FieldValueStatePresent, Number: &num},
					// a present false must survive round-trips distinct
					// from unknown and empty
					"verified":     {State: FieldValueStatePresent, Boolean: &yes},
					"club":         {State: FieldValueStatePresent, Entity: entity},
					"announcement": {State: FieldValueStatePresent, Ref: ref},
				},
				SourceIDs: []string{"src-1", "src-2"},
				ClaimIDs:  []string{"claim-1"},
			},
			{
				// unknown vs empty vs present-zero, all in one row
				RowID: "row-2",
				Values: map[string]FieldValue{
					"name":     {State: FieldValueStatePresent, Text: &name},
					"sessions": {State: FieldValueStateUnknown, Note: "no source reported sessions"},
					"verified": {State: FieldValueStateEmpty},
				},
				SourceIDs: []string{"src-2"},
			},
		},
		GeneratedAt: TimeReference,
	}
}

func TestDatasetSchemaRoundTrip(t *testing.T) {
	s := testSchema()
	if err := s.Validate(); err != nil {
		t.Fatalf("fixture schema does not validate: %v", err)
	}
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshaling the schema: %v", err)
	}
	var got DatasetSchema
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshaling the schema: %v", err)
	}
	if got.StableID != s.StableID || got.ID != s.ID || got.SchemaVersion != s.SchemaVersion {
		t.Errorf("identity fields drifted: %+v", got)
	}
	if len(got.Fields) != len(s.Fields) {
		t.Fatalf("field count drifted: %d vs %d", len(got.Fields), len(s.Fields))
	}
	for i, f := range got.Fields {
		if f.Key != s.Fields[i].Key || f.Type != s.Fields[i].Type || f.Required != s.Fields[i].Required {
			t.Errorf("field %d drifted: %+v vs %+v", i, f, s.Fields[i])
		}
	}
	if got.Owner == nil || got.Owner.RecipeID != "weekly-recap" || got.Owner.RecipeVersion != "3" {
		t.Errorf("owner metadata drifted: %+v", got.Owner)
	}
	if got.RowCardinality == nil || got.RowCardinality.Mode != CardinalityMinimum || got.RowCardinality.Count != 1 {
		t.Errorf("cardinality drifted: %+v", got.RowCardinality)
	}
	if !got.CreatedAt.Equal(TimeReference) {
		t.Errorf("created_at drifted: %v", got.CreatedAt)
	}
}

func TestDatasetRoundTrip(t *testing.T) {
	d := testDataset()
	if err := d.Validate(); err != nil {
		t.Fatalf("fixture dataset does not validate: %v", err)
	}
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatalf("marshaling the dataset: %v", err)
	}
	var got Dataset
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshaling the dataset: %v", err)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("round-tripped dataset does not validate: %v", err)
	}
	if got.StableID != d.StableID || len(got.Rows) != 2 {
		t.Fatalf("identity/rows drifted: %+v", got)
	}
	row1 := got.Rows[0]
	if row1.Values["name"].Text == nil || *row1.Values["name"].Text != "Ada" {
		t.Errorf("row-1 name drifted: %+v", row1.Values["name"])
	}
	if len(row1.Values["name"].SourceIDs) != 1 || row1.Values["name"].SourceIDs[0] != "src-1" {
		t.Errorf("field-level provenance drifted: %+v", row1.Values["name"])
	}
	if len(row1.Values["name"].ClaimIDs) != 1 || row1.Values["name"].ClaimIDs[0] != "claim-1" {
		t.Errorf("field-level claim provenance drifted: %+v", row1.Values["name"])
	}
	if row1.Values["verified"].Boolean == nil || *row1.Values["verified"].Boolean != true {
		t.Errorf("row-1 bool drifted: %+v", row1.Values["verified"])
	}
	if row1.Values["club"].Entity == nil || row1.Values["club"].Entity.Name != "Springfield FC" {
		t.Errorf("row-1 entity drifted: %+v", row1.Values["club"])
	}
	if row1.Values["announcement"].Ref == nil || row1.Values["announcement"].Ref.Kind != RefKindSource {
		t.Errorf("row-1 ref drifted: %+v", row1.Values["announcement"])
	}
}

// TestDatasetRoundTripDistinguishesValueStates pins the core invariant:
// unknown, empty and present false/zero survive serialization as three
// different states.
func TestDatasetRoundTripDistinguishesValueStates(t *testing.T) {
	no := false
	zero := 0.0
	d := &Dataset{
		StableID:      "dataset-states",
		SchemaID:      "schema-1",
		SchemaVersion: SchemaVersion,
		Rows: []DatasetRow{{
			RowID: "row-1",
			Values: map[string]FieldValue{
				"unknown":   {State: FieldValueStateUnknown},
				"empty":     {State: FieldValueStateEmpty},
				"false":     {State: FieldValueStatePresent, Boolean: &no},
				"zero":      {State: FieldValueStatePresent, Number: &zero},
				"emptyList": {State: FieldValueStateEmpty},
			},
		}},
		GeneratedAt: TimeReference,
	}
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatalf("marshaling: %v", err)
	}
	var got Dataset
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshaling: %v", err)
	}
	vals := got.Rows[0].Values
	if vals["unknown"].State != FieldValueStateUnknown {
		t.Errorf("unknown state drifted: %+v", vals["unknown"])
	}
	if vals["empty"].State != FieldValueStateEmpty {
		t.Errorf("empty state drifted: %+v", vals["empty"])
	}
	if vals["false"].State != FieldValueStatePresent || vals["false"].Boolean == nil || *vals["false"].Boolean {
		t.Errorf("present false drifted: %+v", vals["false"])
	}
	if vals["zero"].State != FieldValueStatePresent || vals["zero"].Number == nil || *vals["zero"].Number != 0 {
		t.Errorf("present zero drifted: %+v", vals["zero"])
	}
}

func TestDatasetValidationResultRoundTrip(t *testing.T) {
	r := &DatasetValidationResult{
		StableID:      "valid-1",
		DatasetID:     "dataset-1",
		SchemaID:      "schema-1",
		ValidatedAt:   TimeReference,
		OverallStatus: DatasetValidationPass,
		ExpectedRows:  &Cardinality{Mode: CardinalityMinimum, Count: 1},
		ActualCount:   2,
		Findings: []DatasetValidationFinding{
			{FindingID: "f-1", Code: "missing_optional", Severity: ValidationSeverityInfo, RowID: "row-2", FieldKey: "tags", Message: "no tags found"},
		},
		Summary: "1 info finding",
	}
	if err := r.Validate(); err != nil {
		t.Fatalf("fixture result does not validate: %v", err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshaling: %v", err)
	}
	var got DatasetValidationResult
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshaling: %v", err)
	}
	if got.OverallStatus != DatasetValidationPass || got.ActualCount != 2 || len(got.Findings) != 1 {
		t.Fatalf("result drifted: %+v", got)
	}
	if got.Findings[0].RowID != "row-2" || got.Findings[0].FieldKey != "tags" {
		t.Errorf("finding location drifted: %+v", got.Findings[0])
	}
}

func TestDeriveStableIDs(t *testing.T) {
	d := testDataset()
	id1 := DeriveDatasetID(d)
	id2 := DeriveDatasetID(testDataset())
	if id1 == "" || id1 != id2 {
		t.Errorf("content-addressed IDs are not deterministic: %q vs %q", id1, id2)
	}
	clone := *d
	clone.Rows = append([]DatasetRow(nil), d.Rows...)
	clone.Rows[1].Values["verified"] = FieldValue{State: FieldValueStatePresent, Boolean: ptr(true)}
	if DeriveDatasetID(&clone) == id1 {
		t.Error("a content change did not change the derived ID")
	}
	if DeriveDatasetID(nil) != "" || DeriveSchemaID(nil) != "" {
		t.Error("nil inputs must derive the empty ID")
	}

	s := testSchema()
	sid := DeriveSchemaID(s)
	if sid == "" || sid != DeriveSchemaID(testSchema()) {
		t.Errorf("schema IDs are not deterministic: %q", sid)
	}
}

func TestDatasetSchemaValidateRejects(t *testing.T) {
	cases := []struct {
		name     string
		nilInput bool
		mutate   func(*DatasetSchema)
	}{
		{"nil", true, nil},
		{"no stable id", false, func(s *DatasetSchema) { s.StableID = "" }},
		{"no version", false, func(s *DatasetSchema) { s.SchemaVersion = "" }},
		{"no id", false, func(s *DatasetSchema) { s.ID = "" }},
		{"no fields", false, func(s *DatasetSchema) { s.Fields = nil }},
		{"duplicate field key", false, func(s *DatasetSchema) {
			s.Fields = append(s.Fields, FieldDefinition{Key: s.Fields[0].Key, Type: FieldTypeString})
		}},
		{"unknown type", false, func(s *DatasetSchema) { s.Fields[0].Type = FieldType("graph") }},
		{"list without item type", false, func(s *DatasetSchema) { s.Fields[4].ItemType = "" }},
		{"nested list", false, func(s *DatasetSchema) { s.Fields[4].ItemType = FieldTypeList }},
		{"item type on scalar", false, func(s *DatasetSchema) { s.Fields[0].ItemType = FieldTypeString }},
		{"unique key on undeclared field", false, func(s *DatasetSchema) {
			s.UniqueKeys[0].FieldKeys = []string{"ghost"}
		}},
		{"empty unique key", false, func(s *DatasetSchema) { s.UniqueKeys[0].FieldKeys = nil }},
		{"bad cardinality mode", false, func(s *DatasetSchema) { s.RowCardinality.Mode = CardinalityMode("approx") }},
		{"negative cardinality", false, func(s *DatasetSchema) { s.RowCardinality.Count = -1 }},
		{"owner without recipe", false, func(s *DatasetSchema) { s.Owner.RecipeID = "" }},
		{"zero timestamps", false, func(s *DatasetSchema) { s.CreatedAt = time.Time{} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := testSchema()
			if tc.nilInput {
				s = nil
			}
			if tc.mutate != nil {
				tc.mutate(s)
			}
			if err := s.Validate(); err == nil {
				t.Errorf("schema accepted: %s", tc.name)
			}
		})
	}
}

func TestDatasetValidateRejects(t *testing.T) {
	cases := []struct {
		name     string
		nilInput bool
		mutate   func(*Dataset)
	}{
		{"nil", true, nil},
		{"no stable id", false, func(d *Dataset) { d.StableID = "" }},
		{"no schema id", false, func(d *Dataset) { d.SchemaID = "" }},
		{"no schema version", false, func(d *Dataset) { d.SchemaVersion = "" }},
		{"nil rows", false, func(d *Dataset) { d.Rows = nil }},
		{"empty row id", false, func(d *Dataset) { d.Rows[0].RowID = "" }},
		{"duplicate row id", false, func(d *Dataset) { d.Rows[1].RowID = d.Rows[0].RowID }},
		{"unknown value state", false, func(d *Dataset) {
			d.Rows[0].Values["name"] = FieldValue{State: FieldValueState("maybe")}
		}},
		{"payload on unknown", false, func(d *Dataset) {
			d.Rows[0].Values["name"] = FieldValue{State: FieldValueStateUnknown, Text: ptr("Ada")}
		}},
		{"present without payload", false, func(d *Dataset) {
			d.Rows[0].Values["name"] = FieldValue{State: FieldValueStatePresent}
		}},
		{"non-canonical claim id", false, func(d *Dataset) {
			d.Rows[0].Values["name"] = FieldValue{State: FieldValueStatePresent, Text: ptr("Ada"), ClaimIDs: []string{"claimy"}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := testDataset()
			if tc.nilInput {
				d = nil
			}
			if tc.mutate != nil {
				tc.mutate(d)
			}
			if err := d.Validate(); err == nil {
				t.Errorf("dataset accepted: %s", tc.name)
			}
		})
	}
}

func TestDatasetValidationResultValidateRejects(t *testing.T) {
	base := func() *DatasetValidationResult {
		return &DatasetValidationResult{
			StableID:      "valid-1",
			DatasetID:     "dataset-1",
			SchemaID:      "schema-1",
			ValidatedAt:   TimeReference,
			OverallStatus: DatasetValidationPass,
			ActualCount:   2,
		}
	}
	cases := []struct {
		name     string
		nilInput bool
		mutate   func(*DatasetValidationResult)
	}{
		{"nil", true, nil},
		{"no stable id", false, func(r *DatasetValidationResult) { r.StableID = "" }},
		{"no dataset id", false, func(r *DatasetValidationResult) { r.DatasetID = "" }},
		{"no schema id", false, func(r *DatasetValidationResult) { r.SchemaID = "" }},
		{"unknown status", false, func(r *DatasetValidationResult) { r.OverallStatus = DatasetValidationStatus("maybe") }},
		{"negative count", false, func(r *DatasetValidationResult) { r.ActualCount = -1 }},
		{"finding without id", false, func(r *DatasetValidationResult) {
			r.Findings = []DatasetValidationFinding{{Code: "c", Severity: ValidationSeverityInfo, Message: "m"}}
		}},
		{"finding without code", false, func(r *DatasetValidationResult) {
			r.Findings = []DatasetValidationFinding{{FindingID: "f-1", Severity: ValidationSeverityInfo, Message: "m"}}
		}},
		{"finding without message", false, func(r *DatasetValidationResult) {
			r.Findings = []DatasetValidationFinding{{FindingID: "f-1", Code: "c", Severity: ValidationSeverityInfo}}
		}},
		{"unknown severity", false, func(r *DatasetValidationResult) {
			r.Findings = []DatasetValidationFinding{{FindingID: "f-1", Code: "c", Severity: ValidationSeverity("fatal"), Message: "m"}}
		}},
		{"error finding but pass status", false, func(r *DatasetValidationResult) {
			r.Findings = []DatasetValidationFinding{{FindingID: "f-1", Code: "c", Severity: ValidationSeverityError, Message: "m"}}
		}},
		{"no error findings but fail status", false, func(r *DatasetValidationResult) {
			r.OverallStatus = DatasetValidationFail
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := base()
			if tc.nilInput {
				r = nil
			}
			if tc.mutate != nil {
				tc.mutate(r)
			}
			if err := r.Validate(); err == nil {
				t.Errorf("validation result accepted: %s", tc.name)
			}
		})
	}
}

func TestFieldTypeHelpers(t *testing.T) {
	if !FieldTypeString.IsValid() || FieldType("blob").IsValid() {
		t.Error("FieldType.IsValid misbehaves")
	}
	if FieldTypeList.IsScalar() {
		t.Error("list must not be scalar")
	}
	if !FieldTypeBool.IsScalar() {
		t.Error("bool must be scalar")
	}
	if !FieldValueStatePresent.IsValid() || FieldValueState("null").IsValid() {
		t.Error("FieldValueState.IsValid misbehaves")
	}
	if !CardinalityExact.IsValid() || CardinalityMode("range").IsValid() {
		t.Error("CardinalityMode.IsValid misbehaves")
	}
}

// ptr is a small pointer helper for the test literals.
func ptr[T any](v T) *T { return &v }
