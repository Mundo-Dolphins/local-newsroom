package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/orchestrator"
	"github.com/Mundo-Dolphins/local-newsroom/internal/profiles"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
)

// ---------------------------------------------------------------------------
// Issue #172: the UI-agnostic application service.
// ---------------------------------------------------------------------------

// writeAppFile writes one file (creating parent directories).
func writeAppFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestInfoProfilesFromBundleWithPublicationPreset is the acceptance test for
// issue #172's Info() contract: when a publication is selected, the profile
// listing comes from the editorial bundle (not profiles.root), the preset's
// own profile reference is exposed as the preselection, and every recipe
// option carries its declared input schema.
func TestInfoProfilesFromBundleWithPublicationPreset(t *testing.T) {
	root := t.TempDir()

	// A profiles root that must NOT be used while a publication is selected.
	profilesRoot := filepath.Join(root, "profiles-root")
	writeAppFile(t, filepath.Join(profilesRoot, profiles.AuthorsDir, "outsider", "style.md"), "# outsider\n")

	// An editorial bundle with its own author layer, a publication whose
	// preset names profile "javi", and a recipe with declared inputs.
	bundle := filepath.Join(root, "bundle")
	writeAppFile(t, filepath.Join(bundle, profiles.AuthorsDir, "javi", "style.md"), "# javi\n")
	writeAppFile(t, filepath.Join(bundle, profiles.AuthorsDir, "ana", "style.md"), "# ana\n")
	writeAppFile(t, filepath.Join(bundle, "publications", "mundodolphins", "publication.yaml"),
		"profile: javi\nlanguage: es\nrenderer: thread\n")
	writeAppFile(t, filepath.Join(bundle, "common", "recipes", "standings-recap.yaml"), `
schema: 0.6.0
id: standings-recap
title: Standings Recap
version: 1.0.0
output_format: thread
description: Weekly standings feature.
inputs:
  - name: week
    type: week
    required: true
  - name: date
    type: date
    default: "2025-10-01"
`)

	cfg := config.New(nil, "")
	a, err := New(Options{
		Config:        cfg,
		WorkspaceRoot: filepath.Join(root, "runs"),
		Overrides: map[string]config.Override{
			config.SettingEditorialBundle:      {Value: bundle, Changed: true},
			config.SettingEditorialPublication: {Value: "mundodolphins", Changed: true},
			config.SettingProfilesRoot:         {Value: profilesRoot, Changed: true},
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	info, err := a.Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}

	var specs []string
	for _, p := range info.Profiles {
		specs = append(specs, p.Spec)
	}
	if strings.Join(specs, ",") != "ana,javi" {
		t.Errorf("Profiles = %v, want the bundle's authors [ana javi] (not profiles.root)", specs)
	}
	if info.ProfilePreset != "javi" {
		t.Errorf("ProfilePreset = %q, want javi (the preset's profile reference)", info.ProfilePreset)
	}

	if len(info.Recipes) != 1 || info.Recipes[0].ID != "standings-recap" {
		t.Fatalf("Recipes = %+v, want the bundle recipe standings-recap", info.Recipes)
	}
	inputs := info.Recipes[0].Inputs
	if len(inputs) != 2 {
		t.Fatalf("Inputs = %+v, want the recipe's two declared inputs", inputs)
	}
	if inputs[0].Name != "week" || inputs[0].Type != "week" || !inputs[0].Required {
		t.Errorf("input[0] = %+v, want week/week/required", inputs[0])
	}
	if inputs[1].Name != "date" || inputs[1].Default != "2025-10-01" {
		t.Errorf("input[1] = %+v, want date with default 2025-10-01", inputs[1])
	}
}

// TestInfoProfilesFromProfilesRootWithoutPublication keeps the legacy
// behavior: without a publication, the profiles come from profiles.root and
// no preset preselection is exposed.
func TestInfoProfilesFromProfilesRootWithoutPublication(t *testing.T) {
	root := t.TempDir()
	profilesRoot := filepath.Join(root, "profiles-root")
	writeAppFile(t, filepath.Join(profilesRoot, profiles.AuthorsDir, "javi", "style.md"), "# javi\n")

	a, err := New(Options{
		Config:        config.New(nil, ""),
		WorkspaceRoot: filepath.Join(root, "runs"),
		Overrides: map[string]config.Override{
			config.SettingProfilesRoot: {Value: profilesRoot, Changed: true},
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	info, err := a.Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if len(info.Profiles) != 1 || info.Profiles[0].Spec != "javi" {
		t.Errorf("Profiles = %+v, want [javi] from profiles.root", info.Profiles)
	}
	if info.ProfilePreset != "" {
		t.Errorf("ProfilePreset = %q, want empty without a publication", info.ProfilePreset)
	}
}

// TestListProfiles walks a synthetic profiles tree (root authors plus
// per-publication authors).
func TestListProfiles(t *testing.T) {
	root := t.TempDir()
	mk := func(p string) {
		t.Helper()
		writeAppFile(t, p, "# x")
	}
	mk(filepath.Join(root, profiles.AuthorsDir, "javi", "style.md"))
	mk(filepath.Join(root, "pub1", profiles.AuthorsDir, "ana", "style.md"))
	mk(filepath.Join(root, "pub1", profiles.AuthorsDir, "bob", "style.md"))
	mk(filepath.Join(root, "pub2", profiles.AuthorsDir, "ana", "style.md"))
	mk(filepath.Join(root, "notauth", "style.md")) // a plain directory, no authors

	got, err := listProfiles(root)
	if err != nil {
		t.Fatalf("listProfiles: %v", err)
	}
	var specs []string
	for _, p := range got {
		specs = append(specs, p.Spec)
	}
	want := []string{"javi", "pub1/ana", "pub1/bob", "pub2/ana"}
	if strings.Join(specs, ",") != strings.Join(want, ",") {
		t.Errorf("profiles = %v, want %v", specs, want)
	}
}

// TestAppStartCycleLifecycle exercises the single-flight cycle management
// (begin, cancel, done, in-flight reporting, graceful drain) without the
// pipeline: the work function is a stub.
func TestAppStartCycleLifecycle(t *testing.T) {
	root := t.TempDir()
	a, err := New(Options{Config: config.New(nil, ""), WorkspaceRoot: root})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	m, err := run.NewManifest(run.NewManifestParams{
		Workspace:  run.Workspace{Name: "default", Path: root},
		Topic:      "stub",
		SourceMode: run.SourceModeExplicit,
		Stages:     run.CanonicalStages(),
	})
	if err != nil {
		t.Fatalf("NewManifest: %v", err)
	}

	// Work blocks until the cycle context is cancelled (simulates a long
	// pipeline waiting to be cancelled).
	err = a.StartCycle(context.Background(), string(m.ID), func() (string, bool, error) {
		<-a.runCtx.Done()
		return string(m.ID), true, nil
	})
	if err != nil {
		t.Fatalf("StartCycle: %v", err)
	}
	if got := a.InFlight(); got != string(m.ID) {
		t.Fatalf("InFlight = %q, want the run id", got)
	}
	// A second cycle must be refused while one is in flight.
	if err := a.StartCycle(context.Background(), "second", func() (string, bool, error) {
		return "x", true, nil
	}); err == nil {
		t.Error("a second StartCycle while one is running must be refused")
	}
	// Cancel and drain.
	a.Cancel()
	deadline := time.After(10 * time.Second)
	select {
	case <-a.Done():
	case <-deadline:
		t.Fatal("the cycle did not finish after cancellation")
	}
	a.WaitInFlight()
	if got := a.InFlight(); got != "" {
		t.Errorf("InFlight = %q after completion, want empty", got)
	}
}

// TestSourceModeFromString maps wizard labels to manifest source modes.
func TestSourceModeFromString(t *testing.T) {
	cases := map[string]run.SourceMode{
		"auto (search)":       run.SourceModeDiscovered,
		"discovered (search)": run.SourceModeDiscovered,
		"explicit":            run.SourceModeExplicit,
		"supplement":          run.SourceModeSupplement,
		"":                    run.SourceModeDiscovered,
	}
	for in, want := range cases {
		if got := sourceModeFromString(in); got != want {
			t.Errorf("sourceModeFromString(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestMaxSourcesOrDefault checks the default-bound logic.
func TestMaxSourcesOrDefault(t *testing.T) {
	if got := maxSourcesOrDefault(0); got != orchestrator.DefaultMaxSources {
		t.Errorf("zero = %d, want the default %d", got, orchestrator.DefaultMaxSources)
	}
	if got := maxSourcesOrDefault(-4); got != orchestrator.DefaultMaxSources {
		t.Errorf("negative = %d, want the default", got)
	}
	if got := maxSourcesOrDefault(3); got != 3 {
		t.Errorf("positive = %d, want 3", got)
	}
}

// TestDedupeURLs checks trimming, dedup, and empty filtering.
func TestDedupeURLs(t *testing.T) {
	got := dedupeURLs([]string{" http://a ", "http://a", "http://b", "", "   "})
	if len(got) != 2 || got[0] != "http://a" || got[1] != "http://b" {
		t.Errorf("dedupe = %v", got)
	}
}
