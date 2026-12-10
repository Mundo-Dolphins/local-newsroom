package datasetunits

import (
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
)

var fixedNow = time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

func strField(text, claim string) contracts.FieldValue {
	return contracts.FieldValue{State: contracts.FieldValueStatePresent, Text: ptr(text), ClaimIDs: []string{claim}}
}

func numField(n float64) contracts.FieldValue {
	return contracts.FieldValue{State: contracts.FieldValueStatePresent, Number: ptr(n)}
}

func playerRow(id, name string, pts float64, team string, claim string) contracts.DatasetRow {
	return contracts.DatasetRow{
		RowID: id,
		Values: map[string]contracts.FieldValue{
			"name":   strField(name, claim),
			"points": numField(pts),
			"team":   strField(team, claim),
		},
		ClaimIDs:  []string{claim},
		SourceIDs: []string{"src-1"},
	}
}

func testDataset() *contracts.Dataset {
	d := &contracts.Dataset{
		SchemaID:      "roster",
		SchemaVersion: contracts.SchemaVersion,
		Title:         "Roster",
		Topic:         "test",
		Rows: []contracts.DatasetRow{
			playerRow("row-001", "Zoe", 20, "North", "claim-1"),
			playerRow("row-002", "Ada", 35, "South", "claim-2"),
			playerRow("row-003", "Bea", 35, "North", "claim-3"),
		},
		GeneratedAt: fixedNow,
	}
	d.StableID = contracts.DeriveDatasetID(d)
	return d
}

func newMapper() *Mapper {
	m := New()
	m.TimeNow = func() time.Time { return fixedNow }
	return m
}

func rowSpec() Spec {
	return Spec{Role: "player-card", NameField: "name"}
}

func TestMapOneUnitPerRowDeterministic(t *testing.T) {
	in := PlanInput{RecipeID: "r", DatasetID: "ds-1", Dataset: testDataset(), Spec: rowSpec()}
	units, err := newMapper().Map(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 3 {
		t.Fatalf("expected 3 units, got %d", len(units))
	}
	for i, u := range units {
		if u.ID != "unit-"+string(rune('1'+i)) {
			t.Errorf("unit %d has non-deterministic ID %q", i, u.ID)
		}
		if u.Role != "player-card" || !u.Required {
			t.Errorf("unit %q drifted: %+v", u.ID, u)
		}
		if u.Entity == nil || u.Entity.Name == "" {
			t.Errorf("unit %q has no entity name", u.ID)
		}
		if u.Fields["points"] == "" || u.Fields["name"] == "" {
			t.Errorf("unit %q missing rendered fields: %+v", u.ID, u.Fields)
		}
	}
	// Second run: identical units (IDs, order, fields).
	units2, err := newMapper().Map(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(units2) != len(units) {
		t.Fatal("unit count drifted")
	}
	for i := range units {
		if units[i].ID != units2[i].ID || units[i].Title != units2[i].Title || units[i].Entity.Name != units2[i].Entity.Name {
			t.Errorf("units not deterministic at %d", i)
		}
	}
}

func TestMapNoHiddenRowLoss(t *testing.T) {
	// A row whose name field is unknown still produces a unit.
	d := testDataset()
	d.Rows[1].Values["name"] = contracts.FieldValue{State: contracts.FieldValueStateUnknown}
	units, err := newMapper().Map(PlanInput{RecipeID: "r", DatasetID: "ds-1", Dataset: d, Spec: rowSpec()})
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != len(d.Rows) {
		t.Errorf("row loss: %d units for %d rows", len(units), len(d.Rows))
	}
	if units[1].Entity.Name != "row-002" {
		t.Errorf("unknown-name entity should fall back to row ID: %q", units[1].Entity.Name)
	}
}

func TestMapOrderByField(t *testing.T) {
	spec := rowSpec()
	spec.OrderBy = &OrderSpec{Field: "points", Direction: "desc"}
	units, err := newMapper().Map(PlanInput{RecipeID: "r", DatasetID: "ds-1", Dataset: testDataset(), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, u := range units {
		names = append(names, u.Entity.Name)
	}
	if strings.Join(names, ",") != "Ada,Bea,Zoe" {
		t.Errorf("desc order drifted: %v", names)
	}

	spec.OrderBy.Direction = "asc"
	units, err = newMapper().Map(PlanInput{RecipeID: "r", DatasetID: "ds-1", Dataset: testDataset(), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	names = nil
	for _, u := range units {
		names = append(names, u.Entity.Name)
	}
	if strings.Join(names, ",") != "Zoe,Ada,Bea" {
		t.Errorf("asc order drifted: %v", names)
	}
}

func TestMapOrderByMissingValuesLast(t *testing.T) {
	d := testDataset()
	d.Rows[0].Values["points"] = contracts.FieldValue{State: contracts.FieldValueStateUnknown}
	spec := rowSpec()
	spec.OrderBy = &OrderSpec{Field: "points", Direction: "asc"}
	units, err := newMapper().Map(PlanInput{RecipeID: "r", DatasetID: "ds-1", Dataset: d, Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	if units[2].Entity.Name != "Zoe" {
		t.Errorf("missing value not sorted last: %q", units[2].Entity.Name)
	}
}

func TestMapGroupedUnits(t *testing.T) {
	spec := rowSpec()
	spec.GroupBy = "team"
	spec.Group = &GroupUnitSpec{Role: "standings"}
	units, err := newMapper().Map(PlanInput{RecipeID: "r", DatasetID: "ds-1", Dataset: testDataset(), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	// 3 row units + 2 group units, groups sorted by key.
	if len(units) != 5 {
		t.Fatalf("expected 5 units, got %d", len(units))
	}
	groups := units[3:]
	if groups[0].Entity.Name != "North" || groups[1].Entity.Name != "South" {
		t.Errorf("groups not sorted by key: %q, %q", groups[0].Entity.Name, groups[1].Entity.Name)
	}
	if groups[0].Fields["rows"] != "2" || !strings.Contains(groups[0].Fields["members"], "Zoe") {
		t.Errorf("group members drifted: %+v", groups[0].Fields)
	}
	if groups[0].Role != "standings" || groups[0].Entity.Kind != "team" {
		t.Errorf("group unit drifted: %+v", groups[0])
	}
}

func TestMapGroupedUnitsWithGroupOrder(t *testing.T) {
	spec := rowSpec()
	spec.GroupBy = "team"
	spec.Group = &GroupUnitSpec{Role: "standings", OrderBy: &OrderSpec{Field: "team", Direction: "desc"}}
	units, err := newMapper().Map(PlanInput{RecipeID: "r", DatasetID: "ds-1", Dataset: testDataset(), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	if units[3].Entity.Name != "South" {
		t.Errorf("desc group order drifted: %q", units[3].Entity.Name)
	}
}

func TestMapSummaryUnit(t *testing.T) {
	spec := rowSpec()
	spec.GroupBy = "team"
	spec.Group = &GroupUnitSpec{Role: "standings"}
	spec.Summary = &SummarySpec{Role: "roundup"}
	units, err := newMapper().Map(PlanInput{RecipeID: "r", DatasetID: "ds-1", Dataset: testDataset(), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	last := units[len(units)-1]
	if last.Role != "roundup" || last.Entity != nil {
		t.Errorf("summary unit drifted: %+v", last)
	}
	if last.Fields["rows"] != "3" || last.Fields["groups"] != "2" {
		t.Errorf("summary counts drifted: %+v", last.Fields)
	}
}

func TestMapProvenanceCarried(t *testing.T) {
	units, err := newMapper().Map(PlanInput{RecipeID: "r", DatasetID: "ds-1", Dataset: testDataset(), Spec: rowSpec()})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range units {
		if len(u.ClaimIDs) == 0 || len(u.SourceIDs) == 0 {
			t.Errorf("unit %q lost provenance: %+v", u.ID, u)
		}
	}
}

func TestBuildPlanValidatesAndIsDeterministic(t *testing.T) {
	in := PlanInput{RecipeID: "r", DatasetID: "ds-1", Dataset: testDataset(), Spec: rowSpec()}
	p1, err := newMapper().BuildPlan(in)
	if err != nil {
		t.Fatal(err)
	}
	if err := p1.Validate(); err != nil {
		t.Fatalf("mapped plan does not validate: %v", err)
	}
	p2, err := newMapper().BuildPlan(in)
	if err != nil {
		t.Fatal(err)
	}
	if p1.StableID != p2.StableID {
		t.Errorf("plan not deterministic: %q vs %q", p1.StableID, p2.StableID)
	}
	if !strings.HasPrefix(p1.StableID, "plan-") {
		t.Errorf("plan ID drifted: %q", p1.StableID)
	}
}

func TestMapRejectsBadInputs(t *testing.T) {
	d := testDataset()
	cases := []struct {
		name string
		in   PlanInput
	}{
		{"nil dataset", PlanInput{RecipeID: "r", Spec: rowSpec()}},
		{"no role", PlanInput{RecipeID: "r", Dataset: d, Spec: Spec{NameField: "name"}}},
		{"no name field", PlanInput{RecipeID: "r", Dataset: d, Spec: Spec{Role: "player-card"}}},
		{"grouping without group spec", PlanInput{RecipeID: "r", Dataset: d, Spec: Spec{Role: "player-card", NameField: "name", GroupBy: "team"}}},
		{"group without role", PlanInput{RecipeID: "r", Dataset: d, Spec: Spec{Role: "player-card", NameField: "name", GroupBy: "team", Group: &GroupUnitSpec{}}}},
	}
	for _, tc := range cases {
		if _, err := newMapper().Map(tc.in); err == nil {
			t.Errorf("%s accepted", tc.name)
		}
	}
	if _, err := newMapper().BuildPlan(PlanInput{Spec: rowSpec()}); err == nil {
		t.Error("BuildPlan accepted empty recipe ID")
	}
}

func TestMapOversizedDatasetRefused(t *testing.T) {
	d := testDataset()
	// MaxPlanUnits units: pad the dataset beyond the bound.
	d.Rows = make([]contracts.DatasetRow, contracts.MaxPlanUnits+1)
	for i := range d.Rows {
		d.Rows[i] = playerRow("row-x", "n", 1, "t", "claim-1")
	}
	if _, err := newMapper().Map(PlanInput{RecipeID: "r", DatasetID: "ds", Dataset: d, Spec: rowSpec()}); err == nil {
		t.Error("oversized mapping accepted")
	}
}
