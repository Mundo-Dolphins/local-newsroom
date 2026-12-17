package sourceimport

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
	"github.com/Mundo-Dolphins/local-newsroom/internal/chunker"
	"github.com/Mundo-Dolphins/local-newsroom/internal/embedding"
	"github.com/Mundo-Dolphins/local-newsroom/internal/types"
)

// Importer turns records into archive documents.
//
// It owns the pipeline the archive's own `add` command runs, minus the fetch
// and the extraction: the collector already did both, and re-fetching the
// article to read a body the sender supplied would be re-downloading the
// corpus one URL at a time.
type Importer struct {
	// Store receives the documents. It is the archive contract, not the
	// SQLite implementation, so an import can be tested without a database.
	Store archive.Store

	// Chunker splits a document into the units retrieval works on.
	Chunker *chunker.Chunker

	// Embedder vectorises the chunks. It may be nil, in which case the
	// document is archived and retrievable by text but not by meaning — a
	// degraded archive is better than no archive, and the import still writes
	// the document rather than losing it to a vector store being down.
	Embedder embedding.Embedder

	// EmbeddingModel names the model the vectors came from.
	EmbeddingModel string

	// Clock supplies the import time recorded as provenance.
	Clock func() time.Time

	// EmbedBatchSize bounds how many chunks are embedded per call.
	EmbedBatchSize int

	// Progress receives one line per record when set.
	Progress func(string)
}

const defaultEmbedBatchSize = 10

func (im *Importer) clock() time.Time {
	if im.Clock != nil {
		return im.Clock().UTC()
	}
	return time.Now().UTC()
}

func (im *Importer) embedBatchSize() int {
	if im.EmbedBatchSize > 0 {
		return im.EmbedBatchSize
	}
	return defaultEmbedBatchSize
}

// Import writes a batch into the archive.
//
// A record that fails to store is reported as a rejection and the rest of the
// batch continues: one unreadable body is not a reason to lose twenty thousand
// good ones. An error is returned only when the import as a whole could not
// run — no chunker, or a store that will not answer at all.
func (im *Importer) Import(ctx context.Context, batch Batch, dryRun bool) (Result, error) {
	// A dry run does not touch the archive, so it must not create one: opening
	// the store is what creates the database file, and a dry run that leaves a
	// database behind has written something.
	if im == nil || (im.Store == nil && !dryRun) {
		return Result{}, errors.New("import: no archive store")
	}
	if im.Chunker == nil {
		return Result{}, errors.New("import: no chunker")
	}

	if strings.TrimSpace(batch.Origin) == "" && !batchHasOwnOrigin(batch) {
		return Result{}, ErrNoOrigin
	}

	res := Result{
		Accepted:   len(batch.Records),
		Rejections: append([]Rejection(nil), batch.Rejections...),
		Origin:     batch.Origin,
		DryRun:     dryRun,
	}

	for _, rec := range batch.Records {
		if ctx.Err() != nil {
			res.Skipped += len(batch.Records) - res.Imported - res.Updated - res.Unchanged
			return res, ctx.Err()
		}
		written, err := im.write(ctx, rec, dryRun)
		if err != nil {
			res.Rejections = append(res.Rejections, Rejection{
				URL:    rec.URL,
				Code:   RejectStoreFailed,
				Reason: err.Error(),
			})
			res.Skipped++
			continue
		}
		if written.EmbedErr != nil {
			// The document is archived. Only the vector is missing, so the
			// record is counted as imported and the gap is reported beside it
			// rather than hidden in a rejection list.
			res.NotEmbedded++
			res.EmbeddingFailures = append(res.EmbeddingFailures, Rejection{
				URL:    rec.URL,
				Code:   RejectEmbeddingFailed,
				Reason: written.EmbedErr.Error(),
			})
		}
		outcome := written.Outcome
		switch outcome {
		case outcomeImported:
			res.Imported++
		case outcomeUpdated:
			res.Updated++
		case outcomeUnchanged:
			res.Unchanged++
		}
		if im.Progress != nil {
			im.Progress(outcome.String() + ": " + rec.URL)
		}
	}
	return res, nil
}

// batchHasOwnOrigin reports whether every record names its own origin, in which
// case the batch does not need one.
func (b Batch) HasOrigin() bool { return batchHasOwnOrigin(b) }

func batchHasOwnOrigin(batch Batch) bool {
	for _, rec := range batch.Records {
		if strings.TrimSpace(rec.Origin) == "" {
			return false
		}
	}
	return len(batch.Records) > 0
}

// ErrNoOrigin is the refusal to import material nobody collected.
//
// A document with a blank provenance field cannot be traced back to the
// service that produced it, which is the only reason to import it at all
// rather than fetch it.
var ErrNoOrigin = errors.New("no origin service: name the service that collected the material with --origin, or declare it once in the payload envelope")

const (
	// RejectStoreFailed is a record the archive refused to store.
	RejectStoreFailed = "store_failed"

	// RejectEmbeddingFailed is a document that was archived but not embedded.
	RejectEmbeddingFailed = "embedding_failed"
)

// written describes what an import did with one record.
type written struct {
	// Outcome is what happened to the document.
	Outcome outcome

	// EmbedErr is set when the document was written but its vectors were not.
	EmbedErr error
}

type outcome int

const (
	outcomeImported outcome = iota
	outcomeUpdated
	outcomeUnchanged
)

func (o outcome) String() string {
	switch o {
	case outcomeUpdated:
		return "updated"
	case outcomeUnchanged:
		return "unchanged"
	default:
		return "imported"
	}
}

// importOne writes one record.
//
// It compares the text against the document already in the archive under the
// same URL-derived ID before writing: a re-import of an unchanged record
// should say "unchanged" rather than re-chunk, re-embed and rewrite the same
// bytes, because a collector that re-sends its corpus nightly would otherwise
// re-embed twenty thousand articles a night.
func (im *Importer) write(ctx context.Context, rec Record, dryRun bool) (written, error) {
	text := rec.DocumentText()
	if strings.TrimSpace(text) == "" {
		return written{}, errors.New("the record carries no text to archive")
	}

	url := strings.TrimSpace(rec.URL)
	title := strings.TrimSpace(rec.Title)
	published, _, _ := rec.Published()
	now := im.clock()

	doc := &types.Document{
		SourceID:     sourceIDFor(rec),
		DocumentType: types.SourceTypeLive,
		CanonicalURL: &url,
		Title:        &title,
		PlainText:    text,
		RetrievedAt:  now,
	}
	if !published.IsZero() {
		doc.PublishedAt = &published
	}

	chunks, err := im.Chunker.Chunk(doc)
	if err != nil {
		return written{}, fmt.Errorf("chunking failed: %w", err)
	}
	if len(chunks) == 0 {
		return written{}, errors.New("chunking produced no chunks")
	}

	id := archive.ImportedDocumentID(url)
	publishedAt := ""
	if !published.IsZero() {
		// The archive stores timestamps in its own text shape and compares
		// them lexicographically; writing RFC 3339 here would put this
		// document outside every day-bounded selection.
		publishedAt = archive.FormatStoredTime(published)
	}

	archived := &archive.ArchiveDocument{
		StableID:      id,
		PlainText:     text,
		PlainTextHash: chunker.ComputeContentHash(text),
		ChunkCount:    len(chunks),
		SourceProvenance: archive.SourceProvenance{
			SourceID:    doc.SourceID,
			SourceURL:   url,
			SourceType:  types.SourceTypeWeb,
			RetrievedAt: now,
			ExtractedAt: now,
			Origin:      rec.Origin,
			PublishedAt: publishedAt,
		},
		ArchivedAt: now,
		Metadata:   importedMetadata(rec, url),
	}

	if dryRun {
		return written{Outcome: outcomeImported}, nil
	}

	previous, err := im.Store.GetDocument(ctx, id)
	if err != nil && !archive.IsDocumentNotFoundError(err) {
		return written{}, fmt.Errorf("looking up the existing document: %w", err)
	}
	if previous != nil && previous.PlainTextHash == archived.PlainTextHash {
		return written{Outcome: outcomeUnchanged}, nil
	}
	// The chunker gives every chunk the document ID it derived from the source
	// and the content. An imported document's ID comes from the URL instead, so
	// the chunk IDs are rebuilt against it: chunks that name a document that
	// does not exist are rejected by the foreign key, and even where they are
	// not, retrieval would return a chunk whose document cannot be found.
	archiveChunks := make([]archive.Chunk, len(chunks))
	for i, c := range chunks {
		archiveChunks[i] = archive.Chunk{
			StableID:         chunker.ComputeChunkID(id, c.ContentHash, c.Position, c.Length),
			DocumentStableID: id,
			ContentHash:      c.ContentHash,
			Position:         c.Position,
			Length:           c.Length,
			HasEmbedding:     false,
		}
	}
	if err := im.Store.UpsertDocument(ctx, archived, archiveChunks); err != nil {
		return written{}, fmt.Errorf("storing the document: %w", err)
	}

	out := outcomeUpdated
	if previous == nil {
		out = outcomeImported
	}
	if im.Embedder == nil {
		return written{Outcome: out}, nil
	}
	// The document is archived and its text is searchable even if the embedding
	// failed. Failing the record would lose the article to a vector store being
	// briefly unavailable, and the corpus would have to be sent again.
	if err := im.embed(ctx, archiveChunks, text); err != nil {
		return written{Outcome: out, EmbedErr: fmt.Errorf("embedding failed: %w", err)}, nil
	}
	return written{Outcome: out}, nil
}

// embed vectorises the document's chunks and records them against them.
func (im *Importer) embed(ctx context.Context, chunks []archive.Chunk, text string) error {
	now := im.clock()
	for start := 0; start < len(chunks); start += im.embedBatchSize() {
		end := min(start+im.embedBatchSize(), len(chunks))
		inputs := make([]string, 0, end-start)
		for _, c := range chunks[start:end] {
			if c.Position < 0 || c.Position > len(text) {
				inputs = append(inputs, "")
				continue
			}
			stop := min(c.Position+c.Length, len(text))
			inputs = append(inputs, text[c.Position:stop])
		}

		vecs, err := im.Embedder.Embed(ctx, embedding.Request{
			Model:  im.EmbeddingModel,
			Inputs: inputs,
		})
		if err != nil {
			return err
		}
		for i, v := range vecs {
			// The provider reports which input a vector belongs to; trusting
			// the order would mis-assign every vector the first time a
			// provider answered out of order.
			at := start + i
			if v.Index >= 0 && v.Index < len(inputs) {
				at = start + v.Index
			}
			if at >= len(chunks) {
				continue
			}
			id := chunks[at].StableID
			if err := im.Store.SetEmbeddingVector(ctx, id, v.Vector); err != nil {
				return err
			}
			meta := &archive.EmbeddingMetadata{
				ModelName:   archive.EmbeddingModelName(im.EmbeddingModel),
				Dimensions:  archive.EmbeddingDimensions(len(v.Vector)),
				GeneratedAt: now,
			}
			if err := im.Store.SetEmbeddingMetadata(ctx, id, meta); err != nil {
				return err
			}
		}
	}
	return nil
}

// sourceIDFor is the source identifier of a record: the URL, prefixed the way
// the fetcher prefixes one.
func sourceIDFor(rec Record) string { return "src:" + strings.TrimSpace(rec.URL) }

// importedMetadata records what the archive cannot otherwise know about an
// imported document: the collector's own classification, its tags, and the
// title.
//
// The title is repeated here even though it is already the first line of the
// document text. The document text is what gets chunked and retrieved; a
// retrieval hit is one passage out of twenty, and a citation that can only
// name a passage cannot tell a reader what the article was. Keeping the title
// as a field is what lets a review say which article a sentence came from.
func importedMetadata(rec Record, url string) map[string]string {
	meta := map[string]string{"imported": "true", "original_url": url}
	if v := strings.TrimSpace(rec.Title); v != "" {
		meta["title"] = v
	}
	if v := strings.TrimSpace(rec.SourceType); v != "" {
		meta["source_type"] = v
	}
	if len(rec.Tags) > 0 {
		meta["tags"] = strings.Join(rec.Tags, ",")
	}
	return meta
}
