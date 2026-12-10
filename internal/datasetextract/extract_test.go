package datasetextract

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/llm"
)

// fakeClient returns a canned response (or an error).
type fakeClient struct {
	content string
	err     error
	lastReq llm.Request
}

func (f *fakeClient) Complete(_ context.Context, req llm.Request) (llm.Response, error) {
	f.lastReq = req
	if f.err != nil {
		return llm.Response{}, f.err
	}
	return llm.Response{Content: f.content}, nil
}

var fixedNow = time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)

func testSchema() *contracts.DatasetSchema {
	s := &contracts.DatasetSchema{
		SchemaVersion: contracts.SchemaVersion,
		ID:            "workout-roster",
		Title:         "Workout roster",
		Fields: []contracts.FieldDefinition{
			{Key: "name", Type: contracts.FieldTypeString, Required: true, Unique: true},
			{Key: "sessions", Type: contracts.FieldTypeNumber},
			{Key: "verified", Type: contracts.FieldTypeBool},
			{Key: "first_seen", Type: contracts.FieldTypeDate},
			{Key: "tags", Type: contracts.FieldTypeList, ItemType: contracts.FieldTypeString},
			{Key: "club", Type: contracts.FieldTypeEntity},
			{Key: "announcement", Type: contracts.FieldTypeRef},
		},
		CreatedAt: fixedNow,
		UpdatedAt: fixedNow,
	}
	s.StableID = contracts.DeriveSchemaID(s)
	return s
}

func testInput(response string) Input {
	return Input{
		Schema:          testSchema(),
		Topic:           "Local workout league",
		InputResearchID: "dossier-1",
		Claims: []EvidenceClaim{
			{ID: "claim-1", Statement: "Ada trains three sessions per week", SourceIDs: []string{"src-1"}},
			{ID: "claim-2", Statement: "Ada joined Springfield FC", SourceIDs: []string{"src-1"}},
			{ID: "claim-3", Statement: "Bea is unverified", Unsupported: true},
		},
		Sources: []EvidenceSource{
			{ID: "src-1", Title: "Club bulletin", URL: "https://example.com/bulletin"},
			{ID: "src-2", Title: "League report"},
		},
	}
}

func newExtracter(t *testing.T, content string) (*Extracter, *fakeClient) {
	t.Helper()
	c := &fakeClient{content: content}
	ex, err := New(c, "test-model", ClientConfig{TimeNow: func() time.Time { return fixedNow }})
	if err != nil {
		t.Fatal(err)
	}
	return ex, c
}

const fullResponse = `{
  "rows": [
    {
      "row_id": "row-ada",
      "source_ids": ["src-1"],
      "values": {
        "name": {"state": "present", "value": "Ada", "source_ids": ["src-1"], "claim_ids": ["claim-1"]},
        "sessions": {"state": "present", "value": 3, "claim_ids": ["claim-1"]},
        "verified": {"state": "present", "value": false, "source_ids": ["src-1"]},
        "first_seen": {"state": "present", "value": "2025-02-01", "source_ids": ["src-1"]},
        "tags": {"state": "present", "value": [{"state": "present", "value": "midfield", "source_ids": ["src-1"]}], "source_ids": ["src-1"]},
        "club": {"state": "present", "value": {"kind": "club", "name": "Springfield FC"}, "claim_ids": ["claim-2"]},
        "announcement": {"state": "unknown"}
      }
    },
    {
      "row_id": "row-bea",
      "values": {
        "name": {"state": "present", "value": "Bea", "claim_ids": ["claim-3"]},
        "sessions": {"state": "unknown", "note": "no source reported sessions"},
        "verified": {"state": "empty"},
        "first_seen": {"state": "empty"},
        "tags": {"state": "empty"},
        "club": {"state": "empty"},
        "announcement": {"state": "empty"}
      }
    }
  ]
}`

func TestExtractFixtureResearch(t *testing.T) {
	ex, _ := newExtracter(t, fullResponse)
	res, err := ex.Extract(context.Background(), testInput(fullResponse))
	if err != nil {
		t.Fatalf("fixture extraction failed: %v", err)
	}
	ds := res.Dataset
	if ds.SchemaID != "workout-roster" || ds.SchemaVersion != contracts.SchemaVersion {
		t.Errorf("schema binding drifted: %+v", ds)
	}
	if ds.InputResearchID != "dossier-1" || ds.Topic != "Local workout league" {
		t.Errorf("provenance back-reference drifted: %+v", ds)
	}
	if !ds.GeneratedAt.Equal(fixedNow) {
		t.Errorf("generated_at drifted: %v", ds.GeneratedAt)
	}
	if ds.StableID == "" || ds.StableID != contracts.DeriveDatasetID(ds) {
		t.Errorf("stable ID not derived: %q", ds.StableID)
	}
	if res.RawResponse != fullResponse {
		t.Error("raw response not preserved for audit")
	}

	ada := ds.Rows[0]
	name := ada.Values["name"]
	if name.State != contracts.FieldValueStatePresent || name.Text == nil || *name.Text != "Ada" {
		t.Fatalf("name drifted: %+v", name)
	}
	if len(name.SourceIDs) != 1 || name.SourceIDs[0] != "src-1" || len(name.ClaimIDs) != 1 || name.ClaimIDs[0] != "claim-1" {
		t.Errorf("per-field provenance drifted: %+v", name)
	}
	// present false survives distinctly from unknown/empty
	if v := ada.Values["verified"]; v.State != contracts.FieldValueStatePresent || v.Boolean == nil || *v.Boolean {
		t.Errorf("present false drifted: %+v", v)
	}
	// deterministic date normalization to UTC midnight
	if d := ada.Values["first_seen"]; d.Date == nil || d.Date.UTC().Format("2006-01-02") != "2025-02-01" {
		t.Errorf("date drifted: %+v", d)
	}
	// list items keep their own provenance
	tags := ada.Values["tags"]
	if len(tags.Items) != 1 || tags.Items[0].Text == nil || *tags.Items[0].Text != "midfield" {
		t.Errorf("list drifted: %+v", tags)
	}
	if ent := ada.Values["club"]; ent.Entity == nil || ent.Entity.Name != "Springfield FC" {
		t.Errorf("entity drifted: %+v", ent)
	}
	// row-level provenance unions the field-level sources
	if len(ada.SourceIDs) == 0 {
		t.Errorf("row provenance empty: %+v", ada)
	}

	bea := ds.Rows[1]
	for key, want := range map[string]contracts.FieldValueState{
		"sessions":     contracts.FieldValueStateUnknown,
		"verified":     contracts.FieldValueStateEmpty,
		"first_seen":   contracts.FieldValueStateEmpty,
		"tags":         contracts.FieldValueStateEmpty,
		"club":         contracts.FieldValueStateEmpty,
		"announcement": contracts.FieldValueStateEmpty,
	} {
		if got := bea.Values[key]; got.State != want {
			t.Errorf("row-bea %s: state %q, want %q", key, got.State, want)
		}
	}
	if err := ds.Validate(); err != nil {
		t.Errorf("extracted dataset does not validate: %v", err)
	}
}

func TestExtractPromptContainsSchemaAndEvidence(t *testing.T) {
	ex, c := newExtracter(t, fullResponse)
	in := testInput(fullResponse)
	if _, err := ex.Extract(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"claim-1", "src-1", "workout-roster", "Local workout league", "UNVERIFIED"} {
		if !strings.Contains(c.lastReq.UserPrompt, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
	if strings.TrimSpace(c.lastReq.SystemPrompt) == "" {
		t.Error("empty system prompt")
	}
	if c.lastReq.Model != "test-model" {
		t.Errorf("model = %q", c.lastReq.Model)
	}
}

func TestExtractMaterializesMissingFieldsAsUnknown(t *testing.T) {
	response := `{"rows": [{"row_id": "r1", "source_ids": ["src-1"], "values": {
		"name": {"state": "present", "value": "Ada", "source_ids": ["src-1"]}
	}}]}`
	ex, _ := newExtracter(t, response)
	res, err := ex.Extract(context.Background(), testInput(response))
	if err != nil {
		t.Fatal(err)
	}
	row := res.Dataset.Rows[0]
	for _, key := range []string{"sessions", "verified", "first_seen", "tags", "club", "announcement"} {
		if v := row.Values[key]; v.State != contracts.FieldValueStateUnknown {
			t.Errorf("%s: state %q, want unknown", key, v.State)
		}
	}
}

func TestExtractRefuses(t *testing.T) {
	cases := []struct {
		name     string
		response string
		mutate   func(*Input)
		wantMsg  string
	}{
		{"not JSON", `oops`, nil, "not valid JSON"},
		{"no rows", `{"rows": []}`, nil, "no rows"},
		{"unknown state", strings.Replace(fullResponse, `"state": "unknown"`, `"state": "maybe"`, 1), nil, "unknown state"},
		{"present without value", strings.Replace(fullResponse, `"sessions": {"state": "present", "value": 3, "claim_ids": ["claim-1"]}`, `"sessions": {"state": "present", "claim_ids": ["claim-1"]}`, 1), nil, "requires a value"},
		{"value on unknown", strings.Replace(fullResponse, `"sessions": {"state": "unknown", "note": "no source reported sessions"}`, `"sessions": {"state": "unknown", "value": 3}`, 1), nil, "must not carry a value"},
		{"type mismatch number", strings.Replace(fullResponse, `"value": 3`, `"value": "3"`, 1), nil, "expects a JSON number"},
		{"type mismatch bool", strings.Replace(fullResponse, `"value": false`, `"value": "no"`, 1), nil, "expects a JSON boolean"},
		{"empty present string", strings.Replace(fullResponse, `"value": "Ada"`, `"value": "   "`, 1), nil, `present string is empty`},
		{"missing provenance", strings.Replace(fullResponse, `"sessions": {"state": "present", "value": 3, "claim_ids": ["claim-1"]}`, `"sessions": {"state": "present", "value": 3}`, 1), nil, "must reference at least one source or claim"},
		{"dangling claim ref", strings.Replace(fullResponse, `"claim_ids": ["claim-1"]`, `"claim_ids": ["claim-99"]`, 1), nil, "unknown evidence ID"},
		{"dangling source ref", strings.Replace(fullResponse, `"source_ids": ["src-1"]`, `"source_ids": ["src-99"]`, 1), nil, "unknown evidence ID"},
		{"undeclared field", strings.Replace(fullResponse, `"sessions": {"state": "present", "value": 3, "claim_ids": ["claim-1"]},`, `"goals": {"state": "present", "value": 3, "claim_ids": ["claim-1"]},`, 1), nil, "undeclared field"},
		{"duplicate row id", strings.Replace(fullResponse, `"row-bea"`, `"row-ada"`, 1), nil, "more than once"},
		{"bad date", strings.Replace(fullResponse, `"value": "2025-02-01"`, `"value": "yesterday"`, 1), nil, "neither RFC 3339 nor YYYY-MM-DD"},
		{"bad entity", strings.Replace(fullResponse, `"value": {"kind": "club", "name": "Springfield FC"}`, `"value": {"kind": ""}`, 1), nil, "requires kind and name"},
		{"ref unknown source", strings.Replace(fullResponse, `"announcement": {"state": "unknown"}`, `"announcement": {"state": "present", "value": {"kind": "source", "id": "src-99"}, "source_ids": ["src-1"]}`, 1), nil, "unknown source"},
		{"no evidence claims", `{"rows": [{"values": {}}]}`, func(i *Input) { i.Claims = nil }, "no evidence claims"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := testInput(tc.response)
			if tc.mutate != nil {
				tc.mutate(&in)
			}
			ex, _ := newExtracter(t, tc.response)
			_, err := ex.Extract(context.Background(), in)
			if err == nil {
				t.Fatalf("extraction accepted bad response: %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("error %q does not contain %q", err, tc.wantMsg)
			}
			// The raw response survives the refusal for audit.
			var xerr *ExtractError
			if errors.As(err, &xerr) && xerr.Raw == "" && tc.response != "" {
				t.Error("ExtractError lost the raw response")
			}
		})
	}
}

func TestExtractLLMFailure(t *testing.T) {
	c := &fakeClient{err: errors.New("boom")}
	ex, err := New(c, "m", ClientConfig{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ex.Extract(context.Background(), testInput(""))
	if err == nil || !strings.Contains(err.Error(), "llm completion failed") {
		t.Fatalf("llm failure not surfaced: %v", err)
	}
}

func TestExtractRequiresValidSchema(t *testing.T) {
	ex, _ := newExtracter(t, fullResponse)
	in := testInput(fullResponse)
	in.Schema = nil
	if _, err := ex.Extract(context.Background(), in); err == nil {
		t.Error("nil schema accepted")
	}
	in.Schema = testSchema()
	in.Schema.Fields = nil
	if _, err := ex.Extract(context.Background(), in); err == nil || !strings.Contains(err.Error(), "invalid schema") {
		t.Errorf("invalid schema not rejected: %v", err)
	}
}

func TestExtractDeterministicIDs(t *testing.T) {
	ex1, _ := newExtracter(t, fullResponse)
	res1, err := ex1.Extract(context.Background(), testInput(fullResponse))
	if err != nil {
		t.Fatal(err)
	}
	ex2, _ := newExtracter(t, fullResponse)
	res2, err := ex2.Extract(context.Background(), testInput(fullResponse))
	if err != nil {
		t.Fatal(err)
	}
	if res1.Dataset.StableID != res2.Dataset.StableID {
		t.Errorf("IDs differ across identical runs: %q vs %q", res1.Dataset.StableID, res2.Dataset.StableID)
	}
	// Row IDs the model omits are generated deterministically.
	response := `{"rows": [{"source_ids": ["src-1"], "values": {"name": {"state": "present", "value": "Ada", "source_ids": ["src-1"]}}}]}`
	ex3, _ := newExtracter(t, response)
	res3, err := ex3.Extract(context.Background(), testInput(response))
	if err != nil {
		t.Fatal(err)
	}
	if res3.Dataset.Rows[0].RowID != "row-001" {
		t.Errorf("generated row ID = %q, want row-001", res3.Dataset.Rows[0].RowID)
	}
}

func TestExtractRoundTrip(t *testing.T) {
	ex, _ := newExtracter(t, fullResponse)
	res, err := ex.Extract(context.Background(), testInput(fullResponse))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(res.Dataset)
	if err != nil {
		t.Fatal(err)
	}
	var got contracts.Dataset
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.StableID != res.Dataset.StableID || len(got.Rows) != 2 {
		t.Fatalf("round-trip drifted: %+v", got)
	}
}

func TestNewRejectsNilClient(t *testing.T) {
	if _, err := New(nil, "m", ClientConfig{}); err == nil {
		t.Error("nil client accepted")
	}
}

func TestStripFences(t *testing.T) {
	ex, _ := newExtracter(t, "```json\n"+fullResponse+"\n```")
	res, err := ex.Extract(context.Background(), testInput(fullResponse))
	if err != nil {
		t.Fatalf("fenced response rejected: %v", err)
	}
	if len(res.Dataset.Rows) != 2 {
		t.Errorf("rows = %d", len(res.Dataset.Rows))
	}
}
