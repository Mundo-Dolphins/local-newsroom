package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// recFixtureTree writes two common-layer recipes: one about player
// workouts, one about postgame analysis.
func recFixtureTree(t *testing.T, root string) {
	t.Helper()
	writeFile := func(rel, content string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	writeFile("common/recipes/player-workouts.yaml", `schema: "0.6.0"
id: player-workouts
title: Player Workouts
description: Weekly workout log recap for the training facility.
inputs:
  - name: week
    type: int
    required: true
source_policy:
  preferred_domains: [.teamwebsite.com]
`)
	writeFile("common/recipes/postgame-analysis.yaml", `schema: "0.6.0"
id: postgame-analysis
title: Postgame Analysis
description: Deep dive into the game results and play-by-play.
output_format: article
`)
}

func TestRecipesRecommendRanksTopicMatch(t *testing.T) {
	setHermeticEnv(t)
	root := t.TempDir()
	recFixtureTree(t, root)
	out := captureStdout(t, func() {
		if err := runCommand(t, "recipes", "recommend", "--profile-root", root, "--topic", "player workout logs this week", "--input", "week=3"); err != nil {
			t.Fatalf("recommend: %v", err)
		}
	})
	first := strings.Index(out, "player-workouts")
	second := strings.Index(out, "postgame-analysis")
	if first < 0 || second < 0 || first > second {
		t.Errorf("workouts must rank first, got:\n%s", out)
	}
	if !strings.Contains(out, "topic-match") {
		t.Errorf("missing topic-match reason:\n%s", out)
	}
	if !strings.Contains(out, "input-shape") {
		t.Errorf("missing input-shape reason:\n%s", out)
	}
	if !strings.Contains(out, "Advisory ranking") {
		t.Errorf("output must stress that the ranking is advisory:\n%s", out)
	}
}

func TestRecipesRecommendJSON(t *testing.T) {
	setHermeticEnv(t)
	root := t.TempDir()
	recFixtureTree(t, root)
	out := captureStdout(t, func() {
		if err := runCommand(t, "recipes", "recommend", "--profile-root", root, "--topic", "game analysis", "--format", "json"); err != nil {
			t.Fatalf("recommend json: %v", err)
		}
	})
	if !strings.Contains(out, `"recipe_id": "postgame-analysis"`) {
		t.Errorf("json output missing recipe id:\n%s", out)
	}
	if !strings.Contains(out, `"signals"`) {
		t.Errorf("json output missing signals:\n%s", out)
	}
}

func TestRecipesRecommendValidation(t *testing.T) {
	setHermeticEnv(t)
	root := t.TempDir()
	recFixtureTree(t, root)
	if err := runCommand(t, "recipes", "recommend", "--profile-root", root); err == nil {
		t.Error("missing --topic accepted")
	}
	if err := runCommand(t, "recipes", "recommend", "--profile-root", root, "--topic", "x", "--input", "bad"); err == nil {
		t.Error("invalid --input accepted")
	}
	if err := runCommand(t, "recipes", "recommend", "--profile-root", root, "--topic", "x", "--format", "xml"); err == nil {
		t.Error("invalid --format accepted")
	}
}
