package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// Bounds on the retained record.
//
// The retention window is the bound an operator can reason about; the record
// count is the bound that keeps the file from growing without one. A newsroom
// that types commands all day still produces a few hundred records a month, so
// both are generous, and both are reported when they bite.
const (
	// DefaultRetainDays is how many days of interactions are kept.
	DefaultRetainDays = 90

	// DefaultMaxRecords bounds how many records one transport keeps.
	DefaultMaxRecords = 5000

	// recordSchemaVersion is the version of the stored document. A future change
	// to the record's shape reads this and migrates rather than failing on a file
	// written by the version before it.
	recordSchemaVersion = 1
)

// Policy bounds what a transport retains.
type Policy struct {
	// RetainDays is how many days of records are kept. Zero means the default.
	RetainDays int

	// MaxRecords bounds how many records are kept. Zero means the default.
	MaxRecords int
}

// retain returns the policy's window and count with the defaults filled in and
// out-of-range values refused.
func (p Policy) retain() (days int, max int, err error) {
	days, max = p.RetainDays, p.MaxRecords
	if days == 0 {
		days = DefaultRetainDays
	}
	if days < 0 {
		return 0, 0, fmt.Errorf("audit: retention of %d days cannot be negative", days)
	}
	if max == 0 {
		max = DefaultMaxRecords
	}
	if max < 0 {
		return 0, 0, fmt.Errorf("audit: a record bound of %d cannot be negative", max)
	}
	return days, max, nil
}

// Recorder records what a transport was asked and what it answered.
//
// A Recorder is safe for concurrent use: the chat surface answers one update at
// a time but a press and a message can overlap, and a record written by two
// goroutines would lose one of them.
type Recorder struct {
	store  *workspace.Store
	source string
	name   string
	logf   func(string, ...any)
	now    func() time.Time

	retainDays int
	maxRecords int

	sanitizer *run.Sanitizer

	mu sync.Mutex
}

// NewRecorder returns a recorder that writes to the workspace's durable record
// and to logf.
//
// logf may be nil, which turns the log line off and keeps the durable record.
//
// The store must be a plain workspace.NewStore, not one built with the
// configured secret values: the record is a list of who asked, and a chat id is
// a routing key rather than a credential, so a store that replaced every
// configured secret value wherever it appeared would redact the one field the
// record exists to keep. The values that do matter are redacted here, in the
// two fields that carry what a person typed — see WithSecrets.
func NewRecorder(store *workspace.Store, source string, logf func(string, ...any), policy Policy) (*Recorder, error) {
	if store == nil {
		return nil, errors.New("audit: a recorder needs the workspace store")
	}
	if source != SourceChat {
		return nil, fmt.Errorf("audit: no record is kept for source %q", source)
	}
	days, max, err := policy.retain()
	if err != nil {
		return nil, err
	}
	return &Recorder{
		store:      store,
		source:     source,
		name:       RecordFileName,
		logf:       logf,
		now:        time.Now,
		retainDays: days,
		maxRecords: max,
	}, nil
}

// RetainDays reports how many days this recorder keeps.
func (r *Recorder) RetainDays() int { return r.retainDays }

// MaxRecords reports how many records this recorder keeps.
func (r *Recorder) MaxRecords() int { return r.maxRecords }

// WithSecrets sets the given values to be redacted verbatim, wherever they
// appear in a payload or a detail.
//
// A configured secret value is the one thing a pattern redactor cannot always
// recognise: a bot token typed into a chat as a bare string has no assignment,
// no header and no URL to be recognised by. The operator's own values are known,
// so they are replaced by name.
func (r *Recorder) WithSecrets(values ...string) {
	r.sanitizer = run.NewSanitizer(values...)
}

// Redact returns s with anything that looks like a credential replaced, and the
// number of replacements.
//
// It is exported because a caller that shows a payload to an operator anywhere
// other than through a record needs the same policy the record uses. Two redaction
// rules for one newsroom is how a secret reaches a log.
func Redact(s string) (string, int) { return run.RedactSecretsCounted(s) }

// Sanitizer returns the policy this recorder redacts a record with.
//
// A reader needs the same policy the writer used: a record on disk is a file an
// operator can also edit, and printing one is the last place a credential could
// reach a terminal. A recorder that was never given values answers with the
// pattern-only redactor rather than with nil, so a caller never has to choose.
func (r *Recorder) Sanitizer() *run.Sanitizer {
	if r.sanitizer == nil {
		return run.NewSanitizer()
	}
	return r.sanitizer
}

// redact returns s with the configured secret values and anything credential
// shaped replaced. A record redacts the question; it does not redact the person
// asking it, whose chat and user ids are routing keys and not credentials.
func (r *Recorder) redact(s string) (string, int) {
	if r.sanitizer == nil {
		return Redact(s)
	}
	return r.sanitizer.Sanitize(s)
}

// Record writes one event to both sinks.
//
// The log line is written first and unconditionally: an operator watching the
// process should see what arrived even when the durable record cannot be
// written. A failure of the durable write is returned and never swallowed — a
// record that fails quietly is a history that is missing without a word — but
// the caller decides what to do about it, because a conversation that cannot be
// recorded must still be answered.
func (r *Recorder) Record(_ context.Context, e Event) error {
	payload, n := r.redact(e.Payload)
	detail, detailN := r.redact(strings.TrimSpace(e.Detail))
	e.Payload = clamp(payload, MaxPayloadRunes)
	e.Redacted = n + detailN
	e.Detail = clamp(detail, MaxDetailRunes)
	e.Time = e.Time.UTC()

	r.log(e)

	if err := e.Validate(); err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	doc, err := r.load()
	if err != nil {
		return err
	}
	doc.Events = append(doc.Events, e)
	kept, dropped := r.prune(doc.Events)
	doc.Events = kept
	doc.Source = r.source
	// The count the policy has dropped is kept in the document, not only in the
	// log line: the question "was this ever recorded, or was it pruned?" is
	// asked weeks later, when the log has rotated away.
	doc.Dropped += dropped

	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("audit: encoding the record of %s: %w", r.source, err)
	}
	if _, err := r.store.SaveState(r.name, data); err != nil {
		return fmt.Errorf("audit: recording %s: %w", r.source, err)
	}
	if dropped > 0 {
		// Said once per write rather than per record: the operator learns that
		// the record has a floor without reading a line per pruned event.
		r.printf("audit: %s record dropped %d record(s) older than %d day(s) or beyond %d", r.source, dropped, r.retainDays, r.maxRecords)
	}
	return nil
}

// Read returns the retained records of this transport, newest first, filtered by
// the query.
//
// A record that was never written is an empty set, not an error: a newsroom that
// has never heard of Telegram has no history, and "no history" is the truthful
// answer.
func (r *Recorder) Read(_ context.Context, q Query) (RecordSet, error) {
	doc, err := r.load()
	if err != nil {
		return RecordSet{Source: r.source}, err
	}
	out := make([]Event, 0, len(doc.Events))
	dropped := doc.Dropped
	for _, e := range doc.Events {
		if q.Source != "" && e.Source != q.Source {
			continue
		}
		if q.ChatID != "" && e.ChatID != q.ChatID {
			continue
		}
		if q.UserID != "" && e.UserID != q.UserID {
			continue
		}
		if q.Outcome != "" && e.Outcome != q.Outcome {
			continue
		}
		if !q.Since.IsZero() && e.Time.Before(q.Since) {
			dropped++
			continue
		}
		if !q.Until.IsZero() && !e.Time.Before(q.Until) {
			dropped++
			continue
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	if q.Limit > 0 && len(out) > q.Limit {
		dropped += len(out) - q.Limit
		out = out[:q.Limit]
	}
	return RecordSet{Source: r.source, Events: out, Dropped: dropped}, nil
}

// load reads the durable record, treating a file that was never written as an
// empty one.
func (r *Recorder) load() (record, error) {
	data, err := r.store.LoadState(r.name)
	if err != nil {
		if errors.Is(err, workspace.ErrStateNotFound) {
			return record{Version: recordSchemaVersion, Source: r.source}, nil
		}
		return record{}, fmt.Errorf("audit: reading the record of %s: %w", r.source, err)
	}
	var doc record
	if err := json.Unmarshal(data, &doc); err != nil {
		return record{}, fmt.Errorf("audit: the record of %s is unreadable (%w)", r.source, err)
	}
	if doc.Version != recordSchemaVersion {
		return record{}, fmt.Errorf("audit: the record of %s is version %d and this newsroom writes version %d", r.source, doc.Version, recordSchemaVersion)
	}
	if doc.Source != r.source {
		return record{}, fmt.Errorf("audit: %s holds the record of %s, not of %s", r.name, doc.Source, r.source)
	}
	return doc, nil
}

// prune drops what the policy no longer keeps and returns what is left, newest
// first, with the number dropped.
func (r *Recorder) prune(events []Event) ([]Event, int) {
	sort.SliceStable(events, func(i, j int) bool { return events[i].Time.After(events[j].Time) })
	cutoff := r.now().AddDate(0, 0, -r.retainDays)
	kept := events[:0:0]
	dropped := 0
	for _, e := range events {
		if e.Time.Before(cutoff) {
			dropped++
			continue
		}
		kept = append(kept, e)
	}
	if len(kept) > r.maxRecords {
		dropped += len(kept) - r.maxRecords
		kept = kept[:r.maxRecords]
	}
	return kept, dropped
}

// log writes the one greppable line for an event.
//
// key=value pairs rather than prose because the line is read by grep and by a
// log shipper, and because a value with a space in it is quoted rather than
// split. Nothing here can carry a secret: the payload has been redacted, and the
// fields are ids.
func (r *Recorder) log(e Event) {
	r.printf("audit: at=%s %s update=%d chat=%s user=%s kind=%s command=%s profile=%s run=%s outcome=%s redacted=%d detail=%s",
		e.Time.Format(time.RFC3339), e.Source, e.UpdateID, quote(e.ChatID), quote(e.UserID), e.Kind,
		quote(e.Command), quote(e.Profile), quote(e.RunID), e.Outcome, e.Redacted, quote(e.Detail))
}

// printf writes a line of the recorder's own log, when one was configured.
func (r *Recorder) printf(format string, args ...any) {
	if r.logf == nil {
		return
	}
	r.logf(format, args...)
}

// record is the stored document.
type record struct {
	Version int    `json:"version"`
	Source  string `json:"source"`
	// Dropped counts the records the retention policy has removed. It is part of
	// the document so the count outlives the log line that first reported it.
	Dropped int     `json:"dropped,omitempty"`
	Events  []Event `json:"events"`
}

// quote wraps v in double quotes when it holds a space or is empty, so a
// key=value line stays readable by something that splits on spaces.
func quote(v string) string {
	if v == "" {
		return `""`
	}
	if !strings.ContainsAny(v, " \t\n\r\"") {
		return v
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`).Replace(v) + `"`
}

// clamp bounds s to n runes on a rune boundary.
func clamp(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
