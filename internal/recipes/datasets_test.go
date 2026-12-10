package recipes

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
)

// The tests in this file cover the v0.8 recipe dataset declarations
// (issue #156): loading, validation rejections, merge precedence and the
// contract-schema translation.

const datasetsRecipe = `
schema: 0.6.0
id: standings-recap
title: Standings Recap
version: 1.0.0
inputs:
  - name: week
    type: week
    required: true
datasets:
  - id: division-standings
    title: Division standings
    description: one row per division team
    fields:
      - key: team
        type: string
        label: Team
        required: true
        unique: true
      - key: wins
        type: number
        required: true
      - key: clinched
        type: bool
      - key: tags
        type: list
        item_type: string
    unique_keys:
      - [team, wins]
    cardinality:
      mode: minimum
      count: 4
    completeness:
      min_sources_per_row: 1
    order_by:
      field: wins
      direction: desc
    group_by: clinched
    validation:
      severity: warning
    output_unit:
      role: standings
      required: true
blueprint:
  missing_policy: warn
  units:
    - role: intro
      title: "Week {week} in review"
      required: true
    - role: standings
      title: "Standings"
      required: true
`

func TestDatasetRecipeLoads(t *testing.T) {
	root := writeTree(t, "javi", map[string]string{
		"common/recipes/standings-recap.yaml": datasetsRecipe,
	})
	l, err := NewLoader(root)
	if err != nil {
		t.Fatal(err)
	}
	res, err := l.Resolve("standings-recap", "")
	if err != nil {
		t.Fatalf("recipe with datasets rejected: %v", err)
	}
	if len(res.Recipe.Datasets) != 1 {
		t.Fatalf("datasets = %d", len(res.Recipe.Datasets))
	}
	ds := res.Recipe.Datasets[0]
	if ds.ID != "division-standings" || ds.GroupBy != "clinched" {
		t.Fatalf("dataset drifted: %+v", ds)
	}
	if ds.Validation.Severity != DatasetSeverityWarning {
		t.Errorf("severity = %q", ds.Validation.Severity)
	}
	if ds.OutputUnit == nil || ds.OutputUnit.Role != "standings" {
		t.Errorf("output unit drifted: %+v", ds.OutputUnit)
	}
	// The hash covers the declarations: changing them must change the hash.
	if res.Hash == "" {
		t.Error("empty recipe hash")
	}
}

func TestDatasetRecipeBackwardCompatible(t *testing.T) {
	// A recipe without datasets keeps validating exactly as before.
	root := writeTree(t, "javi", map[string]string{
		"common/recipes/afc-east-weekly.yaml": validCommonRecipe,
		"common/examples/afc-east-weekly.md":  "# Example\n",
	})
	l, err := NewLoader(root)
	if err != nil {
		t.Fatal(err)
	}
	res, err := l.Resolve("afc-east-weekly", "")
	if err != nil {
		t.Fatalf("legacy recipe rejected: %v", err)
	}
	if len(res.Recipe.Datasets) != 0 {
		t.Errorf("unexpected datasets: %+v", res.Recipe.Datasets)
	}
}

func TestDatasetValidationRejects(t *testing.T) {
	base := func() *Recipe {
		return &Recipe{
			Schema: SchemaVersion,
			ID:     "standings-recap",
			Title:  "Standings Recap",
			Datasets: []DatasetSpec{{
				ID: "division-standings",
				Fields: []DatasetField{
					{Key: "team", Type: contracts.FieldTypeString, Required: true, Unique: true},
					{Key: "wins", Type: contracts.FieldTypeNumber},
					{Key: "tags", Type: contracts.FieldTypeList, ItemType: contracts.FieldTypeString},
				},
			}},
		}
	}
	cases := []struct {
		name     string
		nilInput bool
		mutate   func(*Recipe)
	}{
		{"nil", true, nil},
		{"too many datasets", false, func(r *Recipe) {
			for i := 0; i < MaxDatasets; i++ {
				r.Datasets = append(r.Datasets, base().Datasets[0])
			}
		}},
		{"bad dataset id", false, func(r *Recipe) { r.Datasets[0].ID = "Bad_ID" }},
		{"duplicate dataset id", false, func(r *Recipe) { r.Datasets = append(r.Datasets, r.Datasets[0]) }},
		{"no fields", false, func(r *Recipe) { r.Datasets[0].Fields = nil }},
		{"bad field key", false, func(r *Recipe) { r.Datasets[0].Fields[0].Key = "Team!" }},
		{"duplicate field key", false, func(r *Recipe) {
			r.Datasets[0].Fields = append(r.Datasets[0].Fields, DatasetField{Key: "team", Type: contracts.FieldTypeString})
		}},
		{"unknown field type", false, func(r *Recipe) { r.Datasets[0].Fields[0].Type = contracts.FieldType("graph") }},
		{"list without item type", false, func(r *Recipe) { r.Datasets[0].Fields[2].ItemType = "" }},
		{"nested list", false, func(r *Recipe) { r.Datasets[0].Fields[2].ItemType = contracts.FieldTypeList }},
		{"item type on scalar", false, func(r *Recipe) { r.Datasets[0].Fields[0].ItemType = contracts.FieldTypeString }},
		{"bad cardinality mode", false, func(r *Recipe) { r.Datasets[0].Cardinality.Mode = "approx" }},
		{"zero count", false, func(r *Recipe) { r.Datasets[0].Cardinality.Mode = "minimum" }},
		{"derived with count", false, func(r *Recipe) {
			r.Datasets[0].Cardinality = DatasetCardinality{Mode: CardinalityDerived, Count: 4}
			r.Datasets[0].GroupBy = "team"
		}},
		{"derived without group_by", false, func(r *Recipe) {
			r.Datasets[0].Cardinality = DatasetCardinality{Mode: CardinalityDerived}
		}},
		{"group_by on undeclared field", false, func(r *Recipe) { r.Datasets[0].GroupBy = "ghost" }},
		{"order_by on undeclared field", false, func(r *Recipe) {
			r.Datasets[0].OrderBy = &DatasetOrder{Field: "ghost"}
		}},
		{"order_by bad direction", false, func(r *Recipe) {
			r.Datasets[0].OrderBy = &DatasetOrder{Field: "wins", Direction: "sideways"}
		}},
		{"negative min sources", false, func(r *Recipe) {
			r.Datasets[0].Completeness = &DatasetCompleteness{MinSourcesPerRow: -1}
		}},
		{"min sources above ceiling", false, func(r *Recipe) {
			r.Datasets[0].Completeness = &DatasetCompleteness{MinSourcesPerRow: EngineMaxSources + 1}
		}},
		{"bad severity", false, func(r *Recipe) { r.Datasets[0].Validation.Severity = "fatal" }},
		{"bad output unit role", false, func(r *Recipe) {
			r.Datasets[0].OutputUnit = &DatasetOutputUnit{Role: "Standings"}
		}},
		{"unknown fields reference", false, func(r *Recipe) {
			r.Datasets[0].UniqueKeys = [][]string{{"ghost"}}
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
			var err error
			if r == nil {
				err = r.Validate()
			} else {
				err = r.Validate()
			}
			if err == nil {
				t.Fatalf("recipe accepted: %s", tc.name)
			}
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("error is not ErrInvalid: %v", err)
			}
		})
	}
}

func TestDatasetOutputUnitAgainstBlueprint(t *testing.T) {
	r := &Recipe{
		Schema: SchemaVersion,
		ID:     "standings-recap",
		Title:  "Standings Recap",
		Blueprint: &Blueprint{
			Units: []BlueprintUnit{{Role: "intro", Required: true}},
		},
		Datasets: []DatasetSpec{{
			ID:         "standings",
			Fields:     []DatasetField{{Key: "team", Type: contracts.FieldTypeString}},
			OutputUnit: &DatasetOutputUnit{Role: "standings"},
		}},
	}
	err := r.Validate()
	if err == nil || !strings.Contains(err.Error(), "blueprint unit role") {
		t.Fatalf("unknown output unit role accepted: %v", err)
	}
	r.Blueprint.Units = append(r.Blueprint.Units, BlueprintUnit{Role: "standings"})
	if err := r.Validate(); err != nil {
		t.Fatalf("matching output unit role rejected: %v", err)
	}
}

func TestDatasetToContractSchema(t *testing.T) {
	ds := DatasetSpec{
		ID:          "division-standings",
		Title:       "Division standings",
		Description: "one row per division team",
		Fields: []DatasetField{
			{Key: "team", Type: contracts.FieldTypeString, Required: true, Unique: true},
			{Key: "wins", Type: contracts.FieldTypeNumber},
		},
		UniqueKeys:  [][]string{{"team"}},
		Cardinality: DatasetCardinality{Mode: "minimum", Count: 4},
	}
	schema, err := ds.ToContractSchema("standings-recap", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if schema.ID != "division-standings" || schema.SchemaVersion != contracts.SchemaVersion {
		t.Fatalf("identity drifted: %+v", schema)
	}
	if schema.Owner == nil || schema.Owner.RecipeID != "standings-recap" {
		t.Fatalf("owner drifted: %+v", schema.Owner)
	}
	if schema.RowCardinality == nil || schema.RowCardinality.Mode != contracts.CardinalityMinimum || schema.RowCardinality.Count != 4 {
		t.Fatalf("cardinality drifted: %+v", schema.RowCardinality)
	}
	if err := schema.Validate(); err != nil {
		t.Fatalf("translated schema invalid: %v", err)
	}
	// derived cardinality maps to no contract cardinality
	ds.Cardinality = DatasetCardinality{Mode: CardinalityDerived}
	schema, err = ds.ToContractSchema("standings-recap", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if schema.RowCardinality != nil {
		t.Errorf("derived cardinality leaked into the contract: %+v", schema.RowCardinality)
	}
	if _, err := (*DatasetSpec)(nil).ToContractSchema("x", time.Now()); err == nil {
		t.Error("nil spec accepted")
	}
}

func TestDatasetsMergeByAuthorID(t *testing.T) {
	common := `
schema: 0.6.0
id: standings-recap
title: Standings Recap
datasets:
  - id: division-standings
    fields:
      - key: team
        type: string
        unique: true
  - id: schedule
    fields:
      - key: week
        type: number
`
	author := `
schema: 0.6.0
id: standings-recap
datasets:
  - id: division-standings
    fields:
      - key: team
        type: string
        required: true
      - key: wins
        type: number
`
	root := writeTree(t, "javi", map[string]string{
		"common/recipes/standings-recap.yaml":       common,
		"authors/javi/recipes/standings-recap.yaml": author,
	})
	l, err := NewLoader(root)
	if err != nil {
		t.Fatal(err)
	}
	res, err := l.Resolve("standings-recap", "javi")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Recipe.Datasets) != 2 {
		t.Fatalf("datasets = %d, want 2 (merged by id + kept common-only)", len(res.Recipe.Datasets))
	}
	byID := map[string]DatasetSpec{}
	for _, ds := range res.Recipe.Datasets {
		byID[ds.ID] = ds
	}
	merged := byID["division-standings"]
	if len(merged.Fields) != 2 {
		t.Fatalf("author override did not replace by id: %+v", merged.Fields)
	}
	if !merged.Fields[0].Required {
		t.Errorf("author field not applied: %+v", merged.Fields[0])
	}
	if _, ok := byID["schedule"]; !ok {
		t.Error("common-only dataset dropped by the merge")
	}
}
