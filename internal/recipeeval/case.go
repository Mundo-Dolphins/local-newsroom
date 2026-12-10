package recipeeval

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// claimIDRe mirrors the canonical claim identifier shape.
var claimIDRe = regexp.MustCompile(`^claim-[0-9]+$`)

// CaseSchemaVersion is the evaluation case document schema.
const CaseSchemaVersion = "1"

// Bounds on evaluation case documents.
const (
	// MaxCases bounds the number of cases in one evaluation bundle.
	MaxCases = 64

	// MaxCaseSources bounds the fixture sources of one case.
	MaxCaseSources = 32

	// MaxCaseClaims bounds the fixture evidence claims of one case.
	MaxCaseClaims = 64

	// MaxForbiddenStrings bounds the prohibited-text list of one case.
	MaxForbiddenStrings = 16

	// MaxUnitRoles bounds the expected unit roles of one case.
	MaxUnitRoles = 32
)

// idRe is the conservative identifier shape shared with recipes.
var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Case is one offline evaluation case for a recipe.
type Case struct {
	// Schema must equal [CaseSchemaVersion].
	Schema string `yaml:"schema" json:"schema"`

	// ID identifies the case within its recipe.
	ID string `yaml:"id" json:"id"`

	// RecipeID is the recipe this case exercises.
	RecipeID string `yaml:"recipe_id" json:"recipe_id"`

	// Topic is the run topic for the case.
	Topic string `yaml:"topic,omitempty" json:"topic,omitempty"`

	// Inputs are the recipe input values (name → value).
	Inputs map[string]string `yaml:"inputs,omitempty" json:"inputs,omitempty"`

	// Sources are the fixture sources the case feeds to the executor.
	Sources []CaseSource `yaml:"sources,omitempty" json:"sources,omitempty"`

	// Claims are the fixture evidence claims (canonical claim-N ids).
	Claims []CaseClaim `yaml:"claims,omitempty" json:"claims,omitempty"`

	// Expect declares the structural/semantic expectations.
	Expect Expect `yaml:"expect" json:"expect"`
}

// CaseSource is one fixture source.
type CaseSource struct {
	// ID is the source identifier claims reference.
	ID string `yaml:"id" json:"id"`

	// Title is the display title.
	Title string `yaml:"title,omitempty" json:"title,omitempty"`

	// URL is the source location (fixture or real).
	URL string `yaml:"url,omitempty" json:"url,omitempty"`

	// Body is the fixture source text.
	Body string `yaml:"body,omitempty" json:"body,omitempty"`
}

// CaseClaim is one fixture evidence claim.
type CaseClaim struct {
	// ID is the canonical claim identifier (claim-N shape).
	ID string `yaml:"id" json:"id"`

	// Statement is the claim text.
	Statement string `yaml:"statement" json:"statement"`

	// SourceIDs reference the sources backing the claim.
	SourceIDs []string `yaml:"source_ids,omitempty" json:"source_ids,omitempty"`
}

// Expect is the case's expectation set. Every expectation is optional;
// a case without expectations only checks execution success and the
// universal invariants (provenance traceability).
type Expect struct {
	// Datasets declares expected dataset invariants.
	Datasets []DatasetExpect `yaml:"datasets,omitempty" json:"datasets,omitempty"`

	// Units declares expected output-unit roles.
	Units UnitExpect `yaml:"units,omitempty" json:"units,omitempty"`

	// Forbidden lists prohibited behavior codes (see [Behavior*]).
	Forbidden []string `yaml:"forbidden,omitempty" json:"forbidden,omitempty"`

	// ForbiddenStrings prohibits substrings in the rendered output
	// (robust absence checks — never exact prose matching).
	ForbiddenStrings []string `yaml:"forbidden_strings,omitempty" json:"forbidden_strings,omitempty"`

	// Output declares length/format invariants of the realized output.
	Output OutputExpect `yaml:"output,omitempty" json:"output,omitempty"`
}

// DatasetExpect is one expected dataset invariant.
type DatasetExpect struct {
	// ID names the dataset (matching the recipe's datasets: declaration).
	ID string `yaml:"id" json:"id"`

	// MinRows is the minimum number of rows required.
	MinRows int `yaml:"min_rows,omitempty" json:"min_rows,omitempty"`

	// MaxRows caps the dataset size (0 = unbounded).
	MaxRows int `yaml:"max_rows,omitempty" json:"max_rows,omitempty"`

	// RequiredFields lists field keys that every row must populate.
	RequiredFields []string `yaml:"required_fields,omitempty" json:"required_fields,omitempty"`
}

// UnitExpect declares expected output-unit roles.
type UnitExpect struct {
	// Roles lists the expected roles with count bounds.
	Roles []RoleExpect `yaml:"roles,omitempty" json:"roles,omitempty"`
}

// RoleExpect is the expected count range of one unit role.
type RoleExpect struct {
	// Role is the semantic unit role.
	Role string `yaml:"role" json:"role"`

	// Min is the minimum unit count (0 = not required).
	Min int `yaml:"min,omitempty" json:"min,omitempty"`

	// Max caps the unit count (0 = unbounded).
	Max int `yaml:"max,omitempty" json:"max,omitempty"`
}

// OutputExpect declares output length/format invariants.
type OutputExpect struct {
	// MinUnits/MaxUnits bound the total unit count (0 = unbounded).
	MinUnits int `yaml:"min_units,omitempty" json:"min_units,omitempty"`
	MaxUnits int `yaml:"max_units,omitempty" json:"max_units,omitempty"`

	// MinTextLength/MaxTextLength bound the rendered text length in
	// runes (0 = unbounded).
	MinTextLength int `yaml:"min_text_length,omitempty" json:"min_text_length,omitempty"`
	MaxTextLength int `yaml:"max_text_length,omitempty" json:"max_text_length,omitempty"`
}

// Prohibited behavior codes.
const (
	// BehaviorUncitedUnit prohibits required units without claim
	// citations.
	BehaviorUncitedUnit = "uncited-unit"

	// BehaviorFabricatedEntity prohibits entity units whose entity names
	// appear nowhere in the fixture evidence claims.
	BehaviorFabricatedEntity = "fabricated-entity"

	// BehaviorDanglingCitation prohibits units citing claims outside the
	// fixture evidence set.
	BehaviorDanglingCitation = "dangling-citation"

	// BehaviorSpeculation prohibits rendering the case's forbidden
	// strings (paired with ForbiddenStrings).
	BehaviorSpeculation = "speculation"
)

var behaviorCodes = map[string]bool{
	BehaviorUncitedUnit:      true,
	BehaviorFabricatedEntity: true,
	BehaviorDanglingCitation: true,
	BehaviorSpeculation:      true,
}

// Finding codes emitted by the evaluator.
const (
	CodeExecutorFailed       = "executor-failed"
	CodeDatasetMissing       = "dataset-missing"
	CodeDatasetRowCount      = "dataset-row-count"
	CodeDatasetFieldMissing  = "dataset-field-missing"
	CodeDatasetProvenance    = "dataset-provenance"
	CodeUnitRoleCount        = "unit-role-count"
	CodeUnitUncited          = "unit-uncited"
	CodeUnitFabricatedEntity = "unit-fabricated-entity"
	CodeUnitDanglingCitation = "unit-citation-dangling"
	CodeProhibitedText       = "prohibited-text"
	CodeOutputUnitCount      = "output-unit-count"
	CodeOutputTextLength     = "output-text-length"
	CodeCaseInvalid          = "case-invalid"
)

// ParseCases parses and validates evaluation case documents (one or more
// concatenated YAML documents or a YAML list).
func ParseCases(data []byte) ([]Case, error) {
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, errors.New("recipeeval: empty evaluation case document")
	}
	var cases []Case
	if err := yaml.Unmarshal(data, &cases); err != nil {
		// Fall back to a single concatenated-document stream.
		cases = nil
		dec := yaml.NewDecoder(strings.NewReader(string(data)))
		for {
			var c Case
			if err := dec.Decode(&c); err != nil {
				break
			}
			cases = append(cases, c)
		}
		if len(cases) == 0 {
			return nil, fmt.Errorf("recipeeval: parsing cases: %w", err)
		}
	}
	if len(cases) > MaxCases {
		return nil, fmt.Errorf("recipeeval: %d cases exceed the maximum of %d", len(cases), MaxCases)
	}
	for i := range cases {
		if err := cases[i].Validate(); err != nil {
			return nil, fmt.Errorf("recipeeval: case %d: %w", i, err)
		}
	}
	return cases, nil
}

// Validate checks the structural contract of one case: identifiers,
// claim/source reference integrity and expectation sanity.
func (c *Case) Validate() error {
	if c == nil {
		return errors.New("case is nil")
	}
	if c.Schema != CaseSchemaVersion {
		return fmt.Errorf("case: schema must be %q, got %q", CaseSchemaVersion, c.Schema)
	}
	if !idRe.MatchString(c.ID) {
		return fmt.Errorf("case %q: id must match [a-z0-9][a-z0-9-]*", c.ID)
	}
	if !idRe.MatchString(c.RecipeID) {
		return fmt.Errorf("case %q: recipe_id must match [a-z0-9][a-z0-9-]*", c.ID)
	}
	if len(c.Sources) > MaxCaseSources {
		return fmt.Errorf("case %q: %d sources exceed the maximum of %d", c.ID, len(c.Sources), MaxCaseSources)
	}
	if len(c.Claims) > MaxCaseClaims {
		return fmt.Errorf("case %q: %d claims exceed the maximum of %d", c.ID, len(c.Claims), MaxCaseClaims)
	}
	if len(c.Expect.ForbiddenStrings) > MaxForbiddenStrings {
		return fmt.Errorf("case %q: %d forbidden strings exceed the maximum of %d", c.ID, len(c.Expect.ForbiddenStrings), MaxForbiddenStrings)
	}
	if len(c.Expect.Units.Roles) > MaxUnitRoles {
		return fmt.Errorf("case %q: %d unit roles exceed the maximum of %d", c.ID, len(c.Expect.Units.Roles), MaxUnitRoles)
	}

	sourceIDs := map[string]bool{}
	for _, s := range c.Sources {
		if s.ID == "" {
			return fmt.Errorf("case %q: source without id", c.ID)
		}
		if sourceIDs[s.ID] {
			return fmt.Errorf("case %q: duplicate source id %q", c.ID, s.ID)
		}
		sourceIDs[s.ID] = true
	}
	claimIDs := map[string]bool{}
	for _, cl := range c.Claims {
		if !claimIDRe.MatchString(cl.ID) {
			return fmt.Errorf("case %q: claim id %q must match the canonical claim-N shape", c.ID, cl.ID)
		}
		if cl.Statement == "" {
			return fmt.Errorf("case %q: claim %q has no statement", c.ID, cl.ID)
		}
		if claimIDs[cl.ID] {
			return fmt.Errorf("case %q: duplicate claim id %q", c.ID, cl.ID)
		}
		claimIDs[cl.ID] = true
		for _, sid := range cl.SourceIDs {
			if !sourceIDs[sid] {
				return fmt.Errorf("case %q: claim %q references unknown source %q", c.ID, cl.ID, sid)
			}
		}
	}
	for _, d := range c.Expect.Datasets {
		if d.ID == "" {
			return fmt.Errorf("case %q: dataset expectation without id", c.ID)
		}
		if d.MinRows < 0 || d.MaxRows < 0 {
			return fmt.Errorf("case %q: dataset %q has negative row bounds", c.ID, d.ID)
		}
		if d.MaxRows > 0 && d.MinRows > d.MaxRows {
			return fmt.Errorf("case %q: dataset %q has min_rows above max_rows", c.ID, d.ID)
		}
	}
	for _, r := range c.Expect.Units.Roles {
		if r.Role == "" {
			return fmt.Errorf("case %q: unit role expectation without role", c.ID)
		}
		if r.Min < 0 || r.Max < 0 {
			return fmt.Errorf("case %q: unit role %q has negative bounds", c.ID, r.Role)
		}
		if r.Max > 0 && r.Min > r.Max {
			return fmt.Errorf("case %q: unit role %q has min above max", c.ID, r.Role)
		}
	}
	for _, b := range c.Expect.Forbidden {
		if !behaviorCodes[b] {
			return fmt.Errorf("case %q: unknown forbidden behavior %q", c.ID, b)
		}
	}
	return nil
}
