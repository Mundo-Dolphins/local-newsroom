package app

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/sourceimport"
)

// Material is the imported material one run started from.
type Material struct {
	// Ref is the reference the run was given, in canonical form.
	Ref string

	// Origin is the collecting service, when the reference named one.
	Origin string

	// From and To are the inclusive day bounds, in YYYY-MM-DD ("" when open).
	From, To string

	// URLs are the sources the run will fetch.
	URLs []string
}

// materialDB returns the archive a run may read its material from, or "" when
// the operator configured none.
func materialDB(r *runResolved) string {
	if !r.archiveExplicit {
		return ""
	}
	return r.archiveDB
}

// resolveMaterial turns the run's material reference into the sources it will
// read, or returns nil when the run named no material.
//
// It fails rather than falling back to discovery when the reference cannot be
// honoured. An operator who asks for "the imported material of the 15th" and
// silently gets a web search has been given a different article than the one
// they asked for, with nothing in the record to say so.
func resolveMaterial(ctx context.Context, db string, intent Intent) (*Material, error) {
	ref := strings.TrimSpace(intent.MaterialRef)
	if ref == "" {
		return nil, nil
	}

	sel, err := sourceimport.ParseMaterialRef(ref)
	if err != nil {
		return nil, err
	}

	if db == "" {
		return nil, fmt.Errorf("material reference %q needs an archive, and none is configured (%s)", ref, config.SettingArchiveDBPath)
	}

	// A selection never creates the archive. Reading a database that does not
	// exist yet would write an empty file into the operator's directory and
	// then report that nothing matched — indistinguishable from "the import
	// has not run yet", which it has not.
	if _, err := os.Stat(db); err != nil {
		return nil, fmt.Errorf("material reference %q: no archive at %s; the material has not been imported yet", ref, db)
	}

	store, err := archive.NewSQLiteStore(db)
	if err != nil {
		return nil, fmt.Errorf("opening archive: %w", err)
	}
	defer store.Close() //nolint:errcheck

	docs, err := sel.Select(ctx, store)
	if err != nil {
		return nil, fmt.Errorf("selecting imported material %q: %w", ref, err)
	}
	urls := sourceimport.URLs(docs)
	if len(urls) == 0 {
		return nil, fmt.Errorf("material reference %q matches nothing in the archive; the material has not been imported yet", ref)
	}

	mat := &Material{
		Ref:    sel.Ref(),
		Origin: sel.Origin,
		URLs:   urls,
	}
	if !sel.From.IsZero() {
		mat.From = sel.From.Format("2006-01-02")
	}
	if !sel.To.IsZero() {
		mat.To = sel.To.Format("2006-01-02")
	}
	return mat, nil
}
