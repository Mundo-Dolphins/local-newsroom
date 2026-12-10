// Package datasetunits implements the v0.8 deterministic bridge between
// validated dataset rows/groups and semantic output units (issue #161):
// repeated formats no longer rely on the Writer remembering cardinality
// from prose.
//
// The mapper is declarative and deterministic:
//
//   - one output unit per dataset row (Role), in the declared order;
//   - one grouped unit per group of rows (GroupBy + GroupRole), e.g. a
//     standings unit assembled from grouped rows;
//   - ordered units by a field (OrderBy);
//   - grouped units by category/status (GroupBy);
//   - an optional summary unit (Summary).
//
// Guarantees:
//
//   - No hidden row loss: every dataset row produces exactly one row unit
//     (the mapping refuses to silently drop rows, including when the unit
//     count would exceed the content-plan bound);
//   - Deterministic: units are ordered by the declared order (stable) and
//     the resulting plan's StableID is content-addressed — identical
//     inputs produce identical plans;
//   - Generic: the mapper knows only contract vocabulary (fields, rows,
//     groups), never domain concepts;
//   - The Writer still writes prose: the mapper precomputes the required
//     semantic units (roles, entities, field values, provenance), the
//     Writer realizes them.
//
// Provenance: each row unit carries the row's claim and source references
// (field-level claims included). For the result to pass
// contracts.ContentPlan.Validate, evidence claim IDs must use the
// canonical claim-N shape — the pipeline guarantees that at extraction.
package datasetunits

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
)

// OrderSpec is a declarative ordering expectation over a field.
type OrderSpec struct {
	// Field names a dataset field.
	Field string

	// Direction is "asc" (default) or "desc".
	Direction string
}

// GroupUnitSpec describes the grouped unit produced per group.
type GroupUnitSpec struct {
	// Role is the semantic role of each group unit.
	Role string

	// OrderBy optionally orders the groups by their key.
	OrderBy *OrderSpec
}

// SummarySpec describes the optional summary unit.
type SummarySpec struct {
	// Role is the semantic role of the summary unit.
	Role string
}

// Spec is one dataset-to-units mapping declaration.
type Spec struct {
	// Role is the semantic role of the per-row units (required).
	Role string

	// EntityKind labels the per-row units' entity kind (default
	// "dataset-row").
	EntityKind string

	// NameField names the field whose value becomes the unit's entity
	// name (required).
	NameField string

	// OrderBy orders the row units by a field (stable sort; rows without
	// a comparable value sort last).
	OrderBy *OrderSpec

	// GroupBy names the field rows are grouped by; when set, Group is
	// required and one group unit is produced per group.
	GroupBy string

	// Group describes the per-group units (required when GroupBy is set).
	Group *GroupUnitSpec

	// Summary optionally appends one summary unit.
	Summary *SummarySpec
}

// Mapper builds content-plan units from validated datasets.
type Mapper struct {
	// TimeNow stamps the plan's GeneratedAt (defaults to time.Now).
	TimeNow func() time.Time
}

// New creates a mapper.
func New() *Mapper {
	return &Mapper{TimeNow: time.Now}
}

// PlanInput is one mapping run.
type PlanInput struct {
	// RecipeID records the plan's recipe.
	RecipeID string

	// DatasetID records the plan's input dataset reference.
	DatasetID string

	// Dataset is the validated dataset to map.
	Dataset *contracts.Dataset

	// Spec is the mapping declaration.
	Spec Spec
}

// Map translates a validated dataset into ordered content-plan units.
func (m *Mapper) Map(in PlanInput) ([]contracts.PlanUnit, error) {
	if in.Dataset == nil {
		return nil, errors.New("datasetunits: no dataset provided")
	}
	if err := in.Dataset.Validate(); err != nil {
		return nil, fmt.Errorf("datasetunits: invalid dataset: %w", err)
	}
	spec := in.Spec
	if spec.Role == "" {
		return nil, errors.New("datasetunits: row unit role is required")
	}
	if spec.NameField == "" {
		return nil, errors.New("datasetunits: name field is required")
	}
	if spec.GroupBy != "" && spec.Group == nil {
		return nil, errors.New("datasetunits: group unit spec is required when grouping")
	}
	if spec.Group != nil && spec.Group.Role == "" {
		return nil, errors.New("datasetunits: group unit role is required")
	}

	rows := applyOrder(in.Dataset.Rows, spec.OrderBy)

	units := make([]contracts.PlanUnit, 0, len(rows)+1)
	rowUnits := make([]contracts.PlanUnit, 0, len(rows))
	for _, row := range rows {
		rowUnits = append(rowUnits, rowUnit(row, spec))
	}
	units = append(units, rowUnits...)

	if spec.GroupBy != "" {
		groupUnits := groupUnitsOf(rows, rowUnits, spec)
		units = append(units, groupUnits...)
	}
	if spec.Summary != nil {
		units = append(units, summaryUnit(in.Dataset, spec))
	}

	// No hidden row loss: every dataset row produced exactly one unit.
	if len(rowUnits) != len(in.Dataset.Rows) {
		return nil, fmt.Errorf("datasetunits: row loss detected: %d rows produced %d units", len(in.Dataset.Rows), len(rowUnits))
	}
	for i := range units {
		units[i].ID = fmt.Sprintf("unit-%d", i+1)
	}
	if len(units) > contracts.MaxPlanUnits {
		return nil, fmt.Errorf("datasetunits: %d units exceed the content-plan bound of %d", len(units), contracts.MaxPlanUnits)
	}
	return units, nil
}

// BuildPlan maps a dataset into a validated, deterministic content plan.
func (m *Mapper) BuildPlan(in PlanInput) (*contracts.ContentPlan, error) {
	if in.RecipeID == "" {
		return nil, errors.New("datasetunits: recipe ID is required")
	}
	units, err := m.Map(in)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if m.TimeNow != nil {
		now = m.TimeNow()
	}
	plan := &contracts.ContentPlan{
		RecipeID:            in.RecipeID,
		Format:              "article",
		Units:               units,
		GeneratedAt:         now.UTC(),
		InputVerificationID: in.DatasetID,
	}
	plan.StableID = derivePlanID(plan)
	if err := plan.Validate(); err != nil {
		return nil, fmt.Errorf("datasetunits: mapped plan does not validate: %w", err)
	}
	return plan, nil
}

func rowUnit(row contracts.DatasetRow, spec Spec) contracts.PlanUnit {
	name, hasName := rowName(row, spec.NameField)
	u := contracts.PlanUnit{
		Role:      spec.Role,
		Title:     name,
		Entity:    &contracts.PlanEntity{Kind: entityKind(spec), Name: nameOrRowID(name, row.RowID)},
		Fields:    renderFields(row, spec),
		ClaimIDs:  rowClaimIDs(row),
		SourceIDs: append([]string{}, row.SourceIDs...),
		Required:  true,
		Supported: false, // recomputed by the engine's claim check
	}
	if !hasName {
		// The row exists but its name field is not populated: keep the
		// unit (no hidden row loss) with the row ID as the entity name.
		u.Entity.Name = row.RowID
	}
	return u
}

func groupUnitsOf(rows []contracts.DatasetRow, rowUnits []contracts.PlanUnit, spec Spec) []contracts.PlanUnit {
	type group struct {
		key   string
		units []contracts.PlanUnit
	}
	var groups []group
	index := map[string]*group{}
	for _, u := range rowUnits {
		key := groupKeyOf(u, spec)
		g, ok := index[key]
		if !ok {
			g = &group{key: key}
			index[key] = g
			groups = append(groups, *g)
		}
		g.units = append(g.units, u)
	}
	keys := make([]string, 0, len(groups))
	for _, g := range groups {
		keys = append(keys, g.key)
	}
	if spec.Group.OrderBy != nil {
		sort.SliceStable(groups, func(i, j int) bool {
			if spec.Group.OrderBy.Direction == "desc" {
				return groups[i].key > groups[j].key
			}
			return groups[i].key < groups[j].key
		})
	} else {
		sort.Strings(keys)
		ordered := make([]group, 0, len(groups))
		for _, k := range keys {
			ordered = append(ordered, *index[k])
		}
		groups = ordered
	}

	out := make([]contracts.PlanUnit, 0, len(groups))
	for _, g := range groups {
		var names []string
		for _, u := range g.units {
			if u.Entity != nil {
				names = append(names, u.Entity.Name)
			}
		}
		u := contracts.PlanUnit{
			Role:   spec.Group.Role,
			Title:  g.key,
			Entity: &contracts.PlanEntity{Kind: spec.GroupBy, Name: g.key},
			Fields: map[string]string{
				"members": strings.Join(names, ", "),
				"rows":    strconv.Itoa(len(g.units)),
			},
			Required:  true,
			Supported: false,
		}
		out = append(out, u)
	}
	return out
}

func summaryUnit(dataset *contracts.Dataset, spec Spec) contracts.PlanUnit {
	groupCount := 0
	if spec.GroupBy != "" {
		seen := map[string]bool{}
		for _, row := range dataset.Rows {
			if key, ok := renderValue(rowField(row, spec.GroupBy)); ok {
				seen[key] = true
			}
		}
		groupCount = len(seen)
	}
	return contracts.PlanUnit{
		Role:      spec.Summary.Role,
		Title:     "Summary",
		Fields:    map[string]string{"rows": strconv.Itoa(len(dataset.Rows)), "groups": strconv.Itoa(groupCount)},
		Required:  true,
		Supported: false,
	}
}

// applyOrder sorts rows by the declared order (stable); rows without a
// comparable value always sort last, so ordering never hides data.
func applyOrder(rows []contracts.DatasetRow, order *OrderSpec) []contracts.DatasetRow {
	out := append([]contracts.DatasetRow{}, rows...)
	if order == nil || order.Field == "" {
		return out
	}
	desc := order.Direction == "desc"
	sort.SliceStable(out, func(i, j int) bool {
		vi, oi := renderValue(rowField(out[i], order.Field))
		vj, oj := renderValue(rowField(out[j], order.Field))
		if !oi && !oj {
			return false
		}
		if !oi {
			return false // missing values last
		}
		if !oj {
			return true
		}
		if desc {
			return vi > vj
		}
		return vi < vj
	})
	return out
}

func rowField(row contracts.DatasetRow, key string) contracts.FieldValue {
	return row.Values[key]
}

func rowName(row contracts.DatasetRow, nameField string) (string, bool) {
	v := rowField(row, nameField)
	if v.State != contracts.FieldValueStatePresent {
		return "", false
	}
	return renderValue(v)
}

func nameOrRowID(name, rowID string) string {
	if name == "" {
		return rowID
	}
	return name
}

func groupKeyOf(u contracts.PlanUnit, spec Spec) string {
	if u.Entity != nil && u.Fields != nil {
		// The group key is the row's GroupBy field value; the unit's
		// entity name came from NameField, so re-derive from fields.
		if v, ok := u.Fields[spec.GroupBy]; ok && v != "" {
			return v
		}
	}
	return "(ungrouped)"
}

func entityKind(spec Spec) string {
	if spec.EntityKind != "" {
		return spec.EntityKind
	}
	return "dataset-row"
}

func rowClaimIDs(row contracts.DatasetRow) []string {
	seen := map[string]bool{}
	var out []string
	add := func(ids []string) {
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	add(row.ClaimIDs)
	for _, key := range sortedValueKeys(row.Values) {
		add(row.Values[key].ClaimIDs)
	}
	return out
}

// renderFields renders every declared field value of the row as a
// deterministic string map (the unit's semantic fields).
func renderFields(row contracts.DatasetRow, spec Spec) map[string]string {
	out := make(map[string]string, len(row.Values))
	for _, key := range sortedValueKeys(row.Values) {
		if rendered, ok := renderValue(row.Values[key]); ok {
			out[key] = rendered
		}
	}
	return out
}

func sortedValueKeys(m map[string]contracts.FieldValue) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// renderValue renders a field value deterministically; unknown/empty
// states render as "" with ok=false (the field is omitted).
func renderValue(val contracts.FieldValue) (string, bool) {
	switch {
	case val.State != contracts.FieldValueStatePresent:
		return "", false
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
			rendered, ok := renderValue(item)
			if ok {
				parts = append(parts, rendered)
			}
		}
		return strings.Join(parts, ", "), true
	}
	return "", false
}

// derivePlanID content-addresses the plan so identical mappings produce
// identical plans.
func derivePlanID(plan *contracts.ContentPlan) string {
	sum := sha256.Sum256([]byte(plan.RecipeID + "\x00" + plan.InputVerificationID + "\x00" + plan.Format))
	for _, u := range plan.Units {
		keys := make([]string, 0, len(u.Fields))
		for k := range u.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		line := u.ID + "\x00" + u.Role + "\x00" + u.Title
		if u.Entity != nil {
			line += "\x00" + u.Entity.Kind + "\x00" + u.Entity.Name
		}
		for _, k := range keys {
			line += "\x00" + k + "=" + u.Fields[k]
		}
		sum = sha256.Sum256(append(sum[:], []byte(line)...))
	}
	return "plan-" + hex.EncodeToString(sum[:])[:16]
}
