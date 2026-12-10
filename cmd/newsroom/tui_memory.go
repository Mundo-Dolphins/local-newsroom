package main

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
	"github.com/Mundo-Dolphins/local-newsroom/internal/patterns"
	"github.com/Mundo-Dolphins/local-newsroom/internal/suggestions"
	"github.com/Mundo-Dolphins/local-newsroom/internal/tui"
)

// tuiMemoryApp is the tui.MemoryService implementation for the newsroom
// application (v0.7): the TUI memory & feedback screen is presentation-only,
// and every value here is a display DTO assembled from the memory services
// (memorystore queries, the suggestions review service, the patterns
// detector). It contains no memory business logic of its own — the same
// services the `newsroom memory` CLI commands drive.
type tuiMemoryApp struct {
	store       memorystore.Store
	suggestions *suggestions.Service
	patterns    *patterns.Store
}

// tuiMemoryLimit bounds list-style TUI queries (browsing / search).
const tuiMemoryLimit = 50

// newTuiMemoryApp builds the TUI memory surface over the configured memory
// database. The store honors the same configuration chain as the CLI
// (editorial.memory.db_path, falling back to the default name).
func newTuiMemoryApp(cmd *cobra.Command) (*tuiMemoryApp, error) {
	store, err := memoryStore(cmd)
	if err != nil {
		return nil, err
	}
	return &tuiMemoryApp{
		store:       store,
		suggestions: suggestions.NewService(store, nil),
		patterns:    patterns.NewStore(store, nil),
	}, nil
}

// Close releases the memory database.
func (a *tuiMemoryApp) Close() error { return a.store.Close() }

// ---------------------------------------------------------------------------
// read paths
// ---------------------------------------------------------------------------

// MemoryStats aggregates the store by kind and lifecycle status.
func (a *tuiMemoryApp) MemoryStats(ctx context.Context) (tui.MemoryStatsView, error) {
	records, err := a.store.Query(ctx, memorystore.Query{Status: memorystore.StatusAny})
	if err != nil {
		return tui.MemoryStatsView{}, err
	}
	now := time.Now().UTC()
	view := tui.MemoryStatsView{}
	index := map[string]*tui.MemoryKindCount{}
	for _, rec := range records {
		row := index[string(rec.Kind)]
		if row == nil {
			row = &tui.MemoryKindCount{Kind: string(rec.Kind)}
			index[string(rec.Kind)] = row
		}
		switch rec.Expiration.InvalidationStatus {
		case memory.InvalidationSuperseded:
			row.Superseded++
			view.Superseded++
		case memory.InvalidationInvalidated:
			row.Invalidated++
			view.Invalidated++
		default:
			row.Active++
			view.Active++
		}
		if rec.Freshness.IsStale(now) {
			view.Stale++
		}
		view.Total++
	}
	for _, row := range index {
		view.ByKind = append(view.ByKind, *row)
	}
	sort.Slice(view.ByKind, func(i, j int) bool { return view.ByKind[i].Kind < view.ByKind[j].Kind })
	return view, nil
}

// MemoryQuery browses ("" query) or searches (non-empty) memory records.
// The matching mirrors the CLI: exact subject match first, then a folded
// containment scan, then a case-insensitive haystack search.
func (a *tuiMemoryApp) MemoryQuery(ctx context.Context, query string) ([]tui.MemoryRecordView, error) {
	now := time.Now().UTC()
	query = strings.TrimSpace(query)
	if query == "" {
		records, err := a.store.Query(ctx, memorystore.Query{
			Status: memorystore.StatusAny,
			Limit:  tuiMemoryLimit,
		})
		if err != nil {
			return nil, err
		}
		return memRecordViews(records, now), nil
	}
	records, err := a.store.Query(ctx, memorystore.Query{SubjectName: query, Status: memorystore.StatusAny})
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		folded := strings.ToLower(query)
		all, err := a.store.Query(ctx, memorystore.Query{Status: memorystore.StatusAny})
		if err != nil {
			return nil, err
		}
		for _, rec := range all {
			haystack := strings.ToLower(rec.Subject.Name + " " + rec.Field + " " + string(rec.Value))
			if strings.Contains(strings.ToLower(rec.Subject.Name), folded) || strings.Contains(haystack, folded) {
				records = append(records, rec)
				if len(records) >= tuiMemoryLimit {
					break
				}
			}
		}
	}
	return memRecordViews(records, now), nil
}

// MemoryStale returns active records due for re-verification.
func (a *tuiMemoryApp) MemoryStale(ctx context.Context) ([]tui.MemoryRecordView, error) {
	records, err := a.store.Query(ctx, memorystore.Query{StaleAt: time.Now().UTC()})
	if err != nil {
		return nil, err
	}
	return memRecordViews(records, time.Now().UTC()), nil
}

// RecentCorrections returns the newest correction records (newest first).
func (a *tuiMemoryApp) RecentCorrections(ctx context.Context) ([]tui.MemoryRecordView, error) {
	records, err := a.store.Query(ctx, memorystore.Query{
		Kind:   memory.KindCorrection,
		Status: memorystore.StatusAny,
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(records, func(i, j int) bool {
		return records[i].UpdatedAt.After(records[j].UpdatedAt)
	})
	if len(records) > tuiMemoryLimit {
		records = records[:tuiMemoryLimit]
	}
	return memRecordViews(records, time.Now().UTC()), nil
}

// FeedbackPatterns detects recurring editorial feedback patterns.
func (a *tuiMemoryApp) FeedbackPatterns(ctx context.Context) ([]tui.FeedbackPatternView, error) {
	recs, err := a.patterns.DetectPatterns(ctx, patterns.Config{MinOccurrences: 2})
	if err != nil {
		return nil, err
	}
	views := make([]tui.FeedbackPatternView, 0, len(recs))
	for _, rec := range recs {
		var pat memory.PatternRecord
		if err := json.Unmarshal(rec.Value, &pat); err != nil {
			continue
		}
		views = append(views, tui.FeedbackPatternView{
			Category:    pat.Category,
			GroupKey:    pat.GroupKey,
			Occurrences: len(pat.Occurrences),
			Sample:      pat.SampleFeedback,
		})
	}
	sort.Slice(views, func(i, j int) bool {
		if views[i].Occurrences != views[j].Occurrences {
			return views[i].Occurrences > views[j].Occurrences
		}
		return views[i].Category < views[j].Category
	})
	return views, nil
}

// PendingSuggestions returns the suggestions awaiting review.
func (a *tuiMemoryApp) PendingSuggestions(ctx context.Context) ([]tui.SuggestionView, error) {
	records, err := a.suggestions.List(ctx, memory.SuggestionProposed)
	if err != nil {
		return nil, err
	}
	views := make([]tui.SuggestionView, 0, len(records))
	for _, rec := range records {
		var sug memory.SuggestionRecord
		if err := json.Unmarshal(rec.Value, &sug); err != nil {
			continue
		}
		views = append(views, tui.SuggestionView{
			ID:         string(rec.StableID),
			Kind:       sug.SuggestionKind,
			Status:     string(sug.Status),
			Target:     strings.TrimSpace(sug.TargetScope + " " + sug.TargetID),
			Wording:    sug.Wording,
			Proposal:   sug.Proposal,
			Evidence:   sug.Evidence,
			ReviewedBy: sug.ReviewedBy,
		})
	}
	return views, nil
}

// ---------------------------------------------------------------------------
// deliberate actions (always confirmed by the Model before they run)
// ---------------------------------------------------------------------------

// ReviewSuggestion records the human decision on a suggestion.
func (a *tuiMemoryApp) ReviewSuggestion(ctx context.Context, id, decision string) error {
	dec, err := suggestions.ParseDecision(decision)
	if err != nil {
		return err
	}
	_, err = a.suggestions.Review(ctx, memory.MemoryStableID(id), dec, "tui")
	return err
}

// InvalidateRecord marks a record as invalidated (soft, auditable).
func (a *tuiMemoryApp) InvalidateRecord(ctx context.Context, id, reason string) error {
	_, err := a.store.Invalidate(ctx, memory.MemoryStableID(id), reason)
	return err
}

// ForgetRecord physically deletes a record (irreversible).
func (a *tuiMemoryApp) ForgetRecord(ctx context.Context, id string) error {
	return a.store.Delete(ctx, memory.MemoryStableID(id))
}

// ---------------------------------------------------------------------------
// record mapping
// ---------------------------------------------------------------------------

// memRecordViews maps records to display DTOs (values are secret-sanitized
// at write time; the summary is a truncated payload sketch, never a
// credential vector).
func memRecordViews(records []*memory.MemoryRecord, now time.Time) []tui.MemoryRecordView {
	views := make([]tui.MemoryRecordView, 0, len(records))
	for _, rec := range records {
		v := recordView(rec, now)
		prov := append(v.Provenance.Sources, v.Provenance.DerivedFrom...)
		if v.Provenance.UserCorrected {
			prov = append(prov, "user-corrected")
		}
		summary := strings.TrimSpace(string(rec.Value))
		if len(summary) > 160 {
			summary = summary[:157] + "…"
		}
		views = append(views, tui.MemoryRecordView{
			ID:           v.ID,
			Kind:         v.Kind,
			Subject:      strings.TrimSpace(v.SubjectKind + " " + v.SubjectName),
			Field:        v.Field,
			Status:       v.Status,
			Stale:        v.Stale,
			Updated:      v.Updated,
			LastVerified: v.LastVerified,
			Provenance:   prov,
			Summary:      summary,
		})
	}
	return views
}

// compile-time assertion: the application layer implements the TUI surface.
var _ tui.MemoryService = (*tuiMemoryApp)(nil)
