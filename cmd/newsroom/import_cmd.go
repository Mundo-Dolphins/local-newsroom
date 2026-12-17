package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
	"github.com/Mundo-Dolphins/local-newsroom/internal/chunker"
	"github.com/Mundo-Dolphins/local-newsroom/internal/embedding"
	"github.com/Mundo-Dolphins/local-newsroom/internal/sourceimport"
	"github.com/spf13/cobra"
)

// importFlags holds the flags of "newsroom archive import".
type importFlags struct {
	file          string
	origin        string
	recordFormat  string
	dryRun        bool
	noEmbed       bool
	progress      bool
	maxRejections int
}

var importCmdFlags importFlags

// importCmd is the "newsroom archive import" subcommand.
var importCmd = &cobra.Command{
	Use:   "import [flags]",
	Short: "Import material collected by another service",
	Long: `Import records collected elsewhere into the local archive index.

Another service that already gathers material — an RSS collector, a wire
service, a scraping bot — can hand its records to the newsroom instead of the
newsroom re-fetching the same articles. The contract is a record format, not a
shared database file: two writers on one SQLite file is how both end up
corrupted.

Each record is:

  {"url": "...", "title": "...", "published_at": "...", "body": "...",
   "source_type": "rss", "tags": ["nfl"], "origin": "phins-news-bot"}

The payload may be a JSON batch ({"version":1,"records":[...]}), a bare array
of records, a single record, or NDJSON with one record per line; the shape is
read from the payload itself.

Importing is idempotent: a record whose URL is already in the archive updates
that document rather than adding a second one, and a record whose text has not
changed is left alone rather than re-embedded.

A record that cannot be imported is reported with its reason and skipped; one
bad record does not fail the import.

Examples:

  # Import a JSONL dump from the collecting bot
  newsroom archive import -f corpus.ndjson --origin phins-news-bot

  # Import one batch and see what would happen
  newsroom archive import -f corpus.json --origin phins-news-bot --dry-run

  # Import without touching the embedding service
  cat corpus.ndjson | newsroom archive import --origin phins-news-bot --no-embed

  # Import from a pipe
  phins-news-bot dump --since 2026-12-16 | newsroom archive import --origin phins-news-bot`,
	RunE: doArchiveImport,
}

// doArchiveImport implements the "archive import" command.
func doArchiveImport(cmd *cobra.Command, _ []string) error {
	if err := resolveArchiveSettings(cmd, true); err != nil {
		return err
	}

	// The origin is checked after the payload is read, because the payload may
	// declare one: an envelope carries it once for the whole batch, and a
	// collector that has already put its name in the file should not have to
	// repeat it on the command line. What must never happen is a document
	// written with a blank provenance field, and the importer refuses that
	// whichever way the name arrived.

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigChan)
	go func() {
		<-sigChan
		if importCmdFlags.progress {
			fmt.Fprintln(os.Stderr, "\nCancelling...")
		}
		cancel()
	}()

	payload, err := readImportPayload(importCmdFlags.file)
	if err != nil {
		return err
	}

	recordFormat := sourceimport.Format(strings.ToLower(strings.TrimSpace(importCmdFlags.recordFormat)))
	batch, err := sourceimport.Parse(payload, recordFormat, importCmdFlags.origin)
	if err != nil {
		if errors.Is(err, sourceimport.ErrNoRecords) {
			return fmt.Errorf("%w: the payload carried nothing to import", err)
		}
		return fmt.Errorf("import failed: %w", err)
	}

	// A batch with no origin is refused before the store is opened: opening it
	// is what creates the database file, and a refused import should leave
	// nothing behind rather than an empty archive the operator has to explain.
	if !batch.HasOrigin() {
		return sourceimport.ErrNoOrigin
	}

	// The store is opened only when something is going to be written: opening
	// it is what creates the database file.
	var store *archive.SQLiteStore
	if !importCmdFlags.dryRun {
		store, err = archive.NewSQLiteStore(aFlags.dbPath)
		if err != nil {
			return fmt.Errorf("failed to create archive store: %w", err)
		}
		defer store.Close() //nolint:errcheck
	}

	chunkerClient, err := chunker.New(chunker.Config{
		TargetChunkSize: aaFlags.targetChunkSize,
		MaxChunkSize:    aaFlags.maxChunkSize,
		OverlapRatio:    aaFlags.overlapRatio,
	})
	if err != nil {
		return fmt.Errorf("failed to create chunker: %w", err)
	}

	importer := &sourceimport.Importer{
		Store:          store,
		Chunker:        chunkerClient,
		EmbeddingModel: aFlags.embeddingModel,
		EmbedBatchSize: defaultEmbedBatchSize,
	}
	if !importCmdFlags.noEmbed {
		importer.Embedder = embedding.NewClient(embedding.Config{
			BaseURL:        aFlags.embeddingBaseURL,
			EmbeddingModel: aFlags.embeddingModel,
			Timeout:        time.Duration(aFlags.embeddingTimeout) * time.Second,
			APIKey:         aFlags.embeddingAPIKey,
		})
	}
	if importCmdFlags.progress {
		importer.Progress = func(line string) { fmt.Fprintln(os.Stderr, line) }
	}

	res, err := importer.Import(ctx, batch, importCmdFlags.dryRun)
	if err != nil {
		return fmt.Errorf("import failed: %w", err)
	}

	return outputImportResult(cmd, res, importCmdFlags)
}

// outputImportResult reports what an import did.
//
// The rejections are printed before the counts, because they are the part an
// operator has to act on and the counts are the part that confirms it.
func outputImportResult(cmd *cobra.Command, res sourceimport.Result, flags importFlags) error {
	limit := flags.maxRejections
	if limit <= 0 || limit > len(res.Rejections) {
		limit = len(res.Rejections)
	}

	if aFlags.format == "json" {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}

	out := cmd.OutOrStdout()
	verb := "Imported"
	if flags.dryRun {
		verb = "Would import"
	}
	// The writer is cmd.OutOrStdout(), which a caller may replace with
	// anything. The error is discarded rather than returned: a report that
	// could not be written has still been produced, and failing the command
	// would report an import as failed when it succeeded.
	_, _ = fmt.Fprintf(out, "%s %d record(s): %d new, %d updated, %d unchanged, %d skipped\n",
		verb, res.Accepted, res.Imported, res.Updated, res.Unchanged, res.Skipped)

	if res.NotEmbedded > 0 {
		_, _ = fmt.Fprintf(out, "%d document(s) were archived but not embedded\n", res.NotEmbedded)
	}
	if len(res.Rejections) > 0 {
		_, _ = fmt.Fprintf(out, "\n%d record(s) were not imported:\n", len(res.Rejections))
		for _, rej := range res.Rejections[:limit] {
			_, _ = fmt.Fprintf(out, "  - %s\n", rej)
		}
		if more := len(res.Rejections) - limit; more > 0 {
			_, _ = fmt.Fprintf(out, "  … and %d more\n", more)
		}
	}
	return nil
}

// readImportPayload reads the records to import, from a file or from stdin.
func readImportPayload(path string) ([]byte, error) {
	if path == "" || path == "-" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return nil, fmt.Errorf("reading the records from stdin: %w", err)
		}
		return data, nil
	}
	// #nosec G304 -- path is operator-supplied (--file); importing a file the
	// operator did not name is not a thing this command does. The import is
	// read-only with respect to that file: it is parsed, never written to.
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the records from %s: %w", path, err)
	}
	return data, nil
}

const defaultEmbedBatchSize = 10
