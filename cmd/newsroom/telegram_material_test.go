package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
)

// ---------------------------------------------------------------------------
// The imported corpus the day menu reads (issue #254)
// ---------------------------------------------------------------------------

// chatMaterialConfig installs a configuration whose archive lives at dbPath.
func chatMaterialConfig(t *testing.T, dbPath string) {
	t.Helper()
	f, err := config.LoadBytes([]byte("archive:\n  db_path: "+dbPath+"\n"), "<test>")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	swapAppConfig(t, config.New(f, "<test>"))
}

// logSink collects what the surface said, so a refusal can be read.
func logSink(lines *[]string) func(string, ...any) {
	return func(format string, args ...any) {
		*lines = append(*lines, fmt.Sprintf(format, args...))
	}
}

func TestChatMaterialOpensAnArchiveThatIsAlreadyThere(t *testing.T) {
	setHermeticEnv(t)
	dbPath := filepath.Join(t.TempDir(), "archive.db")

	// The archive is built by the import command, not by the chat surface: opening
	// a path that does not exist is what creates it.
	store, err := archive.NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	if _, err := store.ImportedDays(context.Background(), 7); err != nil {
		t.Fatalf("ImportedDays: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	chatMaterialConfig(t, dbPath)
	var lines []string
	material, closeMaterial, err := chatMaterial(logSink(&lines))
	if err != nil {
		t.Fatalf("chatMaterial: %v", err)
	}
	defer closeMaterial()

	if material == nil {
		t.Fatal("an archive that exists was not opened")
	}
	days, err := material.ImportedDays(context.Background(), 7)
	if err != nil {
		t.Fatalf("ImportedDays: %v", err)
	}
	if len(days) != 0 {
		t.Errorf("an empty archive holds %d day(s), want none", len(days))
	}
	if len(lines) != 0 {
		t.Errorf("the surface said %v about an archive it opened", lines)
	}
}

func TestChatMaterialLeavesACorpusAloneThatWasNeverImported(t *testing.T) {
	setHermeticEnv(t)
	dbPath := filepath.Join(t.TempDir(), "archive.db")

	chatMaterialConfig(t, dbPath)
	var lines []string
	material, closeMaterial, err := chatMaterial(logSink(&lines))
	if err != nil {
		t.Fatalf("chatMaterial: %v", err)
	}
	defer closeMaterial()

	// The chat surface must not create an archive: a newsroom that never ran
	// newsroom import would be left with an empty database and a day menu that
	// answers with a corpus that does not exist.
	if material != nil {
		t.Error("a newsroom with no archive was given a corpus")
	}
	if _, statErr := os.Stat(dbPath); statErr == nil {
		t.Error("the chat surface created an archive file")
	}
	if len(lines) == 0 || !strings.Contains(lines[0], "newsroom import") {
		t.Errorf("the operator was told %v, want it to say what to run", lines)
	}
}

func TestChatMaterialWithNoArchiveConfiguredIsNotAFailure(t *testing.T) {
	setHermeticEnv(t)
	swapAppConfig(t, config.New(&config.File{}, "<test>"))

	var lines []string
	material, closeMaterial, err := chatMaterial(logSink(&lines))
	if err != nil {
		t.Fatalf("chatMaterial: %v", err)
	}
	defer closeMaterial()

	if material != nil {
		t.Error("a newsroom with no archive configured was given a corpus")
	}
	if len(lines) == 0 {
		t.Error("the operator was not told the day menu reads live search only")
	}
}

func TestChatMaterialRefusesAnArchiveThatCannotBeOpened(t *testing.T) {
	setHermeticEnv(t)
	// A directory in place of a database file: it exists, so the chat surface tries
	// to open it, and SQLite refuses.
	dbPath := filepath.Join(t.TempDir(), "archive.db")
	if err := os.MkdirAll(dbPath, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	chatMaterialConfig(t, dbPath)
	var lines []string
	material, closeMaterial, err := chatMaterial(logSink(&lines))
	closeMaterial()
	if err == nil {
		t.Fatal("an archive that cannot be opened was accepted")
	}
	if material != nil {
		t.Error("a corpus was handed over alongside the failure")
	}
	if !strings.Contains(err.Error(), "imported corpus") {
		t.Errorf("err = %v, want the corpus named", err)
	}
}

// TestChatMaterialCloseIsAlwaysSafe covers the contract the caller relies on: the
// close is deferred before anything is known about the archive, so it has to work
// when nothing was opened.
func TestChatMaterialCloseIsAlwaysSafe(t *testing.T) {
	setHermeticEnv(t)
	swapAppConfig(t, config.New(&config.File{}, "<test>"))

	_, closeMaterial, err := chatMaterial(func(string, ...any) {})
	if err != nil {
		t.Fatalf("chatMaterial: %v", err)
	}
	closeMaterial()
	closeMaterial()

	// And a store that was opened closes without complaint.
	store, err := archive.NewSQLiteStore(filepath.Join(t.TempDir(), "archive.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	if _, err := store.ImportedDays(context.Background(), 1); err != nil {
		t.Fatalf("ImportedDays: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
