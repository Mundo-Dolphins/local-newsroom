package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
	"github.com/Mundo-Dolphins/local-newsroom/internal/chunker"
	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/sourceimport"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// seedMaterialArchive imports dated material into a real SQLite archive, the
// way a collector would, so the tests below exercise the selection the run
// would actually make.
func seedMaterialArchive(t *testing.T) string {
	t.Helper()
	db := filepath.Join(t.TempDir(), "archive.db")
	store, err := archive.NewSQLiteStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	chunkerClient, err := chunker.New(chunker.DefaultConfig())
	if err != nil {
		t.Fatalf("chunker: %v", err)
	}
	payload := `{"origin":"phins-news-bot","records":[` +
		`{"url":"https://e.com/dolphins","title":"Dolphins","body":"The body of the dolphins article.","published_at":"2026-12-15T08:30:00Z"},` +
		`{"url":"https://e.com/other","title":"Other","body":"Another unrelated body.","published_at":"2026-12-14T08:30:00Z"}` +
		`]}`
	batch, err := sourceimport.Parse([]byte(payload), sourceimport.FormatJSON, "")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	imp := &sourceimport.Importer{Store: store, Chunker: chunkerClient}
	if _, err := imp.Import(context.Background(), batch, false); err != nil {
		t.Fatalf("Import: %v", err)
	}
	return db
}

// TestResolveMaterialSelectsTheImportedDay pins the selection a material
// reference makes: only the named origin, only the named day.
func TestResolveMaterialSelectsTheImportedDay(t *testing.T) {
	db := seedMaterialArchive(t)

	mat, err := resolveMaterial(context.Background(), db, Intent{
		MaterialRef: "origin=phins-news-bot,from=2026-12-15,to=2026-12-15",
	})
	if err != nil {
		t.Fatalf("resolveMaterial: %v", err)
	}
	if mat == nil {
		t.Fatal("no material was resolved")
	}
	if len(mat.URLs) != 1 || mat.URLs[0] != "https://e.com/dolphins" {
		t.Errorf("URLs = %v, want only the article of the 15th", mat.URLs)
	}
	if mat.Origin != "phins-news-bot" {
		t.Errorf("origin = %q", mat.Origin)
	}
	if mat.From != "2026-12-15" || mat.To != "2026-12-15" {
		t.Errorf("bounds = %q..%q", mat.From, mat.To)
	}
	if mat.Ref != "origin=phins-news-bot,from=2026-12-15,to=2026-12-15" {
		t.Errorf("ref = %q", mat.Ref)
	}
}

// TestResolveMaterialWithoutAReferenceIsNoOp keeps a run that named no material
// from opening an archive it does not need.
func TestResolveMaterialWithoutAReferenceIsNoOp(t *testing.T) {
	mat, err := resolveMaterial(context.Background(), "", Intent{})
	if err != nil {
		t.Fatalf("resolveMaterial: %v", err)
	}
	if mat != nil {
		t.Errorf("material = %+v, want none", mat)
	}
}

// TestResolveMaterialRefusesWhatItCannotHonour is the reason the resolution
// fails instead of falling back to discovery: an operator who asks for the
// imported material of a day and silently gets a web search has been given a
// different article, with nothing in the record to say so.
func TestResolveMaterialRefusesWhatItCannotHonour(t *testing.T) {
	// No archive configured at all.
	if _, err := resolveMaterial(context.Background(), "", Intent{MaterialRef: "origin=bot"}); err == nil {
		t.Error("a material reference with no archive configured was accepted")
	}

	// An archive that holds nothing for that day.
	empty := filepath.Join(t.TempDir(), "archive.db")
	store, err := archive.NewSQLiteStore(empty)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	_ = store.Close()
	if _, err := resolveMaterial(context.Background(), empty, Intent{
		MaterialRef: "origin=bot,from=2026-12-15",
	}); err == nil {
		t.Error("a reference matching nothing was accepted")
	}

	// A reference that cannot be parsed.
	db := seedMaterialArchive(t)
	if _, err := resolveMaterial(context.Background(), db, Intent{
		MaterialRef: "origin=bot,day=2026-12-15",
	}); err == nil {
		t.Error("an unparseable reference was accepted")
	}
}

// TestPlanRunRecordsImportedMaterial puts the selection in the run manifest:
// without it, an article written from an imported corpus and one written from
// a web search look identical in the run record.
func TestPlanRunRecordsImportedMaterial(t *testing.T) {
	db := seedMaterialArchive(t)
	cfg := config.New(nil, "")
	srv, _ := newPlanUnitLLMServer(t)
	bundle := planUnitBundle(t)

	root := t.TempDir()
	ws, err := workspace.NewStore(root)
	if err != nil {
		t.Fatalf("creating workspace store: %v", err)
	}

	plan, err := PlanRun(context.Background(), cfg, Intent{
		Topic:       "material plan test",
		MaterialRef: "origin=phins-news-bot,from=2026-12-15,to=2026-12-15",
		Workspace:   run.Workspace{Name: "default", Path: root},
	}, map[string]config.Override{
		config.SettingArchiveDBPath:   config.Override{Value: db, Changed: true},
		config.SettingLLMBaseURL:      config.Override{Value: srv.URL, Changed: true},
		config.SettingLLMModel:        config.Override{Value: "unit-model", Changed: true},
		config.SettingEditorialBundle: config.Override{Value: bundle, Changed: true},
	})
	if err != nil {
		t.Fatalf("PlanRun: %v", err)
	}
	_ = ws

	if plan.Manifest.Material == nil {
		t.Fatal("the manifest records no imported material")
	}
	if plan.Manifest.Material.Count != 1 {
		t.Errorf("count = %d, want 1", plan.Manifest.Material.Count)
	}
	if plan.Manifest.Material.Origin != "phins-news-bot" {
		t.Errorf("origin = %q", plan.Manifest.Material.Origin)
	}
	if plan.Manifest.Material.From != "2026-12-15" || plan.Manifest.Material.To != "2026-12-15" {
		t.Errorf("bounds = %q..%q", plan.Manifest.Material.From, plan.Manifest.Material.To)
	}

	// The material became the run's sources: the pipeline fetches the same
	// URLs it read from the archive rather than reaching into the archive
	// behind the researcher's back.
	v, ok := plan.Manifest.Config.Get("run.explicit_urls")
	if !ok || !strings.Contains(v, "https://e.com/dolphins") {
		t.Errorf("run.explicit_urls = %q (%v)", v, ok)
	}
	if plan.Manifest.SourceMode != run.SourceModeExplicit && plan.Manifest.SourceMode != run.SourceModeSupplement {
		t.Errorf("source mode = %q, want the run to read supplied sources", plan.Manifest.SourceMode)
	}
}

// TestPlanRunRefusesAMaterialReferenceWithNoArchive keeps a misconfigured
// newsroom from quietly running a web search under an import request.
func TestPlanRunRefusesAMaterialReferenceWithNoArchive(t *testing.T) {
	cfg := config.New(nil, "")
	srv, _ := newPlanUnitLLMServer(t)
	bundle := planUnitBundle(t)

	_, err := PlanRun(context.Background(), cfg, Intent{
		Topic:       "no archive",
		MaterialRef: "origin=phins-news-bot,from=2026-12-15",
		Workspace:   run.Workspace{Name: "default", Path: t.TempDir()},
	}, map[string]config.Override{
		config.SettingLLMBaseURL:      config.Override{Value: srv.URL, Changed: true},
		config.SettingEditorialBundle: config.Override{Value: bundle, Changed: true},
	})
	if err == nil {
		t.Fatal("a material reference with no archive configured was accepted")
	}
	if !strings.Contains(err.Error(), "archive.db_path") {
		t.Errorf("the error does not name the setting: %v", err)
	}
}

// TestImportSourcesOverTheApplication exercises the import surface the web API
// calls, and the refusal when no archive is configured.
//
// The application owns the pipeline, so an import over HTTP chunks and embeds
// exactly as `newsroom archive import` does: two paths that disagreed about
// chunk sizes would produce two archives with different retrieval behaviour
// from the same corpus.
func TestImportSourcesOverTheApplication(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(root, "archive.db")
	path := db
	cfg := config.New(&config.File{Archive: config.ArchiveSection{DBPath: &path}}, "")

	a, err := New(Options{Config: cfg, WorkspaceRoot: root, WorkspaceName: "default"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !a.ArchiveConfigured() {
		t.Fatal("an application with an archive path reports none configured")
	}

	payload := `{"origin":"phins-news-bot","records":[{"url":"https://e.com/a","title":"A","body":"The body of the article."}]}`
	res, err := a.ImportSources(context.Background(), SourceImportRequest{Payload: []byte(payload)})
	if err != nil {
		t.Fatalf("ImportSources: %v", err)
	}
	if res.Imported != 1 || res.Origin != "phins-news-bot" {
		t.Fatalf("result = %+v", res)
	}

	// The document is in the archive, marked as imported.
	store, err := archive.NewSQLiteStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()
	doc, err := store.GetDocument(context.Background(), archive.ImportedDocumentID("https://e.com/a"))
	if err != nil {
		t.Fatalf("GetDocument: %v", err)
	}
	if doc.SourceProvenance.Origin != "phins-news-bot" {
		t.Errorf("origin = %q, want the collector", doc.SourceProvenance.Origin)
	}
	if doc.ChunkCount == 0 {
		t.Error("the document was archived without chunks")
	}
}

// TestImportSourcesWithoutAnArchiveRefuses keeps an import from creating an
// archive file the operator never configured.
func TestImportSourcesWithoutAnArchiveRefuses(t *testing.T) {
	a, err := New(Options{Config: config.New(nil, ""), WorkspaceRoot: t.TempDir(), WorkspaceName: "default"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a.ArchiveConfigured() {
		t.Error("the built-in default path is reported as a configured archive")
	}

	payload := `{"origin":"bots","records":[{"url":"https://e.com/a","body":"Body text here."}]}`
	if _, err := a.ImportSources(context.Background(), SourceImportRequest{Payload: []byte(payload)}); !errors.Is(err, ErrNoArchive) {
		t.Errorf("err = %v, want ErrNoArchive", err)
	}
}

// TestArchivePathIgnoresTheDefault keeps the default out of every import path.
func TestArchivePathIgnoresTheDefault(t *testing.T) {
	if _, ok := archivePath(config.New(nil, "")); ok {
		t.Error("the built-in default was reported as configured")
	}

	explicit := "/tmp/somewhere.db"
	cfg := config.New(&config.File{Archive: config.ArchiveSection{DBPath: &explicit}}, "")
	got, ok := archivePath(cfg)
	if !ok || got != explicit {
		t.Errorf("archivePath = %q (%v), want %q", got, ok, explicit)
	}
}

// TestImportedDaysAnswersWithNoDaysWhenNoArchiveIsConfigured pins the answer a
// keyboard-driven chat gets before anybody has imported anything.
//
// It is "no days" rather than an error because "no imported material" is the
// truthful answer and the caller's menu has somewhere to put it: a day question
// that fails on a newsroom with no archive is a chat surface that cannot ask its
// own question.
func TestImportedDaysAnswersWithNoDaysWhenNoArchiveIsConfigured(t *testing.T) {
	a, err := New(Options{Config: config.New(nil, ""), WorkspaceRoot: t.TempDir(), WorkspaceName: "default"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	days, err := a.ImportedDays(context.Background(), DefaultImportedDays)
	if err != nil {
		t.Fatalf("ImportedDays: %v", err)
	}
	if len(days) != 0 {
		t.Errorf("a newsroom with no archive holds %d day(s), want none", len(days))
	}
}

// TestImportedDaysListsTheDaysTheArchiveHolds is the question the day menu asks,
// answered from a real archive.
func TestImportedDaysListsTheDaysTheArchiveHolds(t *testing.T) {
	db := seedMaterialArchive(t)
	path := db
	a, err := New(Options{Config: config.New(&config.File{Archive: config.ArchiveSection{DBPath: &path}}, ""),
		WorkspaceRoot: filepath.Dir(db), WorkspaceName: "default"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	days, err := a.ImportedDays(context.Background(), DefaultImportedDays)
	if err != nil {
		t.Fatalf("ImportedDays: %v", err)
	}
	if len(days) != 2 {
		t.Fatalf("the archive holds %d day(s), want the two seeded ones: %+v", len(days), days)
	}
	// Newest first, because a menu that offers last Tuesday before today is a
	// menu an operator has to read twice.
	if !days[0].Date.After(days[1].Date) {
		t.Errorf("the days came back %+v, want newest first", days)
	}
	if days[0].Count == 0 {
		t.Error("a day was offered with nothing to read on it")
	}
}

// TestImportedDaysBoundsTheCalendar keeps one menu from asking for every day in
// the archive.
func TestImportedDaysBoundsTheCalendar(t *testing.T) {
	db := seedMaterialArchive(t)
	path := db
	a, err := New(Options{Config: config.New(&config.File{Archive: config.ArchiveSection{DBPath: &path}}, ""),
		WorkspaceRoot: filepath.Dir(db), WorkspaceName: "default"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// A caller asking for more than the ceiling is bounded rather than answered
	// with a calendar years long, and a caller asking for none gets the default.
	for _, limit := range []int{MaxImportedDays + 100, 0, -1} {
		days, err := a.ImportedDays(context.Background(), limit)
		if err != nil {
			t.Fatalf("ImportedDays(%d): %v", limit, err)
		}
		if len(days) != 2 {
			t.Errorf("limit %d answered with %d day(s), want the two seeded ones", limit, len(days))
		}
	}
}
