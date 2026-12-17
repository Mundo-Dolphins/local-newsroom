package orchestrator

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archiverev"
	"github.com/Mundo-Dolphins/local-newsroom/internal/factcheck"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
	"github.com/Mundo-Dolphins/local-newsroom/internal/researcher"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/runner"
	"github.com/Mundo-Dolphins/local-newsroom/internal/types"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// corpusArchive answers archive retrieval with one retrieved chunk, the way the
// corpus retrieval path does: the document's ID *is* the chunk ID.
type corpusArchive struct {
	hits  []types.Document
	err   error
	topic string
	calls int
}

func (a *corpusArchive) Retrieve(_ context.Context, topic string, _ []string) (*archiverev.RetrieveResult, error) {
	a.calls++
	a.topic = topic
	if a.err != nil {
		return nil, a.err
	}
	docs := make([]types.Document, len(a.hits))
	copy(docs, a.hits)
	return &archiverev.RetrieveResult{
		Documents:   docs,
		SourceIDs:   sourceIDsOf(docs),
		TotalChunks: len(docs),
		HasArchive:  len(docs) > 0,
	}, nil
}

func sourceIDsOf(docs []types.Document) []string {
	out := make([]string, 0, len(docs))
	for _, d := range docs {
		out = append(out, d.SourceID)
	}
	return out
}

// retrievedChunk builds the one document the corpus path returns for a topic.
func retrievedChunk(url, chunkID string) types.Document {
	return types.Document{
		SourceID:     chunkID,
		DocumentType: types.SourceTypeArchive,
		CanonicalURL: &url,
		Title:        &[]string{"Retrieved passage"}[0],
		PlainText:    "Miami signed the receiver on the 15th.",
		RetrievedAt:  testTime,
		ExtractionMetadata: map[string]string{
			"source":           url,
			"chunk_stable_id":  chunkID,
			"corpus_origin":    "phins-news-bot",
			"corpus_relevance": "0.8123",
		},
	}
}

// citationConfig wires a run whose dossier cites the given source IDs.
func citationConfig(url string, cited []string, arch *corpusArchive) Config {
	dossier := factCheckDossier("Fact Check Topic", url)
	dossier.Claims[0].Evidence[0].SourceID = cited[0]
	dossier.Claims[0].Evidence[0].Excerpts = nil
	if len(cited) > 1 {
		dossier.Claims = append(dossier.Claims, researcher.Claim{
			ID:         "c2",
			Statement:  "A second claim.",
			Confidence: researcher.ConfidenceHigh,
			Evidence:   []researcher.Evidence{{SourceID: cited[1]}},
		})
	}
	cfg := Config{
		Format:       FormatArticle,
		ExplicitURLs: []string{url},
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			url: "<html><head><title>Alpha</title></head><body><p>Alpha content.</p></body></html>",
		}},
		Research:  &fakeResearch{dossier: dossier},
		Verify:    &fakeVerify{},
		Write:     &fakeWrite{artifact: factCheckArtifact("Denver won 26-9.")},
		Check:     &fakeCheck{},
		FactCheck: &factcheck.Options{},
	}
	// Assigned through a nil check: a typed-nil *corpusArchive stored in the
	// ArchiveService interface is a non-nil interface, and the run would call
	// Retrieve on a nil receiver.
	if arch != nil {
		cfg.Archive = arch
	}
	return cfg
}

// runCitation Runs one full run over the given config and returns the result
// and the report the gate wrote.
func runCitation(t *testing.T, store *workspace.Store, cfg Config) (*Result, factcheck.Report) {
	t.Helper()
	url := "http://example.test/a"
	cfg.ExplicitURLs = []string{url}
	m := testManifest(t, store, "Fact Check Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, []string{url})

	o, svcs := newOrchestrator(t, store, cfg)
	svcs.verify.res = testVerification(svcs.research.dossier)
	res, err := o.Run(context.Background(), m, false)
	if err != nil {
		t.Fatalf("the run failed: %v", err)
	}
	if res.Status != run.RunStatusSucceeded {
		t.Fatalf("status = %s, want succeeded (err=%v)", res.Status, res.Err)
	}
	return res, readFactCheckReport(t, store, res.RunID)
}

// The acceptance path the ticket names: a query retrieves chunks, the chunks
// enter the run, and a claim citing one of them passes.
func TestFactCheck_ACitationToARetrievedChunkPasses(t *testing.T) {
	url := "http://example.test/a"
	chunk := retrievedChunk(url, "arch_doc:arch:abc:chunk:0:20")
	arch := &corpusArchive{hits: []types.Document{chunk}}
	cfg := citationConfig(url, []string{"arch_doc:arch:abc:chunk:0:20"}, arch)

	store := testStore(t)
	_, report := runCitation(t, store, cfg)
	if !report.CitationsChecked {
		t.Fatal("the citation check did not run although the run had sources")
	}
	if !report.Citations.IsEmpty() {
		t.Fatalf("a claim citing a retrieved chunk was reported: %v", report.Citations)
	}
	if arch.calls != 1 {
		t.Errorf("the archive was consulted %d times, want once", arch.calls)
	}
}

// The second acceptance case: a passage the run was never given cannot be
// cited, and saying otherwise is the whole point of the check.
func TestFactCheck_ACitationToAPassageTheRunNeverHadFails(t *testing.T) {
	url := "http://example.test/a"
	chunk := retrievedChunk(url, "arch_doc:arch:abc:chunk:0:20")
	arch := &corpusArchive{hits: []types.Document{chunk}}

	cfg := citationConfig(url, []string{"arch_doc:arch:ZZZ:not-retrieved"}, arch)

	store := testStore(t)
	res, report := runCitation(t, store, cfg)
	if report.Citations.IsEmpty() {
		t.Fatal("a claim citing a passage the run never had passed the check")
	}
	if got := report.Citations[0].SourceID; got != "arch_doc:arch:ZZZ:not-retrieved" {
		t.Errorf("reported source = %q, want the invented one", got)
	}
	found := false
	for _, w := range res.Manifest.Warnings {
		if w.Code == "factcheck.citations" {
			found = true
		}
	}
	if !found {
		t.Errorf("the uncited claim produced no warning; warnings = %v", res.Manifest.Warnings)
	}
}

func TestFactCheck_ALiveCitationStillPasses(t *testing.T) {
	// The corpus must not break the ordinary live-source path: a claim citing
	// the article the run fetched is exactly what it did before.
	url := "http://example.test/a"
	cfg := citationConfig(url, []string{url}, nil)

	store := testStore(t)
	_, report := runCitation(t, store, cfg)
	if !report.Citations.IsEmpty() {
		t.Fatalf("the live citation was reported: %v", report.Citations)
	}
}

func TestFactCheck_DegradesWhenTheRunHadNoSources(t *testing.T) {
	// With nothing to check against, reporting every claim as uncited would be
	// noise that buries the real findings. The record says the check did not
	// run, which is the difference between "passed" and "could not".
	url := "http://example.test/a"
	store := testStore(t)
	m := testManifest(t, store, "Fact Check Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, []string{url})

	// A dossier with no claims and no evidence: the run produced a document, so
	// the documents index exists, but there is nothing that cites anything.
	empty := &researcher.ResearchDossier{
		StableID:    "dossier-citation-empty",
		Topic:       "Fact Check Topic",
		GeneratedAt: testTime,
	}
	cfg := Config{
		Format:       FormatArticle,
		ExplicitURLs: []string{url},
		Fetcher: &fakeFetcher{bodyFor: map[string]string{
			url: "<html><head><title>Alpha</title></head><body><p>Alpha content.</p></body></html>",
		}},
		Research:  &fakeResearch{dossier: empty},
		Verify:    &fakeVerify{},
		Write:     &fakeWrite{artifact: factCheckArtifact("Denver won 26-9.")},
		Check:     &fakeCheck{},
		FactCheck: &factcheck.Options{},
	}
	o, svcs := newOrchestrator(t, store, cfg)
	svcs.verify.res = testVerification(empty)
	res, err := o.Run(context.Background(), m, false)
	if err != nil {
		t.Fatalf("the run failed: %v", err)
	}
	report := readFactCheckReport(t, store, res.RunID)
	if !report.Citations.IsEmpty() {
		t.Errorf("a dossier with no claims produced citations: %v", report.Citations)
	}
}

// TestRetrievedChunksAreRecorded covers the acceptance criterion that the run
// records which chunks were retrieved and used.
func TestRetrievedChunksAreRecorded(t *testing.T) {
	url := "http://example.test/a"
	chunk := retrievedChunk(url, "arch_doc:arch:abc:chunk:0:20")
	arch := &corpusArchive{hits: []types.Document{chunk}}

	store := testStore(t)
	m := testManifest(t, store, "Fact Check Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, []string{url})

	cfg := factCheckConfig(store, []string{url}, "Denver won 26-9.", &factcheck.Options{})
	cfg.Archive = arch
	cfg.ExplicitURLs = []string{url}
	o, svcs := newOrchestrator(t, store, cfg)
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(context.Background(), m, false)
	if err != nil {
		t.Fatalf("the run failed: %v", err)
	}
	var idx researchIndex
	data, err := store.LoadArtifact(res.RunID, researchIndexPath)
	if err != nil {
		t.Fatalf("loading the research index: %v", err)
	}
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatalf("parsing the research index: %v", err)
	}
	if len(idx.RetrievedChunks) != 1 || idx.RetrievedChunks[0] != chunk.SourceID {
		t.Errorf("retrieved chunks = %v, want [%s]", idx.RetrievedChunks, chunk.SourceID)
	}
	if idx.FromArchive != 1 {
		t.Errorf("from_archive = %d, want 1", idx.FromArchive)
	}

	// The documents index must carry the chunk too, or the citation check is
	// answered against a record that stops before the archive was read.
	var didx documentsIndex
	data, err = store.LoadArtifact(res.RunID, documentsIndexPath)
	if err != nil {
		t.Fatalf("loading the documents index: %v", err)
	}
	if err := json.Unmarshal(data, &didx); err != nil {
		t.Fatalf("parsing the documents index: %v", err)
	}
	found := false
	for _, id := range didx.SourceIDs {
		if id == chunk.SourceID {
			found = true
		}
	}
	if !found {
		t.Errorf("the retrieved chunk is missing from the documents index: %v", didx.SourceIDs)
	}
}

// TestRetrievalOffLeavesTheRunUnchanged is the last acceptance criterion at the
// level the orchestrator can observe: a run whose recipe asks for nothing leaves
// no trace of a corpus on the record, so a review comparing it with a run from
// before the corpus existed sees the same thing.
func TestRetrievalOffLeavesTheRunUnchanged(t *testing.T) {
	url := "http://example.test/a"
	store := testStore(t)
	m := testManifest(t, store, "Fact Check Topic", string(run.SourceModeExplicit))
	runTestManifest(m, FormatArticle, false, []string{url})

	cfg := factCheckConfig(store, []string{url}, "Denver won 26-9.", &factcheck.Options{})
	cfg.ExplicitURLs = []string{url}
	cfg.Recipe = &recipes.Resolved{
		Recipe: &recipes.Recipe{
			Retrieval: &recipes.RetrievalSpec{Mode: recipes.RetrievalModeOff},
			Blueprint: &recipes.Blueprint{MissingPolicy: recipes.MissingWarn},
		},
		Root: "/tmp",
		Hash: "deadbeef",
	}
	o, svcs := newOrchestrator(t, store, cfg)
	svcs.verify.res = testVerification(svcs.research.dossier)

	res, err := o.Run(context.Background(), m, false)
	if err != nil {
		t.Fatalf("the run failed: %v", err)
	}
	if _, ok := res.Manifest.Config.Values[SettingRunRetrieval]; ok {
		t.Errorf("a run with retrieval off recorded %q on the manifest",
			res.Manifest.Config.Values[SettingRunRetrieval])
	}

	// And with the archive configured, the keyword path is untouched: the
	// corpus is an alternative reading, not an addition to it.
	var idx researchIndex
	data, err := store.LoadArtifact(res.RunID, researchIndexPath)
	if err != nil {
		t.Fatalf("loading the research index: %v", err)
	}
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatalf("parsing the research index: %v", err)
	}
	if idx.RetrievedChunks != nil {
		t.Errorf("a run with retrieval off recorded retrieved chunks: %v", idx.RetrievedChunks)
	}
}

// TestRunSourceIDs_ReadsTheRecordNotMemory is why the citation check reads the
// documents index from disk: a resumed run is answered against what the run
// actually did, not against what the process still remembers.
func TestRunSourceIDs_ReadsTheRecordNotMemory(t *testing.T) {
	store := testStore(t)
	o, _ := newOrchestrator(t, store, Config{Format: FormatArticle, FactCheck: &factcheck.Options{}})

	m := testManifest(t, store, "Fact Check Topic", "explicit")
	if _, err := store.CreateRun(m); err != nil {
		t.Fatalf("creating the run: %v", err)
	}
	in := &runner.StageInput{RunID: m.ID, Store: store, Manifest: m}
	// No index on disk yet: nothing was given, and saying so is different from
	// saying everything was given.
	if got := o.runSourceIDs(in); len(got) != 0 {
		t.Errorf("with no index on disk, got %v; want nothing to check against", got)
	}

	idx := documentsIndex{
		Count:     2,
		SourceIDs: []string{"https://e.com/a", "arch_doc:arch:abc:chunk:0:20", ""},
		Paths:     []string{"a.json", "b.json", ""},
	}
	data, err := json.Marshal(idx)
	if err != nil {
		t.Fatalf("marshaling the index: %v", err)
	}
	if _, err := store.SaveArtifact(in.RunID, run.ArtifactRef{
		Kind: run.ArtifactKindCustom, ID: "idx-1", Stage: run.StageResearch, Path: documentsIndexPath,
		ProducedAt: run.Timestamp(testTime.UTC()),
	}, data); err != nil {
		t.Fatalf("saving the index: %v", err)
	}

	got := o.runSourceIDs(in)
	if !got["https://e.com/a"] || !got["arch_doc:arch:abc:chunk:0:20"] {
		t.Errorf("the index was not read: %v", got)
	}
	if len(got) != 2 {
		t.Errorf("the empty ID was recorded: %v", got)
	}
}

// TestRunFactCheck_RecordsWhetherTheGateCouldRun is what separates "the article
// cited nothing unknown" from "there was nothing to cite against".
func TestRunFactCheck_RecordsWhetherTheGateCouldRun(t *testing.T) {
	store := testStore(t)
	o, _ := newOrchestrator(t, store, Config{Format: FormatArticle, FactCheck: &factcheck.Options{}})

	dossier := factCheckDossier("Fact Check Topic", "https://e.com/a")
	dossierData, err := json.Marshal(dossier)
	if err != nil {
		t.Fatalf("marshaling the dossier: %v", err)
	}
	m := testManifest(t, store, "Fact Check Topic", "explicit")
	runID := m.ID
	if _, err := store.CreateRun(m); err != nil {
		t.Fatalf("creating the run: %v", err)
	}
	if _, err := store.SaveArtifact(runID, run.ArtifactRef{
		Kind: run.ArtifactKindCustom, ID: "dossier-1", Stage: run.StageResearch, Path: dossierPath,
		ProducedAt: run.Timestamp(testTime.UTC()),
	}, dossierData); err != nil {
		t.Fatalf("saving the dossier: %v", err)
	}

	in := &runner.StageInput{
		RunID:    runID,
		Store:    store,
		Manifest: m,
	}
	artifact := factCheckArtifact("Denver won 26-9.")

	// No documents index: the run has a dossier but no record of what it was
	// given, so the citation gate cannot run and must not claim it did.
	report, _, err := o.runFactCheck(in, artifact)
	if err != nil {
		t.Fatalf("runFactCheck: %v", err)
	}
	if report.CitationsChecked {
		t.Error("the report says the citation check ran with no source record")
	}

	// With the record in place the same dossier is checked, and its citation of
	// a source the record does not list is reported.
	idx := documentsIndex{Count: 1, SourceIDs: []string{"https://e.com/other"}, Paths: []string{"x.json"}}
	idxData, err := json.Marshal(idx)
	if err != nil {
		t.Fatalf("marshaling the index: %v", err)
	}
	if _, err := store.SaveArtifact(runID, run.ArtifactRef{
		Kind: run.ArtifactKindCustom, ID: "idx-2", Stage: run.StageResearch, Path: documentsIndexPath,
		ProducedAt: run.Timestamp(testTime.UTC()),
	}, idxData); err != nil {
		t.Fatalf("saving the index: %v", err)
	}
	report, _, err = o.runFactCheck(in, artifact)
	if err != nil {
		t.Fatalf("runFactCheck: %v", err)
	}
	if !report.CitationsChecked {
		t.Error("the report says the citation check did not run although there was a source record")
	}
	if report.Citations.IsEmpty() {
		t.Error("a claim citing a source outside the record passed")
	}
}
