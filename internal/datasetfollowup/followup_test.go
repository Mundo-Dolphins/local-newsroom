package datasetfollowup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetextract"
	"github.com/Mundo-Dolphins/local-newsroom/internal/datasetvalidate"
)

func ptr[T any](v T) *T { return &v }

var fixedNow = time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)

// fakeExtractor serves canned datasets per call, optionally failing.
type fakeExtractor struct {
	datasets []*contracts.Dataset
	err      error
	calls    int
	lastIn   datasetextract.Input
}

func (f *fakeExtractor) Extract(_ context.Context, in datasetextract.Input) (*datasetextract.Result, error) {
	f.lastIn = in
	if f.err != nil {
		return nil, f.err
	}
	ds := f.datasets[min(f.calls, len(f.datasets)-1)]
	f.calls++
	return &datasetextract.Result{Dataset: ds}, nil
}

// fakeGatherer returns canned evidence per call, optionally failing.
type fakeGatherer struct {
	batches []GatheredEvidence
	err     error
	calls   int
	lastQs  []FollowUpQuery
}

func (g *fakeGatherer) Gather(_ context.Context, qs []FollowUpQuery) (GatheredEvidence, error) {
	g.lastQs = qs
	if g.err != nil {
		return GatheredEvidence{}, g.err
	}
	batch := g.batches[min(g.calls, len(g.batches)-1)]
	g.calls++
	return batch, nil
}

func testSchema() *contracts.DatasetSchema {
	s := &contracts.DatasetSchema{
		SchemaVersion: contracts.SchemaVersion,
		ID:            "squad",
		Title:         "Squad",
		Fields: []contracts.FieldDefinition{
			{Key: "name", Type: contracts.FieldTypeString, Required: true},
			{Key: "position", Type: contracts.FieldTypeString, Required: true},
		},
		RowCardinality: &contracts.Cardinality{Mode: contracts.CardinalityMinimum, Count: 2},
		CreatedAt:      fixedNow,
		UpdatedAt:      fixedNow,
	}
	s.StableID = contracts.DeriveSchemaID(s)
	return s
}

func datasetWithRows(rows ...contracts.DatasetRow) *contracts.Dataset {
	d := &contracts.Dataset{
		SchemaID:      "squad",
		SchemaVersion: contracts.SchemaVersion,
		Title:         "Squad",
		Rows:          rows,
		GeneratedAt:   fixedNow,
	}
	d.StableID = contracts.DeriveDatasetID(d)
	return d
}

func playerRow(rowID, name, position string) contracts.DatasetRow {
	return contracts.DatasetRow{
		RowID: rowID,
		Values: map[string]contracts.FieldValue{
			"name":     {State: contracts.FieldValueStatePresent, Text: ptr(name), SourceIDs: []string{"src-1"}},
			"position": {State: contracts.FieldValueStatePresent, Text: ptr(position), SourceIDs: []string{"src-1"}},
		},
		SourceIDs: []string{"src-1"},
	}
}

// incompleteDataset fails validation two ways: a required field left
// unknown and one row short of the minimum cardinality.
func incompleteDataset() *contracts.Dataset {
	return datasetWithRows(contracts.DatasetRow{
		RowID: "r1",
		Values: map[string]contracts.FieldValue{
			"name":     {State: contracts.FieldValueStatePresent, Text: ptr("Ada"), SourceIDs: []string{"src-1"}},
			"position": {State: contracts.FieldValueStateUnknown},
		},
		SourceIDs: []string{"src-1"},
	})
}

func completeDataset() *contracts.Dataset {
	return datasetWithRows(playerRow("r1", "Ada", "forward"), playerRow("r2", "Bea", "guard"))
}

func baseClaims() []datasetextract.EvidenceClaim {
	return []datasetextract.EvidenceClaim{
		{ID: "claim-1", Statement: "Ada is on the squad", SourceIDs: []string{"src-1"}},
	}
}

func baseSources() []datasetextract.EvidenceSource {
	return []datasetextract.EvidenceSource{{ID: "src-1", Title: "Bulletin"}}
}

func TestRunPassedDatasetStopsImmediately(t *testing.T) {
	ex := &fakeExtractor{datasets: []*contracts.Dataset{completeDataset()}}
	g := &fakeGatherer{batches: []GatheredEvidence{{}}}
	e := &Engine{Extractor: ex, Gatherer: g}
	res, err := e.Run(context.Background(), Input{
		Schema: testSchema(), Topic: "Squad", Dataset: completeDataset(),
		Claims: baseClaims(), Sources: baseSources(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopPassed || res.Attempts != 0 || len(res.Queries) > 0 {
		t.Errorf("clean dataset triggered work: %+v", res)
	}
	if g.calls != 0 {
		t.Error("gatherer called for a clean dataset")
	}
}

func TestRunMissingFieldTriggersTargetedFollowUp(t *testing.T) {
	fixed := datasetWithRows(playerRow("r1", "Ada", "forward"), playerRow("r2", "Bea", "guard"))
	ex := &fakeExtractor{datasets: []*contracts.Dataset{fixed}}
	g := &fakeGatherer{batches: []GatheredEvidence{{
		Claims:  []datasetextract.EvidenceClaim{{ID: "claim-2", Statement: "Bea joined; Ada plays forward", SourceIDs: []string{"src-2"}}},
		Sources: []datasetextract.EvidenceSource{{ID: "src-2", Title: "Report"}},
	}}}
	e := &Engine{Extractor: ex, Gatherer: g}
	res, err := e.Run(context.Background(), Input{
		Schema: testSchema(), Topic: "Squad", Dataset: incompleteDataset(),
		Claims: baseClaims(), Sources: baseSources(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopPassed || res.Attempts != 1 {
		t.Fatalf("loop stopped early: stop=%q attempts=%d", res.Stop, res.Attempts)
	}
	// Both gap kinds surface and drive targeted queries.
	kinds := map[string]bool{}
	for _, gap := range res.Gaps {
		kinds[gap.Kind] = true
	}
	if !kinds[GapField] || !kinds[GapRows] {
		t.Errorf("expected field and rows gaps, got %+v", res.Gaps)
	}
	if len(res.Queries) < 2 {
		t.Errorf("expected a query per gap, got %+v", res.Queries)
	}
	for _, q := range res.Queries {
		if q.Purpose == GapField && !strings.Contains(q.Query, "position") {
			t.Errorf("field query not targeted: %q", q.Query)
		}
	}
	// The merged evidence base reaches the re-extraction.
	if len(ex.lastIn.Claims) != 2 || len(ex.lastIn.Sources) != 2 {
		t.Errorf("evidence not merged: claims=%d sources=%d", len(ex.lastIn.Claims), len(ex.lastIn.Sources))
	}
	if res.Final.StableID == res.Initial.StableID {
		t.Error("final dataset unchanged")
	}
}

func TestRunBoundedNoEndlessRetries(t *testing.T) {
	// The extractor can never resolve the gaps: the loop must stop without
	// repeating the same query and without endless retries.
	stuck := incompleteDataset()
	ex := &fakeExtractor{datasets: []*contracts.Dataset{stuck}}
	g := &fakeGatherer{batches: []GatheredEvidence{{
		Claims:  []datasetextract.EvidenceClaim{{ID: "c2", Statement: "x"}},
		Sources: []datasetextract.EvidenceSource{{ID: "s2"}},
	}}}
	e := &Engine{Extractor: ex, Gatherer: g, MaxAttempts: 5}
	res, err := e.Run(context.Background(), Input{
		Schema: testSchema(), Topic: "Squad", Dataset: incompleteDataset(),
		Claims: baseClaims(), Sources: baseSources(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopNoNewQueries || res.Attempts != 1 {
		t.Errorf("loop not bounded: stop=%q attempts=%d", res.Stop, res.Attempts)
	}
	seen := map[string]bool{}
	for _, q := range res.Queries {
		if seen[q.Fingerprint] {
			t.Errorf("query %q repeated across attempts", q.Fingerprint)
		}
		seen[q.Fingerprint] = true
	}
	if g.lastQs == nil || len(g.lastQs) != len(res.Queries) {
		t.Error("gatherer did not receive the planned queries")
	}
}

func TestRunAttemptsBudget(t *testing.T) {
	// Gaps change each round (fingerprints differ), so the attempt budget
	// is the binding bound.
	round1 := datasetWithRows(contracts.DatasetRow{
		RowID:     "r1",
		Values:    map[string]contracts.FieldValue{"name": {State: contracts.FieldValueStatePresent, Text: ptr("Ada"), SourceIDs: []string{"src-1"}}},
		SourceIDs: []string{"src-1"},
	})
	// Round A: two rows, both missing the required position.
	roundA := datasetWithRows(
		contracts.DatasetRow{
			RowID:     "r1",
			Values:    map[string]contracts.FieldValue{"name": {State: contracts.FieldValueStatePresent, Text: ptr("Ada"), SourceIDs: []string{"src-1"}}},
			SourceIDs: []string{"src-1"},
		},
		contracts.DatasetRow{
			RowID:     "r2",
			Values:    map[string]contracts.FieldValue{"name": {State: contracts.FieldValueStatePresent, Text: ptr("Bea"), SourceIDs: []string{"src-1"}}},
			SourceIDs: []string{"src-1"},
		},
	)
	// Round B: positions fixed, but a new unknown required name appears —
	// the gap fingerprints change, so the loop keeps pursuing until the
	// attempt budget runs out.
	roundB := datasetWithRows(
		contracts.DatasetRow{
			RowID: "r1",
			Values: map[string]contracts.FieldValue{
				"name":     {State: contracts.FieldValueStatePresent, Text: ptr("Ada"), SourceIDs: []string{"src-1"}},
				"position": {State: contracts.FieldValueStatePresent, Text: ptr("forward"), SourceIDs: []string{"src-1"}},
			},
			SourceIDs: []string{"src-1"},
		},
		contracts.DatasetRow{
			RowID:     "r2",
			Values:    map[string]contracts.FieldValue{"name": {State: contracts.FieldValueStateUnknown}},
			SourceIDs: []string{"src-1"},
		},
	)
	ex := &fakeExtractor{datasets: []*contracts.Dataset{roundA, roundB}}
	g := &fakeGatherer{batches: []GatheredEvidence{{}}}
	e := &Engine{Extractor: ex, Gatherer: g, MaxAttempts: 2}
	res, err := e.Run(context.Background(), Input{
		Schema: testSchema(), Topic: "Squad", Dataset: round1,
		Claims: baseClaims(), Sources: baseSources(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopAttempts || res.Attempts != 2 {
		t.Errorf("attempts budget not enforced: stop=%q attempts=%d", res.Stop, res.Attempts)
	}
}

func TestRunWarnStopsWithoutResearch(t *testing.T) {
	// Two complete rows: the only finding is an advisory group warning,
	// which must never trigger research.
	d := datasetWithRows(playerRow("r1", "Ada", "forward"), playerRow("r2", "Bea", "guard"))
	schema := testSchema()
	schema.RowCardinality = nil
	schema.StableID = contracts.DeriveSchemaID(schema)
	g := &fakeGatherer{batches: []GatheredEvidence{{}}}
	e := &Engine{Extractor: &fakeExtractor{datasets: []*contracts.Dataset{d}}, Gatherer: g}
	res, err := e.Run(context.Background(), Input{
		Schema: schema, Topic: "Squad", Dataset: d,
		Claims: baseClaims(), Sources: baseSources(),
		Config: datasetvalidate.Config{
			Groups: []datasetvalidate.GroupRule{{Field: "name", Value: "Ghost", MinRows: 1}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopAdvisory || g.calls != 0 || res.Attempts != 0 {
		t.Errorf("advisory-only result triggered research: stop=%q gather calls=%d attempts=%d", res.Stop, g.calls, res.Attempts)
	}
}

func TestRunGatherFailureDegradesGracefully(t *testing.T) {
	ex := &fakeExtractor{datasets: []*contracts.Dataset{incompleteDataset()}}
	g := &fakeGatherer{err: errors.New("network down")}
	e := &Engine{Extractor: ex, Gatherer: g}
	res, err := e.Run(context.Background(), Input{
		Schema: testSchema(), Topic: "Squad", Dataset: incompleteDataset(),
		Claims: baseClaims(), Sources: baseSources(),
	})
	if err != nil {
		t.Fatalf("loop must not fail the run on gather errors: %v", err)
	}
	if res.Stop != StopGatherFailed || res.Final != res.Initial {
		t.Errorf("graceful degradation broken: stop=%q", res.Stop)
	}
}

func TestRunExtractFailureDegradesGracefully(t *testing.T) {
	ex := &fakeExtractor{err: errors.New("refused")}
	g := &fakeGatherer{batches: []GatheredEvidence{{}}}
	e := &Engine{Extractor: ex, Gatherer: g}
	res, err := e.Run(context.Background(), Input{
		Schema: testSchema(), Topic: "Squad", Dataset: incompleteDataset(),
		Claims: baseClaims(), Sources: baseSources(),
	})
	if err != nil {
		t.Fatalf("loop must not fail the run on extraction refusals: %v", err)
	}
	if res.Stop != StopExtractFailed || res.Final != res.Initial {
		t.Errorf("graceful degradation broken: stop=%q", res.Stop)
	}
}

func TestRunGroupGapTriggersFollowUp(t *testing.T) {
	d := datasetWithRows(playerRow("r1", "Ada", "forward"))
	fixed := datasetWithRows(playerRow("r1", "Ada", "forward"), playerRow("r2", "Cora", "guard"))
	ex := &fakeExtractor{datasets: []*contracts.Dataset{fixed}}
	g := &fakeGatherer{batches: []GatheredEvidence{{
		Claims:  []datasetextract.EvidenceClaim{{ID: "claim-9", Statement: "Cora is in", SourceIDs: []string{"src-1"}}},
		Sources: []datasetextract.EvidenceSource{{ID: "src-1"}},
	}}}
	schema := testSchema()
	schema.RowCardinality = nil // no cardinality gap; only the group gap
	schema.StableID = contracts.DeriveSchemaID(schema)
	e := &Engine{Extractor: ex, Gatherer: g}
	res, err := e.Run(context.Background(), Input{
		Schema: schema, Topic: "Squad", Dataset: d,
		Claims: baseClaims(), Sources: baseSources(),
		Config: datasetvalidate.Config{
			Groups:            []datasetvalidate.GroupRule{{Field: "name", Value: "Cora", MinRows: 1}},
			SeverityOverrides: map[string]string{datasetvalidate.RuleGroupMembership: datasetvalidate.SeverityError},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopPassed || res.Attempts != 1 {
		t.Fatalf("group gap not resolved: stop=%q attempts=%d", res.Stop, res.Attempts)
	}
	if len(res.Gaps) == 0 || res.Gaps[0].Kind != GapGroup {
		t.Errorf("expected a group gap, got %+v", res.Gaps)
	}
	if !strings.Contains(res.Queries[0].Query, "Cora") {
		t.Errorf("query not targeted: %q", res.Queries[0].Query)
	}
}

func TestPersistDatasetArtifacts(t *testing.T) {
	dir := t.TempDir()
	d := completeDataset()
	ip, err := PersistDataset(d, dir, "initial")
	if err != nil {
		t.Fatal(err)
	}
	fp, err := PersistDataset(d, dir, "final")
	if err != nil {
		t.Fatal(err)
	}
	if ip == fp {
		t.Error("initial and final artifacts collide")
	}
	for _, p := range []string{ip, fp} {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var got contracts.Dataset
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if got.StableID != d.StableID {
			t.Errorf("artifact drifted: %+v", got)
		}
	}
	if _, err := PersistDataset(nil, dir, "x"); err == nil {
		t.Error("nil dataset persisted")
	}
	if _, err := PersistDataset(d, "", "x"); err == nil {
		t.Error("empty dir accepted")
	}
	if _, err := PersistDataset(d, dir, ""); err == nil {
		t.Error("empty name accepted")
	}
}

func TestRunValidatesInputs(t *testing.T) {
	g := &fakeGatherer{batches: []GatheredEvidence{{}}}
	if _, err := (&Engine{}).Run(context.Background(), Input{}); err == nil {
		t.Error("nil extractor accepted")
	}
	if _, err := (&Engine{Extractor: &fakeExtractor{}}).Run(context.Background(), Input{}); err == nil {
		t.Error("nil gatherer accepted")
	}
	e := &Engine{Extractor: &fakeExtractor{datasets: []*contracts.Dataset{completeDataset()}}, Gatherer: g}
	if _, err := e.Run(context.Background(), Input{}); err == nil {
		t.Error("nil schema/dataset accepted")
	}
}
