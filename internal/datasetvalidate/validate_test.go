package datasetvalidate

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
)

var fixedNow = time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

func testSchema() *contracts.DatasetSchema {
	s := &contracts.DatasetSchema{
		SchemaVersion: contracts.SchemaVersion,
		ID:            "roster",
		Title:         "Roster",
		Fields: []contracts.FieldDefinition{
			{Key: "name", Type: contracts.FieldTypeString, Required: true},
			{Key: "score", Type: contracts.FieldTypeNumber},
			{Key: "active", Type: contracts.FieldTypeBool},
			{Key: "joined", Type: contracts.FieldTypeDate},
		},
		UniqueKeys: []contracts.UniquenessKey{
			{Name: "by-name", FieldKeys: []string{"name"}},
		},
		RowCardinality: &contracts.Cardinality{Mode: contracts.CardinalityMinimum, Count: 2},
		CreatedAt:      fixedNow,
		UpdatedAt:      fixedNow,
	}
	s.StableID = contracts.DeriveSchemaID(s)
	return s
}

func present(rowID string, vals map[string]contracts.FieldValue, sourceIDs ...string) contracts.DatasetRow {
	return contracts.DatasetRow{
		RowID:     rowID,
		Values:    vals,
		SourceIDs: sourceIDs,
	}
}

func strField(text string) contracts.FieldValue {
	return contracts.FieldValue{State: contracts.FieldValueStatePresent, Text: ptr(text), SourceIDs: []string{"src-1"}}
}

func numField(n float64) contracts.FieldValue {
	return contracts.FieldValue{State: contracts.FieldValueStatePresent, Number: ptr(n), SourceIDs: []string{"src-1"}}
}

func testDataset(rows ...contracts.DatasetRow) *contracts.Dataset {
	d := &contracts.Dataset{
		SchemaID:      "roster",
		SchemaVersion: contracts.SchemaVersion,
		Title:         "Roster",
		Rows:          rows,
		GeneratedAt:   fixedNow,
	}
	d.StableID = contracts.DeriveDatasetID(d)
	return d
}

func newEngine() *Engine {
	e := New()
	e.TimeNow = func() time.Time { return fixedNow }
	return e
}

func goodDataset() *contracts.Dataset {
	return testDataset(
		present("r1", map[string]contracts.FieldValue{
			"name":   strField("Ada"),
			"score":  numField(10),
			"active": {State: contracts.FieldValueStatePresent, Boolean: ptr(true), SourceIDs: []string{"src-1"}},
			"joined": {State: contracts.FieldValueStatePresent, Date: ptr(fixedNow), SourceIDs: []string{"src-1"}},
		}, "src-1"),
		present("r2", map[string]contracts.FieldValue{
			"name":   strField("Bea"),
			"score":  numField(20),
			"active": {State: contracts.FieldValueStatePresent, Boolean: ptr(false), SourceIDs: []string{"src-1"}},
			"joined": {State: contracts.FieldValueStatePresent, Date: ptr(fixedNow.AddDate(0, 1, 0)), SourceIDs: []string{"src-1"}},
		}, "src-1"),
	)
}

func TestValidateCleanDataset(t *testing.T) {
	res, err := newEngine().Validate(testSchema(), goodDataset(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	if res.OverallStatus != contracts.DatasetValidationPass {
		t.Errorf("status = %q, findings: %+v", res.OverallStatus, res.Findings)
	}
	if got := OutcomeOf(res); got != OutcomePass {
		t.Errorf("outcome = %q, want PASS", got)
	}
	if res.ActualCount != 2 || res.ExpectedRows == nil || res.ExpectedRows.Count != 2 {
		t.Errorf("result metadata drifted: %+v", res)
	}
	if res.StableID == "" || !strings.HasPrefix(res.StableID, "validation-") {
		t.Errorf("stable ID drifted: %q", res.StableID)
	}
	if err := res.Validate(); err != nil {
		t.Errorf("result does not validate against contract: %v", err)
	}
}

func TestValidateFindingsPointAtRowFieldRule(t *testing.T) {
	d := testDataset(
		present("r1", map[string]contracts.FieldValue{
			"name":  strField("Ada"),
			"score": numField(10),
		}, "src-1"),
		present("r2", map[string]contracts.FieldValue{
			"name": strField("Ada"), // unique key clash
		}, "src-1"),
		present("r3", map[string]contracts.FieldValue{
			"name": {State: contracts.FieldValueStateUnknown}, // required gap
		}),
	)
	res, err := newEngine().Validate(testSchema(), d, Config{})
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]bool{}
	for _, f := range res.Findings {
		codes[f.Code] = true
		if f.Code == RuleRequiredField && (f.RowID != "r3" || f.FieldKey != "name") {
			t.Errorf("required-field finding not localized: %+v", f)
		}
		if f.Code == RuleUniqueKey && (f.RowID != "r2" || f.FieldKey != "name") {
			t.Errorf("unique-key finding not localized: %+v", f)
		}
	}
	for _, want := range []string{RuleRequiredField, RuleUniqueKey} {
		if !codes[want] {
			t.Errorf("missing code %q in %+v", want, res.Findings)
		}
	}
	if got := OutcomeOf(res); got != OutcomeFail {
		t.Errorf("outcome = %q, want FAIL", got)
	}
	if res.OverallStatus != contracts.DatasetValidationFail {
		t.Errorf("status = %q", res.OverallStatus)
	}
}

func TestValidateSeverityOverrides(t *testing.T) {
	// Cardinality violation demoted to warning -> WARN, not FAIL.
	d := testDataset(
		present("r1", map[string]contracts.FieldValue{
			"name":  strField("Ada"),
			"score": numField(10),
		}, "src-1"),
	)
	cfg := Config{SeverityOverrides: map[string]string{RuleRowCardinality: SeverityWarning}}
	res, err := newEngine().Validate(testSchema(), d, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// required-field still fires on r1 (score/joined unknown but required
	// only name is required) -> only the cardinality warning remains.
	if got := OutcomeOf(res); got != OutcomeWarn {
		t.Errorf("outcome = %q, want WARN (findings %+v)", got, res.Findings)
	}
	// Unknown override severity is rejected.
	if _, err := newEngine().Validate(testSchema(), d, Config{SeverityOverrides: map[string]string{RuleOrdering: "fatal"}}); err == nil {
		t.Error("invalid override accepted")
	}
}

func TestValidateDeterministic(t *testing.T) {
	d := testDataset(
		present("r1", map[string]contracts.FieldValue{"name": strField("Ada"), "score": numField(30)}, "src-1"),
		present("r2", map[string]contracts.FieldValue{"name": strField("Bea"), "score": numField(10)}, "src-1"),
	)
	cfg := Config{OrderBy: []OrderByRule{{Field: "score", Direction: "asc"}}}
	res1, err := newEngine().Validate(testSchema(), d, cfg)
	if err != nil {
		t.Fatal(err)
	}
	res2, err := newEngine().Validate(testSchema(), d, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res1.StableID != res2.StableID {
		t.Errorf("result IDs differ: %q vs %q", res1.StableID, res2.StableID)
	}
	if len(res1.Findings) == 0 || res1.Findings[0].Code != RuleOrdering {
		t.Fatalf("expected an ordering finding, got %+v", res1.Findings)
	}
}

func TestValidateDuplicateRows(t *testing.T) {
	d := testDataset(
		present("r1", map[string]contracts.FieldValue{"name": strField("Ada"), "score": numField(10)}, "src-1"),
		present("r2", map[string]contracts.FieldValue{"name": strField("Ada"), "score": numField(10)}, "src-1"),
	)
	res, err := newEngine().Validate(testSchema(), d, Config{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range res.Findings {
		if f.Code == RuleDuplicateRow {
			found = true
		}
	}
	if !found {
		t.Errorf("duplicate row not flagged: %+v", res.Findings)
	}
}

func TestValidateProvenanceAndDangling(t *testing.T) {
	d := testDataset(
		present("r1", map[string]contracts.FieldValue{
			"name": {State: contracts.FieldValueStatePresent, Text: ptr("Ada")}, // no citation
		}), // no row-level provenance either
	)
	res, err := newEngine().Validate(testSchema(), d, Config{})
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]bool{}
	for _, f := range res.Findings {
		codes[f.Code] = true
	}
	if !codes[RuleCitationMissing] {
		t.Errorf("missing citation-missing: %+v", res.Findings)
	}
	if !codes[RuleRowEvidence] {
		t.Errorf("missing row-evidence: %+v", res.Findings)
	}

	d2 := testDataset(
		present("r1", map[string]contracts.FieldValue{
			"name": {State: contracts.FieldValueStatePresent, Text: ptr("Ada"), SourceIDs: []string{"src-99"}},
		}, "src-99"),
	)
	res2, err := newEngine().Validate(testSchema(), d2, Config{
		KnownSourceIDs: []string{"src-1"},
		KnownClaimIDs:  []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res2.Summary, "error") || OutcomeOf(res2) != OutcomeFail {
		t.Errorf("dangling citation not rejected: %+v", res2.Findings)
	}
	for _, f := range res2.Findings {
		if f.Code == RuleCitationDangling {
			return
		}
	}
	t.Errorf("missing citation-dangling finding: %+v", res2.Findings)
}

func TestValidateTypeConsistency(t *testing.T) {
	d := testDataset(
		present("r1", map[string]contracts.FieldValue{
			// number field carrying a text payload (defensive check).
			"name":  strField("Ada"),
			"score": {State: contracts.FieldValueStatePresent, Text: ptr("ten"), SourceIDs: []string{"src-1"}},
		}, "src-1"),
	)
	res, err := newEngine().Validate(testSchema(), d, Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Findings {
		if f.Code == RuleTypeConsistency && f.FieldKey == "score" {
			return
		}
	}
	t.Errorf("type mismatch not flagged: %+v", res.Findings)
}

func TestValidateGroupsAndCrossField(t *testing.T) {
	d := goodDataset()
	cfg := Config{
		Groups: []GroupRule{{Field: "name", Value: "Cora", MinRows: 1}},
		CrossField: []CrossFieldRule{
			{WhenField: "name", Requires: []string{"joined"}},
		},
	}
	res, err := newEngine().Validate(testSchema(), d, cfg)
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]bool{}
	for _, f := range res.Findings {
		codes[f.Code] = true
		if f.Code == RuleGroupMembership && f.Severity != contracts.ValidationSeverityWarning {
			t.Errorf("group finding should default to warning: %+v", f)
		}
	}
	if !codes[RuleGroupMembership] {
		t.Errorf("missing group-membership finding: %+v", res.Findings)
	}
	// Cross-field: joined is populated in both rows, so no finding.
	for _, f := range res.Findings {
		if f.Code == RuleCrossField {
			t.Errorf("unexpected cross-field finding: %+v", f)
		}
	}
	if got := OutcomeOf(res); got != OutcomeWarn {
		t.Errorf("outcome = %q, want WARN", got)
	}
}

func TestValidateExplicitEmptySatisfiesRequired(t *testing.T) {
	d := testDataset(
		present("r1", map[string]contracts.FieldValue{
			"name": {State: contracts.FieldValueStateEmpty, SourceIDs: []string{"src-1"}},
		}, "src-1"),
		present("r2", map[string]contracts.FieldValue{
			"name": {State: contracts.FieldValueStateEmpty, SourceIDs: []string{"src-1"}},
		}, "src-1"),
	)
	res, err := newEngine().Validate(testSchema(), d, Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Findings {
		if f.Code == RuleRequiredField {
			t.Errorf("explicit empty flagged as required-field gap: %+v", f)
		}
	}
}

func TestValidateRejectsBadInputs(t *testing.T) {
	e := newEngine()
	if _, err := e.Validate(nil, goodDataset(), Config{}); err == nil {
		t.Error("nil schema accepted")
	}
	if _, err := e.Validate(testSchema(), nil, Config{}); err == nil {
		t.Error("nil dataset accepted")
	}
	if _, err := e.Validate(testSchema(), goodDataset(), Config{}); err != nil {
		t.Errorf("valid inputs rejected: %v", err)
	}
	d := goodDataset()
	d.SchemaID = "other"
	if _, err := e.Validate(testSchema(), d, Config{}); err == nil {
		t.Error("schema mismatch accepted")
	}
}

func TestPersistArtifact(t *testing.T) {
	res, err := newEngine().Validate(testSchema(), goodDataset(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path, err := Persist(res, dir)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got contracts.DatasetValidationResult
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.StableID != res.StableID || got.DatasetID != res.DatasetID {
		t.Errorf("persisted artifact drifted: %+v", got)
	}
	// Deterministic bytes.
	path2, err := Persist(res, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data2, err := os.ReadFile(path2)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(data2) {
		t.Error("artifact bytes not deterministic")
	}
	if _, err := Persist(nil, dir); err == nil {
		t.Error("nil result persisted")
	}
	if _, err := Persist(res, ""); err == nil {
		t.Error("empty dir accepted")
	}
}

func TestValidateMinSourcesPerRow(t *testing.T) {
	d := testDataset(
		present("r1", map[string]contracts.FieldValue{"name": strField("Ada")}, "src-1"),
		present("r2", map[string]contracts.FieldValue{"name": strField("Bea")}, "src-1", "src-2"),
	)
	res, err := newEngine().Validate(testSchema(), d, Config{MinSourcesPerRow: 2})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range res.Findings {
		if f.Code == RuleRowSourceMinimum && f.RowID == "r1" {
			found = true
		}
	}
	if !found {
		t.Errorf("row-source-minimum not flagged: %+v", res.Findings)
	}
	if OutcomeOf(res) != OutcomeFail {
		t.Errorf("outcome = %q, want FAIL", OutcomeOf(res))
	}
	// Zero disables the rule.
	res2, err := newEngine().Validate(testSchema(), d, Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res2.Findings {
		if f.Code == RuleRowSourceMinimum {
			t.Errorf("rule fired when disabled: %+v", f)
		}
	}
}

func TestOutcomeOfNil(t *testing.T) {
	if got := OutcomeOf(nil); got != OutcomeFail {
		t.Errorf("nil outcome = %q", got)
	}
}
