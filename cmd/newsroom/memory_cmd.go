package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/memorystore"
	"github.com/Mundo-Dolphins/local-newsroom/internal/suggestions"
)

// memoryCmd is the "newsroom memory" command group (v0.7, issue #152): it
// exposes the editorial memory for inspection (stats, entity, search,
// stale, feedback, suggestions), review (suggestion decisions), and safe
// lifecycle management (invalidate vs forget).
//
// Lifecycle semantics (the command makes the distinction explicit):
//
//   - invalidate <id>  marks a record as wrong (soft, auditable): the record
//     and its provenance stay in the store; it just stops being used.
//   - forget <id>      physically deletes the record (destructive, requires
//     confirmation). Provenance is lost — prefer invalidate when the goal is
//     to stop using a record, not to erase it.
//
// Records are already secret-sanitized at write time, so rendering them is
// safe; the command never prints raw configuration or credentials.
var memoryCmd = &cobra.Command{
	Use:   "memory",
	Short: "Inspect and manage the editorial memory",
	Long: `Inspect and manage the editorial memory.

The memory command group exposes the local memory database for review:

  newsroom memory stats                    Record counts by kind and lifecycle
  newsroom memory entity "<name>"        All records about one entity
  newsroom memory search "<text>"        Case-insensitive search across records
  newsroom memory stale                    Records whose freshness is stale
  newsroom memory feedback [--author X]    Recorded editorial feedback
  newsroom memory suggestions              Improvement suggestions and status
  newsroom memory review <id> ...          Accept/reject/defer a suggestion
  newsroom memory invalidate <id> --reason R  Soft, auditable stop-use
  newsroom memory forget <id>               Destructive physical deletion

invalidate keeps the record and its provenance (the auditable way to stop
using a record); forget physically deletes it (confirm with --yes or by
typing the record ID at the prompt).`,
}

// memoryFlags holds the shared flags for the memory command group.
type memoryFlags struct {
	dbPath string
	format string
}

var mf memoryFlags

func init() {
	f := memoryCmd.PersistentFlags()
	f.StringVar(&mf.dbPath, "db-path", "", "memory database path override (defaults to editorial.memory.db_path)")
	f.StringVar(&mf.format, "format", "text", "output format: text or json")

	memoryCmd.AddCommand(memoryStatsCmd)
	memoryCmd.AddCommand(memoryEntityCmd)
	memoryCmd.AddCommand(memorySearchCmd)
	memoryCmd.AddCommand(memoryStaleCmd)
	memoryCmd.AddCommand(memoryFeedbackCmd)
	memoryCmd.AddCommand(memorySuggestionsCmd)
	memoryCmd.AddCommand(memoryReviewCmd)
	memoryCmd.AddCommand(memoryInvalidateCmd)
	memoryCmd.AddCommand(memoryForgetCmd)

	rootCmd.AddCommand(memoryCmd)
}

// memoryStore opens the memory store for the command, honoring the --db-path
// override over the configured editorial.memory.db_path.
func memoryStore(cmd *cobra.Command) (memorystore.Store, error) {
	dbPath, _, err := appConfig.GetString(config.SettingMemoryDBPath, flagOverride(cmd, "db-path"))
	if err != nil {
		return nil, fmt.Errorf("reading the memory database path: %w", err)
	}
	var store memorystore.Store
	if strings.TrimSpace(dbPath) == "" {
		store, err = memorystore.NewSQLiteStore("", memorystore.DefaultDBName)
	} else {
		store, err = memorystore.NewSQLiteStoreAt(dbPath)
	}
	if err != nil {
		return nil, fmt.Errorf("opening the memory store: %w", err)
	}
	return store, nil
}

// checkFormat validates the --format flag value.
func checkFormat(cmd *cobra.Command) error {
	switch strings.ToLower(strings.TrimSpace(mf.format)) {
	case "text", "json":
		return nil
	default:
		return exitf(2, "invalid --format %q: use text or json", mf.format)
	}
}

// outputJSON writes v as indented JSON to the command's output.
func outputJSON(cmd *cobra.Command, v any) error {
	_, err := fmt.Fprintln(cmd.OutOrStdout(), marshalJSON(v))
	return err
}

// memOut renders command output while retaining the first write error, so
// handlers return it instead of ignoring write failures. Tests capture the
// output through rootCmd.SetOut.
type memOut struct {
	w   io.Writer
	err error
}

func newMemOut(cmd *cobra.Command) *memOut { return &memOut{w: cmd.OutOrStdout()} }

func (o *memOut) printf(format string, args ...any) {
	if o.err != nil {
		return
	}
	_, o.err = fmt.Fprintf(o.w, format, args...)
}

func (o *memOut) line(args ...any) {
	if o.err != nil {
		return
	}
	_, o.err = fmt.Fprintln(o.w, args...)
}

func (o *memOut) flush() error { return o.err }

// ---------------------------------------------------------------------------
// stats
// ---------------------------------------------------------------------------

var memoryStatsCmd = &cobra.Command{
	Use:   "stats",
	Short: "Show record counts by kind and lifecycle status",
	Args:  cobra.ExactArgs(0),
	RunE:  doMemoryStats,
}

type statsReport struct {
	Total   int            `json:"total"`
	Stale   int            `json:"stale"`
	Kinds   []statsKindRow `json:"kinds"`
	Status  map[string]int `json:"status"`
	DBPath  string         `json:"db_path,omitempty"`
	Version int            `json:"schema_version,omitempty"`
}

type statsKindRow struct {
	Kind        string `json:"kind"`
	Active      int    `json:"active"`
	Superseded  int    `json:"superseded"`
	Invalidated int    `json:"invalidated"`
}

func doMemoryStats(cmd *cobra.Command, _ []string) error {
	if err := checkFormat(cmd); err != nil {
		return err
	}
	store, err := memoryStore(cmd)
	if err != nil {
		return exitf(5, "%v", err)
	}
	defer func() { _ = store.Close() }()

	records, err := store.Query(cmd.Context(), memorystore.Query{Status: memorystore.StatusAny})
	if err != nil {
		return exitf(5, "querying memory: %v", err)
	}
	now := time.Now().UTC()
	rep := statsReport{Total: len(records), Status: map[string]int{}}
	index := map[string]*statsKindRow{}
	for _, rec := range records {
		row := index[string(rec.Kind)]
		if row == nil {
			row = &statsKindRow{Kind: string(rec.Kind)}
			index[string(rec.Kind)] = row
		}
		switch rec.Expiration.InvalidationStatus {
		case memory.InvalidationSuperseded:
			row.Superseded++
			rep.Status["superseded"]++
		case memory.InvalidationInvalidated:
			row.Invalidated++
			rep.Status["invalidated"]++
		default:
			row.Active++
			rep.Status["active"]++
		}
		if rec.Freshness.IsStale(now) {
			rep.Stale++
		}
	}
	for _, row := range index {
		rep.Kinds = append(rep.Kinds, *row)
	}
	sort.Slice(rep.Kinds, func(i, j int) bool { return rep.Kinds[i].Kind < rep.Kinds[j].Kind })
	if v, err := store.SchemaVersion(cmd.Context()); err == nil {
		rep.Version = v
	}

	if strings.EqualFold(strings.TrimSpace(mf.format), "json") {
		return outputJSON(cmd, rep)
	}
	o := newMemOut(cmd)
	o.printf("Memory records: %d (%d active, %d superseded, %d invalidated)\n",
		rep.Total, rep.Status["active"], rep.Status["superseded"], rep.Status["invalidated"])
	o.printf("Stale now: %d\n\n", rep.Stale)
	o.printf("%-20s %8s %11s %12s\n", "KIND", "ACTIVE", "SUPERSEDED", "INVALIDATED")
	for _, k := range rep.Kinds {
		o.printf("%-20s %8d %11d %12d\n", k.Kind, k.Active, k.Superseded, k.Invalidated)
	}
	return o.flush()
}

// ---------------------------------------------------------------------------
// shared rendering
// ---------------------------------------------------------------------------

// memoryRecordView is the JSON shape of one record row.
type memoryRecordView struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	Scope        string `json:"scope"`
	SubjectKind  string `json:"subject_kind,omitempty"`
	SubjectName  string `json:"subject_name,omitempty"`
	Field        string `json:"field,omitempty"`
	Status       string `json:"status"`
	SupersededBy string `json:"superseded_by,omitempty"`
	Confidence   string `json:"confidence"`
	Created      string `json:"created"`
	Updated      string `json:"updated"`
	LastVerified string `json:"last_verified,omitempty"`
	Stale        bool   `json:"stale,omitempty"`
	Provenance   struct {
		Sources       []string `json:"sources,omitempty"`
		DerivedFrom   []string `json:"derived_from,omitempty"`
		UserCorrected bool     `json:"user_corrected,omitempty"`
	} `json:"provenance"`
}

func recordView(rec *memory.MemoryRecord, now time.Time) memoryRecordView {
	v := memoryRecordView{
		ID:          string(rec.StableID),
		Kind:        string(rec.Kind),
		Scope:       string(rec.Scope),
		SubjectKind: rec.Subject.Kind,
		SubjectName: rec.Subject.Name,
		Field:       rec.Field,
		Status:      string(rec.Expiration.InvalidationStatus),
		Confidence:  string(rec.Confidence),
		Created:     rec.CreatedAt.UTC().Format(time.RFC3339),
		Updated:     rec.UpdatedAt.UTC().Format(time.RFC3339),
		Stale:       rec.Freshness.IsStale(now),
	}
	if v.Status == "" {
		v.Status = string(memory.InvalidationActive)
	}
	v.SupersededBy = rec.Expiration.SupersededBy
	if !rec.Freshness.LastVerifiedAt.IsZero() {
		v.LastVerified = rec.Freshness.LastVerifiedAt.UTC().Format(time.RFC3339)
	}
	for _, s := range rec.Provenance.Sources {
		id := s.SourceID
		if id == "" {
			id = "-"
		}
		v.Provenance.Sources = append(v.Provenance.Sources, s.SourceType+":"+id)
	}
	v.Provenance.DerivedFrom = append(v.Provenance.DerivedFrom, rec.Provenance.DerivedFrom...)
	v.Provenance.UserCorrected = rec.Provenance.UserCorrected
	return v
}

// printRecordLines prints one text block per record (metadata + provenance,
// never raw credentials — values are secret-sanitized at write time).
func printRecordLines(o *memOut, recs []*memory.MemoryRecord, now time.Time, showPayload bool) {
	for _, rec := range recs {
		v := recordView(rec, now)
		subject := strings.TrimSpace(v.SubjectKind + " " + v.SubjectName)
		o.printf("- %s [%s]", v.ID, v.Kind)
		if subject != "" {
			o.printf(" %s", subject)
		}
		if v.Field != "" {
			o.printf(" field=%s", v.Field)
		}
		o.printf("\n    status=%s confidence=%s updated=%s", v.Status, v.Confidence, v.Updated)
		if v.Stale {
			o.printf(" STALE")
		}
		if v.LastVerified != "" {
			o.printf(" last_verified=%s", v.LastVerified)
		}
		if v.SupersededBy != "" {
			o.printf(" superseded_by=%s", v.SupersededBy)
		}
		o.line()
		if len(v.Provenance.Sources) > 0 {
			o.line("    provenance sources: " + strings.Join(v.Provenance.Sources, ", "))
		}
		if len(v.Provenance.DerivedFrom) > 0 {
			o.line("    derived from: " + strings.Join(v.Provenance.DerivedFrom, ", "))
		}
		if v.Provenance.UserCorrected {
			o.line("    user-corrected: yes")
		}
		if showPayload {
			o.line("    value: " + strings.TrimSpace(string(rec.Value)))
		}
	}
}

// ---------------------------------------------------------------------------
// entity
// ---------------------------------------------------------------------------

var memoryEntityCmd = &cobra.Command{
	Use:   "entity <name>",
	Short: "Show every memory record about one entity",
	Args:  cobra.ExactArgs(1),
	RunE:  doMemoryEntity,
}

func doMemoryEntity(cmd *cobra.Command, args []string) error {
	if err := checkFormat(cmd); err != nil {
		return err
	}
	name := strings.TrimSpace(args[0])
	if name == "" {
		return exitf(2, "entity name is required")
	}
	store, err := memoryStore(cmd)
	if err != nil {
		return exitf(5, "%v", err)
	}
	defer func() { _ = store.Close() }()

	records, err := store.Query(cmd.Context(), memorystore.Query{
		SubjectName: name,
		Status:      memorystore.StatusAny,
	})
	if err != nil {
		return exitf(5, "querying memory: %v", err)
	}
	if len(records) == 0 {
		// Exact subject match missed: fall back to a folded containment
		// scan so "malik willis" finds "Malik Willis" records too.
		folded := strings.ToLower(name)
		all, err := store.Query(cmd.Context(), memorystore.Query{Status: memorystore.StatusAny})
		if err != nil {
			return exitf(5, "querying memory: %v", err)
		}
		for _, rec := range all {
			if strings.Contains(strings.ToLower(rec.Subject.Name), folded) {
				records = append(records, rec)
			}
		}
	}
	now := time.Now().UTC()
	if strings.EqualFold(strings.TrimSpace(mf.format), "json") {
		views := make([]memoryRecordView, 0, len(records))
		for _, rec := range records {
			views = append(views, recordView(rec, now))
		}
		return outputJSON(cmd, map[string]any{"entity": name, "count": len(views), "records": views})
	}
	o := newMemOut(cmd)
	if len(records) == 0 {
		o.printf("No memory records for %q.\n", name)
		return o.flush()
	}
	o.printf("%d record(s) for %q:\n", len(records), name)
	printRecordLines(o, records, now, true)
	return o.flush()
}

// ---------------------------------------------------------------------------
// search
// ---------------------------------------------------------------------------

var memorySearchCmd = &cobra.Command{
	Use:   "search <text>",
	Short: "Case-insensitive search across memory records",
	Args:  cobra.ExactArgs(1),
	RunE:  doMemorySearch,
}

func doMemorySearch(cmd *cobra.Command, args []string) error {
	if err := checkFormat(cmd); err != nil {
		return err
	}
	needle := strings.ToLower(strings.TrimSpace(args[0]))
	if needle == "" {
		return exitf(2, "search text is required")
	}
	store, err := memoryStore(cmd)
	if err != nil {
		return exitf(5, "%v", err)
	}
	defer func() { _ = store.Close() }()

	records, err := store.Query(cmd.Context(), memorystore.Query{Status: memorystore.StatusAny})
	if err != nil {
		return exitf(5, "querying memory: %v", err)
	}
	var hits []*memory.MemoryRecord
	for _, rec := range records {
		haystack := strings.ToLower(rec.Subject.Name + " " + rec.Field + " " + string(rec.Value))
		if strings.Contains(haystack, needle) {
			hits = append(hits, rec)
			if len(hits) >= memorySearchLimit {
				break
			}
		}
	}
	now := time.Now().UTC()
	if strings.EqualFold(strings.TrimSpace(mf.format), "json") {
		views := make([]memoryRecordView, 0, len(hits))
		for _, rec := range hits {
			views = append(views, recordView(rec, now))
		}
		return outputJSON(cmd, map[string]any{"query": needle, "count": len(views), "records": views})
	}
	o := newMemOut(cmd)
	if len(hits) == 0 {
		o.printf("No records matching %q.\n", needle)
		return o.flush()
	}
	o.printf("%d record(s) matching %q:\n", len(hits), needle)
	printRecordLines(o, hits, now, true)
	return o.flush()
}

// memorySearchLimit bounds the search result size.
const memorySearchLimit = 50

// ---------------------------------------------------------------------------
// stale
// ---------------------------------------------------------------------------

var memoryStaleCmd = &cobra.Command{
	Use:   "stale",
	Short: "List active records whose freshness is stale (need re-verification)",
	Args:  cobra.ExactArgs(0),
	RunE:  doMemoryStale,
}

func doMemoryStale(cmd *cobra.Command, _ []string) error {
	if err := checkFormat(cmd); err != nil {
		return err
	}
	store, err := memoryStore(cmd)
	if err != nil {
		return exitf(5, "%v", err)
	}
	defer func() { _ = store.Close() }()

	records, err := store.Query(cmd.Context(), memorystore.Query{StaleAt: time.Now().UTC()})
	if err != nil {
		return exitf(5, "querying memory: %v", err)
	}
	now := time.Now().UTC()
	if strings.EqualFold(strings.TrimSpace(mf.format), "json") {
		views := make([]memoryRecordView, 0, len(records))
		for _, rec := range records {
			views = append(views, recordView(rec, now))
		}
		return outputJSON(cmd, map[string]any{"count": len(views), "records": views})
	}
	o := newMemOut(cmd)
	if len(records) == 0 {
		o.line("No stale records.")
		return o.flush()
	}
	o.printf("%d stale record(s) (re-verify before relying on them):\n", len(records))
	printRecordLines(o, records, now, false)
	return o.flush()
}

// ---------------------------------------------------------------------------
// feedback
// ---------------------------------------------------------------------------

var memoryFeedbackCmd = &cobra.Command{
	Use:   "feedback",
	Short: "List recorded editorial feedback",
	Args:  cobra.ExactArgs(0),
	RunE:  doMemoryFeedback,
}

func init() {
	memoryFeedbackCmd.Flags().String("author", "", "filter by feedback author (folded match)")
}

func doMemoryFeedback(cmd *cobra.Command, _ []string) error {
	if err := checkFormat(cmd); err != nil {
		return err
	}
	author, _ := cmd.Flags().GetString("author")
	store, err := memoryStore(cmd)
	if err != nil {
		return exitf(5, "%v", err)
	}
	defer func() { _ = store.Close() }()

	records, err := store.Query(cmd.Context(), memorystore.Query{
		Kind:   memory.KindEditorialFeedback,
		Status: memorystore.StatusAny,
	})
	if err != nil {
		return exitf(5, "querying memory: %v", err)
	}
	type feedbackRow struct {
		ID        string `json:"id"`
		Feedback  string `json:"feedback"`
		By        string `json:"given_by"`
		At        string `json:"given_at"`
		Target    string `json:"target,omitempty"`
		Recurring bool   `json:"recurring,omitempty"`
		Status    string `json:"status"`
	}
	rows := []feedbackRow{}
	for _, rec := range records {
		var fb memory.FeedbackRecord
		if err := json.Unmarshal(rec.Value, &fb); err != nil {
			continue
		}
		if author != "" && !strings.EqualFold(strings.TrimSpace(fb.GivenBy), strings.TrimSpace(author)) {
			continue
		}
		rows = append(rows, feedbackRow{
			ID:        string(rec.StableID),
			Feedback:  fb.Feedback,
			By:        fb.GivenBy,
			At:        fb.GivenAt.UTC().Format(time.RFC3339),
			Target:    strings.TrimSpace(fb.TargetKind + " " + fb.TargetID),
			Recurring: fb.Recurring,
			Status:    string(rec.Expiration.InvalidationStatus),
		})
	}
	if strings.EqualFold(strings.TrimSpace(mf.format), "json") {
		return outputJSON(cmd, map[string]any{"count": len(rows), "feedback": rows})
	}
	o := newMemOut(cmd)
	if len(rows) == 0 {
		o.line("No feedback records.")
		return o.flush()
	}
	for _, r := range rows {
		o.printf("- %s [%s] %s: %s\n", r.ID, r.At, r.By, r.Feedback)
		if r.Target != "" {
			o.printf("    target: %s", r.Target)
			if r.Recurring {
				o.printf(" (recurring)")
			}
			o.line()
		}
	}
	return o.flush()
}

// ---------------------------------------------------------------------------
// suggestions + review
// ---------------------------------------------------------------------------

var memorySuggestionsCmd = &cobra.Command{
	Use:   "suggestions",
	Short: "List improvement suggestions generated from memory",
	Args:  cobra.ExactArgs(0),
	RunE:  doMemorySuggestions,
}

func init() {
	memorySuggestionsCmd.Flags().String("status", "", "filter by status (proposed, approved, rejected, deferred)")
}

func doMemorySuggestions(cmd *cobra.Command, _ []string) error {
	if err := checkFormat(cmd); err != nil {
		return err
	}
	statusFilter, _ := cmd.Flags().GetString("status")
	var status memory.SuggestionStatus
	if statusFilter != "" {
		s, err := memory.ParseSuggestionStatus(statusFilter)
		if err != nil {
			return exitf(2, "invalid --status %q: %v", statusFilter, err)
		}
		status = s
	}
	store, err := memoryStore(cmd)
	if err != nil {
		return exitf(5, "%v", err)
	}
	defer func() { _ = store.Close() }()

	svc := suggestions.NewService(store, nil)
	records, err := svc.List(cmd.Context(), status)
	if err != nil {
		return exitf(5, "querying suggestions: %v", err)
	}
	now := time.Now().UTC()
	if strings.EqualFold(strings.TrimSpace(mf.format), "json") {
		views := make([]memoryRecordView, 0, len(records))
		for _, rec := range records {
			views = append(views, recordView(rec, now))
		}
		return outputJSON(cmd, map[string]any{"count": len(views), "records": views})
	}
	o := newMemOut(cmd)
	if len(records) == 0 {
		o.line("No suggestions.")
		return o.flush()
	}
	for _, rec := range records {
		var sug memory.SuggestionRecord
		if err := json.Unmarshal(rec.Value, &sug); err != nil {
			continue
		}
		o.printf("- %s [%s] %s → %s\n", rec.StableID, sug.Status, sug.SuggestionKind, strings.TrimSpace(sug.TargetScope+" "+sug.TargetID))
		if sug.Wording != "" {
			o.printf("    wording: %s\n", sug.Wording)
		}
		if sug.Proposal != "" {
			o.printf("    proposal: %s\n", sug.Proposal)
		}
		if len(sug.Evidence) > 0 {
			o.printf("    evidence: %s\n", strings.Join(sug.Evidence, "; "))
		}
		if sug.ReviewedBy != "" {
			o.printf("    reviewed by %s at %s\n", sug.ReviewedBy, sug.ReviewedAt.UTC().Format(time.RFC3339))
		}
		o.printf("    review with: newsroom memory review %s --decision accept|reject|defer --by <who>\n", rec.StableID)
	}
	return o.flush()
}

var memoryReviewCmd = &cobra.Command{
	Use:   "review <id>",
	Short: "Accept, reject or defer a suggestion",
	Args:  cobra.ExactArgs(1),
	RunE:  doMemoryReview,
}

func init() {
	memoryReviewCmd.Flags().String("decision", "", "decision: accept, reject or defer (required)")
	memoryReviewCmd.Flags().String("by", "", "reviewer identifier (required)")
}

func doMemoryReview(cmd *cobra.Command, args []string) error {
	if err := checkFormat(cmd); err != nil {
		return err
	}
	decisionRaw, _ := cmd.Flags().GetString("decision")
	by, _ := cmd.Flags().GetString("by")
	if strings.TrimSpace(decisionRaw) == "" || strings.TrimSpace(by) == "" {
		return exitf(2, "--decision and --by are required")
	}
	decision, err := suggestions.ParseDecision(decisionRaw)
	if err != nil {
		return exitf(2, "invalid --decision %q: use accept, reject or defer", decisionRaw)
	}
	store, err := memoryStore(cmd)
	if err != nil {
		return exitf(5, "%v", err)
	}
	defer func() { _ = store.Close() }()

	svc := suggestions.NewService(store, nil)
	rec, err := svc.Review(cmd.Context(), memory.MemoryStableID(strings.TrimSpace(args[0])), decision, strings.TrimSpace(by))
	if err != nil {
		switch {
		case memorystore.IsNotFound(err):
			return exitf(4, "suggestion %s not found", args[0])
		case strings.Contains(err.Error(), "already carries a final decision"):
			return exitf(2, "%v", err)
		case strings.Contains(err.Error(), "not a suggestion"):
			return exitf(2, "%v", err)
		default:
			return exitf(5, "%v", err)
		}
	}
	if strings.EqualFold(strings.TrimSpace(mf.format), "json") {
		return outputJSON(cmd, recordView(rec, time.Now().UTC()))
	}
	o := newMemOut(cmd)
	var sug memory.SuggestionRecord
	if err := json.Unmarshal(rec.Value, &sug); err == nil {
		o.printf("Suggestion %s: %s (by %s)\n", rec.StableID, sug.Status, sug.ReviewedBy)
	}
	o.printf("Suggestion %s reviewed as %q by %s.\n", rec.StableID, decision, by)
	return o.flush()
}

// ---------------------------------------------------------------------------
// invalidate + forget
// ---------------------------------------------------------------------------

var memoryInvalidateCmd = &cobra.Command{
	Use:   "invalidate <id>",
	Short: "Mark a record as wrong (soft, auditable, keeps provenance)",
	Long: `Mark a record as invalidated.

Invalidation is the auditable lifecycle operation: the record and its
provenance stay in the memory database, but consumers stop using it.
Prefer this over "forget" when the goal is to stop relying on a record
without erasing its history. Use "newsroom memory forget" only when the
record must be physically deleted.`,
	Args: cobra.ExactArgs(1),
	RunE: doMemoryInvalidate,
}

func init() {
	memoryInvalidateCmd.Flags().String("reason", "", "why the record is invalidated (required)")
}

func doMemoryInvalidate(cmd *cobra.Command, args []string) error {
	if err := checkFormat(cmd); err != nil {
		return err
	}
	reason, _ := cmd.Flags().GetString("reason")
	if strings.TrimSpace(reason) == "" {
		return exitf(2, "--reason is required (invalidation without a reason is rejected)")
	}
	id := memory.MemoryStableID(strings.TrimSpace(args[0]))
	store, err := memoryStore(cmd)
	if err != nil {
		return exitf(5, "%v", err)
	}
	defer func() { _ = store.Close() }()

	rec, err := store.Invalidate(cmd.Context(), id, strings.TrimSpace(reason))
	if err != nil {
		if memorystore.IsNotFound(err) {
			return exitf(4, "record %s not found", id)
		}
		return exitf(5, "%v", err)
	}
	if strings.EqualFold(strings.TrimSpace(mf.format), "json") {
		return outputJSON(cmd, recordView(rec, time.Now().UTC()))
	}
	o := newMemOut(cmd)
	o.printf("Record %s invalidated (%s). It stays in the store with its provenance; consumers no longer use it.\n", id, rec.Expiration.InvalidationReason)
	return o.flush()
}

var memoryForgetCmd = &cobra.Command{
	Use:   "forget <id>",
	Short: "Physically delete a record (destructive, confirmation required)",
	Long: `Physically delete a record from the memory database.

This is destructive and irreversible: the record and its provenance are
gone. If you only want the memory to stop using a record, use
"newsroom memory invalidate <id> --reason ..." instead (auditable, keeps
history).

Confirmation: pass --yes, or type the record ID at the prompt. Without
confirmation the command exits without deleting anything.`,
	Args: cobra.ExactArgs(1),
	RunE: doMemoryForget,
}

func init() {
	memoryForgetCmd.Flags().Bool("yes", false, "skip the confirmation prompt")
}

func doMemoryForget(cmd *cobra.Command, args []string) error {
	if err := checkFormat(cmd); err != nil {
		return err
	}
	id := memory.MemoryStableID(strings.TrimSpace(args[0]))
	if id == "" {
		return exitf(2, "record ID is required")
	}
	yes, _ := cmd.Flags().GetBool("yes")
	o := newMemOut(cmd)
	if !yes {
		o.printf("About to physically delete memory record %s (irreversible; prefer invalidate to keep provenance).\n", id)
		o.printf("Type the record ID to confirm: ")
		reader := bufio.NewReader(cmd.InOrStdin())
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			return exitf(2, "confirmation required: re-run with --yes or type the record ID (no input available)")
		}
		if strings.TrimSpace(line) != string(id) {
			return exitf(2, "confirmation failed: typed %q, expected %q; nothing was deleted", strings.TrimSpace(line), id)
		}
	}
	store, err := memoryStore(cmd)
	if err != nil {
		return exitf(5, "%v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.Delete(cmd.Context(), id); err != nil {
		if memorystore.IsNotFound(err) {
			return exitf(4, "record %s not found", id)
		}
		return exitf(5, "%v", err)
	}
	o.printf("Record %s forgotten (physically deleted).\n", id)
	return o.flush()
}
