// Package corpus is the retrieval path from an imported archive into a run.
//
// # What this package is for
//
// The archive already stores documents, chunks and embeddings, and
// internal/retrieval already knows how to rank chunks against a query. What
// was missing is the path that asks for *the material of one day, one team or
// one player* and hands a run passages it can cite. That path is here.
//
// # Why retrieval is scoped before it is ranked
//
// A corpus collected by another service is large, and the question a run asks
// of it is almost never "what in this archive is closest to this sentence".
// It is "what was published about the Dolphins on the 14th". Scoring the whole
// corpus to answer that wastes the ranking and, worse, gets the answer wrong:
// the closest passage to a query might be from last season, and nothing in a
// relevance score says so.
//
// So the candidate set is narrowed first — by service of origin and by
// publication date — and the ranking then only ever chooses among material the
// run has already said it wants. The narrowing is a store query, not a filter
// applied after the top-k, which matters: filtering after the top-k means a
// bound of eight can return three passages, and "give me eight passages from
// the 14th" silently becomes "give me three".
//
// # Why every hit carries its chunk
//
// A citation has to survive to the artifact. A hit that only knew its document
// could be cited as "the article", and a review could not tell which passage
// of which article the writer was holding. The chunk ID is the smallest thing
// that is still checkable, so it travels with the text.
package corpus

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
	"github.com/Mundo-Dolphins/local-newsroom/internal/embedding"
	"github.com/Mundo-Dolphins/local-newsroom/internal/retrieval"
	"github.com/Mundo-Dolphins/local-newsroom/internal/types"
)

// Bounds on what a caller may ask for.
const (
	// DefaultTopK is how many passages a query returns when it does not say.
	//
	// Eight is small on purpose. Every passage added to a run is text the
	// writer will treat as evidence, and a long list of mediocre passages is
	// worse than a short list of good ones: the model quotes whatever it is
	// given. Eight fits a thread without crowding out the live sources.
	DefaultTopK = 8

	// MaxTopK is the most passages one query may return. The ceiling exists
	// because the bound is a prompt-budget bound, not a preference: past a
	// few dozen passages the retrieved text crowds out the topic, the recipe
	// and the live sources, and the run stops being about what was asked.
	MaxTopK = 50

	// MinMinScore and MaxMinScore bound the relevance floor. Cosine similarity
	// over normalised vectors lives in [-1, 1], and a floor outside that range
	// is a mistake rather than a setting: below -1 nothing is ever excluded and
	// above 1 nothing ever is.
	MinMinScore = -1.0
	MaxMinScore = 1.0

	// MaxQueryBytes bounds the query text. A query is a topic and a few
	// filters; the corpus is not searched by pasting an article into it.
	MaxQueryBytes = 4 << 10

	// MaxOriginLen bounds an origin name. An origin is a service name, not a
	// paragraph, and it lands in SQL parameters and log lines.
	MaxOriginLen = 128
)

// Errors a query can return. They are distinct values rather than one message
// so a caller can tell "you asked for nothing" from "you asked for too much",
// and so the CLI can say which to fix.
var (
	// ErrNoStore is returned when a reader was built without an archive.
	ErrNoStore = errors.New("corpus: no archive store configured")

	// ErrNoText is returned when a query carries nothing to retrieve on.
	ErrNoText = errors.New("corpus: the query has no text")

	// ErrQueryTooLong is returned when the query text is past MaxQueryBytes.
	ErrQueryTooLong = errors.New("corpus: the query text is too long")

	// ErrBadTopK is returned when a caller asks for a number of passages
	// outside the bounds the engine accepts.
	ErrBadTopK = errors.New("corpus: top_k is out of range")

	// ErrBadMinScore is returned when the relevance floor is outside [-1, 1].
	ErrBadMinScore = errors.New("corpus: min_score is out of range")

	// ErrBadOrigin is returned when an origin is not a usable service name.
	ErrBadOrigin = errors.New("corpus: origin is invalid")

	// ErrBadRange is returned when the publication bounds are the wrong way
	// round.
	ErrBadRange = errors.New("corpus: the date range ends before it starts")
)

// Query is what a run asks the corpus for.
type Query struct {
	// Text is what the passages should be about. It is embedded and ranked
	// against, so it should be the question, not an article.
	Text string

	// Origin restricts the search to material one collector service gathered.
	// Empty means "whatever the archive holds".
	//
	// This is the difference between a corpus and the internet: a newsroom
	// that imported phins-news-bot wants phins-news-bot's reporting, and
	// "closest to this sentence in everything" mixes it with last year's
	// scrape of a wire service.
	Origin string

	// From and To bound publication (UTC, inclusive). Both are instants; the
	// day a caller means is the caller's to say, and a bare date arriving as
	// midnight would silently drop the whole day's evening.
	//
	// Zero means unbounded on that side.
	From time.Time
	To   time.Time

	// TopK is how many passages to return. Zero uses DefaultTopK.
	TopK int

	// MinScore excludes passages whose cosine similarity falls below it.
	//
	// MinScoreSet distinguishes "no floor" from "a floor of zero": a floor of
	// zero is a real setting, since it drops passages that share nothing with
	// the query, and it cannot be told apart from an unset field.
	MinScore    float64
	MinScoreSet bool
}

// Validate reports whether the query can be answered.
// Validate reports whether the query is one the reader can act on.
func (q Query) Validate() error {
	if err := q.ValidateScope(); err != nil {
		return err
	}
	if strings.TrimSpace(q.Text) == "" {
		return ErrNoText
	}
	if len(q.Text) > MaxQueryBytes {
		return fmt.Errorf("%w: %d bytes, at most %d", ErrQueryTooLong, len(q.Text), MaxQueryBytes)
	}
	return nil
}

// ValidateScope reports whether everything about the query except the text it
// asks is one the reader can act on.
//
// It exists because the scope is resolved at plan time, before there is a run
// to ask a question of, and a bound the engine cannot honour has to be refused
// then rather than after the snapshot has been written. The topic arrives later,
// from the run itself, so it cannot be checked here.
func (q Query) ValidateScope() error {
	if topK := q.TopKOrDefault(); topK < 1 || topK > MaxTopK {
		return fmt.Errorf("%w: %d, the accepted range is 1-%d", ErrBadTopK, q.TopK, MaxTopK)
	}
	if q.MinScoreSet && (q.MinScore < MinMinScore || q.MinScore > MaxMinScore) {
		return fmt.Errorf("%w: %g, the accepted range is [%g, %g]", ErrBadMinScore, q.MinScore, MinMinScore, MaxMinScore)
	}
	if !q.From.IsZero() && !q.To.IsZero() && q.From.After(q.To) {
		return fmt.Errorf("%w: %s is after %s", ErrBadRange,
			q.From.UTC().Format(time.RFC3339), q.To.UTC().Format(time.RFC3339))
	}
	if origin := strings.TrimSpace(q.Origin); len(origin) > MaxOriginLen {
		return fmt.Errorf("%w: %d characters, at most %d", ErrBadOrigin, len(origin), MaxOriginLen)
	}
	return nil
}

// TopKOrDefault returns the effective passage bound.
func (q Query) TopKOrDefault() int {
	if q.TopK <= 0 {
		return DefaultTopK
	}
	return q.TopK
}

// Filter is the archive-side selection the query narrows to.
//
// It is exposed so a test, and any future caller that wants to know what a
// query will actually read before it reads it, can inspect the scope.
func (q Query) Filter() archive.ImportedFilter {
	return archive.ImportedFilter{
		Origin: strings.TrimSpace(q.Origin),
		From:   q.From,
		To:     q.To,
		// No limit: the bound belongs to the passages, not to the documents.
		// Capping documents at TopK would mean a query for eight passages from
		// a day with thirty articles could only ever see eight articles, and
		// might see none that mention the query at all.
		Limit: 0,
	}
}

// Hit is one retrieved passage.
type Hit struct {
	// ChunkID identifies the passage inside the archive. This is the
	// identifier a citation points at, so it is the smallest thing in the
	// system that a review can check.
	ChunkID string

	// DocumentID is the archive document the passage came from.
	DocumentID string

	// URL is where the material was collected from.
	URL string

	// Title is the document's title, when the collector recorded one.
	Title string

	// PublishedAt is the publication instant, zero when the record carried no
	// date. A bounded query never returns an undated document — the store
	// excludes it — but an unbounded one can, and a citation should be able to
	// say "undated" rather than implying a date there is not.
	PublishedAt time.Time

	// Origin is the service that collected the material.
	Origin string

	// SourceType is the collector's own classification of the material
	// ("rss", "wire", "scraped", ...), when it recorded one.
	SourceType string

	// Text is the passage itself. This is the text the writer is given and the
	// text the deterministic checks are held against; the two must be the same
	// string or the check is checking something else.
	Text string

	// Score is the cosine similarity, or the reranker's score when reranking
	// ran.
	Score float64
}

// Result is what a query returned.
type Result struct {
	// Hits are the passages, best first.
	Hits []Hit

	// Query is the query that produced them, so the record of a run says what
	// was asked rather than only what came back.
	Query Query

	// Reranked reports whether the second stage ran. A reranker that failed is
	// not reported here: a run that believes it was reranked when it was not
	// has been told something untrue about its own evidence.
	Reranked bool

	// Documents is how many distinct documents the hits came from. Two
	// passages from one article are one source, and a review counting
	// "sources" should count articles.
	Documents int
}

// Reader retrieves passages from an archive.
type Reader struct {
	store     archive.Store
	retriever *retrieval.SemanticRetriever
}

// Options configures a Reader.
type Options struct {
	// Reranker installs the optional second stage. A reranker is a second
	// network call per query, so it is installed only when the caller asked
	// for it: a reader that always reranks charges every query for a stage
	// that may not have been wanted.
	Reranker retrieval.Reranker

	// TopK overrides DefaultTopK for queries that do not say.
	TopK int

	// Embedder is what the query is embedded with. It must be the model that
	// embedded the corpus; a nil Embedder leaves the retriever on its own
	// default, which cannot rank real material.
	Embedder embedding.Embedder
}

// NewReader builds a Reader over an archive store.
func NewReader(store archive.Store, opts Options) (*Reader, error) {
	if store == nil {
		return nil, ErrNoStore
	}
	topK := opts.TopK
	if topK <= 0 {
		topK = DefaultTopK
	}
	if topK > MaxTopK {
		return nil, fmt.Errorf("%w: %d, the accepted range is 1-%d", ErrBadTopK, topK, MaxTopK)
	}
	cfg := retrieval.DefaultConfig().WithTopK(topK)
	if opts.Reranker != nil {
		cfg = cfg.WithReranker(opts.Reranker)
	}
	retriever, err := retrieval.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("corpus: building the retriever: %w", err)
	}
	retriever.SetStore(store)
	reader := &Reader{store: store, retriever: retriever}
	if opts.Embedder != nil {
		reader.SetEmbedder(opts.Embedder)
	}
	return reader, nil
}

// SetEmbedder gives the reader the embedder it queries with.
//
// The query has to be embedded by the same model that embedded the corpus, or
// the similarity is between two unrelated coordinate systems and the ranking
// is noise. The import records which model it used; this is where the run says
// which model it is reading with.
func (r *Reader) SetEmbedder(e embedding.Embedder) {
	r.retriever.SetEmbedder(e)
}

// Retrieve answers a query.
func (r *Reader) Retrieve(ctx context.Context, q Query) (*Result, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	q.TopK = q.TopKOrDefault()
	q.Origin = strings.TrimSpace(q.Origin)

	// Narrow before ranking. The candidate set is the documents the query's own
	// filters select, and nothing outside it is scored.
	docs, err := r.store.ListImported(ctx, q.Filter())
	if err != nil {
		return nil, fmt.Errorf("corpus: selecting the imported material: %w", err)
	}
	if len(docs) == 0 {
		return &Result{Hits: []Hit{}, Query: q}, nil
	}
	docIDs := make([]archive.StableDocumentID, 0, len(docs))
	for _, d := range docs {
		docIDs = append(docIDs, d.StableID)
	}

	res, err := r.retriever.Retrieve(ctx, retrieval.RetrievalQuery{
		Text:        q.Text,
		Target:      archive.RetrievalTargetChunk,
		Limit:       q.TopK,
		MinScore:    q.MinScore,
		MinScoreSet: q.MinScoreSet,
		DocumentIDs: docIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("corpus: retrieving: %w", err)
	}

	return fromRetrieval(res, q), nil
}

// fromRetrieval turns retrieval hits into corpus hits, dropping the ones that
// cannot be cited and sorting what remains into the archive's own order.
func fromRetrieval(res *retrieval.Result, q Query) *Result {
	hits := make([]Hit, 0, len(res.Hits))
	seen := map[string]bool{}
	for i := range res.Hits {
		h := &res.Hits[i]
		if h.Chunk.StableID == "" || strings.TrimSpace(h.ChunkContent) == "" {
			// A passage with no text is not evidence. Dropping it here keeps
			// the run from being handed an empty citation.
			continue
		}
		if seen[string(h.Chunk.StableID)] {
			continue
		}
		hit := Hit{
			ChunkID: string(h.Chunk.StableID),
			Text:    strings.TrimSpace(h.ChunkContent),
			Score:   h.RelevanceScore,
			Origin:  h.SourceProvenance.Origin,
			URL:     h.SourceProvenance.SourceURL,
		}
		if h.Document != nil {
			hit.DocumentID = string(h.Document.StableID)
			hit.Title = h.Document.Metadata["title"]
			hit.SourceType = h.Document.Metadata["source_type"]
			if t, err := archive.ParseStoredTime(h.SourceProvenance.PublishedAt); err == nil {
				hit.PublishedAt = t
			}
		}
		seen[hit.ChunkID] = true
		hits = append(hits, hit)
	}

	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ChunkID < hits[j].ChunkID
	})

	return &Result{
		Hits:      hits,
		Query:     q,
		Reranked:  res.Reranked,
		Documents: countDocuments(hits),
	}
}

// countDocuments counts the distinct documents a set of passages came from.
func countDocuments(hits []Hit) int {
	seen := map[string]bool{}
	for _, h := range hits {
		if h.DocumentID != "" {
			seen[h.DocumentID] = true
		}
	}
	return len(seen)
}

// Documents turns retrieved passages into the documents a run reads.
//
// One passage becomes one document, not one document per article: the run's
// evidence is the passage the writer was shown, and a document that held the
// whole article would let a claim cite text the writer never saw. The chunk ID
// rides in the metadata so the artifact can record what was actually used.
func Documents(hits []Hit, retrievedAt time.Time) []types.Document {
	docs := make([]types.Document, 0, len(hits))
	for _, h := range hits {
		// Trimmed here as well as at retrieval: Documents is exported, and a
		// passage the writer reads with its leading whitespace still has it in
		// the artifact when the check compares it against the sources.
		text := strings.TrimSpace(h.Text)
		if text == "" {
			continue
		}
		doc := types.Document{
			SourceID:     h.ChunkID,
			DocumentType: types.SourceTypeArchive,
			PlainText:    text,
			RetrievedAt:  retrievedAt.UTC(),
			ExtractionMetadata: map[string]string{
				"source":             "corpus",
				"chunk_stable_id":    h.ChunkID,
				"document_stable_id": h.DocumentID,
				"corpus_origin":      h.Origin,
				"corpus_source_type": h.SourceType,
				"corpus_relevance":   formatScore(h.Score),
			},
		}
		if h.URL != "" {
			u := h.URL
			doc.CanonicalURL = &u
		}
		if h.Title != "" {
			t := h.Title
			doc.Title = &t
		}
		if !h.PublishedAt.IsZero() {
			p := h.PublishedAt.UTC()
			doc.PublishedAt = &p
		}
		docs = append(docs, doc)
	}
	return docs
}

// formatScore renders a score without a locale-dependent decimal separator.
func formatScore(s float64) string {
	return strings.TrimSpace(fmt.Sprintf("%.4f", s))
}
