// Package datasetdiff implements provenance-aware comparison between
// compatible structured datasets (issue #167): align rows by a stable
// key, identify added/removed/changed rows, compute numeric deltas and
// carry the source provenance of BOTH sides.
//
// The comparison is strictly descriptive: it reports what changed, never
// why (NO causal inference by default) — "X increased after Y" would be
// an inference; this package only says "X: 10 -> 12 (+2)".
package datasetdiff

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
)

// Row change kinds.
const (
	// RowAdded: the key exists only in the current dataset.
	RowAdded = "added"

	// RowRemoved: the key exists only in the previous dataset.
	RowRemoved = "removed"

	// RowChanged: the key exists in both but at least one field differs.
	RowChanged = "changed"

	// RowUnchanged: the key exists in both and every field matches.
	RowUnchanged = "unchanged"
)

// MaxKeyFields bounds the alignment key.
const MaxKeyFields = 8

// FieldChange is one field-level difference between two aligned rows.
type FieldChange struct {
	// FieldKey is the field being compared.
	FieldKey string `json:"field_key"`

	// FromState / ToState are the explicit value states on both sides.
	FromState contracts.FieldValueState `json:"from_state"`
	ToState   contracts.FieldValueState `json:"to_state"`

	// From / To are rendered values (empty when unrenderable).
	From string `json:"from"`
	To   string `json:"to"`

	// Delta is the numeric difference (To - From) when BOTH sides carry
	// numbers; nil otherwise. Deltas are descriptive, never causal.
	Delta *float64 `json:"delta,omitempty"`

	// FromSourceIDs / ToSourceIDs carry field-level provenance of each
	// side; the comparison never drops them.
	FromSourceIDs []string `json:"from_source_ids,omitempty"`
	ToSourceIDs   []string `json:"to_source_ids,omitempty"`

	// FromClaimIDs / ToClaimIDs carry field-level claim provenance.
	FromClaimIDs []string `json:"from_claim_ids,omitempty"`
	ToClaimIDs   []string `json:"to_claim_ids,omitempty"`
}

// RowChange is one aligned key and its comparison outcome.
type RowChange struct {
	// Key is the alignment key (rendered key-field values joined by "|").
	Key string `json:"key"`

	// Kind is RowAdded / RowRemoved / RowChanged / RowUnchanged.
	Kind string `json:"kind"`

	// CurrentRowID / PreviousRowID are the row IDs on each side.
	CurrentRowID  string `json:"current_row_id,omitempty"`
	PreviousRowID string `json:"previous_row_id,omitempty"`

	// Fields lists the field-level changes (empty for added/removed
	// rows; added/removed rows carry their full values in the datasets).
	Fields []FieldChange `json:"fields,omitempty"`
}

// Diff is the persisted comparison artifact.
type Diff struct {
	// StableID is the content-addressed diff ID (dataset-diff-<16 hex>).
	StableID string `json:"stable_id"`

	// SchemaID is the shared dataset schema ID both sides declare.
	SchemaID string `json:"schema_id"`

	// KeyFields are the alignment key fields, in order.
	KeyFields []string `json:"key_fields"`

	// CurrentDatasetID / PreviousDatasetID are the compared datasets.
	CurrentDatasetID  string `json:"current_dataset_id"`
	PreviousDatasetID string `json:"previous_dataset_id"`

	// GeneratedAt is the comparison time (UTC).
	GeneratedAt time.Time `json:"generated_at"`

	// Rows lists every key's outcome, sorted deterministically.
	Rows []RowChange `json:"rows"`

	// Added counts rows present only in the current dataset.
	Added int `json:"added"`

	// Removed counts rows present only in the previous dataset.
	Removed int `json:"removed"`

	// Changed counts rows whose fields differ.
	Changed int `json:"changed"`

	// Unchanged counts identical rows.
	Unchanged int `json:"unchanged"`
}

// Input is one comparison request.
type Input struct {
	// Current is the newer dataset.
	Current *contracts.Dataset

	// Previous is the older dataset.
	Previous *contracts.Dataset

	// KeyFields are the fields whose values form the alignment key
	// (1..MaxKeyFields; the schema's uniqueness key is the natural pick).
	KeyFields []string

	// TimeNow overrides the artifact timestamp (defaults to time.Now).
	TimeNow func() time.Time
}

// Compare aligns two compatible datasets by their key fields and reports
// added/removed/changed rows with numeric deltas and two-sided
// provenance. It is deterministic and never infers causality.
func Compare(in Input) (*Diff, error) {
	if in.Current == nil || in.Previous == nil {
		return nil, errors.New("datasetdiff: both datasets are required")
	}
	if in.Current.SchemaID == "" || in.Current.SchemaID != in.Previous.SchemaID {
		return nil, errors.New("datasetdiff: datasets declare different schema IDs; they are not comparable")
	}
	if len(in.KeyFields) == 0 || len(in.KeyFields) > MaxKeyFields {
		return nil, fmt.Errorf("datasetdiff: key fields must be 1..%d", MaxKeyFields)
	}
	for _, k := range in.KeyFields {
		if strings.TrimSpace(k) == "" {
			return nil, errors.New("datasetdiff: empty key field")
		}
	}
	now := time.Now()
	if in.TimeNow != nil {
		now = in.TimeNow().UTC()
	} else {
		now = now.UTC()
	}

	curByKey := indexRows(in.Current, in.KeyFields)
	prevByKey := indexRows(in.Previous, in.KeyFields)

	keys := map[string]bool{}
	for k := range curByKey {
		keys[k] = true
	}
	for k := range prevByKey {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)

	d := &Diff{
		SchemaID:          in.Current.SchemaID,
		KeyFields:         append([]string(nil), in.KeyFields...),
		CurrentDatasetID:  in.Current.StableID,
		PreviousDatasetID: in.Previous.StableID,
		GeneratedAt:       now,
	}
	for _, key := range sorted {
		cur, inCur := curByKey[key]
		prev, inPrev := prevByKey[key]
		switch {
		case !inPrev:
			d.Rows = append(d.Rows, RowChange{Key: key, Kind: RowAdded, CurrentRowID: cur.RowID})
			d.Added++
		case !inCur:
			d.Rows = append(d.Rows, RowChange{Key: key, Kind: RowRemoved, PreviousRowID: prev.RowID})
			d.Removed++
		default:
			fields := compareFields(cur, prev)
			if len(fields) == 0 {
				d.Rows = append(d.Rows, RowChange{Key: key, Kind: RowUnchanged, CurrentRowID: cur.RowID, PreviousRowID: prev.RowID})
				d.Unchanged++
			} else {
				d.Rows = append(d.Rows, RowChange{Key: key, Kind: RowChanged, CurrentRowID: cur.RowID, PreviousRowID: prev.RowID, Fields: fields})
				d.Changed++
			}
		}
	}
	d.StableID = "dataset-diff-" + contentHash(d)
	return d, nil
}

// indexRows maps each row's rendered key to the row. Rows whose key
// fields are missing on both... impossible — a row missing a key field is
// keyed under a per-row sentinel so no row is ever silently dropped and
// key-less rows compare as added/removed (explicit, never coerced).
func indexRows(ds *contracts.Dataset, keyFields []string) map[string]*contracts.DatasetRow {
	out := map[string]*contracts.DatasetRow{}
	for i := range ds.Rows {
		row := &ds.Rows[i]
		parts := make([]string, 0, len(keyFields))
		complete := true
		for _, kf := range keyFields {
			v, ok := row.Values[kf]
			if !ok || v.State != contracts.FieldValueStatePresent {
				complete = false
				break
			}
			parts = append(parts, renderValue(&v))
		}
		key := strings.Join(parts, "|")
		if !complete {
			key = "(missing-key:" + row.RowID + ")"
		}
		out[key] = row
	}
	return out
}

// compareFields diffs the union of field keys, deterministic order.
// From is the PREVIOUS side, To the CURRENT side (deltas are To - From).
func compareFields(cur, prev *contracts.DatasetRow) []FieldChange {
	keys := map[string]bool{}
	for k := range cur.Values {
		keys[k] = true
	}
	for k := range prev.Values {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	var out []FieldChange
	for _, k := range sorted {
		cv, inCur := cur.Values[k]
		pv, inPrev := prev.Values[k]
		if inCur && inPrev && fieldEqual(cv, pv) {
			continue
		}
		fc := FieldChange{FieldKey: k}
		if inPrev {
			fc.FromState = pv.State
			fc.From = renderValue(&pv)
			fc.FromSourceIDs = append([]string(nil), pv.SourceIDs...)
			fc.FromClaimIDs = append([]string(nil), pv.ClaimIDs...)
		} else {
			fc.FromState = contracts.FieldValueStateUnknown
		}
		if inCur {
			fc.ToState = cv.State
			fc.To = renderValue(&cv)
			fc.ToSourceIDs = append([]string(nil), cv.SourceIDs...)
			fc.ToClaimIDs = append([]string(nil), cv.ClaimIDs...)
		} else {
			fc.ToState = contracts.FieldValueStateUnknown
		}
		if inCur && inPrev && cv.State == contracts.FieldValueStatePresent && pv.State == contracts.FieldValueStatePresent &&
			cv.Number != nil && pv.Number != nil {
			delta := *cv.Number - *pv.Number
			fc.Delta = &delta
		}
		out = append(out, fc)
	}
	return out
}

// fieldEqual reports whether two field values are identical: same state
// and same rendered value (provenance differences alone are NOT value
// changes, but they ARE recorded when a value changes).
func fieldEqual(a, b contracts.FieldValue) bool {
	if a.State != b.State {
		return false
	}
	return renderValue(&a) == renderValue(&b)
}

// renderValue renders a field value to a comparable display string.
func renderValue(v *contracts.FieldValue) string {
	switch v.State {
	case contracts.FieldValueStateUnknown:
		return ""
	case contracts.FieldValueStateEmpty:
		return ""
	}
	switch {
	case v.Text != nil:
		return *v.Text
	case v.Number != nil:
		return fmt.Sprintf("%g", *v.Number)
	case v.Boolean != nil:
		if *v.Boolean {
			return "true"
		}
		return "false"
	case v.Date != nil:
		return v.Date.Format("2006-01-02")
	case v.Entity != nil:
		return v.Entity.Kind + ":" + v.Entity.Name
	case v.Ref != nil:
		return string(v.Ref.Kind) + ":" + v.Ref.ID
	case len(v.Items) > 0:
		parts := make([]string, 0, len(v.Items))
		for i := range v.Items {
			parts = append(parts, renderValue(&v.Items[i]))
		}
		return strings.Join(parts, ",")
	}
	return ""
}

func contentHash(d *Diff) string {
	c := *d
	c.StableID = ""
	data, err := json.Marshal(&c)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:16]
}

// PersistDiff writes the comparison artifact to
// <dir>/dataset-diff-<stable-id>.json.
func PersistDiff(d *Diff, dir string) (string, error) {
	if d == nil {
		return "", errors.New("datasetdiff: nil diff")
	}
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("datasetdiff: empty directory")
	}
	data, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return "", err
	}
	path := dir + "/dataset-diff-" + d.StableID + ".json"
	// #nosec G304 -- path is operator-supplied dir + content-addressed file name.
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return "", err
	}
	return path, nil
}
