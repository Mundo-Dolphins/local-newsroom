package orchestrator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/llm"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
)

// stubAnswerRecorder is the model layer's answer record, substituted for a
// real rotation so a test can control what "answered" means.
type stubAnswerRecorder struct {
	answer llm.Answer
	ok     bool
}

func (s stubAnswerRecorder) Answer() (llm.Answer, bool) { return s.answer, s.ok }

// TestRecordLLMProvenance_RecordsTheAnsweringEndpoint is the ticket's
// requirement, asserted at the one place both the CLI and the TUI pass
// through: after a run, the manifest says whose model wrote the article.
func TestRecordLLMProvenance_RecordsTheAnsweringEndpoint(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	articleURLs := []string{"http://example.test/a"}

	m := testManifest(t, store, "Rotation Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, articleURLs)

	body := "<html><head><title>Alpha</title></head><body><p>Alpha content.</p></body></html>"
	o, svcs := newOrchestrator(t, store, Config{
		Format:       FormatArticle,
		ExplicitURLs: articleURLs,
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			articleURLs[0]: body,
		}},
		Research: &fakeResearch{dossier: testDossier("Rotation Topic", articleURLs[0])},
		Verify:   &fakeVerify{},
		Write:    &fakeWrite{artifact: testArtifact()},
		Check:    &fakeCheck{},
		LLM: stubAnswerRecorder{ok: true, answer: llm.Answer{
			Provider: "local",
			Model:    "llama3.1:8b",
			Duration: 1200 * time.Millisecond,
			Attempts: []llm.Attempt{{Provider: "local", Duration: 1200 * time.Millisecond}},
		}},
	})
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(ctx, m, false)
	if err != nil {
		t.Fatalf("run should succeed: %v", err)
	}
	if res.Status != run.RunStatusSucceeded {
		t.Fatalf("status = %s, want succeeded (err=%v)", res.Status, res.Err)
	}

	provenance := res.Manifest.LLMProvenance
	if provenance == nil {
		t.Fatal("the run recorded no LLM provenance")
	}
	if provenance.Provider != "local" {
		t.Errorf("provider = %q, want local", provenance.Provider)
	}
	if provenance.Model != "llama3.1:8b" {
		t.Errorf("model = %q, want llama3.1:8b", provenance.Model)
	}
	if provenance.DurationMS != 1200 {
		t.Errorf("duration = %dms, want 1200", provenance.DurationMS)
	}
	if provenance.Fallback {
		t.Error("the configured endpoint answered, but the run is flagged as a fallback")
	}
	if err := res.Manifest.Validate(); err != nil {
		t.Fatalf("the recorded manifest is invalid: %v", err)
	}
}

// TestRecordLLMProvenance_FallbackIsFlaggedAndWarned covers the case the
// record exists for: the preferred endpoint was down and another one wrote
// the article.
func TestRecordLLMProvenance_FallbackIsFlaggedAndWarned(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	articleURLs := []string{"http://example.test/a"}

	m := testManifest(t, store, "Fallback Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, articleURLs)

	body := "<html><head><title>Alpha</title></head><body><p>Alpha content.</p></body></html>"
	o, svcs := newOrchestrator(t, store, Config{
		Format:       FormatArticle,
		ExplicitURLs: articleURLs,
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			articleURLs[0]: body,
		}},
		Research: &fakeResearch{dossier: testDossier("Fallback Topic", articleURLs[0])},
		Verify:   &fakeVerify{},
		Write:    &fakeWrite{artifact: testArtifact()},
		Check:    &fakeCheck{},
		LLM: stubAnswerRecorder{ok: true, answer: llm.Answer{
			Provider: "cloud",
			Model:    "gpt-4o-mini",
			Duration: 800 * time.Millisecond,
			Attempts: []llm.Attempt{
				{Provider: "local", Err: llm.Error{Code: "Internal", Message: "connection refused"}, Duration: 30 * time.Second},
				{Provider: "cloud", Duration: 800 * time.Millisecond},
			},
		}},
	})
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(ctx, m, false)
	if err != nil {
		t.Fatalf("run should succeed: %v", err)
	}

	provenance := res.Manifest.LLMProvenance
	if provenance == nil {
		t.Fatal("the run recorded no LLM provenance")
	}
	if !provenance.Fallback {
		t.Error("a run answered by the second endpoint is not flagged as a fallback")
	}
	if len(provenance.Attempts) != 2 {
		t.Fatalf("recorded %d attempts, want 2", len(provenance.Attempts))
	}
	if provenance.Attempts[0].Outcome != run.LLMAttemptFailed {
		t.Errorf("first attempt outcome = %q, want failed", provenance.Attempts[0].Outcome)
	}
	if provenance.Attempts[1].Outcome != run.LLMAttemptAnswered {
		t.Errorf("second attempt outcome = %q, want answered", provenance.Attempts[1].Outcome)
	}

	var warned bool
	for _, w := range res.Manifest.Warnings {
		if w.Code == "llm.fallback_used" {
			warned = true
		}
	}
	if !warned {
		t.Error("a fallback answer raised no run warning")
	}
	if err := res.Manifest.Validate(); err != nil {
		t.Fatalf("the recorded manifest is invalid: %v", err)
	}
}

// TestRecordLLMProvenance_NoRotationRecordsNothing keeps the manifest quiet
// for the common single-endpoint configuration: the model section already says
// where the text came from, and a second record of the same fact is noise.
func TestRecordLLMProvenance_NoRotationRecordsNothing(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	articleURLs := []string{"http://example.test/a"}

	m := testManifest(t, store, "Plain Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, articleURLs)

	body := "<html><head><title>Alpha</title></head><body><p>Alpha content.</p></body></html>"
	o, svcs := newOrchestrator(t, store, Config{
		Format:       FormatArticle,
		ExplicitURLs: articleURLs,
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			articleURLs[0]: body,
		}},
		Research: &fakeResearch{dossier: testDossier("Plain Topic", articleURLs[0])},
		Verify:   &fakeVerify{},
		Write:    &fakeWrite{artifact: testArtifact()},
		Check:    &fakeCheck{},
	})
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(ctx, m, false)
	if err != nil {
		t.Fatalf("run should succeed: %v", err)
	}
	if res.Manifest.LLMProvenance != nil {
		t.Errorf("a run with no rotation recorded %+v", res.Manifest.LLMProvenance)
	}
}

// TestRecordLLMProvenance_NoAnswerRecordsNothing covers a client that is a
// recorder but was never asked for a completion: writing an empty record would
// claim the manifest knows something it does not.
func TestRecordLLMProvenance_NoAnswerRecordsNothing(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	articleURLs := []string{"http://example.test/a"}

	m := testManifest(t, store, "Silent Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, articleURLs)

	body := "<html><head><title>Alpha</title></head><body><p>Alpha content.</p></body></html>"
	o, svcs := newOrchestrator(t, store, Config{
		Format:       FormatArticle,
		ExplicitURLs: articleURLs,
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			articleURLs[0]: body,
		}},
		Research: &fakeResearch{dossier: testDossier("Silent Topic", articleURLs[0])},
		Verify:   &fakeVerify{},
		Write:    &fakeWrite{artifact: testArtifact()},
		Check:    &fakeCheck{},
		LLM:      stubAnswerRecorder{},
	})
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(ctx, m, false)
	if err != nil {
		t.Fatalf("run should succeed: %v", err)
	}
	if res.Manifest.LLMProvenance != nil {
		t.Errorf("a client that answered nothing recorded %+v", res.Manifest.LLMProvenance)
	}
}

// TestRecordLLMProvenance_ParkedAttemptIsRecorded pins the mapping between the
// rotation's vocabulary and the manifest's: a skipped endpoint must be
// distinguishable from one that was called and failed.
func TestRecordLLMProvenance_ParkedAttemptIsRecorded(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	articleURLs := []string{"http://example.test/a"}

	m := testManifest(t, store, "Parked Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, articleURLs)

	body := "<html><head><title>Alpha</title></head><body><p>Alpha content.</p></body></html>"
	o, svcs := newOrchestrator(t, store, Config{
		Format:       FormatArticle,
		ExplicitURLs: articleURLs,
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			articleURLs[0]: body,
		}},
		Research: &fakeResearch{dossier: testDossier("Parked Topic", articleURLs[0])},
		Verify:   &fakeVerify{},
		Write:    &fakeWrite{artifact: testArtifact()},
		Check:    &fakeCheck{},
		LLM: stubAnswerRecorder{ok: true, answer: llm.Answer{
			Provider: "third",
			Model:    "m",
			Attempts: []llm.Attempt{
				{Provider: "first", Skipped: "parked until 2026-12-17 00:00:00 +0000 UTC"},
				{Provider: "second", Err: errors.New("connection refused")},
				{Provider: "third", Duration: 100 * time.Millisecond},
			},
		}},
	})
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(ctx, m, false)
	if err != nil {
		t.Fatalf("run should succeed: %v", err)
	}

	provenance := res.Manifest.LLMProvenance
	if provenance == nil {
		t.Fatal("the run recorded no LLM provenance")
	}
	want := []string{run.LLMAttemptParked, run.LLMAttemptFailed, run.LLMAttemptAnswered}
	if len(provenance.Attempts) != len(want) {
		t.Fatalf("recorded %d attempts, want %d", len(provenance.Attempts), len(want))
	}
	for i, w := range want {
		if provenance.Attempts[i].Outcome != w {
			t.Errorf("attempt %d outcome = %q, want %q", i, provenance.Attempts[i].Outcome, w)
		}
	}
	if !provenance.Fallback {
		t.Error("an answer from the third endpoint is not flagged as a fallback")
	}
}

// TestRecordLLMProvenance_AFailureToRecordDoesNotFailTheRun is the trade-off
// the record makes: the article was written, so a diagnostic that cannot be
// persisted is reported and ignored rather than thrown away with the run.
func TestRecordLLMProvenance_AFailureToRecordDoesNotFailTheRun(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	articleURLs := []string{"http://example.test/a"}

	m := testManifest(t, store, "Unrecordable Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, articleURLs)

	body := "<html><head><title>Alpha</title></head><body><p>Alpha content.</p></body></html>"
	o, svcs := newOrchestrator(t, store, Config{
		Format:       FormatArticle,
		ExplicitURLs: articleURLs,
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			articleURLs[0]: body,
		}},
		Research: &fakeResearch{dossier: testDossier("Unrecordable Topic", articleURLs[0])},
		Verify:   &fakeVerify{},
		Write:    &fakeWrite{artifact: testArtifact()},
		Check:    &fakeCheck{},
		// An empty provider name is rejected by the manifest's own rules, so
		// the record cannot be written.
		LLM: stubAnswerRecorder{ok: true, answer: llm.Answer{Model: "m"}},
	})
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(ctx, m, false)
	if err != nil {
		t.Fatalf("an unrecordable provenance failed the run: %v", err)
	}
	if res.Status != run.RunStatusSucceeded {
		t.Fatalf("status = %s, want succeeded", res.Status)
	}
	if res.Manifest.LLMProvenance != nil {
		t.Error("an invalid provenance was recorded anyway")
	}
}
