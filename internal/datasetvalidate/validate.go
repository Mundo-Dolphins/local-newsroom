// Package datasetvalidate implements the v0.8 dataset completeness and
// integrity validation engine (issue #158): deterministic, LLM-free checks
// of a contracts.Dataset against its contracts.DatasetSchema, producing
// machine-readable findings (contracts.DatasetValidationResult).
//
// The engine is generic: it knows only the contract vocabulary (fields,
// types, states, unique keys, cardinality) — never domain concepts. Every
// finding points at a row, a field (when applicable) and a rule code, and
// the rule set is deterministic: identical inputs always produce identical
// findings, in a stable order.
//
// Rule codes and default severities:
//
//	required-field    error  a required field is unknown
//	row-cardinality  error  the row count violates the declared cardinality
//	unique-key        error  two rows share a unique key's values
//	duplicate-row     error  two rows are identical in content
//	citation-missing  error  a populated value cites no source or claim
//	citation-dangling error  a value cites evidence the input does not know
//	type-consistency  error  a value's payload does not match its field type
//	row-evidence      error  a populated row carries no provenance at all
//	ordering          warning rows are not in the declared order
//	group-membership  warning a declared group has too few rows
//	cross-field       warning a dependent field is unknown while its
//	                       prerequisite is populated
//
// Severity per rule is overridable through Config.Severity ("error" or
// "warning"). The overall outcome is PASS/WARN/FAIL: FAIL when any
// error-severity finding exists, WARN when only warnings exist, PASS
// otherwise. The contracts.DatasetValidationResult keeps the contract's
// pass/fail status (no error findings = pass) with the full finding list
// as the machine-readable detail.
package datasetvalidate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
)

// Rule codes emitted by the engine (see the package doc for defaults).
const (
	RuleRequiredField    = "required-field"
	RuleRowCardinality   = "row-cardinality"
	RuleUniqueKey        = "unique-key"
	RuleDuplicateRow     = "duplicate-row"
	RuleCitationMissing  = "citation-missing"
	RuleCitationDangling = "citation-dangling"
	RuleTypeConsistency  = "type-consistency"
	RuleRowEvidence      = "row-evidence"
	RuleOrdering         = "ordering"
	RuleGroupMembership  = "group-membership"
	RuleCrossField       = "cross-field"
	RuleRowSourceMinimum = "row-source-minimum"
)

// Severities for rule overrides.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

// Engine validates datasets against their declared schemas.
type Engine struct {
	// TimeNow stamps ValidatedAt (defaults to time.Now).
	TimeNow func() time.Time
}

// New creates a validation engine.
func New() *Engine {
	return &Engine{TimeNow: time.Now}
}

// OrderByRule declares that rows should be sorted by a field.
type OrderByRule struct {
	// Field names a declared schema field.
	Field string

	// Direction is "asc" (default) or "desc".
	Direction string
}

// GroupRule declares expected group membership: rows whose field value
// equals Value must number at least MinRows.
type GroupRule struct {
	// Field names a declared schema field.
	Field string

	// Value is the expected group value (compared against comparable
	// string/number/bool/entity-name renderings of field values).
	Value string

	// MinRows is the minimum number of rows in the group.
	MinRows int
}

// CrossFieldRule declares a dependency: whenever WhenField is populated,
// each field in Requires must not be unknown.
type CrossFieldRule struct {
	// WhenField names the prerequisite field.
	WhenField string

	// Requires lists dependent fields.
	Requires []string
}

// Config tunes the rule set. Zero value = all rules with default
// severities and no extra expectations.
type Config struct {
	// MinSourcesPerRow, when > 0, requires every row to carry at least
	// that many source references (recipe completeness declarations use
	// this; issue #160).
	MinSourcesPerRow int

	// SeverityOverrides maps rule codes to "error" or "warning".
	SeverityOverrides map[string]string

	// OrderBy declares row ordering expectations.
	OrderBy []OrderByRule

	// Groups declares expected group membership.
	Groups []GroupRule

	// CrossField declares dependency rules.
	CrossField []CrossFieldRule

	// KnownSourceIDs / KnownClaimIDs, when non-nil, enable the dangling
	// citation check: cited evidence must be in these sets.
	KnownSourceIDs []string
	KnownClaimIDs  []string
}

func (c Config) severity(rule string) contracts.ValidationSeverity {
	if v, ok := c.SeverityOverrides[rule]; ok {
		if v == SeverityWarning {
			return contracts.ValidationSeverityWarning
		}
		return contracts.ValidationSeverityError
	}
	if advisoryRules[rule] {
		return contracts.ValidationSeverityWarning
	}
	return contracts.ValidationSeverityError
}

// advisoryRules are the rules that report without failing by default;
// every other rule defaults to error severity.
var advisoryRules = map[string]bool{
	RuleOrdering:        true,
	RuleGroupMembership: true,
	RuleCrossField:      true,
}

// Validate checks a dataset against its schema and returns the validation
// result contract. Findings are deterministic: stable order, stable IDs.
func (e *Engine) Validate(schema *contracts.DatasetSchema, dataset *contracts.Dataset, cfg Config) (*contracts.DatasetValidationResult, error) {
	if schema == nil {
		return nil, errors.New("datasetvalidate: no schema provided")
	}
	if err := schema.Validate(); err != nil {
		return nil, fmt.Errorf("datasetvalidate: invalid schema: %w", err)
	}
	if dataset == nil {
		return nil, errors.New("datasetvalidate: no dataset provided")
	}
	if err := dataset.Validate(); err != nil {
		return nil, fmt.Errorf("datasetvalidate: invalid dataset: %w", err)
	}
	if dataset.SchemaID != schema.ID {
		return nil, fmt.Errorf("datasetvalidate: dataset %q targets schema %q, not %q", dataset.StableID, dataset.SchemaID, schema.ID)
	}
	for code, sev := range cfg.SeverityOverrides {
		if sev != SeverityError && sev != SeverityWarning {
			return nil, fmt.Errorf("datasetvalidate: invalid severity %q for rule %q", sev, code)
		}
	}

	kb := e.knownSets(cfg)
	v := &validator{schema: schema, dataset: dataset, cfg: cfg, kb: kb, timeNow: e.TimeNow(), ids: map[string]bool{}}
	v.runRequiredFields()
	v.runCardinality()
	v.runUniqueKeys()
	v.runDuplicateRows()
	v.runProvenance()
	v.runSourceMinimum()
	v.runTypeConsistency()
	v.runOrdering()
	v.runGroups()
	v.runCrossField()
	v.sortFindings()
	return v.result(), nil
}

// knownSet indexes an allow-list for the dangling-citation check.
type knownSet map[string]bool

func (e *Engine) knownSets(cfg Config) map[string]knownSet {
	kb := make(map[string]knownSet, 2)
	if cfg.KnownSourceIDs != nil {
		s := make(knownSet, len(cfg.KnownSourceIDs))
		for _, id := range cfg.KnownSourceIDs {
			s[id] = true
		}
		kb["sources"] = s
	}
	if cfg.KnownClaimIDs != nil {
		s := make(knownSet, len(cfg.KnownClaimIDs))
		for _, id := range cfg.KnownClaimIDs {
			s[id] = true
		}
		kb["claims"] = s
	}
	return kb
}

// validator carries the run state so findings stay deterministic.
type validator struct {
	schema  *contracts.DatasetSchema
	dataset *contracts.Dataset
	cfg     Config
	kb      map[string]knownSet
	timeNow time.Time

	findings []contracts.DatasetValidationFinding
	ids      map[string]bool
}

func (v *validator) add(code string, severity contracts.ValidationSeverity, rowID, fieldKey, message string) {
	id := findingID(code, rowID, fieldKey, message)
	if v.ids[id] {
		return // deduplicate identical findings
	}
	v.ids[id] = true
	f := contracts.DatasetValidationFinding{
		FindingID: id,
		Code:      code,
		Severity:  severity,
		RowID:     rowID,
		FieldKey:  fieldKey,
		Message:   message,
	}
	v.findings = append(v.findings, f)
}

func (v *validator) addWith(code, rowID, fieldKey, message string) {
	v.add(code, v.cfg.severity(code), rowID, fieldKey, message)
}

// runRequiredFields flags required fields left unknown. An explicit empty
// state satisfies a required field (the research established "none"); only
// unknown is a gap.
func (v *validator) runRequiredFields() {
	for _, row := range v.dataset.Rows {
		for _, f := range v.schema.Fields {
			if !f.Required {
				continue
			}
			val, ok := row.Values[f.Key]
			if !ok || val.State == contracts.FieldValueStateUnknown {
				v.addWith(RuleRequiredField, row.RowID, f.Key,
					fmt.Sprintf("required field %q is unknown", f.Key))
			}
		}
	}
}

func (v *validator) runCardinality() {
	card := v.schema.RowCardinality
	if card == nil {
		return
	}
	actual := len(v.dataset.Rows)
	switch card.Mode {
	case contracts.CardinalityMinimum:
		if actual < card.Count {
			v.addWith(RuleRowCardinality, "", "",
				fmt.Sprintf("dataset has %d rows, below the minimum of %d", actual, card.Count))
		}
	case contracts.CardinalityExact:
		if actual != card.Count {
			v.addWith(RuleRowCardinality, "", "",
				fmt.Sprintf("dataset has %d rows, expected exactly %d", actual, card.Count))
		}
	}
}

func (v *validator) runUniqueKeys() {
	for _, uk := range v.schema.UniqueKeys {
		seen := make(map[string]string) // key -> first row ID
		for _, row := range v.dataset.Rows {
			key, ok := uniqueKeyValue(row, uk)
			if !ok {
				continue // a row missing any component cannot violate the key
			}
			if first, dup := seen[key]; dup {
				v.addWith(RuleUniqueKey, row.RowID, strings.Join(uk.FieldKeys, ","),
					fmt.Sprintf("unique key %q (%s) duplicates row %q", uk.Name, key, first))
				continue
			}
			seen[key] = row.RowID
		}
	}
}

func uniqueKeyValue(row contracts.DatasetRow, uk contracts.UniquenessKey) (string, bool) {
	var parts []string
	for _, key := range uk.FieldKeys {
		val, ok := row.Values[key]
		if !ok || val.State != contracts.FieldValueStatePresent {
			return "", false
		}
		rendered, ok := comparableValue(val)
		if !ok {
			return "", false
		}
		parts = append(parts, rendered)
	}
	return strings.Join(parts, "\x00"), true
}

func (v *validator) runDuplicateRows() {
	seen := make(map[string]string) // content fingerprint -> row ID
	for _, row := range v.dataset.Rows {
		fp, ok := rowFingerprint(row)
		if !ok {
			continue
		}
		if first, dup := seen[fp]; dup {
			v.addWith(RuleDuplicateRow, row.RowID, "",
				fmt.Sprintf("row %q is identical to row %q", row.RowID, first))
			continue
		}
		seen[fp] = row.RowID
	}
}

func rowFingerprint(row contracts.DatasetRow) (string, bool) {
	keys := make([]string, 0, len(row.Values))
	for k := range row.Values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		val := row.Values[k]
		rendered, ok := comparableValue(val)
		if !ok {
			// Unknown/empty states still fingerprint distinctly.
			rendered = "<" + string(val.State) + ">"
		}
		parts = append(parts, k+"="+rendered)
	}
	return strings.Join(parts, "\x01"), true
}

func (v *validator) runProvenance() {
	for _, row := range v.dataset.Rows {
		populated := false
		for _, f := range v.schema.Fields {
			val, ok := row.Values[f.Key]
			if !ok || val.State != contracts.FieldValueStatePresent {
				continue
			}
			populated = true
			if len(val.SourceIDs) == 0 && len(val.ClaimIDs) == 0 {
				v.addWith(RuleCitationMissing, row.RowID, f.Key,
					fmt.Sprintf("populated field %q cites no source or claim", f.Key))
			}
			v.checkDangling(row.RowID, f.Key, val.SourceIDs, v.kb["sources"], "source")
			v.checkDangling(row.RowID, f.Key, val.ClaimIDs, v.kb["claims"], "claim")
		}
		if !populated {
			continue
		}
		if len(row.SourceIDs) == 0 && len(row.ClaimIDs) == 0 {
			v.addWith(RuleRowEvidence, row.RowID, "",
				"populated row carries no source or claim provenance")
		}
		v.checkDangling(row.RowID, "", row.SourceIDs, v.kb["sources"], "source")
		v.checkDangling(row.RowID, "", row.ClaimIDs, v.kb["claims"], "claim")
	}
}

// runSourceMinimum enforces the per-row minimum source count declared in
// the recipe's completeness expectations.
func (v *validator) runSourceMinimum() {
	if v.cfg.MinSourcesPerRow <= 0 {
		return
	}
	for _, row := range v.dataset.Rows {
		if len(row.SourceIDs) < v.cfg.MinSourcesPerRow {
			v.addWith(RuleRowSourceMinimum, row.RowID, "",
				fmt.Sprintf("row carries %d source references, minimum is %d", len(row.SourceIDs), v.cfg.MinSourcesPerRow))
		}
	}
}

func (v *validator) checkDangling(rowID, fieldKey string, refs []string, known knownSet, label string) {
	if known == nil {
		return // allow-list not configured
	}
	for _, ref := range refs {
		if !known[ref] {
			v.addWith(RuleCitationDangling, rowID, fieldKey,
				fmt.Sprintf("%s citation %q does not exist in the evidence", label, ref))
		}
	}
}

func (v *validator) runTypeConsistency() {
	for _, row := range v.dataset.Rows {
		for _, f := range v.schema.Fields {
			val, ok := row.Values[f.Key]
			if !ok || val.State != contracts.FieldValueStatePresent {
				continue
			}
			if err := checkPayload(f, val); err != nil {
				v.addWith(RuleTypeConsistency, row.RowID, f.Key, err.Error())
			}
		}
	}
}

func checkPayload(f contracts.FieldDefinition, val contracts.FieldValue) error {
	switch f.Type {
	case contracts.FieldTypeString:
		if val.Text == nil {
			return fmt.Errorf("field %q is typed string but carries no text value", f.Key)
		}
	case contracts.FieldTypeNumber:
		if val.Number == nil {
			return fmt.Errorf("field %q is typed number but carries no numeric value", f.Key)
		}
	case contracts.FieldTypeBool:
		if val.Boolean == nil {
			return fmt.Errorf("field %q is typed bool but carries no boolean value", f.Key)
		}
	case contracts.FieldTypeDate:
		if val.Date == nil || val.Date.IsZero() {
			return fmt.Errorf("field %q is typed date but carries no usable date", f.Key)
		}
	case contracts.FieldTypeList:
		if val.Items == nil {
			return fmt.Errorf("field %q is typed list but carries no items", f.Key)
		}
		for i, item := range val.Items {
			itemField := contracts.FieldDefinition{Key: fmt.Sprintf("%s[%d]", f.Key, i), Type: f.ItemType}
			if err := checkPayload(itemField, item); err != nil {
				return err
			}
		}
	case contracts.FieldTypeEntity:
		if val.Entity == nil {
			return fmt.Errorf("field %q is typed entity but carries no entity value", f.Key)
		}
	case contracts.FieldTypeRef:
		if val.Ref == nil {
			return fmt.Errorf("field %q is typed ref but carries no ref value", f.Key)
		}
	default:
		return fmt.Errorf("field %q has unsupported type %q", f.Key, f.Type)
	}
	return nil
}

func (v *validator) runOrdering() {
	for _, rule := range v.cfg.OrderBy {
		dir := rule.Direction
		if dir == "" {
			dir = "asc"
		}
		var prevRow, prevVal string
		havePrev := false
		for _, row := range v.dataset.Rows {
			val, ok := row.Values[rule.Field]
			if !ok || val.State != contracts.FieldValueStatePresent {
				continue // unknown/empty rows do not participate in ordering
			}
			rendered, ok := comparableValue(val)
			if !ok {
				continue
			}
			if havePrev {
				outOfOrder := rendered < prevVal
				if dir == "desc" {
					outOfOrder = rendered > prevVal
				}
				if outOfOrder {
					v.addWith(RuleOrdering, row.RowID, rule.Field,
						fmt.Sprintf("row %q sorts %s after row %q on field %q", row.RowID, dir, prevRow, rule.Field))
				}
			}
			prevRow, prevVal = row.RowID, rendered
			havePrev = true
		}
	}
}

func (v *validator) runGroups() {
	for _, rule := range v.cfg.Groups {
		count := 0
		for _, row := range v.dataset.Rows {
			val, ok := row.Values[rule.Field]
			if !ok || val.State != contracts.FieldValueStatePresent {
				continue
			}
			rendered, ok := comparableValue(val)
			if ok && rendered == rule.Value {
				count++
			}
		}
		if count < rule.MinRows {
			v.addWith(RuleGroupMembership, "", rule.Field,
				fmt.Sprintf("group %s=%q has %d rows, expected at least %d", rule.Field, rule.Value, count, rule.MinRows))
		}
	}
}

func (v *validator) runCrossField() {
	for _, rule := range v.cfg.CrossField {
		for _, row := range v.dataset.Rows {
			when, ok := row.Values[rule.WhenField]
			if !ok || when.State != contracts.FieldValueStatePresent {
				continue
			}
			for _, dep := range rule.Requires {
				val, ok := row.Values[dep]
				if !ok || val.State == contracts.FieldValueStateUnknown {
					v.addWith(RuleCrossField, row.RowID, dep,
						fmt.Sprintf("field %q is unknown while its prerequisite %q is populated", dep, rule.WhenField))
				}
			}
		}
	}
}

// sortFindings orders findings deterministically: rule code, then row,
// then field, then message.
func (v *validator) sortFindings() {
	sort.SliceStable(v.findings, func(i, j int) bool {
		a, b := v.findings[i], v.findings[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.RowID != b.RowID {
			return a.RowID < b.RowID
		}
		if a.FieldKey != b.FieldKey {
			return a.FieldKey < b.FieldKey
		}
		return a.Message < b.Message
	})
}

func (v *validator) result() *contracts.DatasetValidationResult {
	var errs, warns, infos int
	for _, f := range v.findings {
		switch f.Severity {
		case contracts.ValidationSeverityError:
			errs++
		case contracts.ValidationSeverityWarning:
			warns++
		default:
			infos++
		}
	}
	status := contracts.DatasetValidationPass
	if errs > 0 {
		status = contracts.DatasetValidationFail
	}
	now := v.timeNow
	return &contracts.DatasetValidationResult{
		StableID:      deriveResultID(v.dataset.StableID, v.schema.StableID, v.findings),
		DatasetID:     v.dataset.StableID,
		SchemaID:      v.schema.ID,
		ValidatedAt:   now.UTC(),
		OverallStatus: status,
		ExpectedRows:  v.schema.RowCardinality,
		ActualCount:   len(v.dataset.Rows),
		Findings:      v.findings,
		Summary:       fmt.Sprintf("%d error, %d warning, %d info findings across %d rows", errs, warns, infos, len(v.dataset.Rows)),
	}
}

// Outcome is the engine-level pass/warn/fail verdict.
type Outcome string

// Outcome values.
const (
	// OutcomePass means no findings at all.
	OutcomePass Outcome = "PASS"

	// OutcomeWarn means only warning-severity findings.
	OutcomeWarn Outcome = "WARN"

	// OutcomeFail means at least one error-severity finding.
	OutcomeFail Outcome = "FAIL"
)

// OutcomeOf maps a validation result to PASS/WARN/FAIL.
func OutcomeOf(result *contracts.DatasetValidationResult) Outcome {
	if result == nil {
		return OutcomeFail
	}
	hasError := false
	hasWarning := false
	for _, f := range result.Findings {
		switch f.Severity {
		case contracts.ValidationSeverityError:
			hasError = true
		case contracts.ValidationSeverityWarning:
			hasWarning = true
		}
	}
	switch {
	case hasError:
		return OutcomeFail
	case hasWarning:
		return OutcomeWarn
	default:
		return OutcomePass
	}
}

// Persist writes a validation result as the run's validation artifact
// (deterministic JSON, so identical results produce identical bytes).
func Persist(result *contracts.DatasetValidationResult, dir string) (string, error) {
	if result == nil {
		return "", errors.New("datasetvalidate: nil result")
	}
	if err := result.Validate(); err != nil {
		return "", fmt.Errorf("datasetvalidate: invalid result: %w", err)
	}
	if dir == "" {
		return "", errors.New("datasetvalidate: empty directory")
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("datasetvalidate: marshaling result: %w", err)
	}
	path := filepath.Join(dir, "dataset-validation-"+result.DatasetID+".json")
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("datasetvalidate: writing artifact: %w", err)
	}
	return path, nil
}

// comparableValue renders a present field value as a deterministic string
// suitable for ordering, grouping and keying.
func comparableValue(val contracts.FieldValue) (string, bool) {
	switch {
	case val.Text != nil:
		return *val.Text, true
	case val.Number != nil:
		return strconv.FormatFloat(*val.Number, 'f', -1, 64), true
	case val.Boolean != nil:
		return strconv.FormatBool(*val.Boolean), true
	case val.Date != nil:
		return val.Date.UTC().Format(time.RFC3339), true
	case val.Entity != nil:
		return val.Entity.Name, true
	case val.Ref != nil:
		return val.Ref.ID, true
	case val.Items != nil:
		var parts []string
		for _, item := range val.Items {
			rendered, ok := comparableValue(item)
			if !ok {
				return "", false
			}
			parts = append(parts, rendered)
		}
		return strings.Join(parts, ","), true
	}
	return "", false
}

// findingID derives a stable identifier for a finding from its content.
func findingID(rule, rowID, fieldKey, message string) string {
	sum := sha256.Sum256([]byte(rule + "\x00" + rowID + "\x00" + fieldKey + "\x00" + message))
	return rule + "-" + hex.EncodeToString(sum[:])[:12]
}

// deriveResultID content-addresses a validation result so identical
// validations produce identical artifacts.
func deriveResultID(datasetID, schemaID string, findings []contracts.DatasetValidationFinding) string {
	sum := sha256.Sum256([]byte(datasetID + "\x00" + schemaID))
	for _, f := range findings {
		sum = sha256.Sum256(append(sum[:], []byte(f.FindingID+"\x00"+f.Code+"\x00"+string(f.Severity)+"\x00"+f.RowID+"\x00"+f.FieldKey+"\x00"+f.Message)...))
	}
	return "validation-" + hex.EncodeToString(sum[:])[:16]
}
