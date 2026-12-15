package app

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
)

// ---------------------------------------------------------------------------
// Read API service methods (issue #174)
// ---------------------------------------------------------------------------
//
// These methods back the web UI's read endpoints. They reuse the same recipe
// loader, profile walk and input resolver the TUI and the CLI use, so a form
// rendered from them behaves exactly like a run started from the command
// line. Nothing here duplicates validation: input values go through
// recipes.Recipe.ValidateInputs.

// RecipeDetail is the full form schema of one recipe: everything a run form
// needs to render its controls and explain what the run will produce.
type RecipeDetail struct {
	// ID is the recipe identifier.
	ID string `json:"id"`
	// Title is the human name (falls back to the ID).
	Title string `json:"title"`
	// Version is the recipe's own version string ("" when unset).
	Version string `json:"version,omitempty"`
	// Description is the short summary.
	Description string `json:"description,omitempty"`

	// OutputFormat is the format the recipe presets ("article", "thread",
	// "hybrid"); "" means the run falls back to the configured default.
	OutputFormat string `json:"output_format,omitempty"`
	// FormatLocked reports whether the recipe fixes the output format, so a
	// form can disable and explain the format selector.
	FormatLocked bool `json:"format_locked"`
	// DefaultFormat is the configured default format, offered when the
	// recipe does not lock one.
	DefaultFormat string `json:"default_format,omitempty"`

	// Author is the author layer the recipe was resolved against ("" = the
	// common layer only).
	Author string `json:"author,omitempty"`
	// Layers are the base-relative files that contributed, common first.
	Layers []string `json:"layers,omitempty"`
	// Hash is the merged recipe's provenance hash (recorded on the run).
	Hash string `json:"hash,omitempty"`

	// TopicTemplate is the base the derived topic is built from (the recipe
	// title, or its ID when the title is empty).
	TopicTemplate string `json:"topic_template,omitempty"`
	// TopicDerivation explains how the topic is derived, for the form's help
	// text.
	TopicDerivation string `json:"topic_derivation,omitempty"`

	// Inputs is the ordered input schema the form renders.
	Inputs []RecipeInputOption `json:"inputs"`

	// ExplicitURLs is the recipe's source-policy stance on user-supplied URLs:
	// "required", "optional", "forbidden" ("" when the recipe declares no
	// source policy). The engine only enforces "forbidden", so this is what a
	// run form needs to disable or explain its URL field (issue #177).
	ExplicitURLs string `json:"explicit_urls,omitempty"`
}

// RecipeFieldError is one input validation failure, keyed by the offending
// input name so a form can render it on the right control.
type RecipeFieldError struct {
	// Name is the input the failure belongs to.
	Name string `json:"name"`
	// Code classifies the failure: missing, invalid, or unknown.
	Code string `json:"code"`
	// Message is the human explanation (never contains the raw value).
	Message string `json:"message"`
}

// ResolvedRecipeInput is one declared input with the value the run would use.
type ResolvedRecipeInput struct {
	// Name is the input name.
	Name string `json:"name"`
	// Value is the resolved (provided or default) value.
	Value string `json:"value"`
	// Provided reports whether the caller supplied a value (vs the default).
	Provided bool `json:"provided"`
}

// RecipeValidation is the result of validating recipe input values: the
// derived topic and format the run would use, the resolved values, and the
// per-field errors (empty when Valid).
type RecipeValidation struct {
	// Valid reports whether the values can start a run.
	Valid bool `json:"valid"`
	// Topic is the topic the run would use when the operator gives none.
	Topic string `json:"topic,omitempty"`
	// Format is the output format the recipe presets ("" = configured default).
	Format string `json:"format,omitempty"`
	// Inputs are the resolved values, in declaration order.
	Inputs []ResolvedRecipeInput `json:"inputs"`
	// Errors maps failures onto input names.
	Errors []RecipeFieldError `json:"errors"`
}

// recipeLayers resolves the recipes root and the author layer for a profile
// spec, using exactly the rules a run applies: the editorial bundle root when
// a publication preset is selected, otherwise profiles.root; the author is the
// author segment of the spec, falling back to a simple profiles.name.
func (a *App) recipeLayers(profile string) (root, author string, err error) {
	publication, _, _ := a.get(config.SettingEditorialPublication)
	bundleRoot, _, _ := a.get(config.SettingEditorialBundle)
	if publication != "" && strings.TrimSpace(bundleRoot) != "" {
		root = bundleRoot
	} else {
		root, _, _ = a.get(config.SettingProfilesRoot)
	}
	root = strings.TrimSpace(root)
	if root == "" {
		return "", "", fmt.Errorf("no recipes root: set profiles.root (or select a publication whose bundle root is set)")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", "", fmt.Errorf("resolving recipes root: %w", err)
	}
	return abs, profileSpecAuthor(profile), nil
}

// profileSpecAuthor extracts the author layer a profile spec selects: the
// segment after the last "/" for "<publication>/<author>", the whole spec for
// a bare "<author>", and "" for a spec that selects neither.
func profileSpecAuthor(spec string) string {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return ""
	}
	if i := strings.LastIndex(spec, "/"); i >= 0 {
		if i == len(spec)-1 {
			return ""
		}
		return spec[i+1:]
	}
	return spec
}

// Profiles lists every profile the operator can select, from profiles.root
// and — when an editorial bundle is configured — from that bundle too.
//
// Specs are deduplicated (the first source wins) and sorted, so the list is
// stable across requests.
func (a *App) Profiles() ([]ProfileOption, error) {
	seen := make(map[string]bool)
	var out []ProfileOption
	add := func(opts []ProfileOption) {
		for _, o := range opts {
			if o.Spec == "" || seen[o.Spec] {
				continue
			}
			seen[o.Spec] = true
			out = append(out, o)
		}
	}
	if root, _, _ := a.get(config.SettingProfilesRoot); strings.TrimSpace(root) != "" {
		opts, err := listProfiles(root)
		if err != nil {
			return nil, fmt.Errorf("listing profiles: %w", err)
		}
		add(opts)
	}
	if bundle, _, _ := a.get(config.SettingEditorialBundle); strings.TrimSpace(bundle) != "" {
		opts, err := listProfiles(bundle)
		if err == nil {
			add(opts)
		}
		// An unreadable bundle is not fatal: profiles.root still offers a
		// usable list (the run itself reports the configuration error).
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Spec < out[j].Spec })
	return out, nil
}

// Recipes lists the recipes of the author layer a profile spec selects. An
// empty profile falls back to the configured profiles.name, exactly like a
// run without --profile does.
func (a *App) Recipes(profile string) ([]RecipeOption, error) {
	root, author, err := a.recipeLayers(profile)
	if err != nil {
		return nil, err
	}
	return a.loadRecipeOptions(root, author)
}

// Recipe returns the full form schema of one recipe for a profile spec.
func (a *App) Recipe(id, profile string) (RecipeDetail, error) {
	root, author, err := a.recipeLayers(profile)
	if err != nil {
		return RecipeDetail{}, err
	}
	resolved, err := a.resolveRecipeDoc(root, author, id)
	if err != nil {
		return RecipeDetail{}, err
	}
	return RecipeDetailOf(resolved, a.defaultOutputFormat()), nil
}

// RecipeDetailOf builds the read-API form schema of a resolved recipe.
//
// It is the single definition of that schema: the web endpoints and
// `newsroom recipes show --json` both serve it, so a recipe's inputs, output
// format and topic derivation read identically wherever they are fetched
// from (issue #174).
func RecipeDetailOf(resolved *recipes.Resolved, defaultFormat string) RecipeDetail {
	r := resolved.Recipe
	title := r.Title
	if title == "" {
		title = r.ID
	}
	detail := RecipeDetail{
		ID:              r.ID,
		Title:           title,
		Version:         r.Version,
		Description:     r.Description,
		OutputFormat:    r.OutputFormat,
		FormatLocked:    r.OutputFormat != "",
		DefaultFormat:   defaultFormat,
		Author:          resolved.Author,
		Layers:          resolved.Layers,
		Hash:            resolved.Hash,
		TopicTemplate:   title,
		TopicDerivation: "The topic is the recipe title plus every resolved input as name=value, sorted by input name.",
		Inputs:          recipeInputOptions(r.Inputs),
	}
	if r.Source != nil {
		detail.ExplicitURLs = r.Source.ExplicitURLs
	}
	if detail.Inputs == nil {
		detail.Inputs = []RecipeInputOption{}
	}
	if detail.Layers == nil {
		detail.Layers = []string{}
	}
	return detail
}

// defaultOutputFormat returns the configured default output format ("" when
// unset), for the form's "this is what you get" explanation.
func (a *App) defaultOutputFormat() string {
	v, _, err := a.get(config.SettingOutputFormat)
	if err != nil {
		return ""
	}
	return v
}

// ValidateRecipeInputs validates recipe input values with the recipe's own
// resolver and reports per-field errors plus the derived topic and format.
//
// It never starts a run and never writes anything: it is the source of truth
// the web form validates against before launch.
func (a *App) ValidateRecipeInputs(id, profile string, values map[string]string) (RecipeValidation, error) {
	root, author, err := a.recipeLayers(profile)
	if err != nil {
		return RecipeValidation{}, err
	}
	resolved, err := a.resolveRecipeDoc(root, author, id)
	if err != nil {
		return RecipeValidation{}, err
	}

	res, fieldErrs := resolved.Recipe.ValidateInputs(values)
	out := RecipeValidation{
		Valid:  len(fieldErrs) == 0,
		Format: resolved.Recipe.OutputFormat,
	}
	for _, e := range fieldErrs {
		out.Errors = append(out.Errors, RecipeFieldError{Name: e.Name, Code: e.Code, Message: e.Message})
	}
	if out.Errors == nil {
		out.Errors = []RecipeFieldError{}
	}
	for _, in := range res {
		out.Inputs = append(out.Inputs, ResolvedRecipeInput{Name: in.Name, Value: in.Value, Provided: in.Provided})
	}
	if out.Valid {
		out.Topic = resolved.Recipe.Topic(res)
	}
	if out.Inputs == nil {
		out.Inputs = []ResolvedRecipeInput{}
	}
	return out, nil
}

// resolveRecipeDoc loads one merged recipe document for a root and author.
func (a *App) resolveRecipeDoc(root, author, id string) (*recipes.Resolved, error) {
	loader, err := recipes.NewLoader(root)
	if err != nil {
		return nil, fmt.Errorf("recipes root %s: %w", root, err)
	}
	resolved, err := loader.Resolve(strings.TrimSpace(id), author)
	if err != nil {
		return nil, fmt.Errorf("recipe %q: %w", id, err)
	}
	return resolved, nil
}

// loadRecipeOptions lists a recipes root for one author layer, mapping the
// loader summaries to the display DTO.
func (a *App) loadRecipeOptions(root, author string) ([]RecipeOption, error) {
	loader, err := recipes.NewLoader(root)
	if err != nil {
		return nil, fmt.Errorf("recipes root %s: %w", root, err)
	}
	summaries, err := loader.List(author)
	if err != nil {
		return nil, fmt.Errorf("listing recipes: %w", err)
	}
	out := make([]RecipeOption, 0, len(summaries))
	for _, s := range summaries {
		title := s.Title
		if title == "" {
			title = s.ID
		}
		detail := s.Layer
		if s.OutputFormat != "" {
			detail = s.OutputFormat + " · " + s.Layer
		}
		out = append(out, RecipeOption{
			ID:           s.ID,
			Title:        title,
			Description:  s.Description,
			Version:      s.Version,
			OutputFormat: s.OutputFormat,
			Detail:       detail,
			Inputs:       recipeInputOptions(s.Inputs),
		})
	}
	return out, nil
}
