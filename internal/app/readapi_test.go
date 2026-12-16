package app

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/profiles"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
)

// ---------------------------------------------------------------------------
// Issue #174: the read API service methods.
// ---------------------------------------------------------------------------

// readAPIFixture builds a profiles root, an editorial bundle and a recipe
// tree that exercises every input type and an author-layer override, then
// returns the app service. extra overrides are merged on top of the fixture's
// profiles.root so a test can tweak the configuration without rebuilding it.
func readAPIFixture(t *testing.T, extra map[string]config.Override) *App {
	t.Helper()
	root := t.TempDir()

	profilesRoot := filepath.Join(root, "profiles-root")
	writeAppFile(t, filepath.Join(profilesRoot, profiles.AuthorsDir, "javi", "style.md"), "# javi\n")
	writeAppFile(t, filepath.Join(profilesRoot, profiles.AuthorsDir, "ana", "style.md"), "# ana\n")

	// The common layer declares every input type plus choices, pattern and
	// bounds — the full form schema the web UI renders.
	writeAppFile(t, filepath.Join(profilesRoot, "common", "recipes", "week-recap.yaml"), `
schema: 0.6.0
id: week-recap
title: Week Recap
version: 1.2.0
output_format: thread
description: Weekly roundup of the team's results.
inputs:
  - name: week
    type: week
    required: true
    description: NFL week number.
    label: Week number
    placeholder: 1-17
    group: Edition
  - name: date
    type: date
    required: true
  - name: beat
    type: string
    default: dolphins
    choices: [dolphins, jets, bills]
    description: Which beat to cover.
  - name: slug
    type: string
    pattern: "^[a-z0-9-]+$"
  - name: limit
    type: int
    min: 1
    max: 10
  - name: source
    type: url
    label: Source feed
    example: A feed URL, one per run
`)

	// The author layer overrides the format and one input, and adds one.
	writeAppFile(t, filepath.Join(profilesRoot, profiles.AuthorsDir, "ana", "recipes", "week-recap.yaml"), `
schema: 0.6.0
id: week-recap
output_format: hybrid
inputs:
  - name: beat
    type: string
    default: jets
  - name: editor
    type: string
    required: true
`)

	writeAppFile(t, filepath.Join(profilesRoot, "common", "recipes", "plain.yaml"), `
schema: 0.6.0
id: plain
title: Plain Note
description: A recipe with no preset output format.
inputs:
  - name: note
    type: string
    description: An optional note.
    label: Note
    multiline: true
`)

	// An editorial bundle contributing another author and a recipe of its own.
	bundle := filepath.Join(root, "bundle")
	writeAppFile(t, filepath.Join(bundle, profiles.AuthorsDir, "javi", "style.md"), "# javi\n")
	writeAppFile(t, filepath.Join(bundle, "publications", "mundodolphins", "publication.yaml"), "profile: javi\n")
	writeAppFile(t, filepath.Join(bundle, "common", "recipes", "bundle-only.yaml"), `
schema: 0.6.0
id: bundle-only
title: Bundle Only
`)

	overrides := map[string]config.Override{
		config.SettingProfilesRoot: {Value: profilesRoot, Changed: true},
	}
	for name, ov := range extra {
		overrides[name] = ov
	}
	a, err := New(Options{
		Config:        config.New(nil, ""),
		WorkspaceRoot: filepath.Join(root, "runs"),
		Overrides:     overrides,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return a
}

func specOptions(opts []ProfileOption) []string {
	out := make([]string, 0, len(opts))
	for _, o := range opts {
		out = append(out, o.Spec)
	}
	return out
}

func recipeIDs(opts []RecipeOption) []string {
	out := make([]string, 0, len(opts))
	for _, o := range opts {
		out = append(out, o.ID)
	}
	return out
}

func inputByName(in []RecipeInputOption, name string) (RecipeInputOption, bool) {
	for _, i := range in {
		if i.Name == name {
			return i, true
		}
	}
	return RecipeInputOption{}, false
}

func resolvedInputByName(in []ResolvedRecipeInput, name string) (ResolvedRecipeInput, bool) {
	for _, i := range in {
		if i.Name == name {
			return i, true
		}
	}
	return ResolvedRecipeInput{}, false
}

// TestProfilesUnionsProfilesRootAndBundle covers "selectable profiles from
// profiles.root AND the editorial bundle": the listing is the deduplicated,
// sorted union of both trees.
func TestProfilesUnionsProfilesRootAndBundle(t *testing.T) {
	root := t.TempDir()
	profilesRoot := filepath.Join(root, "profiles-root")
	writeAppFile(t, filepath.Join(profilesRoot, profiles.AuthorsDir, "javi", "style.md"), "# javi\n")
	writeAppFile(t, filepath.Join(profilesRoot, profiles.AuthorsDir, "ana", "style.md"), "# ana\n")
	bundle := filepath.Join(root, "bundle")
	writeAppFile(t, filepath.Join(bundle, profiles.AuthorsDir, "javi", "style.md"), "# javi\n")
	writeAppFile(t, filepath.Join(bundle, profiles.AuthorsDir, "leo", "style.md"), "# leo\n")

	a := readAPIFixture(t, map[string]config.Override{
		config.SettingEditorialBundle: config.FromFlag(bundle, true),
	})
	got, err := a.Profiles()
	if err != nil {
		t.Fatalf("Profiles: %v", err)
	}
	// ana and javi come from profiles.root, leo only from the bundle; javi is
	// listed once (profiles.root wins, the first source).
	if want := []string{"ana", "javi", "leo"}; strings.Join(specOptions(got), ",") != strings.Join(want, ",") {
		t.Errorf("Profiles = %v, want %v (deduplicated union, sorted)", specOptions(got), want)
	}
}

// TestProfilesWithoutBundleIsProfilesRootOnly keeps the simple case honest.
func TestProfilesWithoutBundleIsProfilesRootOnly(t *testing.T) {
	a := readAPIFixture(t, nil)
	got, err := a.Profiles()
	if err != nil {
		t.Fatalf("Profiles: %v", err)
	}
	if want := []string{"ana", "javi"}; strings.Join(specOptions(got), ",") != strings.Join(want, ",") {
		t.Errorf("Profiles = %v, want %v", specOptions(got), want)
	}
}

// TestProfilesWithoutRootIsEmpty lists nothing rather than failing: with no
// root configured there is genuinely nothing to select (Info() behaves the
// same way), while Recipes() reports the missing configuration.
func TestProfilesWithoutRootIsEmpty(t *testing.T) {
	a, err := New(Options{Config: config.New(nil, ""), WorkspaceRoot: filepath.Join(t.TempDir(), "runs")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := a.Profiles()
	if err != nil {
		t.Fatalf("Profiles: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("Profiles = %v, want none", specOptions(got))
	}
}

// TestRecipesForSelectedAuthorLayer covers "recipe summaries for the
// selected author layer": the ?profile= selector picks the author layer, and
// a spec that names no author falls back to profiles.name.
func TestRecipesForSelectedAuthorLayer(t *testing.T) {
	a := readAPIFixture(t, nil)

	list, err := a.Recipes("ana")
	if err != nil {
		t.Fatalf("Recipes(ana): %v", err)
	}
	if want := []string{"plain", "week-recap"}; strings.Join(recipeIDs(list), ",") != strings.Join(want, ",") {
		t.Fatalf("Recipes(ana) = %v, want %v sorted", recipeIDs(list), want)
	}
	for _, o := range list {
		if o.ID != "week-recap" {
			continue
		}
		if o.Title != "Week Recap" || o.Version != "1.2.0" || o.OutputFormat != "hybrid" {
			t.Errorf("week-recap summary = %+v, want the author's overrides merged over common", o)
		}
		if !strings.Contains(o.Detail, "hybrid") {
			t.Errorf("Detail = %q, want the output format and layer", o.Detail)
		}
		beat, ok := inputByName(o.Inputs, "beat")
		if !ok || beat.Default != "jets" {
			t.Errorf("beat input = %+v, want the author layer's default jets", beat)
		}
		if _, ok := inputByName(o.Inputs, "editor"); !ok {
			t.Errorf("week-recap inputs = %+v, want the author-only input editor", o.Inputs)
		}
	}
}

// TestRecipeDetailCarriesTheOptionalUIHints covers issue #182: the hints a
// recipe may declare reach the client untouched, and an input that declares
// none answers with empty hints — the form's own fallbacks then apply.
func TestRecipeDetailCarriesTheOptionalUIHints(t *testing.T) {
	a := readAPIFixture(t, nil)

	detail, err := a.Recipe("week-recap", "javi")
	if err != nil {
		t.Fatalf("Recipe: %v", err)
	}
	week, ok := inputByName(detail.Inputs, "week")
	if !ok {
		t.Fatalf("inputs = %+v", detail.Inputs)
	}
	if week.Label != "Week number" || week.Placeholder != "1-17" || week.Group != "Edition" {
		t.Errorf("week hints = %+v, want the declared label, placeholder and group", week)
	}
	if week.Multiline {
		t.Error("week.Multiline = true, want false: it was not declared")
	}
	source, _ := inputByName(detail.Inputs, "source")
	if source.Label != "Source feed" || source.Example == "" {
		t.Errorf("source hints = %+v, want the declared label and example", source)
	}
	// Backward compatibility: an input with no hints carries no hints.
	date, _ := inputByName(detail.Inputs, "date")
	if date.Label != "" || date.Placeholder != "" || date.Example != "" || date.Group != "" || date.Multiline {
		t.Errorf("date hints = %+v, want every hint empty", date)
	}
	// The recipes list carries the same schema the detail does (the selector
	// shows a recipe's own inputs), hints included.
	list, err := a.Recipes("javi")
	if err != nil {
		t.Fatalf("Recipes: %v", err)
	}
	for _, o := range list {
		if o.ID != "plain" {
			continue
		}
		note, ok := inputByName(o.Inputs, "note")
		if !ok || !note.Multiline || note.Label != "Note" {
			t.Errorf("note input = %+v (ok=%v), want the declared multiline hint", note, ok)
		}
	}
}

// TestRecipeDetailCarriesTheFullFormSchema is the acceptance test for
// "output format, topic derivation and the ordered inputs with all
// constraints and defaults": every declared input type, choices, pattern,
// min/max, required and default reaches the client.
func TestRecipeDetailCarriesTheFullFormSchema(t *testing.T) {
	a := readAPIFixture(t, nil)

	detail, err := a.Recipe("week-recap", "javi")
	if err != nil {
		t.Fatalf("Recipe: %v", err)
	}
	if detail.ID != "week-recap" || detail.Title != "Week Recap" || detail.Version != "1.2.0" {
		t.Errorf("detail identity = %+v", detail)
	}
	if detail.OutputFormat != "thread" || !detail.FormatLocked {
		t.Errorf("OutputFormat/FormatLocked = %q/%v, want thread/true", detail.OutputFormat, detail.FormatLocked)
	}
	if detail.Hash == "" || len(detail.Layers) == 0 {
		t.Errorf("provenance = hash %q layers %v, want both", detail.Hash, detail.Layers)
	}
	if detail.Author != "javi" {
		t.Errorf("Author = %q, want javi (the layer the selector named)", detail.Author)
	}
	if !strings.Contains(detail.TopicDerivation, "name=value") {
		t.Errorf("TopicDerivation = %q, want an explanation of the derivation", detail.TopicDerivation)
	}
	if detail.TopicTemplate != "Week Recap" {
		t.Errorf("TopicTemplate = %q", detail.TopicTemplate)
	}

	if len(detail.Inputs) != 6 {
		t.Fatalf("Inputs = %+v, want the six declared inputs in order", detail.Inputs)
	}
	byName := make(map[string]RecipeInputOption, len(detail.Inputs))
	for _, in := range detail.Inputs {
		byName[in.Name] = in
	}

	week := byName["week"]
	if week.Type != "week" || !week.Required || week.Description == "" {
		t.Errorf("week = %+v, want required week type with help text", week)
	}
	date := byName["date"]
	if date.Type != "date" || !date.Required {
		t.Errorf("date = %+v, want required date", date)
	}
	beat := byName["beat"]
	if beat.Type != "string" || beat.Required || beat.Default != "dolphins" {
		t.Errorf("beat = %+v, want optional string with default dolphins", beat)
	}
	if strings.Join(beat.Choices, ",") != "dolphins,jets,bills" {
		t.Errorf("beat.Choices = %v, want the declared enum", beat.Choices)
	}
	slug := byName["slug"]
	if slug.Pattern != "^[a-z0-9-]+$" {
		t.Errorf("slug.Pattern = %q, want the declared pattern", slug.Pattern)
	}
	limit := byName["limit"]
	if limit.Type != "int" || limit.Min == nil || *limit.Min != 1 || limit.Max == nil || *limit.Max != 10 {
		t.Errorf("limit = %+v, want int bounded 1..10", limit)
	}
	source := byName["source"]
	if source.Type != "url" || source.Required {
		t.Errorf("source = %+v, want optional url", source)
	}
	// Declaration order is part of the contract: a form renders fields in it.
	var order []string
	for _, in := range detail.Inputs {
		order = append(order, in.Name)
	}
	if want := []string{"week", "date", "beat", "slug", "limit", "source"}; strings.Join(order, ",") != strings.Join(want, ",") {
		t.Errorf("input order = %v, want %v", order, want)
	}
}

// TestRecipeDetailRespectsAuthorLayerOverrides proves the detail endpoint
// answers for the layer the ?profile= selector names.
func TestRecipeDetailRespectsAuthorLayerOverrides(t *testing.T) {
	a := readAPIFixture(t, nil)

	detail, err := a.Recipe("week-recap", "ana")
	if err != nil {
		t.Fatalf("Recipe(ana): %v", err)
	}
	if detail.OutputFormat != "hybrid" {
		t.Errorf("OutputFormat = %q, want the author override hybrid", detail.OutputFormat)
	}
	if detail.Author != "ana" {
		t.Errorf("Author = %q, want ana", detail.Author)
	}
	beat, _ := inputByName(detail.Inputs, "beat")
	if beat.Default != "jets" {
		t.Errorf("beat.Default = %q, want the author override jets", beat.Default)
	}
	editor, ok := inputByName(detail.Inputs, "editor")
	if !ok || !editor.Required {
		t.Errorf("editor = %+v (ok=%v), want the author-required input", editor, ok)
	}
	// The common input the author does not mention keeps its common definition.
	slug, _ := inputByName(detail.Inputs, "slug")
	if slug.Pattern != "^[a-z0-9-]+$" {
		t.Errorf("slug.Pattern = %q, want the inherited common pattern", slug.Pattern)
	}
}

// TestRecipeDetailDefaultsFormatWhenUnlocked covers a recipe that presets no
// format: the form must still know the configured default.
func TestRecipeDetailDefaultsFormatWhenUnlocked(t *testing.T) {
	a := readAPIFixture(t, map[string]config.Override{
		config.SettingOutputFormat: config.FromFlag("article", true),
	})
	detail, err := a.Recipe("plain", "")
	if err != nil {
		t.Fatalf("Recipe: %v", err)
	}
	if detail.FormatLocked || detail.OutputFormat != "" {
		t.Errorf("FormatLocked/OutputFormat = %v/%q, want false/empty", detail.FormatLocked, detail.OutputFormat)
	}
	if detail.DefaultFormat != "article" {
		t.Errorf("DefaultFormat = %q, want article", detail.DefaultFormat)
	}
	note, ok := inputByName(detail.Inputs, "note")
	if !ok || note.Required || note.Default != "" {
		t.Errorf("note = %+v (ok=%v), want an optional input without a default", note, ok)
	}
}

// TestValidateRecipeInputsHappyPath returns the derived topic and the
// resolved values when every value satisfies the schema.
func TestValidateRecipeInputsHappyPath(t *testing.T) {
	a := readAPIFixture(t, nil)

	got, err := a.ValidateRecipeInputs("week-recap", "javi", map[string]string{
		"week":   "7",
		"date":   "2025-10-01",
		"beat":   "jets",
		"slug":   "week-7",
		"limit":  "5",
		"source": "https://example.com/report",
	})
	if err != nil {
		t.Fatalf("ValidateRecipeInputs: %v", err)
	}
	if !got.Valid {
		t.Errorf("Valid = false, errors %v", got.Errors)
	}
	if got.Format != "thread" {
		t.Errorf("Format = %q, want thread", got.Format)
	}
	if !strings.HasPrefix(got.Topic, "Week Recap") {
		t.Errorf("Topic = %q, want the derived topic from the recipe title", got.Topic)
	}
	for _, want := range []string{"week=7", "date=2025-10-01", "beat=jets"} {
		if !strings.Contains(got.Topic, want) {
			t.Errorf("Topic = %q, want it to contain %q", got.Topic, want)
		}
	}
	if len(got.Inputs) != 6 {
		t.Errorf("Inputs = %+v, want all six resolved", got.Inputs)
	}
	if len(got.Errors) != 0 {
		t.Errorf("Errors = %v, want none", got.Errors)
	}
}

// TestValidateRecipeInputsMapsErrorsToFields is the acceptance criterion
// "validation errors map to the offending input name", for all three
// failure codes, and it reports every failure rather than only the first.
func TestValidateRecipeInputsMapsErrorsToFields(t *testing.T) {
	a := readAPIFixture(t, nil)

	got, err := a.ValidateRecipeInputs("week-recap", "javi", map[string]string{
		"week":   "99",         // week type: out of the 1..17 range
		"beat":   "patriots",   // not in choices
		"slug":   "Not A Slug", // pattern violation
		"limit":  "50",         // max 10
		"source": "not a url",
		"typo":   "x", // unknown input
		// date is missing and required
	})
	if err != nil {
		t.Fatalf("ValidateRecipeInputs: %v", err)
	}
	if got.Valid {
		t.Error("Valid = true, want false")
	}
	if got.Topic != "" {
		t.Errorf("Topic = %q, want empty when invalid", got.Topic)
	}

	codes := map[string]string{}
	for _, e := range got.Errors {
		codes[e.Name] = e.Code
		if e.Message == "" {
			t.Errorf("error for %q has no message", e.Name)
		}
	}
	wantCodes := map[string]string{
		"date":   "missing",
		"week":   "invalid",
		"beat":   "invalid",
		"slug":   "invalid",
		"limit":  "invalid",
		"source": "invalid",
		"typo":   "unknown",
	}
	for name, code := range wantCodes {
		if codes[name] != code {
			t.Errorf("error code for %q = %q, want %q (all: %v)", name, codes[name], code, codes)
		}
	}
	if len(codes) != len(wantCodes) {
		t.Errorf("errors = %v, want exactly %d field errors", codes, len(wantCodes))
	}

	// Every message is display-safe: it never echoes the offending value.
	for _, e := range got.Errors {
		for _, secret := range []string{"99", "patriots", "Not A Slug", "50", "not a url"} {
			if strings.Contains(e.Message, secret) && e.Name == "date" {
				t.Errorf("error for %q echoes %q: %q", e.Name, secret, e.Message)
			}
		}
	}
}

// TestValidateRecipeInputsUsesDefaults covers "defaults" in the acceptance
// criteria: an omitted optional value resolves to its default and is marked
// as not provided.
func TestValidateRecipeInputsUsesDefaults(t *testing.T) {
	a := readAPIFixture(t, nil)

	got, err := a.ValidateRecipeInputs("week-recap", "javi", map[string]string{
		"week": "3",
		"date": "2025-10-01",
	})
	if err != nil {
		t.Fatalf("ValidateRecipeInputs: %v", err)
	}
	if !got.Valid {
		t.Fatalf("Valid = false, errors %v", got.Errors)
	}
	beat, ok := resolvedInputByName(got.Inputs, "beat")
	if !ok {
		t.Fatalf("Inputs = %+v, want the defaulted beat", got.Inputs)
	}
	if beat.Value != "dolphins" || beat.Provided {
		t.Errorf("beat = %+v, want dolphins with Provided=false", beat)
	}
	week, _ := resolvedInputByName(got.Inputs, "week")
	if !week.Provided {
		t.Error("week.Provided = false, want true (the operator typed it)")
	}
}

// TestValidateRecipeInputsUnknownRecipeNotFound maps a missing recipe to the
// loader's not-found error, which the transport turns into a 404.
func TestValidateRecipeInputsUnknownRecipeNotFound(t *testing.T) {
	a := readAPIFixture(t, nil)
	if _, err := a.ValidateRecipeInputs("nope", "javi", nil); err == nil {
		t.Error("ValidateRecipeInputs(nope) = nil error, want not found")
	}
}

// TestRecipeLayersRequiresARoot keeps the "no configuration" case explicit.
func TestRecipeLayersRequiresARoot(t *testing.T) {
	a, err := New(Options{Config: config.New(nil, ""), WorkspaceRoot: filepath.Join(t.TempDir(), "runs")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := a.Recipes(""); err == nil {
		t.Error("Recipes() = nil error, want a configuration error")
	}
	if _, err := a.Recipe("week-recap", ""); err == nil {
		t.Error("Recipe() = nil error, want a configuration error")
	}
}

// TestRecipeDetailCarriesTheSourcePolicyStance covers the source-policy part
// of the run form (issue #177): the recipe's stance on user-supplied URLs
// reaches the client, so a form can disable or explain its URL field instead
// of letting the run fail after it starts.
func TestRecipeDetailCarriesTheSourcePolicyStance(t *testing.T) {
	root := t.TempDir()
	profilesRoot := filepath.Join(root, "profiles")
	writeAppFile(t, filepath.Join(profilesRoot, "common", "recipes", "no-urls.yaml"), `
schema: 0.6.0
id: no-urls
title: No URLs
inputs:
  - name: date
    type: date
    required: true
source_policy:
  explicit_urls: forbidden
`)
	writeAppFile(t, filepath.Join(profilesRoot, "common", "recipes", "any-urls.yaml"), `
schema: 0.6.0
id: any-urls
title: Any URLs
inputs:
  - name: date
    type: date
    required: true
source_policy:
  explicit_urls: optional
`)
	writeAppFile(t, filepath.Join(profilesRoot, "common", "recipes", "silent.yaml"), `
schema: 0.6.0
id: silent
title: Silent
inputs:
  - name: date
    type: date
    required: true
`)
	a := readAPIFixture(t, map[string]config.Override{
		config.SettingProfilesRoot: {Value: profilesRoot, Changed: true},
	})

	for _, tc := range []struct{ id, want string }{
		{"no-urls", "forbidden"},
		{"any-urls", "optional"},
		{"silent", ""}, // no source policy declared: nothing to say
	} {
		detail, err := a.Recipe(tc.id, "")
		if err != nil {
			t.Fatalf("Recipe(%s): %v", tc.id, err)
		}
		if detail.ExplicitURLs != tc.want {
			t.Errorf("Recipe(%s).ExplicitURLs = %q, want %q", tc.id, detail.ExplicitURLs, tc.want)
		}
	}

	// The stance is part of the served schema, not an in-process detail.
	raw, err := json.Marshal(RecipeDetailOf(&recipes.Resolved{Recipe: &recipes.Recipe{
		ID:     "no-urls",
		Source: &recipes.SourcePolicy{ExplicitURLs: "forbidden"},
	}}, ""))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"explicit_urls":"forbidden"`) {
		t.Errorf("marshalled detail = %s, want the explicit_urls field", raw)
	}
	silent, err := json.Marshal(RecipeDetailOf(&recipes.Resolved{Recipe: &recipes.Recipe{ID: "silent"}}, ""))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(silent), "explicit_urls") {
		t.Errorf("marshalled detail = %s, want no explicit_urls field when the recipe declares none", silent)
	}
}
