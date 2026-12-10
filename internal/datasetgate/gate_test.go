package datasetgate

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetvalidate"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
)

func ptr[T any](v T) *T { return &v }

var fixedNow = time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)

func rosterSpec() recipes.DatasetSpec {
	return recipes.DatasetSpec{
		ID:    "roster",
		Title: "Roster",
		Fields: []recipes.DatasetField{
			{Key: "name", Type: contracts.FieldTypeString, Required: true},
			{Key: "age", Type: contracts.FieldTypeNumber},
		},
		Cardinality: recipes.DatasetCardinality{Mode: "minimum", Count: 2},
	}
}

func rosterDataset(names ...string) *contracts.Dataset {
	var rows []contracts.DatasetRow
	for i, name := range names {
		rows = append(rows, contracts.DatasetRow{
			RowID:     "r" + string(rune('1'+i)),
			Values:    map[string]contracts.FieldValue{"name": {State: contracts.FieldValueStatePresent, Text: ptr(name), SourceIDs: []string{"src-1"}}},
			SourceIDs: []string{"src-1"},
		})
	}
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

func newGate() *Gate {
	g := New()
	g.TimeNow = func() time.Time { return fixedNow }
	return g
}

func TestGateNoDatasetsPassesUntouched(t *testing.T) {
	status, err := newGate().Evaluate(Input{RecipeID: "afc-east-weekly"})
	if err != nil {
		t.Fatal(err)
	}
	if status.Overall != DecisionPass || len(status.Decisions) != 0 {
		t.Errorf("non-dataset recipe not a no-op: %+v", status)
	}
	if status.StableID == "" || !strings.HasPrefix(status.StableID, "gate-") {
		t.Errorf("stable ID drifted: %q", status.StableID)
	}
}

func TestGateMissingDatasetFails(t *testing.T) {
	status, err := newGate().Evaluate(Input{
		RecipeID: "r", Specs: []recipes.DatasetSpec{rosterSpec()},
		Latest: map[string]*contracts.Dataset{}, // nothing persisted
	})
	if err != nil {
		t.Fatal(err)
	}
	if status.Overall != DecisionFail || len(status.Decisions) != 1 {
		t.Fatalf("missing dataset not FAIL: %+v", status)
	}
	d := status.Decisions[0]
	if d.Status != DecisionFail || d.Reason != "dataset missing" {
		t.Errorf("decision drifted: %+v", d)
	}
	if !strings.Contains(RenderReport(status), "dataset missing") {
		t.Errorf("report hides the reason:\n%s", RenderReport(status))
	}
}

func TestGateDiscoveredEightResearchedSevenFails(t *testing.T) {
	// Cardinality: minimum 8 discovered, only 7 researched.
	spec := rosterSpec()
	spec.Cardinality = recipes.DatasetCardinality{Mode: "minimum", Count: 8}
	status, err := newGate().Evaluate(Input{
		RecipeID: "r", Specs: []recipes.DatasetSpec{spec},
		Latest: map[string]*contracts.Dataset{"roster": rosterDataset("a", "b", "c", "d", "e", "f", "g")},
	})
	if err != nil {
		t.Fatal(err)
	}
	d := status.Decisions[0]
	if d.Status != DecisionFail || d.MissingRows != 1 {
		t.Errorf("cardinality gap not surfaced: %+v", d)
	}
	if !strings.Contains(RenderReport(status), "missing rows: 1") {
		t.Errorf("report hides the row gap:\n%s", RenderReport(status))
	}
}

func TestGateOptionalGapWarns(t *testing.T) {
	// Optional field missing for one entity -> the recipe declares the
	// gaps advisory, so the gate WARNs instead of failing.
	spec := rosterSpec()
	spec.Validation = recipes.DatasetValidationSpec{Severity: recipes.DatasetSeverityWarning}
	d := rosterDataset("Ada", "Bea")
	d.Rows[1].Values["name"] = contracts.FieldValue{State: contracts.FieldValueStateUnknown}
	status, err := newGate().Evaluate(Input{
		RecipeID: "r", Specs: []recipes.DatasetSpec{spec},
		Latest: map[string]*contracts.Dataset{"roster": d},
	})
	if err != nil {
		t.Fatal(err)
	}
	if status.Overall != DecisionWarn {
		t.Errorf("advisory gap not WARN: %+v", status)
	}
}

func TestGateRequiredGapFailsWithMissingField(t *testing.T) {
	d := rosterDataset("Ada", "Bea")
	d.Rows[1].Values["name"] = contracts.FieldValue{State: contracts.FieldValueStateUnknown}
	status, err := newGate().Evaluate(Input{
		RecipeID: "r", Specs: []recipes.DatasetSpec{rosterSpec()},
		Latest: map[string]*contracts.Dataset{"roster": d},
	})
	if err != nil {
		t.Fatal(err)
	}
	dec := status.Decisions[0]
	if dec.Status != DecisionFail {
		t.Errorf("required gap not FAIL: %+v", dec)
	}
	if len(dec.MissingFields) != 1 || !strings.Contains(dec.MissingFields[0], "name") {
		t.Errorf("missing field not surfaced: %+v", dec.MissingFields)
	}
	if !strings.Contains(RenderReport(status), "missing field") {
		t.Errorf("report hides the field gap:\n%s", RenderReport(status))
	}
}

func TestGateGroupMembershipFails(t *testing.T) {
	// Required 4 group members, only 3 present: modelled as minimum
	// cardinality 4 with 3 rows.
	spec := rosterSpec()
	spec.Cardinality = recipes.DatasetCardinality{Mode: "exact", Count: 4}
	status, err := newGate().Evaluate(Input{
		RecipeID: "r", Specs: []recipes.DatasetSpec{spec},
		Latest: map[string]*contracts.Dataset{"roster": rosterDataset("a", "b", "c")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if status.Overall != DecisionFail {
		t.Errorf("group shortfall not FAIL: %+v", status)
	}
}

func TestGateCompleteDatasetPasses(t *testing.T) {
	status, err := newGate().Evaluate(Input{
		RecipeID: "r", RecipeVersion: "1.0.0", Specs: []recipes.DatasetSpec{rosterSpec()},
		Latest: map[string]*contracts.Dataset{"roster": rosterDataset("Ada", "Bea")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if status.Overall != DecisionPass || status.Decisions[0].Status != DecisionPass {
		t.Errorf("complete dataset not PASS: %+v", status)
	}
	if status.RecipeVersion != "1.0.0" {
		t.Errorf("recipe version drifted: %+v", status)
	}
}

func TestGateMinSourcesPerRow(t *testing.T) {
	spec := rosterSpec()
	spec.Completeness = &recipes.DatasetCompleteness{MinSourcesPerRow: 2}
	status, err := newGate().Evaluate(Input{
		RecipeID: "r", Specs: []recipes.DatasetSpec{spec},
		Latest: map[string]*contracts.Dataset{"roster": rosterDataset("Ada", "Bea")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if status.Overall != DecisionFail {
		t.Errorf("source minimum not enforced: %+v", status)
	}
	found := false
	for _, f := range status.Decisions[0].Findings {
		if f.Code == datasetvalidate.RuleRowSourceMinimum {
			found = true
		}
	}
	if !found {
		t.Errorf("row-source-minimum finding missing: %+v", status.Decisions[0].Findings)
	}
}

func TestGateOrderByDeclarative(t *testing.T) {
	spec := rosterSpec()
	spec.OrderBy = &recipes.DatasetOrder{Field: "name", Direction: "asc"}
	d := rosterDataset("Zoe", "Ada") // unsorted
	status, err := newGate().Evaluate(Input{
		RecipeID: "r", Specs: []recipes.DatasetSpec{spec},
		Latest: map[string]*contracts.Dataset{"roster": d},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Ordering is advisory by default: WARN, never FAIL.
	if status.Overall != DecisionWarn {
		t.Errorf("ordering breach not WARN: %+v", status)
	}
}

func TestGateDeterministicAndPersisted(t *testing.T) {
	in := Input{
		RecipeID: "r", Specs: []recipes.DatasetSpec{rosterSpec()},
		Latest: map[string]*contracts.Dataset{"roster": rosterDataset("Ada")},
	}
	s1, err := newGate().Evaluate(in)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := newGate().Evaluate(in)
	if err != nil {
		t.Fatal(err)
	}
	if s1.StableID != s2.StableID {
		t.Errorf("gate status not deterministic: %q vs %q", s1.StableID, s2.StableID)
	}
	dir := t.TempDir()
	path, err := PersistGate(s1, dir)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got Status
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.StableID != s1.StableID || got.Overall != s1.Overall {
		t.Errorf("persisted status drifted: %+v", got)
	}
	if _, err := PersistGate(nil, dir); err == nil {
		t.Error("nil status persisted")
	}
	if _, err := PersistGate(s1, ""); err == nil {
		t.Error("empty dir accepted")
	}
}

func TestGateRejectsBadInputs(t *testing.T) {
	if _, err := newGate().Evaluate(Input{}); err == nil {
		t.Error("empty recipe ID accepted")
	}
	bad := rosterSpec()
	bad.Fields = nil
	if _, err := newGate().Evaluate(Input{
		RecipeID: "r", Specs: []recipes.DatasetSpec{bad},
		Latest: map[string]*contracts.Dataset{"roster": rosterDataset("Ada", "Bea")},
	}); err == nil {
		t.Error("invalid spec accepted")
	}
	// A nil Latest entry counts as missing.
	if _, err := newGate().Evaluate(Input{
		RecipeID: "r", Specs: []recipes.DatasetSpec{rosterSpec()},
		Latest: map[string]*contracts.Dataset{"roster": nil},
	}); err != nil {
		t.Errorf("nil latest entry rejected instead of FAIL: %v", err)
	}
}

func TestRenderReportNilAndClean(t *testing.T) {
	if !strings.Contains(RenderReport(nil), "no status") {
		t.Error("nil report drifted")
	}
	clean := &Status{Overall: DecisionPass, RecipeID: "r"}
	if !strings.Contains(RenderReport(clean), "No dataset declarations") {
		t.Error("clean report drifted")
	}
}

func TestGateEngineConfigSeverity(t *testing.T) {
	advisory := engineConfig(recipes.DatasetSpec{Validation: recipes.DatasetValidationSpec{Severity: recipes.DatasetSeverityWarning}})
	if advisory.SeverityOverrides[datasetvalidate.RuleRequiredField] != datasetvalidate.SeverityWarning {
		t.Error("advisory severity not translated")
	}
	strict := engineConfig(recipes.DatasetSpec{})
	if len(strict.SeverityOverrides) != 0 {
		t.Error("default severity injected overrides")
	}
}
