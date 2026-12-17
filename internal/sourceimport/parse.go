package sourceimport

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Format names the wire shape of a batch.
type Format string

const (
	// FormatAuto reads the shape from the payload itself.
	FormatAuto Format = "auto"
	// FormatJSON is one JSON value: an envelope, a bare array of records, or a
	// single record.
	FormatJSON Format = "json"
	// FormatNDJSON is one record per line.
	FormatNDJSON Format = "ndjson"
)

// ErrNoRecords means the payload carried no record at all.
//
// It is distinct from "every record was rejected": a batch of nothing is a
// mistake by the sender, while a batch whose records were all rejected is a
// problem with the corpus that the operator should see and act on. The
// difference is reported differently and the exit status differs.
var ErrNoRecords = errors.New("no records in the payload")

// errNotJSON marks a payload that is not JSON at all.
//
// It is separate from a contract refusal because auto detection must react
// differently to the two: a payload that is not JSON may still be NDJSON, while
// a payload that is JSON but declares a version this build cannot read must be
// refused rather than re-read under the wrong assumptions.
var errNotJSON = errors.New("the payload is not JSON")

// Batch is a parsed import: the records that passed, the records that did not,
// and the origin the batch declared.
type Batch struct {
	// Origin is the batch-level origin service ("" when none was declared).
	Origin string

	// Records are the accepted records, in the order they arrived.
	Records []Record

	// Rejections are the refused records, in the order they arrived.
	Rejections []Rejection

	// seen holds the URLs already accepted, so a batch that repeats a URL
	// reports the repeat instead of writing it twice.
	seen map[string]bool
}

// Result counts what a batch produced.
type Result struct {
	// Accepted is how many records were presented for import.
	Accepted int `json:"accepted"`

	// Imported is how many were new documents.
	Imported int `json:"imported"`

	// Updated is how many replaced a document already in the archive.
	Updated int `json:"updated"`

	// Unchanged is how many were already in the archive with the same text.
	Unchanged int `json:"unchanged"`

	// Skipped is how many were refused by the archive rather than by the
	// contract.
	Skipped int `json:"skipped,omitempty"`

	// NotEmbedded counts documents that were archived but could not be
	// embedded. They are in the archive and searchable by text; they are
	// simply not searchable by meaning until they are re-embedded.
	NotEmbedded int `json:"not_embedded,omitempty"`

	// EmbeddingFailures lists those documents with the reason.
	EmbeddingFailures []Rejection `json:"embedding_failures,omitempty"`

	// Rejections are the per-record refusals.
	Rejections []Rejection `json:"rejections,omitempty"`

	// Origin is the origin service the material came from.
	Origin string `json:"origin,omitempty"`

	// DryRun reports that nothing was written.
	DryRun bool `json:"dry_run,omitempty"`
}

// Total returns how many records the batch carried.
func (b Batch) Total() int { return len(b.Records) + len(b.Rejections) }

// Parse reads a batch from raw payload bytes.
//
// origin is the import-level origin service: the collector that supplied the
// material. It is a parameter rather than a field of the payload because it is
// a property of the import, not of the corpus — the same records imported
// tonight and next week come from the same service, and a sender should not
// have to repeat it twenty thousand times.
//
// The shape is read from the payload, not from a file extension or a content
// type: the payload usually arrives over HTTP where there is no name to read,
// and guessing from a header only fails more slowly. A JSON value decoder
// settles the question by reading the payload as a sequence of JSON values —
// an array is one value, and NDJSON is many — so a batch of twenty thousand
// records and a single record are read by the same code path.
//
// A malformed *batch* is an error. A malformed *record* is a rejection: the
// difference is whether the remaining records can still be read.
func Parse(data []byte, format Format, origin string) (Batch, error) {
	payload := bytes.TrimSpace(data)
	if len(payload) == 0 {
		return Batch{}, fmt.Errorf("%w: the payload is empty", ErrNoRecords)
	}

	switch format {
	case FormatNDJSON:
		return parseNDJSON(data, origin)
	case FormatJSON:
		return parseJSONStream(payload, true, origin)
	case FormatAuto, "":
		// JSON first: a decoder reads a single record, an array and a stream of
		// concatenated objects with one code path. When the payload is not JSON
		// at all it is read as NDJSON instead, so one bad line costs one record
		// rather than the corpus.
		b, err := parseJSONStream(payload, false, origin)
		if err == nil {
			return b, nil
		}
		if !errors.Is(err, errNotJSON) {
			return Batch{}, err
		}
		return parseNDJSON(data, origin)
	default:
		return Batch{}, fmt.Errorf("unknown format %q (want json, ndjson or auto)", format)
	}
}

// ParseReader reads and parses a batch from a stream.
func ParseReader(r io.Reader, format Format, origin string) (Batch, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Batch{}, fmt.Errorf("reading the payload: %w", err)
	}
	return Parse(data, format, origin)
}

// parseJSONStream reads a payload as a sequence of JSON values.
//
// strict refuses a payload carrying more than one value, which is what "this
// is JSON" means when the caller said so explicitly.
func parseJSONStream(payload []byte, strict bool, origin string) (Batch, error) {
	b := newBatch(origin)
	dec := json.NewDecoder(bytes.NewReader(payload))
	values := 0

	for {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return Batch{}, fmt.Errorf("%w: %s", errNotJSON, shorten(err.Error()))
		}
		values++
		if strict && values > 1 {
			return Batch{}, fmt.Errorf("%w: the payload carries more than one JSON value", ErrRecordInvalid)
		}
		if err := b.consume(raw, values-1); err != nil {
			return Batch{}, err
		}
	}

	if values == 0 {
		return Batch{}, fmt.Errorf("%w: the payload is empty", ErrNoRecords)
	}
	return b, nil
}

// consume reads one decoded JSON value: an array of records, an envelope, or a
// single record.
func (b *Batch) consume(raw json.RawMessage, position int) error {
	trimmed := bytes.TrimSpace(raw)

	if trimmed[0] == '[' {
		var records []Record
		if err := json.Unmarshal(trimmed, &records); err != nil {
			return fmt.Errorf("%w: %s", errNotJSON, shorten(err.Error()))
		}
		if len(records) > MaxRecords {
			return fmt.Errorf("%w: the batch carries %d records, at most %d",
				ErrRecordInvalid, len(records), MaxRecords)
		}
		for i, rec := range records {
			b.accept(rec, i)
		}
		return nil
	}

	if trimmed[0] == '{' {
		var probe map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &probe); err != nil {
			return fmt.Errorf("%w: %s", errNotJSON, shorten(err.Error()))
		}
		if envRaw, ok := probe["records"]; ok {
			return b.consumeEnvelope(trimmed, envRaw)
		}
	}

	var rec Record
	if err := json.Unmarshal(trimmed, &rec); err != nil {
		return fmt.Errorf("%w: %s", errNotJSON, shorten(err.Error()))
	}
	b.accept(rec, position)
	return nil
}

// envelopeMeta is the part of an envelope that is not the records.
type envelopeMeta struct {
	Version int    `json:"version"`
	Origin  string `json:"origin"`
}

// consumeEnvelope reads a batch envelope and its records.
func (b *Batch) consumeEnvelope(raw, envRaw json.RawMessage) error {
	var meta envelopeMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return fmt.Errorf("%w: %s", errNotJSON, shorten(err.Error()))
	}
	if meta.Version != 0 && meta.Version != RecordVersion {
		return fmt.Errorf("%w: this build reads version %d, the batch declares %d",
			ErrRecordInvalid, RecordVersion, meta.Version)
	}
	// The envelope's origin applies to the records that do not name their own;
	// an envelope with no origin leaves the import's origin in place rather
	// than blanking it.
	if v := strings.TrimSpace(meta.Origin); v != "" {
		b.Origin = v
	}

	var records []Record
	if err := json.Unmarshal(envRaw, &records); err != nil {
		return fmt.Errorf("%w: the batch's records are not an array", errNotJSON)
	}
	if len(records) > MaxRecords {
		return fmt.Errorf("%w: the batch carries %d records, at most %d",
			ErrRecordInvalid, len(records), MaxRecords)
	}
	for i, rec := range records {
		b.accept(rec, i)
	}
	return nil
}

// parseNDJSON reads one JSON object per line.
//
// A line that cannot be parsed is a rejection, not a failure: a truncated last
// line in a piped stream should cost one record, not the whole corpus. Blank
// lines are ignored rather than rejected, because a trailing newline is not a
// malformed record.
func parseNDJSON(data []byte, origin string) (Batch, error) {
	b := newBatch(origin)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	// A record body can be megabytes; the scanner's default 64 KiB token limit
	// would reject a perfectly good article for being long.
	scanner.Buffer(make([]byte, 0, 64<<10), MaxBodyBytes+(8<<10))

	line := 0
	for scanner.Scan() {
		line++
		text := strings.TrimSpace(scanner.Text())
		if text == "" {
			continue
		}
		var rec Record
		if err := json.Unmarshal([]byte(text), &rec); err != nil {
			b.reject(line, "", RejectUnparsable, "the line is not a JSON object: "+shorten(err.Error()))
			continue
		}
		// A line that is a whole batch is almost certainly one envelope on one
		// line; reading it as a record would import its metadata as an article.
		if looksLikeEnvelope([]byte(text)) {
			b.reject(line, "", RejectUnparsable,
				"the line is a batch envelope, not a record; send batches as JSON or records as NDJSON")
			continue
		}
		b.accept(rec, line)
	}
	if err := scanner.Err(); err != nil {
		return Batch{}, fmt.Errorf("reading the payload: %w", err)
	}
	return b, nil
}

// newBatch returns a batch with the given origin.
func newBatch(origin string) Batch {
	return Batch{Origin: strings.TrimSpace(origin), seen: map[string]bool{}}
}

// accept validates one record and appends it, reporting a rejection instead.
//
// A URL the batch already carried is rejected as a duplicate: two records for
// one URL is a sender bug, and writing both would let the second silently
// overwrite the first with nothing recorded.
func (b *Batch) accept(rec Record, position int) {
	origin := rec.OriginOf(b.Origin)
	if code, reason := rec.Validate(origin); code != "" {
		b.reject(position, strings.TrimSpace(rec.URL), code, reason)
		return
	}
	rec.Origin = origin
	key := strings.TrimSpace(rec.URL)
	if b.seen[key] {
		b.reject(position, key, RejectDuplicate, "the batch already carries this URL")
		return
	}
	b.seen[key] = true
	b.Records = append(b.Records, rec)
}

// reject records one refusal.
func (b *Batch) reject(position int, url, code, reason string) {
	b.Rejections = append(b.Rejections, Rejection{Position: position, URL: url, Code: code, Reason: reason})
}

// looksLikeEnvelope reports whether a JSON object is an envelope rather than a
// single record.
func looksLikeEnvelope(payload []byte) bool {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(payload, &probe); err != nil {
		return false
	}
	_, ok := probe["records"]
	return ok
}

// shorten keeps a decoder message out of the log at a length an operator can
// read in one line.
func shorten(s string) string {
	const max = 160
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
