package app

import (
	"context"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/corpus"
	"github.com/Mundo-Dolphins/local-newsroom/internal/orchestrator"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
)

func TestEmbeddingProviderFor_NeedsAnEndpoint(t *testing.T) {
	// The archive's chunks are embedded by the operator's own model server.
	// Without an endpoint there is nothing to call, and a retriever that
	// invented an embedder would return noise dressed up as relevance.
	if got := embeddingProviderFor(&runResolved{}); got != nil {
		t.Errorf("with no endpoint, got %v; the retriever must fall back on its own", got)
	}
	if got := embeddingProviderFor(&runResolved{embedBaseURL: "   "}); got != nil {
		t.Errorf("a blank endpoint produced %v", got)
	}
	if got := embeddingProviderFor(&runResolved{
		embedBaseURL: "http://127.0.0.1:8000/v1",
		embedModel:   "bge-m3",
	}); got == nil {
		t.Error("an endpoint was configured and no embedder was built")
	}
}

func TestRerankerFor_IsAnOperatorDecision(t *testing.T) {
	// A reranker is a second network call per retrieval. A recipe asking for
	// retrieval must not spend it: only the operator's configuration does.
	if got := rerankerFor(&runResolved{}); got != nil {
		t.Errorf("reranking was not enabled and got %v", got)
	}
	if got := rerankerFor(&runResolved{rerankEnabled: true}); got == nil {
		t.Error("reranking was enabled and no reranker was built")
	}
}

func TestBuildRunServices_RefusesACorpusRequestWithNoArchive(t *testing.T) {
	// A run that says "read the corpus" and silently reads nothing produces an
	// article that looks corpus-backed and is not. Refusing at construction is
	// the same refusal plan.go makes earlier; this is the second line.
	q, err := resolveRetrieval(&recipes.RetrievalSpec{Mode: recipes.RetrievalModeCorpus}, nil)
	if err != nil {
		t.Fatalf("resolveRetrieval: %v", err)
	}
	_, err = buildRunServices(context.Background(), orchestrator.Config{}, serviceInputs{
		resolved:       &runResolved{},
		archiveEnabled: false,
		retrieval:      q,
	})
	if err == nil {
		t.Fatal("a corpus request with no archive was accepted")
	}
	if !strings.Contains(err.Error(), "archive.db_path") {
		t.Errorf("the error does not name the setting the operator has to fix: %v", err)
	}
}

func TestBuildRunServices_AnOrdinaryRunIsNotRefused(t *testing.T) {
	// Retrieval off is the default, and the refusal has to be about the corpus
	// and nothing else: a newsroom that never configured retrieval must reach
	// the same point in construction it reached before the corpus existed.
	_, withCorpus := buildRunServices(context.Background(), orchestrator.Config{}, serviceInputs{
		resolved: &runResolved{},
		retrieval: &corpus.Query{
			Text:   "dolphins",
			Origin: "phins-news-bot",
		},
	})
	_, without := buildRunServices(context.Background(), orchestrator.Config{}, serviceInputs{
		resolved: &runResolved{},
	})
	if withCorpus == nil {
		t.Fatal("a corpus request with no archive was accepted")
	}
	if without != nil && strings.Contains(without.Error(), "archive.db_path") {
		t.Errorf("a run that asked for no corpus was refused over the archive: %v", without)
	}
	if !strings.Contains(withCorpus.Error(), "retrieval mode") {
		t.Errorf("the refusal does not say what was asked for: %v", withCorpus)
	}
}
