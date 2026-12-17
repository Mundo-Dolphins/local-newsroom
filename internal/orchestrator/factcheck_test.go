package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/factcheck"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
	"github.com/Mundo-Dolphins/local-newsroom/internal/researcher"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/types"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// factCheckDossier is a dossier whose sources say exactly one thing: a final
// score, a third-down count and a tackle count. Nothing else. An artifact that
// restates those is clean; one that invents a quantity is not.
func factCheckDossier(topic, url string) *researcher.ResearchDossier {
	return &researcher.ResearchDossier{
		StableID:    "dossier-factcheck-001",
		Topic:       topic,
		GeneratedAt: testTime,
		Sources: []researcher.SourceReference{{
			StableID:    url,
			OriginalURL: url,
			SourceType:  types.SourceTypeWeb,
			RetrievedAt: testTime,
			Title:       "Broncos beat Dolphins",
			Author:      "Pat haaf",
		}},
		Claims: []researcher.Claim{{
			ID:         "c1",
			Statement:  "Denver won 26-9.",
			Confidence: researcher.ConfidenceHigh,
			Evidence: []researcher.Evidence{{
				SourceID: url,
				Excerpts: []researcher.Excerpt{{
					Text:        "Final 26-9, 2 of 14 on third downs, 53 tackles.",
					StartOffset: 0,
					EndOffset:   45,
				}},
			}},
		}},
	}
}

// factCheckConfig wires a full run whose artifact is the given text.
func factCheckConfig(store *workspace.Store, urls []string, body string, opts *factcheck.Options) Config {
	return Config{
		Format:       FormatArticle,
		ExplicitURLs: urls,
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			urls[0]: "<html><head><title>Alpha</title></head><body><p>Alpha content.</p></body></html>",
		}},
		Research:  &fakeResearch{dossier: factCheckDossier("Fact Check Topic", urls[0])},
		Verify:    &fakeVerify{},
		Write:     &fakeWrite{artifact: factCheckArtifact(body)},
		Check:     &fakeCheck{},
		FactCheck: opts,
	}
}

// factCheckArtifact builds an article whose body is the given text.
func factCheckArtifact(body string) *contracts.EditorialArtifact {
	a := testArtifact()
	a.Body = body
	a.Title = "Broncos beat Dolphins"
	a.ClaimReferences = map[string]contracts.ClaimUsage{
		"c1": {ClaimID: "c1", UsageType: contracts.ClaimUsageCore},
	}
	return a
}

// readFactCheckReport reads the gate's artifact out of a run directory.
func readFactCheckReport(t *testing.T, store *workspace.Store, runID run.RunID) factcheck.Report {
	t.Helper()
	data, err := store.LoadArtifact(runID, factCheckPath)
	if err != nil {
		t.Fatalf("reading the fact-check report: %v", err)
	}
	var r factcheck.Report
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatalf("parsing the fact-check report: %v", err)
	}
	return r
}

// TestRunFactCheck_StaysSilentOnASourcedArticle is the acceptance case that
// matters most: a check that cries wolf gets ignored.
func TestRunFactCheck_StaysSilentOnASourcedArticle(t *testing.T) {
	store := testStore(t)
	url := "http://example.test/a"
	m := testManifest(t, store, "Fact Check Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, []string{url})

	o, svcs := newOrchestrator(t, store, factCheckConfig(store, []string{url},
		"Denver won 26-9 with 53 tackles.", &factcheck.Options{}))
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(context.Background(), m, false)
	if err != nil {
		t.Fatalf("run should succeed: %v", err)
	}
	if res.Status != run.RunStatusSucceeded {
		t.Fatalf("status = %s, want succeeded (err=%v)", res.Status, res.Err)
	}

	report := readFactCheckReport(t, store, res.RunID)
	if !report.Clean {
		t.Fatalf("a sourced article produced findings: %v", report.Findings)
	}
	if report.TotalUnits == 0 {
		t.Error("the report does not say how much of the artifact was checked")
	}
	for _, w := range res.Manifest.Warnings {
		if strings.HasPrefix(w.Code, "factcheck.") {
			t.Errorf("unexpected warning %q: %s", w.Code, w.Message)
		}
	}
}

// TestRunFactCheck_CatchesTheFabricationTheTicketNames is the case the ticket
// exists for: «trailing by 14 points» against a source that only says «2 of 14
// on third downs».
func TestRunFactCheck_CatchesTheFabricationTheTicketNames(t *testing.T) {
	store := testStore(t)
	url := "http://example.test/a"
	m := testManifest(t, store, "Fact Check Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, []string{url})

	o, svcs := newOrchestrator(t, store, factCheckConfig(store, []string{url},
		"Denver led 26-9. Miami trailed by 14 points, and Pat Haaf reported it.", &factcheck.Options{}))
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(context.Background(), m, false)
	if err != nil {
		t.Fatalf("the gate reports, it does not fail: %v", err)
	}

	report := readFactCheckReport(t, store, res.RunID)
	if report.Clean {
		t.Fatal("the fabricated quantity was not reported")
	}

	var units int
	for _, f := range report.Findings {
		if f.Check == factcheck.Units && strings.Contains(f.Span, "14 points") {
			units++
		}
	}
	if units != 1 {
		t.Errorf("the 14-points finding is missing; findings: %v", report.Findings)
	}

	// The warning log carries the same finding, so an operator who never opens
	// the run directory still sees it.
	var warned bool
	for _, w := range res.Manifest.Warnings {
		if strings.HasPrefix(w.Code, "factcheck.") && strings.Contains(w.Message, "14 points") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("the finding did not reach the warnings; got %v", res.Manifest.Warnings)
	}
}

// TestRunFactCheck_ReportsAFabricatedNumberAndName covers both of the checks
// an operator cares about, in one run.
func TestRunFactCheck_ReportsAFabricatedNumberAndName(t *testing.T) {
	store := testStore(t)
	url := "http://example.test/a"
	m := testManifest(t, store, "Fact Check Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, []string{url})

	o, svcs := newOrchestrator(t, store, factCheckConfig(store, []string{url},
		"Denver won 31-9 and Tua Tagovailoa called it a day.", &factcheck.Options{}))
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(context.Background(), m, false)
	if err != nil {
		t.Fatalf("the gate reports, it does not fail: %v", err)
	}
	report := readFactCheckReport(t, store, res.RunID)

	checks := report.CountByCheck()
	if checks[factcheck.Numbers] == 0 {
		t.Errorf("the invented score was not reported: %v", report.Findings)
	}
	if checks[factcheck.Names] == 0 {
		t.Errorf("the invented name was not reported: %v", report.Findings)
	}
}

// TestRunFactCheck_TheAuthorOfASourceIsKnown is the "people who spoke, when the
// run knows it" input: the dossier records the author, and an article naming
// that author is not inventing anyone.
func TestRunFactCheck_TheAuthorOfASourceIsKnown(t *testing.T) {
	store := testStore(t)
	url := "http://example.test/a"
	m := testManifest(t, store, "Fact Check Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, []string{url})

	o, svcs := newOrchestrator(t, store, factCheckConfig(store, []string{url},
		"Denver won 26-9, Pat Haaf reports.", &factcheck.Options{}))
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(context.Background(), m, false)
	if err != nil {
		t.Fatalf("run should succeed: %v", err)
	}
	report := readFactCheckReport(t, store, res.RunID)
	if checks := report.CountByCheck(); checks[factcheck.Names] != 0 {
		t.Errorf("the source's own author was reported as invented: %v", report.Findings)
	}
}

// TestRunFactCheck_FailsTheRunOnlyWhenTheBlueprintSaysSo is the ticket's rule:
// findings are reported, and with blueprint.missing_policy: fail they fail the
// run.
func TestRunFactCheck_FailsTheRunOnlyWhenTheBlueprintSaysSo(t *testing.T) {
	url := "http://example.test/a"

	tests := []struct {
		name    string
		policy  string
		wantErr bool
	}{
		{"no recipe", "", false},
		{"warn", recipes.MissingWarn, false},
		{"fail", recipes.MissingFail, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A store per case: the manifest ID is derived from the topic and
			// the timestamp, so two cases would collide in one workspace.
			store := testStore(t)
			m := testManifest(t, store, "Fact Check Topic", string(run.SourceModeExplicit))
			runTestManifest(m, FormatArticle, false, []string{url})

			cfg := factCheckConfig(store, []string{url},
				"Denver won 31-9.", &factcheck.Options{})
			if tt.policy != "" {
				cfg.Recipe = &recipes.Resolved{
					Recipe: &recipes.Recipe{
						Blueprint: &recipes.Blueprint{MissingPolicy: tt.policy},
					},
					Root: "/tmp",
					Hash: "deadbeef",
				}
			}

			o, svcs := newOrchestrator(t, store, cfg)
			svcs.verify.res = testVerification(svcs.research.dossier)

			res, err := o.Run(context.Background(), m, false)
			if tt.wantErr {
				if err == nil && res.Status == run.RunStatusSucceeded {
					t.Fatal("the run succeeded; it should have failed on the policy")
				}
				return
			}
			if err != nil {
				t.Fatalf("the run failed but the policy is %q: %v", tt.policy, err)
			}
			if res.Status != run.RunStatusSucceeded {
				t.Fatalf("status = %s, want succeeded (err=%v)", res.Status, res.Err)
			}
		})
	}
}

// TestRunFactCheck_DisabledWritesNoReport is what keeps a newsroom that never
// configured the gate from suddenly growing an artifact it did not ask for.
func TestRunFactCheck_DisabledWritesNoReport(t *testing.T) {
	store := testStore(t)
	url := "http://example.test/a"
	m := testManifest(t, store, "Fact Check Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, []string{url})

	o, svcs := newOrchestrator(t, store, factCheckConfig(store, []string{url},
		"Denver won 31-9.", nil))
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(context.Background(), m, false)
	if err != nil {
		t.Fatalf("run should succeed: %v", err)
	}
	if _, err := store.LoadArtifact(res.RunID, factCheckPath); err == nil {
		t.Error("a disabled gate still wrote its report")
	}
}

// TestRunFactCheck_DegradesWhenTheRunProducedNoSourceText is the rule the
// memory guard follows: a data problem is not a factual one. A gate with no
// sources would flag every number in a clean article, and telling an operator
// "17 does not appear in any source" when there are no sources at all is a
// misleading thing to say.
func TestRunFactCheck_DegradesWhenTheRunProducedNoSourceText(t *testing.T) {
	store := testStore(t)
	url := "http://example.test/a"
	m := testManifest(t, store, "Fact Check Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, []string{url})

	// A dossier that fetched a document but recorded no title and no excerpt.
	empty := &researcher.ResearchDossier{
		StableID:    "dossier-factcheck-empty",
		Topic:       "Fact Check Topic",
		GeneratedAt: testTime,
		Sources: []researcher.SourceReference{{
			StableID: url, OriginalURL: url, SourceType: types.SourceTypeWeb, RetrievedAt: testTime,
		}},
	}

	o, svcs := newOrchestrator(t, store, Config{
		Format:       FormatArticle,
		ExplicitURLs: []string{url},
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			url: "<html><head><title>Alpha</title></head><body><p>Alpha content.</p></body></html>",
		}},
		Research:  &fakeResearch{dossier: empty},
		Verify:    &fakeVerify{},
		Write:     &fakeWrite{artifact: factCheckArtifact("Denver won 31-9.")},
		Check:     &fakeCheck{},
		FactCheck: &factcheck.Options{},
	})
	svcs.verify.res = testVerification(empty)

	res, err := o.Run(context.Background(), m, false)
	if err != nil {
		t.Fatalf("a missing source text must not fail the run: %v", err)
	}
	report := readFactCheckReport(t, store, res.RunID)
	if !report.Degraded {
		t.Error("the gate did not record that it could not run")
	}
	if report.DegradedReason == "" {
		t.Error("the record does not say why")
	}
	if len(report.Findings) != 0 {
		t.Errorf("the gate flagged %d finding(s) against no sources at all: %v", len(report.Findings), report.Findings)
	}

	var warned bool
	for _, w := range res.Manifest.Warnings {
		if w.Code == "factcheck.degraded" {
			warned = true
		}
		if strings.HasPrefix(w.Code, "factcheck.") && w.Code != "factcheck.degraded" {
			t.Errorf("unexpected finding warning %q with no sources", w.Code)
		}
	}
	if !warned {
		t.Error("the degradation was not reported; an empty run would look like a clean one")
	}
}

// TestRunFactCheck_BoundsTheWarnings keeps a fabricated article from printing
// three hundred warnings: the manifest carries the alert, the report carries
// the record.
func TestRunFactCheck_BoundsTheWarnings(t *testing.T) {
	store := testStore(t)
	url := "http://example.test/a"
	m := testManifest(t, store, "Fact Check Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, []string{url})

	// Every sentence invents a different number, so each one is its own
	// finding rather than a repeat of one already reported.
	var body strings.Builder
	for i := range 20 {
		fmt.Fprintf(&body, "Zeta Squad scored %d points. ", 400+i)
	}
	o, svcs := newOrchestrator(t, store, factCheckConfig(store, []string{url},
		body.String(), &factcheck.Options{}))
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(context.Background(), m, false)
	if err != nil {
		t.Fatalf("run should succeed: %v", err)
	}

	var factChecks int
	var truncated bool
	for _, w := range res.Manifest.Warnings {
		if strings.HasPrefix(w.Code, "factcheck.") && w.Code != "factcheck.truncated" {
			factChecks++
		}
		if w.Code == "factcheck.truncated" {
			truncated = true
		}
	}
	if factChecks > maxFactCheckWarnings {
		t.Errorf("%d fact-check warnings, want at most %d", factChecks, maxFactCheckWarnings)
	}
	if !truncated {
		t.Error("the overflow was not reported; the operator would think that was all")
	}

	// The full list is still in the report.
	report := readFactCheckReport(t, store, res.RunID)
	if len(report.Findings) <= maxFactCheckWarnings {
		t.Errorf("the report holds only %d findings, want more than %d", len(report.Findings), maxFactCheckWarnings)
	}
}

// TestRunFactCheck_CountsEveryPostOfAThread is the "per post" requirement: the
// report attributes findings to the part of the artifact they were found in.
func TestRunFactCheck_CountsEveryPostOfAThread(t *testing.T) {
	store := testStore(t)
	url := "http://example.test/a"
	m := testManifest(t, store, "Fact Check Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatThread, false, []string{url})

	artifact := testArtifact()
	artifact.ArtifactType = contracts.ArtifactTypeThread
	artifact.Body = ""
	artifact.Posts = []contracts.Post{
		{Order: 0, Body: "Denver won 26-9."},
		{Order: 1, Body: "Miami trailed by 14 points."},
	}

	o, svcs := newOrchestrator(t, store, Config{
		Format:       FormatThread,
		ExplicitURLs: []string{url},
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			url: "<html><head><title>Alpha</title></head><body><p>Alpha content.</p></body></html>",
		}},
		Research:  &fakeResearch{dossier: factCheckDossier("Fact Check Topic", url)},
		Verify:    &fakeVerify{},
		Write:     &fakeWrite{artifact: artifact},
		Check:     &fakeCheck{},
		FactCheck: &factcheck.Options{},
	})
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(context.Background(), m, false)
	if err != nil {
		t.Fatalf("run should succeed: %v", err)
	}
	report := readFactCheckReport(t, store, res.RunID)
	if report.TotalUnits != 3 {
		t.Errorf("total_units = %d, want 3 (title plus two posts)", report.TotalUnits)
	}
	var post = -1
	for _, f := range report.Findings {
		if f.Check == factcheck.Units {
			post = f.Post
		}
	}
	if post != 1 {
		t.Errorf("the finding is attributed to post %d, want 1", post)
	}
}
