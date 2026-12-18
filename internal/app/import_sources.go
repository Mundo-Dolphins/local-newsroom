package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
	"github.com/Mundo-Dolphins/local-newsroom/internal/chunker"
	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/embedding"
	"github.com/Mundo-Dolphins/local-newsroom/internal/sourceimport"
)

// SourceImportRequest is what a caller hands the application to import material
// collected elsewhere (issue #248).
type SourceImportRequest struct {
	// Payload is the raw batch: a JSON envelope, an array, one record or NDJSON.
	Payload []byte

	// Format is the shape of the payload: "json", "ndjson" or "auto".
	Format string

	// Origin names the collecting service.
	Origin string

	// DryRun counts what would be imported without writing anything.
	DryRun bool

	// Embed disables the embedding service for this import. The documents are
	// still archived and searchable by text.
	Embed bool
}

// ErrNoArchive means the application has no archive configured.
//
// A caller that reaches for the import surface without an archive configured
// needs to know that specifically: it is a configuration gap, not a bad
// request, and retrying the same payload will not help.
var ErrNoArchive = errors.New("no archive database is configured (archive.db_path)")

// ArchiveConfigured reports whether an archive database is configured.
//
// The web surface asks before offering the import route: a newsroom with no
// archive should say so rather than accept a batch and refuse every record.
func (a *App) ArchiveConfigured() bool {
	_, ok := archivePath(a.cfg)
	return ok
}

// archivePath returns the archive database the operator configured, and whether
// one was configured at all.
//
// The built-in default is not a configuration. Honouring it would mean a
// newsroom that never set archive.db_path starts writing an archive file the
// operator has never heard of — the first import would create ./archive.db in
// whatever directory the process happened to be running in, and the first run
// with a material reference would then read an archive that does not exist.
func archivePath(cfg *config.Config) (string, bool) {
	db, source, err := cfg.Resolve(config.SettingArchiveDBPath, config.Override{})
	if err != nil || db == "" {
		return "", false
	}
	return db, source != "default" && source != "unset"
}

// ImportSources imports material collected by another service into the archive.
//
// The application owns the pipeline the archive commands use, so an import over
// HTTP chunks and embeds exactly as `newsroom archive import` does. Two paths
// that disagree about chunk sizes would produce two archives with different
// retrieval behaviour from the same corpus.
func (a *App) ImportSources(ctx context.Context, req SourceImportRequest) (sourceimport.Result, error) {
	db, ok := archivePath(a.cfg)
	if !ok {
		return sourceimport.Result{}, ErrNoArchive
	}

	baseURL, _, err := a.cfg.Resolve(config.SettingEmbeddingBaseURL, config.Override{})
	if err != nil {
		return sourceimport.Result{}, err
	}
	model, _, err := a.cfg.Resolve(config.SettingEmbeddingModel, config.Override{})
	if err != nil {
		return sourceimport.Result{}, err
	}
	apiKey, _, err := a.cfg.Resolve(config.SettingEmbeddingAPIKey, config.Override{})
	if err != nil {
		return sourceimport.Result{}, err
	}
	timeout, _, err := a.cfg.GetFloat(config.SettingEmbeddingTimeout, config.Override{})
	if err != nil {
		return sourceimport.Result{}, err
	}
	target, _, err := a.cfg.GetInt(config.SettingChunkTargetSize, config.Override{})
	if err != nil {
		return sourceimport.Result{}, err
	}
	maxSize, _, err := a.cfg.GetInt(config.SettingChunkMaxSize, config.Override{})
	if err != nil {
		return sourceimport.Result{}, err
	}
	overlap, _, err := a.cfg.GetFloat(config.SettingChunkOverlapRatio, config.Override{})
	if err != nil {
		return sourceimport.Result{}, err
	}

	store, err := archive.NewSQLiteStore(db)
	if err != nil {
		return sourceimport.Result{}, fmt.Errorf("opening archive: %w", err)
	}
	defer store.Close() //nolint:errcheck

	chunkerClient, err := chunker.New(chunker.Config{
		TargetChunkSize: target,
		MaxChunkSize:    maxSize,
		OverlapRatio:    overlap,
	})
	if err != nil {
		return sourceimport.Result{}, fmt.Errorf("chunker: %w", err)
	}

	batch, err := sourceimport.Parse(req.Payload, sourceimport.Format(req.Format), req.Origin)
	if err != nil {
		return sourceimport.Result{}, err
	}

	importer := &sourceimport.Importer{
		Store:          store,
		Chunker:        chunkerClient,
		EmbeddingModel: model,
		EmbedBatchSize: defaultImportEmbedBatchSize,
	}
	if req.Embed {
		importer.Embedder = embedding.NewClient(embedding.Config{
			BaseURL:        baseURL,
			EmbeddingModel: model,
			Timeout:        time.Duration(timeout) * time.Second,
			APIKey:         apiKey,
		})
	}

	return importer.Import(ctx, batch, req.DryRun)
}

// ImportedDay is one day the archive holds imported material for.
//
// It is the archive's own type rather than a copy: the day a menu offers has
// to be the day a selection would return material for, and two types that
// drift apart would offer days that come back empty.
type ImportedDay = archive.ImportedDay

// DefaultImportedDays is how many days a caller may ask for.
const DefaultImportedDays = 7

// MaxImportedDays is the ceiling on how many days one caller may ask for.
//
// The bound is not about the answer's size, it is about the query: grouping a
// corpus of tens of thousands of records by day is cheap, but a caller asking
// for every day in the archive is asking a chat surface to render a calendar
// years long.
const MaxImportedDays = 60

// ImportedDays lists the days the imported corpus holds material for, newest
// first (issue #254).
//
// It is the question a keyboard-driven chat asks before it offers a day button:
// which days are worth offering? The newsroom with no archive configured answers
// with no days rather than an error, because "no imported material" is the
// truthful answer and the caller's menu has somewhere to put it.
func (a *App) ImportedDays(ctx context.Context, limit int) ([]ImportedDay, error) {
	db, ok := archivePath(a.cfg)
	if !ok {
		return nil, nil
	}
	if limit <= 0 {
		limit = DefaultImportedDays
	}
	if limit > MaxImportedDays {
		limit = MaxImportedDays
	}
	store, err := archive.NewSQLiteStore(db)
	if err != nil {
		return nil, fmt.Errorf("opening archive: %w", err)
	}
	defer store.Close() //nolint:errcheck
	return store.ImportedDays(ctx, limit)
}

// defaultImportEmbedBatchSize bounds how many chunks one embedding call carries.
const defaultImportEmbedBatchSize = 10
