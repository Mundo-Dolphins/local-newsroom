// This file is the v0.7 release gate (issue #154): offline, deterministic
// end-to-end tests for the editorial memory and learning loop.
//
// Scenario map (issue #154):
//
//  1. run stores entity/fact memory          TestE2E_v07_RunStoresEntityAndFactMemory
//  2. second run reuses memory hints         TestE2E_v07_SecondRunReusesMemoryHints
//  3. stale volatile fact re-verification    TestE2E_v07_StaleVolatileFactTriggersReverification
//  4. memory-only fact cannot be a claim     TestE2E_v07_MemoryOnlyFactFailsFinalCheck
//  5. generated output imported with edits   TestE2E_v07_EditedOutputImportedWithHumanEdits
//  6. diff classification stored             TestE2E_v07_DiffClassificationAndCorrectionStored
//  7. repeated feedback produces suggestion   TestE2E_v07_RepeatedFeedbackProducesSuggestions
//  8. suggestion accepted/rejected           TestE2E_v07_SuggestionReviewAcceptAndReject
//  9. correction raises verification         TestE2E_v07_CorrectionRaisesVerificationPriority
//  10. forget/invalidate behavior             TestE2E_v07_InvalidateAndForgetViaCLI
//  11. secret sweep                           TestE2E_v07_SecretSweepOnMemoryWrites
//  12. restart/reload persistence             TestE2E_v07_RestartReusesPersistedMemory
//  13. v0.6 publishing stays compatible       TestE2E_v07_V06PipelineCompatibleWithMemoryEnabled
//
// Every scenario runs the real binary against the offline fakes (fake LLM,
// fake article server) plus an isolated SQLite memory database. No external
// service is contacted and no scenario depends on wall-clock-sensitive
// behavior beyond the freshness windows seeded explicitly below.
package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/correctionmemory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/entitymemory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
	"github.com/Mundo-Dolphins/local-newsroom/internal/researcher"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/suggestions"
)

const (
	// v7Topic mentions the fixture entity by alias ("Acme") so the memory
	// hint projection resolves it.
	v7Topic = "Acme Corp budget approval and renewable energy"

	// v7EntityID is the caller-chosen stable ID of the fixture entity.
	v7EntityID = "entity-acme-corp"

	// v7EntityName is the entity's canonical name (resolved via the "Acme"
	// alias mention above).
	v7EntityName = "Acme Corp"

	// v7MemoryValue is the memory-only fact used by the no-bypass scenario.
	// The claim crafted for that scenario echoes this value verbatim.
	v7MemoryValue = "Acme Corp plays its home matches at Harmon Field"
)

// ---------------------------------------------------------------------------
// Environment
// ---------------------------------------------------------------------------

// v7Env is a bEnv plus an isolated memory database and helpers that always
// run with editorial memory enabled.
type v7Env struct {
	*bEnv
	dbPath string
}

func newV7Env(t *testing.T) *v7Env {
	t.Helper()
	e := newBEnv(t)
	return &v7Env{bEnv: e, dbPath: filepath.Join(t.TempDir(), "memory.db")}
}

// runArgsMemory builds `run` arguments for a fresh run on the given topic.
func (v *v7Env) runArgsMemory(topic string) []string {
	args := []string{"run", "--topic", topic, "--workspace-root", v.wsRoot,
		"--llm-base-url", v.llmURL, "--llm-model", bFakeModel, "--format", "article"}
	for _, u := range v.articleURLs {
		args = append(args, "--url", u)
	}
	return args
}

// execMemory runs the binary with editorial memory enabled and the LLM
// settings pointed at the offline fakes (env, for commands without flags,
// e.g. `feedback --classify`).
//
// It returns standard output only. Several callers parse the result as JSON,
// and the model layer now writes an operational line per completion to
// standard error, so merging the two streams (as cmd.CombinedOutput does)
// would make a perfectly good report unparsable. The diagnostic stream is
// still surfaced: it is attached to the error when the command fails, which
// is the case where a caller wants to read it.
func (v *v7Env) execMemory(args ...string) (string, error) {
	v.t.Helper()
	cmd := exec.Command(v.binary, args...)
	cmd.Dir = v.workDir
	cmd.Env = append(v.childEnv(),
		"NEWSROOM_MEMORY_ENABLED=true",
		"NEWSROOM_MEMORY_DB="+v.dbPath,
		"OMLX_BASE_URL="+v.llmURL,
		"OMLX_MODEL="+bFakeModel,
	)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		return stdout.String(), fmt.Errorf("%w: %s", err, stderr.String())
	}
	return stdout.String(), nil
}

// memoryCLI runs `newsroom memory ...` against the fixture database.
func (v *v7Env) memoryCLI(args ...string) (string, error) {
	return v.execMemory(append([]string{"memory"}, args...)...)
}

// store opens the fixture memory database in-process (for seeding and
// direct assertions between CLI invocations).
func (v *v7Env) store(t *testing.T) memorystore.Store {
	t.Helper()
	s, err := memorystore.NewSQLiteStoreAt(v.dbPath)
	if err != nil {
		t.Fatalf("opening the memory database %s: %v", v.dbPath, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// listRuns returns the run IDs currently present in the workspace.
func (v *v7Env) listRuns(t *testing.T) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(v.wsRoot, "runs"))
	if err != nil {
		return map[string]bool{}
	}
	out := make(map[string]bool, len(entries))
	for _, e := range entries {
		out[e.Name()] = true
	}
	return out
}

// runOnce executes a memory-enabled run and returns its run ID, failing the
// test when the run does not succeed.
func (v *v7Env) runOnce(t *testing.T, topic string) string {
	t.Helper()
	before := v.listRuns(t)
	out, err := v.execMemory(v.runArgsMemory(topic)...)
	if err != nil {
		t.Fatalf("newsroom run exited with an error: %v\noutput:\n%s", err, out)
	}
	after := v.listRuns(t)
	var added []string
	for id := range after {
		if !before[id] {
			added = append(added, id)
		}
	}
	if len(added) != 1 {
		t.Fatalf("expected exactly one new run directory, got %d (%v)", len(added), added)
	}
	runID := added[0]
	m := bLoadManifest(t, v.wsRoot, runID)
	if m.Status != run.RunStatusSucceeded {
		t.Fatalf("manifest status = %s, want succeeded", m.Status)
	}
	return runID
}

// ---------------------------------------------------------------------------
// Memory seeding helpers (the service APIs the system itself uses)
// ---------------------------------------------------------------------------

// seedEntity creates the fixture entity in the memory store. The optional
// attributes are attached as given (a zero LastVerifiedAt marks an attribute
// never verified — the stale projection path).
func (v *v7Env) seedEntity(t *testing.T, attrs ...entitymemory.Attribute) *entitymemory.Entity {
	t.Helper()
	st := entitymemory.NewStore(v.store(t))
	now := time.Now().UTC()
	e := &entitymemory.Entity{
		ID:             v7EntityID,
		Type:           entitymemory.TypeTeam,
		CanonicalName:  v7EntityName,
		Aliases:        []string{"Acme"},
		Attributes:     attrs,
		Confidence:     memory.ConfidenceHigh,
		VerifiedBy:     "e2e-seed",
		CreatedAt:      now,
		UpdatedAt:      now,
		LastVerifiedAt: now,
	}
	if err := st.Create(context.Background(), now, e); err != nil {
		t.Fatalf("seeding the fixture entity: %v", err)
	}
	return e
}

// freshAttribute returns a recently verified attribute.
func (v *v7Env) freshAttribute(key, value string) entitymemory.Attribute {
	return entitymemory.Attribute{
		Key:            key,
		Value:          value,
		Volatility:     memory.VolatileMedium,
		LastVerifiedAt: time.Now().UTC(),
	}
}

// seedCorrection records a factual correction about the fixture entity via
// the correction-memory service (the same path a verified human correction
// takes).
func (v *v7Env) seedCorrection(t *testing.T) *memory.MemoryRecord {
	t.Helper()
	svc := correctionmemory.NewService(v.store(t), nil)
	rec, err := svc.Record(context.Background(), correctionmemory.Correction{
		EntityKind:     "team",
		EntityName:     v7EntityName,
		Field:          "stadium",
		OriginalClaim:  v7MemoryValue,
		CorrectedClaim: "Acme Corp plays its home matches at a different ground",
		Reason:         "human editorial correction",
		CorrectedBy:    "e2e-editor",
		CorrectedAt:    time.Now().UTC(),
		AffectedRunID:  "",
	})
	if err != nil {
		t.Fatalf("seeding the correction: %v", err)
	}
	return rec
}

// seedFeedback writes one editorial feedback record directly (the record
// shape `newsroom feedback` produces), for the pattern-detection scenarios.
func (v *v7Env) seedFeedback(t *testing.T, givenBy, text string) {
	t.Helper()
	store := v.store(t)
	now := time.Now().UTC()
	rec := memory.NewMemoryRecord(now)
	rec.Kind = memory.KindEditorialFeedback
	rec.Scope = memory.ScopeRun
	rec.Subject = memory.EntityRef{Kind: "run", Name: "e2e-feedback-run"}
	rec.Field = "hunk-0"
	rec.Confidence = memory.ConfidenceMedium
	rec.Volatility = memory.VolatileStatic
	rec.Freshness = memory.Freshness{LastVerifiedAt: now}
	rec.Expiration = memory.Expiration{InvalidationStatus: memory.InvalidationActive}
	rec.Provenance = memory.Provenance{UserCorrected: true, CorrectedBy: givenBy, CorrectedAt: now}
	if err := rec.EncodeValue(memory.FeedbackRecord{
		TargetKind: "artifact",
		TargetID:   "e2e-artifact",
		Feedback:   text,
		GivenBy:    givenBy,
		GivenAt:    now,
	}, now); err != nil {
		t.Fatalf("encoding the feedback record: %v", err)
	}
	rec.StableID = memorystore.DeriveStableID(rec)
	if err := store.Write(context.Background(), rec); err != nil {
		t.Fatalf("writing the feedback record: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Result parsers
// ---------------------------------------------------------------------------

// v7StageIndex reads the memory-projection provenance persisted by a stage.
type v7StageIndex struct {
	MemoryHints     string   `json:"memory_hints"`
	MemoryEntityIDs []string `json:"memory_entity_ids"`
}

func (v *v7Env) researchIndex(t *testing.T, runID string) v7StageIndex {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(v.runDir(runID), "research", "index.json"))
	if err != nil {
		t.Fatalf("reading the research index of run %s: %v", runID, err)
	}
	var idx v7StageIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatalf("parsing the research index of run %s: %v", runID, err)
	}
	return idx
}

type v7StatsKind struct {
	Kind        string `json:"kind"`
	Active      int    `json:"active"`
	Superseded  int    `json:"superseded"`
	Invalidated int    `json:"invalidated"`
}

type v7Stats struct {
	Total int           `json:"total"`
	Kinds []v7StatsKind `json:"kinds"`
}

func (v *v7Env) memoryStats(t *testing.T) v7Stats {
	t.Helper()
	out, err := v.memoryCLI("stats", "--format", "json")
	if err != nil {
		t.Fatalf("memory stats failed: %v\noutput:\n%s", err, out)
	}
	var s v7Stats
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatalf("parsing memory stats JSON %q: %v", out, err)
	}
	return s
}

func (s v7Stats) kindActive(kind memory.MemoryKind) int {
	for _, k := range s.Kinds {
		if k.Kind == string(kind) {
			return k.Active
		}
	}
	return 0
}

type v7RecordView struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Status string `json:"status"`
}

func (v *v7Env) suggestions(t *testing.T, status string) []v7RecordView {
	t.Helper()
	args := []string{"suggestions", "--format", "json"}
	if status != "" {
		args = append(args, "--status", status)
	}
	out, err := v.memoryCLI(args...)
	if err != nil {
		t.Fatalf("memory suggestions failed: %v\noutput:\n%s", err, out)
	}
	var rep struct {
		Count   int            `json:"count"`
		Records []v7RecordView `json:"records"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("parsing suggestions JSON %q: %v", out, err)
	}
	return rep.Records
}

type v7FeedbackReport struct {
	RunID          string   `json:"run_id"`
	Identical      bool     `json:"identical"`
	Classified     bool     `json:"classified"`
	FactualChange  bool     `json:"factual_change"`
	HighConfidence bool     `json:"high_confidence"`
	Records        []string `json:"record_ids"`
}

func (v *v7Env) feedback(t *testing.T, runID string, classify bool) v7FeedbackReport {
	t.Helper()
	args := []string{"feedback", string(runID), "--workspace-root", v.wsRoot, "--format", "json"}
	if classify {
		args = append(args, "--classify")
	}
	out, err := v.execMemory(args...)
	if err != nil {
		t.Fatalf("newsroom feedback failed: %v\noutput:\n%s", err, out)
	}
	var rep v7FeedbackReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("parsing feedback JSON %q: %v", out, err)
	}
	return rep
}

// importEditedFinal imports a human-edited final artifact for a run. The
// editor identity is asserted through the manifest (scenario 5).
func (v *v7Env) importEditedFinal(t *testing.T, runID, finalPath string) {
	t.Helper()
	out, err := v.execMemory("final", string(runID), "--workspace-root", v.wsRoot,
		"--final", finalPath, "--editor", "e2e-editor", "--format", "json")
	if err != nil {
		t.Fatalf("newsroom final failed: %v\noutput:\n%s", err, out)
	}
	var rep struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("parsing final JSON %q: %v", out, err)
	}
	if rep.RunID == "" {
		t.Fatalf("final report carries no run id: %s", out)
	}
}

// editArticle writes a human-edited copy of the run's article to finalPath.
// The edit replaces one sentence, producing exactly one diff hunk.
func (v *v7Env) editArticle(t *testing.T, runID, finalPath string) {
	t.Helper()
	article := mustReadFile(t, filepath.Join(v.runDir(runID), "output", "article.md"))
	edited := strings.Replace(article, bClaimOne, strings.Replace(bClaimOne, "2024", "2025", 1), 1)
	if edited == article {
		t.Fatalf("the fixture article does not contain %q; cannot build an edit", bClaimOne)
	}
	if err := os.WriteFile(finalPath, []byte(edited), 0o600); err != nil {
		t.Fatalf("writing the edited final artifact: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Scenario 1: a run (plus the human feedback loop) stores memory
// ---------------------------------------------------------------------------

func TestE2E_v07_RunStoresEntityAndFactMemory(t *testing.T) {
	v := newV7Env(t)
	v.seedEntity(t, v.freshAttribute("hq_city", "Springfield"))

	runID := v.runOnce(t, v7Topic)

	// The run's provenance recorded the memory projection it consulted.
	idx := v.researchIndex(t, runID)
	if len(idx.MemoryEntityIDs) != 1 || idx.MemoryEntityIDs[0] != v7EntityID {
		t.Fatalf("research index memory_entity_ids = %v, want [%s]", idx.MemoryEntityIDs, v7EntityID)
	}

	// The human-edit loop stores fact memory: final + feedback.
	finalPath := filepath.Join(v.t.TempDir(), "final.md")
	v.editArticle(t, runID, finalPath)
	v.importEditedFinal(t, runID, finalPath)
	rep := v.feedback(t, runID, false)
	if rep.Identical {
		t.Fatal("feedback reported the pair identical; the edit did not register")
	}
	if len(rep.Records) == 0 {
		t.Fatal("feedback recorded no memory records")
	}

	stats := v.memoryStats(t)
	if got := stats.kindActive(memory.KindEntity); got < 1 {
		t.Errorf("entity memory records = %d, want >= 1", got)
	}
	if got := stats.kindActive(memory.KindEditorialFeedback); got < 1 {
		t.Errorf("editorial feedback records = %d, want >= 1", got)
	}
	if stats.Total == 0 {
		t.Error("memory store is empty after a run plus the feedback loop")
	}
}

// ---------------------------------------------------------------------------
// Scenario 2: a second run reuses the memory hints
// ---------------------------------------------------------------------------

func TestE2E_v07_SecondRunReusesMemoryHints(t *testing.T) {
	v := newV7Env(t)

	// Run 1 starts from an empty memory: no hints are projected.
	run1 := v.runOnce(t, v7Topic)
	if idx := v.researchIndex(t, run1); strings.TrimSpace(idx.MemoryHints) != "" {
		t.Errorf("run 1 projected memory hints from an empty store: %q", idx.MemoryHints)
	}

	v.seedEntity(t, v.freshAttribute("hq_city", "Springfield"))

	// Run 2 reuses them: the persisted hint block carries the framing and
	// the entity, and the run records the entity it consulted.
	run2 := v.runOnce(t, v7Topic)
	idx := v.researchIndex(t, run2)
	if !strings.Contains(idx.MemoryHints, "HINTS FROM EDITORIAL MEMORY — CONTEXT, NEVER EVIDENCE.") {
		t.Errorf("hint block missing the safety framing:\n%s", idx.MemoryHints)
	}
	if !strings.Contains(idx.MemoryHints, v7EntityName) {
		t.Errorf("hint block does not mention %q:\n%s", v7EntityName, idx.MemoryHints)
	}
	found := false
	for _, id := range idx.MemoryEntityIDs {
		if id == v7EntityID {
			found = true
		}
	}
	if !found {
		t.Errorf("run 2 did not record the memory entity provenance: %v", idx.MemoryEntityIDs)
	}
}

// ---------------------------------------------------------------------------
// Scenario 3: a stale volatile fact triggers live re-verification
// ---------------------------------------------------------------------------

func TestE2E_v07_StaleVolatileFactTriggersReverification(t *testing.T) {
	v := newV7Env(t)
	staleValue := "Harmon Field opened in 1962"
	v.seedEntity(t, entitymemory.Attribute{
		// Zero LastVerifiedAt: never verified, hence stale.
		Key:        "stadium",
		Value:      staleValue,
		Volatility: memory.VolatileMedium,
	})

	runID := v.runOnce(t, v7Topic)
	idx := v.researchIndex(t, runID)
	if !strings.Contains(idx.MemoryHints, "Stale/expired memory values") {
		t.Errorf("hint block does not carry the re-verification section:\n%s", idx.MemoryHints)
	}
	if !strings.Contains(idx.MemoryHints, staleValue) {
		t.Errorf("hint block does not carry the stale value:\n%s", idx.MemoryHints)
	}

	// The stale memory value is context, never content: it must not appear
	// in the rendered article.
	article := mustReadFile(t, filepath.Join(v.runDir(runID), "output", "article.md"))
	if strings.Contains(article, staleValue) {
		t.Errorf("the stale memory value leaked into the article:\n%s", article)
	}
}

// ---------------------------------------------------------------------------
// Scenario 4: a memory-only fact cannot become a verified claim
// ---------------------------------------------------------------------------

func TestE2E_v07_MemoryOnlyFactFailsFinalCheck(t *testing.T) {
	v := newV7Env(t)
	v.seedEntity(t, v.freshAttribute("stadium", v7MemoryValue))

	// Craft the LLM responses so the pipeline is handed a claim that echoes
	// the memory value but carries no live-source evidence: exactly the
	// bypass signature the deterministic no-bypass guard must fail closed on.
	now, _ := time.Parse(time.RFC3339, bBaseTime)
	urls := v.articleURLs

	dossier := researcher.ResearchDossier{
		StableID: "b-dossier-1", Topic: bTopic, GeneratedAt: now,
		Sources: []researcher.SourceReference{
			{StableID: urls[0], OriginalURL: urls[0], SourceType: "web", RetrievedAt: now, Title: "Fixture Article 1"},
			{StableID: urls[1], OriginalURL: urls[1], SourceType: "web", RetrievedAt: now, Title: "Fixture Article 2"},
		},
		Claims: []researcher.Claim{
			{ID: "claim-1", Statement: bClaimOne, Confidence: researcher.ConfidenceHigh,
				Evidence: []researcher.Evidence{{SourceID: urls[0], Excerpts: []researcher.Excerpt{{Text: bClaimOne}}}}},
			{ID: "claim-3", Statement: v7MemoryValue, Confidence: researcher.ConfidenceHigh,
				// The excerpt lives in a real fetched document; the claim's
				// verification evidence (below) is deliberately empty.
				Evidence: []researcher.Evidence{{SourceID: urls[0], Excerpts: []researcher.Excerpt{{Text: bClaimOne}}}}},
		},
	}
	dj, err := json.Marshal(dossier)
	if err != nil {
		t.Fatalf("marshaling the dossier: %v", err)
	}
	v.llm.SetResponse(bMarkerResearch, string(dj))

	verification := map[string]any{
		"stable_id": "b-verification-1", "input_dossier_id": "b-dossier-1",
		"verified_at": now,
		"verification_statuses": map[string]string{
			"claim-1": "supported", "claim-3": "supported",
		},
		"claim_details": map[string]any{
			"claim-1": map[string]any{
				"claim_id": "claim-1", "statement": bClaimOne,
				"verification_status": "supported", "confidence_level": "high",
				"supporting_evidence": []map[string]string{{"source_id": urls[0], "excerpt": bClaimOne}},
			},
			"claim-3": map[string]any{
				"claim_id": "claim-3", "statement": v7MemoryValue,
				"verification_status": "supported", "confidence_level": "high",
				"verification_notes":  "supported by the editorial memory hint alone",
				"supporting_evidence": []map[string]string{},
			},
		},
		"contradictions":       []any{},
		"verification_summary": "claims confirmed",
		"quality_score":        90.0,
	}
	vj, err := json.Marshal(verification)
	if err != nil {
		t.Fatalf("marshaling the verification: %v", err)
	}
	v.llm.SetResponse(bMarkerVerify, string(vj))

	artifact := map[string]any{
		"stable_id": "b-artifact-1", "artifact_type": "article",
		"title": "Council Approves Budget as Renewable Capacity Grows",
		"body":  bClaimOne + " " + v7MemoryValue,
		"sections": []map[string]any{
			{"order": 0, "title": "The budget", "body": bClaimOne, "claim_ids": []string{"claim-1"}},
			{"order": 1, "title": "The ground", "body": v7MemoryValue, "claim_ids": []string{"claim-3"}},
		},
		"claim_references": map[string]any{
			"claim-1": map[string]string{"claim_id": "claim-1", "usage_type": "core"},
			"claim-3": map[string]string{"claim_id": "claim-3", "usage_type": "core"},
		},
		"source_references": map[string]any{},
		"generation_metadata": map[string]any{
			"input_verification_id": "b-verification-1", "generated_at": now,
		},
	}
	aj, err := json.Marshal(artifact)
	if err != nil {
		t.Fatalf("marshaling the artifact: %v", err)
	}
	v.llm.SetResponse(bMarkerWrite, string(aj))

	before := v.listRuns(t)
	out, err := v.execMemory(v.runArgsMemory(v7Topic)...)
	if err == nil {
		t.Fatalf("the memory-only fact passed the final check; the run must fail.\noutput:\n%s", out)
	}
	after := v.listRuns(t)
	var added []string
	for id := range after {
		if !before[id] {
			added = append(added, id)
		}
	}
	if len(added) != 1 {
		t.Fatalf("expected the failed run to keep its directory, got %d new runs", len(added))
	}

	// The failed run keeps its final-check record: it must name the bypass.
	result := mustReadFile(t, filepath.Join(v.runDir(added[0]), "final_check", "result.json"))
	if !strings.Contains(result, "memory-bypass-claim-3") {
		t.Errorf("final check result does not carry the bypass finding:\n%s", result)
	}
	if !strings.Contains(result, "Memory is context, never evidence") {
		t.Errorf("bypass finding does not carry the invariant framing:\n%s", result)
	}
}

// ---------------------------------------------------------------------------
// Scenario 5: generated output imported with human edits
// ---------------------------------------------------------------------------

func TestE2E_v07_EditedOutputImportedWithHumanEdits(t *testing.T) {
	v := newV7Env(t)
	v.seedEntity(t, v.freshAttribute("hq_city", "Springfield"))
	runID := v.runOnce(t, v7Topic)

	finalPath := filepath.Join(v.t.TempDir(), "final.md")
	v.editArticle(t, runID, finalPath)
	v.importEditedFinal(t, runID, finalPath)

	// The manifest records the imported pair and the editor identity.
	m := bLoadManifest(t, v.wsRoot, runID)
	if m.FinalState == nil {
		t.Fatal("manifest carries no final state after the import")
	}
	if m.FinalState.Editor != "e2e-editor" {
		t.Errorf("final state editor = %q, want e2e-editor", m.FinalState.Editor)
	}

	// The feedback loop then stores the analysis with the human's identity
	// in its provenance.
	rep := v.feedback(t, runID, false)
	if len(rep.Records) == 0 {
		t.Fatal("feedback recorded no memory records")
	}
	store := v.store(t)
	rec, err := store.Get(context.Background(), memory.MemoryStableID(rep.Records[0]))
	if err != nil || rec == nil {
		t.Fatalf("reading back feedback record %s: %v", rep.Records[0], err)
	}
	if rec.Kind != memory.KindEditorialFeedback {
		t.Errorf("first feedback record kind = %s, want editorial_feedback", rec.Kind)
	}
	if !rec.Provenance.UserCorrected || rec.Provenance.CorrectedBy != "e2e-editor" {
		t.Errorf("feedback provenance lost the human identity: %+v", rec.Provenance)
	}
}

// ---------------------------------------------------------------------------
// Scenario 6: diff classification stored (and the correction it produces)
// ---------------------------------------------------------------------------

func TestE2E_v07_DiffClassificationAndCorrectionStored(t *testing.T) {
	v := newV7Env(t)
	v.seedEntity(t, v.freshAttribute("hq_city", "Springfield"))
	runID := v.runOnce(t, v7Topic)

	// One hunk, one high-confidence factual label. The fake LLM routes any
	// system prompt outside the five stage markers to "unrecognized", which
	// is how the editorial diff classifier's answer is served here.
	answer := `{"classifications":[{"index":0,"categories":["factual_correction"],"note":"wrong year","confidence":0.95}]}`
	v.llm.SetResponse("unrecognized", answer)

	finalPath := filepath.Join(v.t.TempDir(), "final.md")
	v.editArticle(t, runID, finalPath)
	v.importEditedFinal(t, runID, finalPath)
	rep := v.feedback(t, runID, true)

	if !rep.Classified {
		t.Fatalf("feedback analysis was not classified: %+v", rep)
	}
	if !rep.FactualChange || !rep.HighConfidence {
		t.Errorf("classification did not register a high-confidence factual change: %+v", rep)
	}

	// The classification is stored, and the factual change produced a
	// correction record (kind "correction") in the memory store.
	stats := v.memoryStats(t)
	if got := stats.kindActive(memory.KindCorrection); got < 1 {
		t.Errorf("correction records = %d, want >= 1", got)
	}
}

// ---------------------------------------------------------------------------
// Scenario 7: repeated feedback produces a suggestion
// ---------------------------------------------------------------------------

func TestE2E_v07_RepeatedFeedbackProducesSuggestions(t *testing.T) {
	v := newV7Env(t)
	// Repeated feedback from two editors: one pattern each.
	v.seedFeedback(t, "javi", "tighten the lede and avoid hedging phrases")
	v.seedFeedback(t, "javi", "tighten the lede and avoid hedging phrases")
	v.seedFeedback(t, "mira", "keep the headline under 60 characters")
	v.seedFeedback(t, "mira", "keep the headline under 60 characters")

	out, err := v.execMemory("patterns", "detect")
	if err != nil {
		t.Fatalf("patterns detect failed: %v\noutput:\n%s", err, out)
	}

	// Pattern detection ran; the suggestions service turns the patterns into
	// proposed suggestions from the recorded evidence.
	store := v.store(t)
	svc := suggestions.NewService(store, nil)
	created, err := svc.Generate(context.Background(), suggestions.Config{})
	if err != nil {
		t.Fatalf("generating suggestions: %v", err)
	}
	if len(created) < 2 {
		t.Fatalf("generated %d suggestions, want >= 2 (one per pattern)", len(created))
	}

	suggs := v.suggestions(t, "")
	if len(suggs) < 2 {
		t.Fatalf("memory suggestions listed %d records, want >= 2", len(suggs))
	}
	suggStore := v.store(t)
	for _, s := range suggs {
		rec, err := suggStore.Get(context.Background(), memory.MemoryStableID(s.ID))
		if err != nil || rec == nil {
			t.Fatalf("reading suggestion %s back from the store: %v", s.ID, err)
		}
		payload, err := rec.DecodeValue()
		if err != nil {
			t.Fatalf("decoding suggestion %s: %v", s.ID, err)
		}
		if got := payload.(memory.SuggestionRecord).Status; got != memory.SuggestionProposed {
			t.Errorf("suggestion %s status = %s, want proposed", s.ID, got)
		}
	}

	// Safety: suggestions never auto-modify anything outside the memory
	// store — the workspace gained no profile edits.
	entries, _ := os.ReadDir(filepath.Join(v.wsRoot, "profiles"))
	if len(entries) != 0 {
		t.Errorf("suggestion generation wrote to the workspace profiles: %v", entries)
	}
}

// ---------------------------------------------------------------------------
// Scenario 8: suggestion accepted/rejected (never deleted by a review)
// ---------------------------------------------------------------------------

func TestE2E_v07_SuggestionReviewAcceptAndReject(t *testing.T) {
	v := newV7Env(t)
	v.seedFeedback(t, "javi", "tighten the lede and avoid hedging phrases")
	v.seedFeedback(t, "javi", "tighten the lede and avoid hedging phrases")
	v.seedFeedback(t, "mira", "keep the headline under 60 characters")
	v.seedFeedback(t, "mira", "keep the headline under 60 characters")

	if _, err := v.execMemory("patterns", "detect"); err != nil {
		t.Fatalf("patterns detect failed: %v", err)
	}
	svc := suggestions.NewService(v.store(t), nil)
	if _, err := svc.Generate(context.Background(), suggestions.Config{}); err != nil {
		t.Fatalf("generating suggestions: %v", err)
	}
	suggs := v.suggestions(t, "")
	if len(suggs) < 2 {
		t.Fatalf("need two proposed suggestions to review, got %d", len(suggs))
	}
	acceptID, rejectID := suggs[0].ID, suggs[1].ID

	out, err := v.memoryCLI("review", acceptID, "--decision", "accept", "--by", "javi")
	if err != nil {
		t.Fatalf("accepting the suggestion failed: %v\noutput:\n%s", err, out)
	}
	out, err = v.memoryCLI("review", rejectID, "--decision", "reject", "--by", "javi")
	if err != nil {
		t.Fatalf("rejecting the suggestion failed: %v\noutput:\n%s", err, out)
	}

	approved := v.suggestions(t, "approved")
	rejected := v.suggestions(t, "rejected")
	if len(approved) != 1 || approved[0].ID != acceptID {
		t.Errorf("approved suggestions = %v, want [%s]", approved, acceptID)
	}
	if len(rejected) != 1 || rejected[0].ID != rejectID {
		t.Errorf("rejected suggestions = %v, want [%s]", rejected, rejectID)
	}

	// A final decision is immutable: re-reviewing fails.
	out, err = v.memoryCLI("review", acceptID, "--decision", "reject", "--by", "mira")
	if err == nil {
		t.Fatalf("re-reviewing an approved suggestion must fail.\noutput:\n%s", out)
	}

	// Review records a decision; it never deletes the record (that is
	// forget's job, and forget is separately confirmed).
	store := v.store(t)
	rec, err := store.Get(context.Background(), memory.MemoryStableID(acceptID))
	if err != nil || rec == nil {
		t.Fatalf("the approved suggestion record vanished after review: %v", err)
	}
	if payload, err := rec.DecodeValue(); err != nil {
		t.Fatalf("decoding the approved suggestion: %v", err)
	} else if got := payload.(memory.SuggestionRecord).Status; got != memory.SuggestionApproved {
		t.Errorf("approved suggestion status = %s, want approved", got)
	}
}

// ---------------------------------------------------------------------------
// Scenario 9: a factual correction raises future verification priority
// ---------------------------------------------------------------------------

func TestE2E_v07_CorrectionRaisesVerificationPriority(t *testing.T) {
	v := newV7Env(t)
	c := v.seedCorrection(t)

	// The next run's hint block raises the corrected entity's verification
	// priority — with the invariant framing, never the corrected value.
	run2 := v.runOnce(t, v7Topic)
	idx := v.researchIndex(t, run2)
	if !strings.Contains(idx.MemoryHints, "RE-CHECK, NEVER COPY") {
		t.Errorf("hint block does not raise verification priority:\n%s", idx.MemoryHints)
	}
	if !strings.Contains(idx.MemoryHints, v7EntityName) {
		t.Errorf("hint block does not name the corrected entity:\n%s", idx.MemoryHints)
	}
	if strings.Contains(idx.MemoryHints, "a different ground") {
		t.Errorf("the correction rendered the corrected claim as text:\n%s", idx.MemoryHints)
	}

	// Invalidating the correction removes the priority: a stale correction
	// must never keep raising verification work.
	store := v.store(t)
	if _, err := store.Invalidate(context.Background(), c.StableID, "superseded by a newer correction"); err != nil {
		t.Fatalf("invalidating the correction: %v", err)
	}
	run3 := v.runOnce(t, v7Topic)
	idx3 := v.researchIndex(t, run3)
	if strings.Contains(idx3.MemoryHints, "RE-CHECK, NEVER COPY") {
		t.Errorf("an invalidated correction still raises priority:\n%s", idx3.MemoryHints)
	}
}

// ---------------------------------------------------------------------------
// Scenario 10: forget/invalidate behavior
// ---------------------------------------------------------------------------

func TestE2E_v07_InvalidateAndForgetViaCLI(t *testing.T) {
	v := newV7Env(t)
	v.seedEntity(t, v.freshAttribute("hq_city", "Springfield"))

	// Locate the entity record's stable ID.
	store := v.store(t)
	recs, err := store.Query(context.Background(), memorystore.Query{Kind: memory.KindEntity})
	if err != nil || len(recs) != 1 {
		t.Fatalf("querying entity records: %d records, err %v", len(recs), err)
	}
	id := string(recs[0].StableID)

	// Invalidate: auditable, keeps provenance, requires a reason.
	out, err := v.memoryCLI("invalidate", id)
	if err == nil {
		t.Fatalf("invalidate without --reason must fail.\noutput:\n%s", out)
	}
	out, err = v.memoryCLI("invalidate", id, "--reason", "wrong club affiliation")
	if err != nil {
		t.Fatalf("invalidating the record failed: %v\noutput:\n%s", err, out)
	}
	out, err = v.memoryCLI("entity", "Acme")
	if err != nil {
		t.Fatalf("memory entity failed: %v\noutput:\n%s", err, out)
	}
	if !strings.Contains(out, "status=invalidated") {
		t.Errorf("entity listing does not show the invalidated status:\n%s", out)
	}
	// The reason is retained on the record (auditable, provenance kept).
	invRec, err := store.Get(context.Background(), memory.MemoryStableID(id))
	if err != nil || invRec == nil {
		t.Fatalf("reading back the invalidated record: %v", err)
	}
	if invRec.Expiration.InvalidationReason != "wrong club affiliation" {
		t.Errorf("invalidation reason = %q, want the auditable reason", invRec.Expiration.InvalidationReason)
	}

	// Forget: destructive, so it demands an explicit confirmation.
	out, err = v.memoryCLI("forget", id)
	if err == nil {
		t.Fatalf("forget without confirmation must fail.\noutput:\n%s", out)
	}
	out, err = v.memoryCLI("forget", id, "--yes")
	if err != nil {
		t.Fatalf("forgetting the record failed: %v\noutput:\n%s", err, out)
	}
	rec, err := store.Get(context.Background(), memory.MemoryStableID(id))
	if err != nil {
		t.Fatalf("reading back the forgotten record: %v", err)
	}
	if rec != nil {
		t.Error("the forgotten record is still in the store")
	}

	// Forgetting degrades gracefully: the pipeline still runs without it.
	runID := v.runOnce(t, v7Topic)
	if idx := v.researchIndex(t, runID); len(idx.MemoryEntityIDs) != 0 {
		t.Errorf("run after forget still consulted the forgotten entity: %v", idx.MemoryEntityIDs)
	}
}

// ---------------------------------------------------------------------------
// Scenario 11: secret sweep on memory writes
// ---------------------------------------------------------------------------

func TestE2E_v07_SecretSweepOnMemoryWrites(t *testing.T) {
	v := newV7Env(t)
	now := time.Now().UTC()

	// A gate region (field/provenance) carrying an exact known secret value
	// refuses the whole record, fail-closed, without echoing the secret.
	secret := "V07-e2e-secret-token"
	gz, err := memorystore.NewSQLiteStoreAt(v.dbPath,
		memorystore.WithSanitizer(memorystore.NewProductionSanitizer(secret)))
	if err != nil {
		t.Fatalf("opening the guarded store: %v", err)
	}
	defer func() { _ = gz.Close() }()

	rec := memory.NewMemoryRecord(now)
	rec.Kind = memory.KindEditorialFeedback
	rec.Scope = memory.ScopeRun
	rec.Subject = memory.EntityRef{Kind: "run", Name: "e2e-guarded-run"}
	rec.Field = "operator " + secret
	rec.Confidence = memory.ConfidenceHigh
	rec.Volatility = memory.VolatileStatic
	rec.Freshness = memory.Freshness{LastVerifiedAt: now}
	rec.Expiration = memory.Expiration{InvalidationStatus: memory.InvalidationActive}
	if err := rec.EncodeValue(memory.FeedbackRecord{
		Feedback: "looks clean",
		GivenBy:  "e2e-editor",
		GivenAt:  now,
	}, now); err != nil {
		t.Fatalf("encoding the guarded record: %v", err)
	}
	rec.StableID = memorystore.DeriveStableID(rec)
	err = gz.Write(context.Background(), rec)
	var detected memorystore.SecretDetectedError
	if !errors.As(err, &detected) {
		t.Fatalf("writing a record with a secret in a gate region: err = %v, want SecretDetectedError", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Error("the SecretDetectedError echoed the secret value")
	}

	// A free-form value region is redacted in place, not refused: the store
	// keeps a faithful copy without the secret.
	rec2 := memory.NewMemoryRecord(now)
	rec2.Kind = memory.KindEditorialFeedback
	rec2.Scope = memory.ScopeRun
	rec2.Subject = memory.EntityRef{Kind: "run", Name: "e2e-secret-run"}
	rec2.Confidence = memory.ConfidenceMedium
	rec2.Volatility = memory.VolatileStatic
	rec2.Freshness = memory.Freshness{LastVerifiedAt: now}
	rec2.Expiration = memory.Expiration{InvalidationStatus: memory.InvalidationActive}
	// 32 unique mixed-case + digit characters: over the run-length threshold
	// and above the Shannon-entropy bar the redaction boundary applies.
	longToken := "Qx7Km2Vp9Rw4Tn6Bc1Hd5Js0Ye8LzFqW"
	if err := rec2.EncodeValue(memory.FeedbackRecord{
		Feedback: "credential leaked in the text: " + longToken,
		GivenBy:  "e2e-editor",
		GivenAt:  now,
	}, now); err != nil {
		t.Fatalf("encoding the redaction record: %v", err)
	}
	rec2.StableID = memorystore.DeriveStableID(rec2)
	if err := gz.Write(context.Background(), rec2); err != nil {
		t.Fatalf("writing the redaction record: %v", err)
	}
	got, err := gz.Get(context.Background(), rec2.StableID)
	if err != nil || got == nil {
		t.Fatalf("reading back the redaction record: %v", err)
	}
	if strings.Contains(string(got.Value), longToken) {
		t.Error("the high-entropy token survived redaction in the stored value")
	}
	if !strings.Contains(string(got.Value), run.RedactedPlaceholder) {
		t.Errorf("the redacted value does not carry the placeholder: %s", got.Value)
	}
}

// ---------------------------------------------------------------------------
// Scenario 12: restart/reload persistence
// ---------------------------------------------------------------------------

func TestE2E_v07_RestartReusesPersistedMemory(t *testing.T) {
	v := newV7Env(t)
	v.seedEntity(t, v.freshAttribute("hq_city", "Springfield"))
	v.seedFeedback(t, "javi", "tighten the lede and avoid hedging phrases")

	// Each CLI invocation is a separate process: it must reopen the same
	// database and see the records a previous process wrote.
	before := v.memoryStats(t)
	if before.kindActive(memory.KindEntity) != 1 || before.kindActive(memory.KindEditorialFeedback) != 1 {
		t.Fatalf("first process sees %d records, want entity=1 feedback=1", before.Total)
	}
	after := v.memoryStats(t)
	if after.Total != before.Total {
		t.Errorf("second process sees %d records, first saw %d", after.Total, before.Total)
	}

	// A run in yet another process reuses the persisted entity hints.
	runID := v.runOnce(t, v7Topic)
	if idx := v.researchIndex(t, runID); len(idx.MemoryEntityIDs) == 0 {
		t.Error("run after restart did not reuse the persisted memory")
	}
}

// ---------------------------------------------------------------------------
// Scenario 13: the v0.6 pipeline stays compatible with memory enabled
// ---------------------------------------------------------------------------

func TestE2E_v07_V06PipelineCompatibleWithMemoryEnabled(t *testing.T) {
	v := newV7Env(t)
	v.seedEntity(t, v.freshAttribute("hq_city", "Springfield"))

	runID := v.runOnce(t, v7Topic)

	// The durable v0.6 surface is unchanged: manifest, rendered article and
	// review bundle all exist and read exactly as before.
	m := bLoadManifest(t, v.wsRoot, runID)
	if m.Status != run.RunStatusSucceeded {
		t.Fatalf("manifest status = %s, want succeeded", m.Status)
	}
	article := mustReadFile(t, filepath.Join(v.runDir(runID), "output", "article.md"))
	if !strings.Contains(article, strings.TrimSuffix(bClaimOne, ".")) {
		t.Errorf("article output missing the verified claim:\n%s", article)
	}
	bundle := mustReadFile(t, filepath.Join(v.runDir(runID), "review.md"))
	if !strings.Contains(bundle, "Final factual check") {
		t.Errorf("review bundle missing the final check section:\n%s", bundle)
	}

	// The v0.6 import surface (final) still works on a memory-enabled run.
	finalPath := filepath.Join(v.t.TempDir(), "final.md")
	v.editArticle(t, runID, finalPath)
	v.importEditedFinal(t, runID, finalPath)
}
