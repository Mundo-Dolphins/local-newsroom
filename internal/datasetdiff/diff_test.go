package datasetdiff

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
)

var testNow = time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)

func str(s string) *string   { return &s }
func num(f float64) *float64 { return &f }
func boolean(b bool) *bool   { return &b }

func field(text string, srcs ...string) contracts.FieldValue {
	v := contracts.FieldValue{State: contracts.FieldValueStatePresent, Text: str(text)}
	v.SourceIDs = append([]string(nil), srcs...)
	return v
}

func numberField(f float64, srcs ...string) contracts.FieldValue {
	v := contracts.FieldValue{State: contracts.FieldValueStatePresent, Number: num(f)}
	v.SourceIDs = append([]string(nil), srcs...)
	return v
}

func dataset(rows ...contracts.DatasetRow) *contracts.Dataset {
	return &contracts.Dataset{
		StableID:      contracts.DeriveDatasetID(&contracts.Dataset{SchemaID: "schema-x", Rows: rows}),
		SchemaID:      "schema-x",
		SchemaVersion: contracts.SchemaVersion,
		Title:         "Weekly workouts",
		Rows:          rows,
		GeneratedAt:   testNow,
	}
}

func row(id string, values map[string]contracts.FieldValue) contracts.DatasetRow {
	r := contracts.DatasetRow{RowID: id, Values: values}
	for _, v := range values {
		r.SourceIDs = append(r.SourceIDs, v.SourceIDs...)
	}
	return r
}

func sampleDatasets() (*contracts.Dataset, *contracts.Dataset) {
	prev := dataset(
		row("r1", map[string]contracts.FieldValue{"player": field("Ada", "src-a"), "reps": numberField(10, "src-a")}),
		row("r2", map[string]contracts.FieldValue{"player": field("Bo", "src-b"), "reps": numberField(20, "src-b")}),
	)
	cur := dataset(
		row("r1b", map[string]contracts.FieldValue{"player": field("Ada", "src-a2"), "reps": numberField(12, "src-a2")}),
		row("r3", map[string]contracts.FieldValue{"player": field("Cy", "src-c"), "reps": numberField(30, "src-c")}),
	)
	return cur, prev
}

func TestCompareAddedRemovedChanged(t *testing.T) {
	cur, prev := sampleDatasets()
	d, err := Compare(Input{Current: cur, Previous: prev, KeyFields: []string{"player"}, TimeNow: func() time.Time { return testNow }})
	if err != nil {
		t.Fatal(err)
	}
	if d.Added != 1 || d.Removed != 1 || d.Changed != 1 || d.Unchanged != 0 {
		t.Errorf("counts = +%d -%d ~%d =%d", d.Added, d.Removed, d.Changed, d.Unchanged)
	}
	byKey := map[string]RowChange{}
	for _, rc := range d.Rows {
		byKey[rc.Key] = rc
	}
	ada := byKey["Ada"]
	if ada.Kind != RowChanged || ada.CurrentRowID != "r1b" || ada.PreviousRowID != "r1" {
		t.Errorf("Ada row = %+v", ada)
	}
	if len(ada.Fields) != 1 || ada.Fields[0].FieldKey != "reps" {
		t.Errorf("Ada fields = %+v", ada.Fields)
	} else {
		fc := ada.Fields[0]
		if fc.Delta == nil || *fc.Delta != 2 {
			t.Errorf("delta = %v", fc.Delta)
		}
		if len(fc.FromSourceIDs) != 1 || fc.FromSourceIDs[0] != "src-a" {
			t.Errorf("from provenance lost: %+v", fc.FromSourceIDs)
		}
		if len(fc.ToSourceIDs) != 1 || fc.ToSourceIDs[0] != "src-a2" {
			t.Errorf("to provenance lost: %+v", fc.ToSourceIDs)
		}
	}
	if byKey["Cy"].Kind != RowAdded || byKey["Bo"].Kind != RowRemoved {
		t.Errorf("added/removed wrong: %+v", d.Rows)
	}
	if !strings.HasPrefix(d.StableID, "dataset-diff-") || len(d.StableID) != len("dataset-diff-")+16 {
		t.Errorf("bad stable id %q", d.StableID)
	}
}

func TestCompareDeterministic(t *testing.T) {
	cur, prev := sampleDatasets()
	in := Input{Current: cur, Previous: prev, KeyFields: []string{"player"}, TimeNow: func() time.Time { return testNow }}
	d1, err := Compare(in)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := Compare(in)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(d1)
	b, _ := json.Marshal(d2)
	if string(a) != string(b) {
		t.Error("diff not deterministic")
	}
}

func TestCompareUnchangedRows(t *testing.T) {
	ds := dataset(
		row("r1", map[string]contracts.FieldValue{"player": field("Ada", "src-a")}),
		row("r2", map[string]contracts.FieldValue{"player": field("Bo", "src-b")}),
	)
	d, err := Compare(Input{Current: ds, Previous: ds, KeyFields: []string{"player"}, TimeNow: func() time.Time { return testNow }})
	if err != nil {
		t.Fatal(err)
	}
	if d.Unchanged != 2 || d.Changed != 0 {
		t.Errorf("counts = %d unchanged, %d changed", d.Unchanged, d.Changed)
	}
}

func TestCompareMissingKeysHandledExplicitly(t *testing.T) {
	prev := dataset(
		row("r1", map[string]contracts.FieldValue{"player": field("Ada", "src-a")}),
	)
	cur := dataset(
		row("rX", map[string]contracts.FieldValue{"reps": numberField(5, "src-x")}), // no player key
	)
	d, err := Compare(Input{Current: cur, Previous: prev, KeyFields: []string{"player"}, TimeNow: func() time.Time { return testNow }})
	if err != nil {
		t.Fatal(err)
	}
	// The key-less row appears as added under a sentinel key; nothing is
	// silently dropped.
	if d.Added != 1 || d.Removed != 1 {
		t.Errorf("counts = +%d -%d", d.Added, d.Removed)
	}
	found := false
	for _, rc := range d.Rows {
		if rc.Kind == RowAdded && strings.HasPrefix(rc.Key, "(missing-key:rX)") {
			found = true
		}
	}
	if !found {
		t.Errorf("key-less row not handled explicitly: %+v", d.Rows)
	}
}

func TestCompareStateChanges(t *testing.T) {
	prev := dataset(row("r1", map[string]contracts.FieldValue{"player": field("Ada", "src-a"), "reps": numberField(10, "src-a")}))
	cur := dataset(row("r1", map[string]contracts.FieldValue{"player": field("Ada", "src-a"), "reps": {State: contracts.FieldValueStateUnknown, Note: "gap"}}))
	d, err := Compare(Input{Current: cur, Previous: prev, KeyFields: []string{"player"}, TimeNow: func() time.Time { return testNow }})
	if err != nil {
		t.Fatal(err)
	}
	if d.Changed != 1 {
		t.Fatalf("state change not detected: %+v", d.Rows)
	}
	fc := d.Rows[0].Fields[0]
	if fc.FromState != contracts.FieldValueStatePresent || fc.ToState != contracts.FieldValueStateUnknown {
		t.Errorf("states = %s -> %s", fc.FromState, fc.ToState)
	}
	if fc.Delta != nil {
		t.Error("delta computed without numbers")
	}
}

func TestCompareSchemaMismatchRejected(t *testing.T) {
	prev := dataset()
	cur := dataset()
	cur.SchemaID = "schema-y"
	if _, err := Compare(Input{Current: cur, Previous: prev, KeyFields: []string{"player"}}); err == nil || !strings.Contains(err.Error(), "not comparable") {
		t.Errorf("schema mismatch accepted: %v", err)
	}
}

func TestCompareValidation(t *testing.T) {
	ds := dataset()
	cases := []struct {
		name string
		in   Input
		want string
	}{
		{"nil current", Input{Previous: ds, KeyFields: []string{"player"}}, "required"},
		{"nil previous", Input{Current: ds, KeyFields: []string{"player"}}, "required"},
		{"no keys", Input{Current: ds, Previous: ds}, "key fields"},
		{"too many keys", Input{Current: ds, Previous: ds, KeyFields: make([]string, MaxKeyFields+1)}, "key fields"},
		{"empty key", Input{Current: ds, Previous: ds, KeyFields: []string{" "}}, "empty key field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Compare(tc.in); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestPersistDiffRoundTrip(t *testing.T) {
	cur, prev := sampleDatasets()
	d, err := Compare(Input{Current: cur, Previous: prev, KeyFields: []string{"player"}, TimeNow: func() time.Time { return testNow }})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path, err := PersistDiff(d, dir)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	back := &Diff{}
	if err := json.Unmarshal(data, back); err != nil {
		t.Fatal(err)
	}
	if back.StableID != d.StableID || back.Added != d.Added {
		t.Errorf("round trip mismatch: %+v", back)
	}
	if _, err := PersistDiff(nil, dir); err == nil {
		t.Error("nil diff persisted")
	}
	if _, err := PersistDiff(d, ""); err == nil {
		t.Error("empty dir persisted")
	}
	_ = filepath.Join(dir, "x")
}

func TestRenderValueKinds(t *testing.T) {
	date := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		v    contracts.FieldValue
		want string
	}{
		{contracts.FieldValue{State: contracts.FieldValueStateUnknown}, ""},
		{contracts.FieldValue{State: contracts.FieldValueStateEmpty}, ""},
		{contracts.FieldValue{State: contracts.FieldValueStatePresent, Text: str("x")}, "x"},
		{contracts.FieldValue{State: contracts.FieldValueStatePresent, Number: num(2.5)}, "2.5"},
		{contracts.FieldValue{State: contracts.FieldValueStatePresent, Boolean: boolean(false)}, "false"},
		{contracts.FieldValue{State: contracts.FieldValueStatePresent, Date: &date}, "2025-01-02"},
		{contracts.FieldValue{State: contracts.FieldValueStatePresent, Entity: &contracts.EntityValue{Kind: "player", Name: "Ada"}}, "player:Ada"},
		{contracts.FieldValue{State: contracts.FieldValueStatePresent, Ref: &contracts.RefValue{Kind: contracts.RefKindSource, ID: "s1"}}, "source:s1"},
		{contracts.FieldValue{State: contracts.FieldValueStatePresent, Items: []contracts.FieldValue{{State: contracts.FieldValueStatePresent, Text: str("a")}, {State: contracts.FieldValueStatePresent, Text: str("b")}}}, "a,b"},
	}
	for i, tc := range cases {
		v := tc.v
		if got := renderValue(&v); got != tc.want {
			t.Errorf("case %d: got %q want %q", i, got, tc.want)
		}
	}
}
