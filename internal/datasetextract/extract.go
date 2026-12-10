// Package datasetextract implements the v0.8 research-to-dataset extraction
// stage (issue #157): researched evidence + a declared dataset schema -> a
// structured contracts.Dataset with per-field provenance.
//
// The design follows the repository's stage pattern (see internal/researcher):
// a schema-constrained LLM call, a strict parser, deterministic
// normalization, and validation against the declared contract BEFORE the
// dataset is accepted. The rules are deliberately fail-safe:
//
//   - Every populated (present) field value must reference the evidence:
//     its source/claim IDs must exist in the evidence given to the call.
//     A value with no provenance — or citing evidence that does not exist —
//     is an error, never a silent accept.
//   - Unknown, empty and present are explicit: a field the model omitted is
//     materialized as an explicit unknown, so the downstream completeness
//     engine (issue #158) sees an explicit gap instead of a silent hole.
//   - No silent coercion: a value whose JSON type does not match its
//     declared field type fails the extraction. There is no "best effort"
//     conversion anywhere in this package.
//   - Audit: the raw model response is always preserved (on success in
//     Result.RawResponse, on refusal in ExtractError.Raw).
package datasetextract

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/llm"
)

//go:embed prompts/*.prompt
var extractionPromptFS embed.FS

// Extracter turns researched evidence into a validated contracts.Dataset.
type Extracter struct {
	client llm.Client
	model  string
	cfg    ClientConfig
	system string
}

// ClientConfig configures the extraction call.
type ClientConfig struct {
	// Temperature controls randomness (extraction recommends 0).
	Temperature float64

	// MaxOutputTokens bounds the response.
	MaxOutputTokens int

	// PromptOverride replaces the embedded system prompt (tests).
	PromptOverride string

	// TimeNow stamps Dataset.GeneratedAt (defaults to time.Now).
	TimeNow func() time.Time
}

// EvidenceClaim is one researched claim handed to the extraction: the ID is
// the reference field values may cite; the statement is the fact itself.
type EvidenceClaim struct {
	ID          string
	Statement   string
	SourceIDs   []string
	Unsupported bool
}

// EvidenceSource is one source the research consulted.
type EvidenceSource struct {
	ID    string
	Title string
	URL   string
}

// Input is one extraction call's material.
type Input struct {
	// Schema is the declared dataset schema (v0.8 contract) the extraction
	// must satisfy. It is validated by the contract itself first.
	Schema *contracts.DatasetSchema

	// Topic is the run topic (recorded on the dataset).
	Topic string

	// InputResearchID back-references the run's dossier (provenance).
	InputResearchID string

	// Claims is the evidence the model may cite. At least one claim is
	// required: without evidence no present value can ever be justified.
	Claims []EvidenceClaim

	// Sources is the evidence's source set (provenance references).
	Sources []EvidenceSource
}

// Result is one successful extraction.
type Result struct {
	// Dataset is the validated, normalized dataset.
	Dataset *contracts.Dataset

	// RawResponse is the raw model output, preserved for audit.
	RawResponse string
}

// ExtractError wraps a failure that happened after the model responded: it
// carries the raw response so the audit trail survives even when the
// extraction was refused.
type ExtractError struct {
	// Stage names where the failure happened (parse, normalize, validate).
	Stage string

	// Reason explains the refusal.
	Reason error

	// Raw is the raw model response.
	Raw string
}

func (e *ExtractError) Error() string {
	return fmt.Sprintf("dataset extraction %s failed: %v", e.Stage, e.Reason)
}

// Unwrap exposes the underlying reason for errors.Is/As.
func (e *ExtractError) Unwrap() error { return e.Reason }

// New creates an Extracter with the embedded extraction prompt.
func New(client llm.Client, model string, cfg ClientConfig) (*Extracter, error) {
	if client == nil {
		return nil, errors.New("datasetextract: llm.Client must not be nil")
	}
	system := cfg.PromptOverride
	if system == "" {
		b, err := extractionPromptFS.ReadFile("prompts/dataset_extract.prompt")
		if err != nil {
			return nil, fmt.Errorf("datasetextract: reading prompt: %w", err)
		}
		system = string(b)
	}
	if cfg.TimeNow == nil {
		cfg.TimeNow = time.Now
	}
	return &Extracter{client: client, model: model, cfg: cfg, system: strings.TrimSpace(system)}, nil
}

// Extract runs one schema-constrained extraction call and returns the
// validated dataset. Any refusal (bad JSON, type mismatch, missing
// provenance, dangling reference) is a typed *ExtractError carrying the raw
// model output — extraction never guesses.
func (e *Extracter) Extract(ctx context.Context, in Input) (*Result, error) {
	if in.Schema == nil {
		return nil, errors.New("datasetextract: no dataset schema provided")
	}
	if err := in.Schema.Validate(); err != nil {
		return nil, fmt.Errorf("datasetextract: invalid schema: %w", err)
	}
	if len(in.Claims) == 0 {
		return nil, errors.New("datasetextract: no evidence claims provided")
	}

	resp, err := e.client.Complete(ctx, llm.Request{
		SystemPrompt:    e.system,
		UserPrompt:      buildUserPrompt(in),
		Model:           e.model,
		Temperature:     e.cfg.Temperature,
		MaxOutputTokens: e.cfg.MaxOutputTokens,
	})
	if err != nil {
		return nil, fmt.Errorf("datasetextract: llm completion failed: %w", err)
	}

	dataset, err := e.parseAndNormalize(resp.Content, in)
	if err != nil {
		return nil, &ExtractError{Stage: "normalize", Reason: err, Raw: resp.Content}
	}

	dataset.StableID = contracts.DeriveDatasetID(dataset)
	if err := dataset.Validate(); err != nil {
		return nil, &ExtractError{Stage: "validate", Reason: err, Raw: resp.Content}
	}
	return &Result{Dataset: dataset, RawResponse: resp.Content}, nil
}

// wireValue is the model-facing shape of one field value. The parser decodes
// it strictly: each declared type has exactly one JSON shape, anything else
// fails instead of coercing.
type wireValue struct {
	State     string          `json:"state"`
	Value     json.RawMessage `json:"value,omitempty"`
	SourceIDs []string        `json:"source_ids,omitempty"`
	ClaimIDs  []string        `json:"claim_ids,omitempty"`
	Note      string          `json:"note,omitempty"`
}

// wireEntity is the model-facing entity reference.
type wireEntity struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	StableID string `json:"stable_id,omitempty"`
}

// wireRef is the model-facing evidence reference.
type wireRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Note string `json:"note,omitempty"`
}

// wireRow is the model-facing row.
type wireRow struct {
	RowID     string               `json:"row_id,omitempty"`
	Values    map[string]wireValue `json:"values"`
	SourceIDs []string             `json:"source_ids,omitempty"`
	ClaimIDs  []string             `json:"claim_ids,omitempty"`
	Note      string               `json:"note,omitempty"`
}

// wireResponse is the model-facing envelope.
type wireResponse struct {
	Rows []wireRow `json:"rows"`
}

// parseAndNormalize parses the raw model response into a schema-shaped
// dataset. It is exhaustive about refusals: unknown field keys, undeclared
// states, type mismatches, empty present values, and dangling provenance
// references all fail the extraction.
func (e *Extracter) parseAndNormalize(raw string, in Input) (*contracts.Dataset, error) {
	body := stripFences(strings.TrimSpace(raw))
	if body == "" {
		return nil, errors.New("empty model response")
	}
	var wire wireResponse
	if err := json.Unmarshal([]byte(body), &wire); err != nil {
		return nil, fmt.Errorf("response is not valid JSON: %w", err)
	}
	if len(wire.Rows) == 0 {
		return nil, errors.New("response contains no rows")
	}

	claimIDs := make(map[string]bool, len(in.Claims))
	for _, c := range in.Claims {
		if strings.TrimSpace(c.ID) == "" {
			return nil, errors.New("evidence claim with empty ID provided to extraction")
		}
		claimIDs[c.ID] = true
	}
	sourceIDs := make(map[string]bool, len(in.Sources))
	for _, s := range in.Sources {
		if strings.TrimSpace(s.ID) == "" {
			return nil, errors.New("evidence source with empty ID provided to extraction")
		}
		sourceIDs[s.ID] = true
	}

	dataset := &contracts.Dataset{
		SchemaID:        in.Schema.ID,
		SchemaVersion:   in.Schema.SchemaVersion,
		Title:           in.Schema.Title,
		Topic:           in.Topic,
		InputResearchID: in.InputResearchID,
		GeneratedAt:     e.cfg.TimeNow().UTC(),
	}

	rowIDs := make(map[string]bool, len(wire.Rows))
	dataset.Rows = make([]contracts.DatasetRow, 0, len(wire.Rows))
	for i, row := range wire.Rows {
		rowID := strings.TrimSpace(row.RowID)
		if rowID == "" {
			rowID = fmt.Sprintf("row-%03d", i+1)
		}
		if rowIDs[rowID] {
			return nil, fmt.Errorf("row %q appears more than once", rowID)
		}
		rowIDs[rowID] = true

		wr := contracts.DatasetRow{RowID: rowID, Note: strings.TrimSpace(row.Note), Values: map[string]contracts.FieldValue{}}

		// Every declared field gets an explicit value: missing fields are
		// materialized as unknown so downstream completeness checks see an
		// explicit gap instead of a silent hole.
		for _, f := range in.Schema.Fields {
			wv, ok := row.Values[f.Key]
			if !ok {
				wr.Values[f.Key] = contracts.FieldValue{
					State: contracts.FieldValueStateUnknown,
					Note:  "not provided by the extraction",
				}
				continue
			}
			val, err := decodeValue(wv, f, claimIDs, sourceIDs)
			if err != nil {
				return nil, fmt.Errorf("row %q field %q: %w", rowID, f.Key, err)
			}
			wr.Values[f.Key] = val
		}
		// Unknown keys are a refusal, not a silent drop: the model produced
		// data the schema does not declare.
		for key := range row.Values {
			if _, declared := fieldByKey(in.Schema.Fields, key); !declared {
				return nil, fmt.Errorf("row %q: undeclared field %q", rowID, key)
			}
		}

		// Row provenance: the model may state it, but the union of the
		// field-level references is the safe floor — rows are never less
		// traceable than their values.
		stated, err := checkRefs(row.SourceIDs, sourceIDs)
		if err != nil {
			return nil, fmt.Errorf("row %q: %w", rowID, err)
		}
		statedClaims, err := checkRefs(row.ClaimIDs, claimIDs)
		if err != nil {
			return nil, fmt.Errorf("row %q: %w", rowID, err)
		}
		wr.SourceIDs = mergeRefs(stated, fieldRefs(wr.Values, func(v contracts.FieldValue) []string { return v.SourceIDs }))
		wr.ClaimIDs = mergeRefs(statedClaims, fieldRefs(wr.Values, func(v contracts.FieldValue) []string { return v.ClaimIDs }))
		if len(wr.SourceIDs) == 0 && len(wr.ClaimIDs) == 0 && !allUnknown(wr.Values) {
			return nil, fmt.Errorf("row %q: no provenance for a populated row", rowID)
		}
		dataset.Rows = append(dataset.Rows, wr)
	}
	return dataset, nil
}

// decodeValue strictly decodes one model-facing value against its declared
// field. Every populated value must cite evidence that exists in the input.
func decodeValue(wv wireValue, f contracts.FieldDefinition, claimIDs, sourceIDs map[string]bool) (contracts.FieldValue, error) {
	switch wv.State {
	case string(contracts.FieldValueStateUnknown):
		if len(wv.Value) > 0 {
			return contracts.FieldValue{}, fmt.Errorf("state %q must not carry a value", contracts.FieldValueStateUnknown)
		}
		return contracts.FieldValue{State: contracts.FieldValueStateUnknown, Note: strings.TrimSpace(wv.Note)}, nil
	case string(contracts.FieldValueStateEmpty):
		if len(wv.Value) > 0 {
			return contracts.FieldValue{}, fmt.Errorf("state %q must not carry a value", contracts.FieldValueStateEmpty)
		}
		return contracts.FieldValue{State: contracts.FieldValueStateEmpty, Note: strings.TrimSpace(wv.Note)}, nil
	case string(contracts.FieldValueStatePresent):
	default:
		return contracts.FieldValue{}, fmt.Errorf("unknown state %q (want unknown|empty|present)", wv.State)
	}
	if len(wv.Value) == 0 {
		return contracts.FieldValue{}, errors.New(`state "present" requires a value`)
	}

	out := contracts.FieldValue{State: contracts.FieldValueStatePresent, Note: strings.TrimSpace(wv.Note)}
	srcs, err := checkRefs(wv.SourceIDs, sourceIDs)
	if err != nil {
		return contracts.FieldValue{}, fmt.Errorf("source_ids: %w", err)
	}
	clms, err := checkRefs(wv.ClaimIDs, claimIDs)
	if err != nil {
		return contracts.FieldValue{}, fmt.Errorf("claim_ids: %w", err)
	}
	out.SourceIDs = srcs
	out.ClaimIDs = clms
	if len(out.SourceIDs) == 0 && len(out.ClaimIDs) == 0 {
		return contracts.FieldValue{}, errors.New("populated field must reference at least one source or claim")
	}

	switch f.Type {
	case contracts.FieldTypeString:
		var s string
		if err := strictUnmarshal(wv.Value, &s); err != nil {
			return contracts.FieldValue{}, fmt.Errorf("string field expects a JSON string: %w", err)
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return contracts.FieldValue{}, errors.New(`present string is empty; use state "empty" instead`)
		}
		out.Text = &s
	case contracts.FieldTypeNumber:
		var n float64
		if err := strictUnmarshal(wv.Value, &n); err != nil {
			return contracts.FieldValue{}, fmt.Errorf("number field expects a JSON number: %w", err)
		}
		out.Number = &n
	case contracts.FieldTypeBool:
		var b bool
		if err := strictUnmarshal(wv.Value, &b); err != nil {
			return contracts.FieldValue{}, fmt.Errorf("bool field expects a JSON boolean: %w", err)
		}
		out.Boolean = &b
	case contracts.FieldTypeDate:
		var s string
		if err := strictUnmarshal(wv.Value, &s); err != nil {
			return contracts.FieldValue{}, fmt.Errorf("date field expects an RFC 3339 or YYYY-MM-DD string: %w", err)
		}
		t, err := parseDate(strings.TrimSpace(s))
		if err != nil {
			return contracts.FieldValue{}, err
		}
		out.Date = &t
	case contracts.FieldTypeList:
		var items []wireValue
		if err := strictUnmarshal(wv.Value, &items); err != nil {
			return contracts.FieldValue{}, fmt.Errorf("list field expects a JSON array: %w", err)
		}
		itemField := contracts.FieldDefinition{Key: f.Key, Type: f.ItemType}
		out.Items = make([]contracts.FieldValue, 0, len(items))
		for i, iv := range items {
			item, err := decodeValue(iv, itemField, claimIDs, sourceIDs)
			if err != nil {
				return contracts.FieldValue{}, fmt.Errorf("item %d: %w", i, err)
			}
			out.Items = append(out.Items, item)
		}
	case contracts.FieldTypeEntity:
		var ent wireEntity
		if err := strictUnmarshal(wv.Value, &ent); err != nil {
			return contracts.FieldValue{}, fmt.Errorf("entity field expects an object {kind,name}: %w", err)
		}
		if strings.TrimSpace(ent.Kind) == "" || strings.TrimSpace(ent.Name) == "" {
			return contracts.FieldValue{}, errors.New("entity value requires kind and name")
		}
		out.Entity = &contracts.EntityValue{
			Kind:     strings.TrimSpace(ent.Kind),
			Name:     strings.TrimSpace(ent.Name),
			StableID: strings.TrimSpace(ent.StableID),
		}
	case contracts.FieldTypeRef:
		var ref wireRef
		if err := strictUnmarshal(wv.Value, &ref); err != nil {
			return contracts.FieldValue{}, fmt.Errorf("ref field expects an object {kind,id}: %w", err)
		}
		ref.Kind = strings.TrimSpace(ref.Kind)
		ref.ID = strings.TrimSpace(ref.ID)
		if ref.ID == "" {
			return contracts.FieldValue{}, errors.New("ref value requires an id")
		}
		switch ref.Kind {
		case string(contracts.RefKindSource):
			if !sourceIDs[ref.ID] {
				return contracts.FieldValue{}, fmt.Errorf("ref cites unknown source %q", ref.ID)
			}
		case string(contracts.RefKindClaim):
			if !claimIDs[ref.ID] {
				return contracts.FieldValue{}, fmt.Errorf("ref cites unknown claim %q", ref.ID)
			}
		case string(contracts.RefKindDocument):
		default:
			return contracts.FieldValue{}, fmt.Errorf("ref kind %q must be source|claim|document", ref.Kind)
		}
		out.Ref = &contracts.RefValue{Kind: contracts.RefKind(ref.Kind), ID: ref.ID, Note: strings.TrimSpace(ref.Note)}
	default:
		return contracts.FieldValue{}, fmt.Errorf("field %q has unsupported type %q", f.Key, f.Type)
	}
	return out, nil
}

// strictUnmarshal decodes one JSON value with strict type checking: a string
// never decodes into a number, a number never into a string, and trailing
// data is refused.
func strictUnmarshal(data []byte, target any) error {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	if err := dec.Decode(target); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing data")
	}
	return nil
}

func parseDate(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("date %q is neither RFC 3339 nor YYYY-MM-DD", s)
}

// checkRefs validates a provenance list against the known evidence set:
// known IDs are kept (deduplicated, order preserved); unknown IDs are a
// refusal, because citing evidence that does not exist is exactly the kind
// of silent corruption this pipeline must never produce.
func checkRefs(refs []string, known map[string]bool) ([]string, error) {
	var out []string
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		if !known[ref] {
			return nil, fmt.Errorf("references unknown evidence ID %q", ref)
		}
		if seen[ref] {
			continue
		}
		seen[ref] = true
		out = append(out, ref)
	}
	return out, nil
}

// mergeRefs unions model-stated row provenance with the field-level sources
// (deterministic: stated first, then derived in field-key order).
func mergeRefs(stated, derived []string) []string {
	out := make([]string, 0, len(stated)+len(derived))
	seen := make(map[string]bool, len(stated)+len(derived))
	for _, ref := range append(append([]string{}, stated...), derived...) {
		if seen[ref] {
			continue
		}
		seen[ref] = true
		out = append(out, ref)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func fieldRefs(values map[string]contracts.FieldValue, pick func(contracts.FieldValue) []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, key := range sortedKeys(values) {
		for _, ref := range pick(values[key]) {
			if !seen[ref] {
				seen[ref] = true
				out = append(out, ref)
			}
		}
	}
	return out
}

func allUnknown(values map[string]contracts.FieldValue) bool {
	for _, v := range values {
		if v.State != contracts.FieldValueStateUnknown {
			return false
		}
	}
	return true
}

func fieldByKey(fields []contracts.FieldDefinition, key string) (contracts.FieldDefinition, bool) {
	for _, f := range fields {
		if f.Key == key {
			return f, true
		}
	}
	return contracts.FieldDefinition{}, false
}

func sortedKeys(m map[string]contracts.FieldValue) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func stripFences(content string) string {
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```JSON")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	return strings.TrimSpace(content)
}
