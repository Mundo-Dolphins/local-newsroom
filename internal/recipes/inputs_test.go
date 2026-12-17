package recipes

import (
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Issue #174: per-field input validation.
//
// Recipe.ValidateInputs is the single source of truth the read API maps onto
// form fields, so its error codes, ordering and display-safety are part of
// the contract.
// ---------------------------------------------------------------------------

// schemaRecipe declares one input of every type plus choices, pattern and
// bounds — the full form schema.
func schemaRecipe() *Recipe {
	return &Recipe{
		Schema: SchemaVersion, ID: "schema", Title: "Schema",
		Inputs: []Input{
			{Name: "week", Type: InputTypeWeek, Required: true},
			{Name: "date", Type: InputTypeDate, Required: true},
			{Name: "league", Type: InputTypeString, Choices: []string{"nfl", "afc"}, Default: "nfl"},
			{Name: "label", Type: InputTypeString, Pattern: `^[A-Z]{3,8}$`},
			{Name: "count", Type: InputTypeInt, Min: intPtr(1), Max: intPtr(5)},
			{Name: "feed", Type: InputTypeURL},
			{Name: "nick", Type: InputTypeString},
			{Name: "material", Type: InputTypeMaterial, Default: "origin=collector"},
		},
	}
}

func errByName(errs []InputError, name string) (InputError, bool) {
	for _, e := range errs {
		if e.Name == name {
			return e, true
		}
	}
	return InputError{}, false
}

// TestValidateInputsHappyPath covers every declared type at once.
func TestValidateInputsHappyPath(t *testing.T) {
	res, errs := schemaRecipe().ValidateInputs(map[string]string{
		"week": "7",
		"date": "2025-10-01T12:00:00Z",
		// league is omitted on purpose: it must fall back to its default
		"label": "RECAP",
		"count": "3",
		"feed":  "https://example.com/feed",
	})
	if len(errs) != 0 {
		t.Fatalf("errors = %+v, want none", errs)
	}
	if len(res) != 7 {
		t.Fatalf("resolved %d inputs, want the seven declared (nick stays absent)", len(res))
	}
	byName := map[string]ResolvedInput{}
	for _, ri := range res {
		byName[ri.Name] = ri
	}
	if byName["league"].Value != "nfl" || byName["league"].Provided {
		t.Errorf("league = %+v, want the default nfl, not provided", byName["league"])
	}
	if _, ok := byName["nick"]; ok {
		t.Error("nick should stay absent (optional, no value)")
	}
}

// TestValidateInputsReportsEveryFieldFailure is the contract the read API
// relies on: all failures, keyed by name, in declaration order.
func TestValidateInputsReportsEveryFieldFailure(t *testing.T) {
	_, errs := schemaRecipe().ValidateInputs(map[string]string{
		"week":   "33",        // out of the week range
		"league": "nba",       // bad choice
		"label":  "ab",        // pattern
		"count":  "9",         // above max
		"feed":   "not a url", // shape
		// date is missing and required
	})
	if len(errs) != 6 {
		t.Fatalf("errors = %+v, want 6", errs)
	}
	// Declaration order: week, date, league, label, count, feed — then the
	// unknown names.
	var order []string
	for _, e := range errs {
		order = append(order, e.Name+":"+e.Code)
	}
	wantOrder := []string{"week:invalid", "date:missing", "league:invalid", "label:invalid", "count:invalid", "feed:invalid"}
	if strings.Join(order, ",") != strings.Join(wantOrder, ",") {
		t.Errorf("error order = %v, want %v", order, wantOrder)
	}
	for _, name := range []string{"league", "label", "count", "feed"} {
		e, ok := errByName(errs, name)
		if !ok || e.Code != InputErrInvalid {
			t.Errorf("%s: %+v (ok=%v), want an invalid error", name, e, ok)
		}
	}
	missing, _ := errByName(errs, "date")
	if missing.Code != InputErrMissing {
		t.Errorf("date code = %q, want missing", missing.Code)
	}
	if !strings.Contains(missing.Message, "nfl") && !strings.Contains(missing.Message, "date") {
		t.Errorf("date message = %q, want it to describe the constraint", missing.Message)
	}
}

// TestValidateInputsUnknownNamesAreSortedAndNamed keeps the closed vocabulary
// deterministic: a form must be able to point at the offending key.
func TestValidateInputsUnknownNamesAreSortedAndNamed(t *testing.T) {
	_, errs := schemaRecipe().ValidateInputs(map[string]string{
		"week": "7", "date": "2025-10-01", "zzz": "1", "aaa": "2", "mmm": "3",
	})
	var names []string
	for _, e := range errs {
		if e.Code != InputErrUnknown {
			t.Errorf("error %+v is not an unknown error", e)
		}
		names = append(names, e.Name)
	}
	if strings.Join(names, ",") != "aaa,mmm,zzz" {
		t.Errorf("unknown names = %v, want aaa,mmm,zzz sorted", names)
	}
}

// TestResolveInputsKeepsFieldPrecedenceOverUnknown keeps ResolveInputs'
// historical behaviour: the first DECLARED field failure is reported, not an
// unknown name, and the message is unchanged.
func TestResolveInputsKeepsFieldPrecedenceOverUnknown(t *testing.T) {
	res, err := schemaRecipe().ResolveInputs(map[string]string{"week": "33", "zzz": "1"})
	if res != nil {
		t.Errorf("resolved = %+v, want nil on error", res)
	}
	if err == nil || !strings.Contains(err.Error(), `input "week"`) {
		t.Errorf("err = %v, want the week field failure", err)
	}
	// With only an unknown name, the unknown error is reported.
	_, err = schemaRecipe().ResolveInputs(map[string]string{
		"week": "7", "date": "2025-10-01", "zzz": "1",
	})
	if err == nil || !strings.Contains(err.Error(), "unknown input") {
		t.Errorf("err = %v, want the unknown-input error", err)
	}
}

// TestInputErrorErrWrapsErrInvalid keeps the CLI/run error contract: the
// first field error is still an ErrInvalid-wrapped message.
func TestInputErrorErrWrapsErrInvalid(t *testing.T) {
	_, errs := schemaRecipe().ValidateInputs(map[string]string{})
	if len(errs) == 0 {
		t.Fatal("want errors")
	}
	err := errs[0].Err()
	if !isErrInvalid(err) {
		t.Errorf("Err() = %v, want it to wrap ErrInvalid", err)
	}
	if got, want := err.Error(), `invalid recipe: missing required input "week" (type week (required))`; got != want {
		t.Errorf("Err() = %q, want %q", got, want)
	}
}

func isErrInvalid(err error) bool {
	type wrapper interface{ Unwrap() error }
	for e := err; e != nil; {
		if e == ErrInvalid {
			return true
		}
		w, ok := e.(wrapper)
		if !ok {
			return false
		}
		e = w.Unwrap()
	}
	return false
}

// TestValidateInputsConstraintMatrix covers the acceptance criterion "every
// input type, choices, pattern, min/max, defaults" as a table.
func TestValidateInputsConstraintMatrix(t *testing.T) {
	cases := []struct {
		name    string
		input   Input
		value   string
		wantErr string // "" when the value is accepted
	}{
		{"int below min", Input{Name: "n", Type: InputTypeInt, Min: intPtr(2)}, "1", "between 2 and"},
		{"int above max", Input{Name: "n", Type: InputTypeInt, Max: intPtr(4)}, "5", "between"},
		{"int not a number", Input{Name: "n", Type: InputTypeInt}, "x", "integer"},
		{"int at min", Input{Name: "n", Type: InputTypeInt, Min: intPtr(2)}, "2", ""},
		{"week below range", Input{Name: "w", Type: InputTypeWeek}, "0", "between 1 and 17"},
		{"week above range", Input{Name: "w", Type: InputTypeWeek}, "18", "between 1 and 17"},
		{"week in range", Input{Name: "w", Type: InputTypeWeek}, "17", ""},
		{"date not a date", Input{Name: "d", Type: InputTypeDate}, "yesterday", "date"},
		{"date iso", Input{Name: "d", Type: InputTypeDate}, "2025-10-01", ""},
		{"date rfc3339", Input{Name: "d", Type: InputTypeDate}, "2025-10-01T08:00:00Z", ""},
		{"url relative", Input{Name: "u", Type: InputTypeURL}, "/feed", "absolute http(s) URL"},
		{"url ftp", Input{Name: "u", Type: InputTypeURL}, "ftp://example.com", "absolute http(s) URL"},
		{"url http", Input{Name: "u", Type: InputTypeURL}, "http://example.com/f", ""},
		{"string too short", Input{Name: "s", Type: InputTypeString, Min: intPtr(4)}, "ab", "shorter than 4"},
		{"string too long", Input{Name: "s", Type: InputTypeString, Max: intPtr(3)}, "abcd", "longer than 3"},
		{"string bad choice", Input{Name: "s", Type: InputTypeString, Choices: []string{"a", "b"}}, "c", "one of a, b"},
		{"string good choice", Input{Name: "s", Type: InputTypeString, Choices: []string{"a", "b"}}, "b", ""},
		{"string bad pattern", Input{Name: "s", Type: InputTypeString, Pattern: `^\d+$`}, "abc", "pattern"},
		{"string good pattern", Input{Name: "s", Type: InputTypeString, Pattern: `^\d+$`}, "12", ""},
		{"string unknown type", Input{Name: "s", Type: "yaml"}, "x", "unknown input type"},
	}
	for _, c := range cases {
		r := &Recipe{Schema: SchemaVersion, ID: "matrix", Title: "Matrix", Inputs: []Input{c.input}}
		_, errs := r.ValidateInputs(map[string]string{c.input.Name: c.value})
		if c.wantErr == "" {
			if len(errs) != 0 {
				t.Errorf("%s: value %q rejected: %+v", c.name, c.value, errs)
			}
			continue
		}
		if len(errs) != 1 {
			t.Errorf("%s: value %q: got %d errors, want 1", c.name, c.value, len(errs))
			continue
		}
		e := errs[0]
		if e.Name != c.input.Name || e.Code != InputErrInvalid {
			t.Errorf("%s: error = %+v, want %s/invalid", c.name, e, c.input.Name)
		}
		if !strings.Contains(e.Message, c.wantErr) {
			t.Errorf("%s: message %q does not mention %q", c.name, e.Message, c.wantErr)
		}
	}
}

// TestValidateInputsTrimsAndDefaults keeps the whitespace and default rules
// the form depends on: values are trimmed, blanks fall back to defaults.
func TestValidateInputsTrimsAndDefaults(t *testing.T) {
	r := &Recipe{
		Schema: SchemaVersion, ID: "trim", Title: "Trim",
		Inputs: []Input{
			{Name: "s", Type: InputTypeString, Default: "fallback"},
			{Name: "n", Type: InputTypeInt},
		},
	}
	res, errs := r.ValidateInputs(map[string]string{"s": "   ", "n": "  7  "})
	if len(errs) != 0 {
		t.Fatalf("errors = %+v", errs)
	}
	byName := map[string]ResolvedInput{}
	for _, ri := range res {
		byName[ri.Name] = ri
	}
	if byName["s"].Value != "fallback" || byName["s"].Provided {
		t.Errorf("s = %+v, want the default (a blank value is no value)", byName["s"])
	}
	if byName["n"].Value != "7" || !byName["n"].Provided {
		t.Errorf("n = %+v, want the trimmed 7, provided", byName["n"])
	}
}

// TestValidateInputsMessagesNeverEchoValues keeps the API display-safe: an
// error message describes the rule, not what the operator typed.
func TestValidateInputsMessagesNeverEchoValues(t *testing.T) {
	r := &Recipe{
		Schema: SchemaVersion, ID: "safe", Title: "Safe",
		Inputs: []Input{
			{Name: "s", Type: InputTypeString, Choices: []string{"yes"}},
			{Name: "n", Type: InputTypeInt},
		},
	}
	_, errs := r.ValidateInputs(map[string]string{"s": "sup3rs3cret", "n": "also-secret"})
	if len(errs) != 2 {
		t.Fatalf("errors = %+v, want 2", errs)
	}
	for _, e := range errs {
		if strings.Contains(e.Message, "sup3rs3cret") || strings.Contains(e.Message, "also-secret") {
			t.Errorf("message %q echoes the offending value", e.Message)
		}
	}
}

// TestValidateInputsRejectsUnknownTypeKeepsFieldMapping covers a recipe file
// that declares a type the engine does not know: the failure still lands on
// the declared field rather than aborting the whole document.
func TestValidateInputsRejectsUnknownTypeKeepsFieldMapping(t *testing.T) {
	r := &Recipe{
		Schema: SchemaVersion, ID: "badtype", Title: "Bad Type",
		Inputs: []Input{
			{Name: "good", Type: InputTypeString},
			{Name: "bad", Type: "yaml", Required: true},
		},
	}
	_, errs := r.ValidateInputs(map[string]string{"bad": "x"})
	e, ok := errByName(errs, "bad")
	if !ok || e.Code != InputErrInvalid {
		t.Fatalf("errors = %+v, want an invalid error on \"bad\"", errs)
	}
	if _, ok := errByName(errs, "good"); ok {
		t.Error("the absent optional input must not produce an error")
	}
}

// TestMaterialInputIsValidated is the recipe-side contract for imported
// material (issue #248).
//
// The recipe layer only checks that the input is declared and non-empty:
// reading a material reference means reading the archive, and a recipe bundle
// must stay loadable on a machine that has no archive configured.
func TestMaterialInputIsValidated(t *testing.T) {
	rec := &Recipe{
		Schema: SchemaVersion, ID: "digest", Title: "Daily digest",
		Inputs: []Input{{
			Name:     "material",
			Type:     InputTypeMaterial,
			Required: true,
		}},
	}

	res, errs := rec.ValidateInputs(map[string]string{
		"material": "origin=phins-news-bot,from=2026-12-15,to=2026-12-15,limit=25",
	})
	if len(errs) != 0 {
		t.Fatalf("errors = %+v, want none", errs)
	}
	if len(res) != 1 || res[0].Type != InputTypeMaterial {
		t.Fatalf("resolved = %+v", res)
	}
	if res[0].Value != "origin=phins-news-bot,from=2026-12-15,to=2026-12-15,limit=25" {
		t.Errorf("value = %q", res[0].Value)
	}

	// An empty reference is refused here, because that much is knowable
	// without an archive.
	if _, errs := rec.ValidateInputs(map[string]string{"material": "   "}); len(errs) == 0 {
		t.Error("an empty material reference was accepted")
	}

	// The type must be one the loader knows.
	bad := &Recipe{
		Schema: SchemaVersion, ID: "bad", Title: "Bad",
		Inputs: []Input{{Name: "material", Type: "corpus"}},
	}
	if err := bad.Validate(); err == nil {
		t.Error("an unknown input type was accepted")
	}
}
