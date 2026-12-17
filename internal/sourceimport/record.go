// Package sourceimport reads material another service already collected and
// turns it into archive documents (issue #248).
//
// # Why an import is a record format and not a shared database
//
// Mundo-Dolphins/phins-news-bot keeps a corpus of tens of thousands of dated
// articles — RSS, wires, YouTube metadata, scraped bodies — in its own SQLite
// database. The obvious way to let the newsroom use it is to open that file.
//
// That is how both end up corrupted. SQLite allows one writer at a time; two
// services pointed at one file serialize their writes by lock contention and
// deadlock the one that holds the longest transaction. Neither service can
// take the other's lock, run its own migrations, or survive the other's
// schema change. A bot upgrade that renames a column would break the
// newsroom's reads at 3am with no deploy on the newsroom's side.
//
// So the contract is a record format. The bot stays the collector and writes
// whatever it likes; the newsroom reads records and writes its own database.
// The coupling is a shape both sides can test against, and it can be versioned
// (see [RecordVersion]).
//
// # Why a rejected record does not fail the import
//
// A corpus of 26,000 records contains a malformed one. Failing the whole batch
// because one record has an empty body would mean the collector's next good
// run is blocked by its own worst record, and the newsroom would be left with
// nothing rather than with 25,999 articles. Every rejection is reported per
// record with its reason and its position, so the problem is visible without
// being fatal.
package sourceimport

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// RecordVersion is the version of the record contract this package reads and
// writes.
//
// It is recorded in the JSON envelope and checked when present. A batch that
// declares a version this build does not understand is refused outright rather
// than read with the wrong assumptions: a field that changed meaning between
// versions would be silently misread, and a misread corpus is worse than no
// corpus.
const RecordVersion = 1

// Limits bound one import. They exist because the input arrives from another
// service, and "another service" includes "another service that is looping".
const (
	// MaxRecords bounds how many records one batch may carry.
	MaxRecords = 20000

	// MaxBodyBytes bounds one record's body. A scraped article is a few tens
	// of kilobytes; several megabytes is not an article.
	MaxBodyBytes = 2 << 20 // 2 MiB

	// MaxTitleBytes bounds one record's title.
	MaxTitleBytes = 2 << 10

	// MaxTags bounds how many tags one record may carry, and MaxTagBytes their
	// length: an unbounded array of unbounded strings is a memory problem.
	MaxTags     = 32
	MaxTagBytes = 128
)

// Rejection codes. They are stable strings so a front end can group them
// without matching message text.
const (
	// RejectURLMissing is a record with no url.
	RejectURLMissing = "url_missing"
	// RejectURLInvalid is a url that is not a usable absolute URL.
	RejectURLInvalid = "url_invalid"
	// RejectURLScheme is a url whose scheme is not http or https.
	RejectURLScheme = "url_scheme"
	// RejectBodyEmpty is a record with no body text.
	RejectBodyEmpty = "body_empty"
	// RejectBodyTooLong is a record whose body exceeds MaxBodyBytes.
	RejectBodyTooLong = "body_too_long"
	// RejectTitleTooLong is a record whose title exceeds MaxTitleBytes.
	RejectTitleTooLong = "title_too_long"
	// RejectTagsTooMany is a record with more than MaxTags tags.
	RejectTagsTooMany = "tags_too_many"
	// RejectPublishedAtInvalid is a published_at this package cannot read.
	RejectPublishedAtInvalid = "published_at_invalid"
	// RejectOriginMissing is a record whose origin cannot be determined: it
	// names none and the import named none either.
	RejectOriginMissing = "origin_missing"
	// RejectUnparsable is an NDJSON line or a record that is not a JSON object.
	RejectUnparsable = "record_unparsable"
	// RejectBatchTooLarge is a batch with more than MaxRecords records.
	RejectBatchTooLarge = "batch_too_large"
	// RejectEnvelopeVersion is a batch declaring an unsupported version.
	RejectEnvelopeVersion = "version_unsupported"
	// RejectDuplicate is a URL the batch already carried.
	RejectDuplicate = "duplicate_url"
)

// Rejection is one record that was not imported, and why.
type Rejection struct {
	// Position locates the record in the payload: its index (0-based) when the
	// payload was read as JSON, or its line number (1-based) when it was read
	// as NDJSON. A rejection with no position is a message the sender cannot
	// act on, so it is always filled in.
	Position int `json:"position"`

	// URL is the record's url when it had a readable one, otherwise "".
	URL string `json:"url,omitempty"`

	// Code classifies the rejection.
	Code string `json:"code"`

	// Reason explains it. It never contains the record's body.
	Reason string `json:"reason"`
}

func (r Rejection) String() string {
	where := fmt.Sprintf("record %d", r.Position)
	if r.URL != "" {
		where += " " + r.URL
	}
	return fmt.Sprintf("%s: %s (%s)", where, r.Reason, r.Code)
}

// Record is one imported source.
//
// The field set is the contract with the collecting service. It is
// deliberately small: every field the newsroom invents is a field the collector
// has to guess at, and a contract that grows by accident cannot be versioned.
type Record struct {
	// URL identifies the article. It is the identity of the imported document:
	// re-importing the same URL updates the document rather than adding one.
	URL string `json:"url"`

	// Title is the article's title as the collector has it.
	Title string `json:"title,omitempty"`

	// PublishedAt is when the collector says the article was published.
	// RFC 3339, or a bare YYYY-MM-DD date, which is read as midnight UTC.
	PublishedAt string `json:"published_at,omitempty"`

	// Body is the article text. It is required: a record with no body has
	// nothing to research, retrieve or cite.
	Body string `json:"body"`

	// SourceType classifies the material ("rss", "wire", "youtube", "scrape").
	// It is the collector's vocabulary and the newsroom does not interpret it;
	// it is kept for provenance and for selection.
	SourceType string `json:"source_type,omitempty"`

	// Tags are the collector's own subject tags.
	Tags []string `json:"tags,omitempty"`

	// Origin names the service that supplied the record. It may be omitted
	// when the whole batch declares one.
	Origin string `json:"origin,omitempty"`
}

// publishedAtLayouts are the publication-date shapes a collector sends.
//
// A bare date is accepted because that is what a corpus dump carries: a batch
// of twenty thousand records with a full timestamp on each is noise when the
// day is what matters. It is read as midnight UTC so the day is unambiguous.
var publishedAtLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05Z",
	"2006-01-02 15:04:05",
	"2006-01-02",
}

// Published parses the record's publication date.
//
// It returns the zero time and false when the record carried no date, and an
// error when it carried one this package cannot read — the two are different
// failures and the caller reports them differently.
func (r Record) Published() (time.Time, bool, error) {
	raw := strings.TrimSpace(r.PublishedAt)
	if raw == "" {
		return time.Time{}, false, nil
	}
	for _, layout := range publishedAtLayouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true, nil
		}
	}
	return time.Time{}, false, fmt.Errorf("cannot read the publication date %q", raw)
}

// ErrRecordInvalid marks a record that cannot be imported.
var ErrRecordInvalid = errors.New("record invalid")

// Validate checks one record against the contract.
//
// It returns the rejection reason rather than an error, because the caller
// reports reasons per record and continues. origin is the batch's origin, used
// when the record does not carry its own.
func (r Record) Validate(origin string) (string, string) {
	u := strings.TrimSpace(r.URL)
	if u == "" {
		return RejectURLMissing, "the record carries no url"
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" {
		return RejectURLInvalid, fmt.Sprintf("%q is not an absolute URL", truncate(u, 120))
	}
	switch parsed.Scheme {
	case "http", "https":
	default:
		return RejectURLScheme, fmt.Sprintf("the scheme %q is not http or https", parsed.Scheme)
	}

	if strings.TrimSpace(r.Body) == "" {
		return RejectBodyEmpty, "the record carries no body text"
	}
	if len(r.Body) > MaxBodyBytes {
		return RejectBodyTooLong, fmt.Sprintf("the body is %d bytes, at most %d", len(r.Body), MaxBodyBytes)
	}
	if len(r.Title) > MaxTitleBytes {
		return RejectTitleTooLong, fmt.Sprintf("the title is %d bytes, at most %d", len(r.Title), MaxTitleBytes)
	}
	if len(r.Tags) > MaxTags {
		return RejectTagsTooMany, fmt.Sprintf("the record carries %d tags, at most %d", len(r.Tags), MaxTags)
	}
	if _, _, err := r.Published(); err != nil {
		return RejectPublishedAtInvalid, err.Error()
	}
	// An origin is not part of the record contract: the import supplies one for
	// the whole batch. It is checked here because a record that can never have
	// an origin — no origin of its own and none to inherit — is refused at the
	// record rather than written with a blank provenance field.
	if strings.TrimSpace(origin) == "" && strings.TrimSpace(r.Origin) == "" {
		return RejectOriginMissing, "neither the record nor the import names an origin service"
	}
	return "", ""
}

// Origin returns the origin service that applies to the record: its own when
// it carries one, otherwise the batch's.
func (r Record) OriginOf(batch string) string {
	if v := strings.TrimSpace(r.Origin); v != "" {
		return v
	}
	return strings.TrimSpace(batch)
}

// DocumentText returns the text the archive indexes for this record.
//
// The title leads the body. A corpus record is often a headline plus a body
// that starts with a pronoun, and retrieval that sees only the body cannot
// match a query about who the article is about.
func (r Record) DocumentText() string {
	title := strings.TrimSpace(r.Title)
	body := strings.TrimSpace(r.Body)
	if title == "" {
		return body
	}
	if body == "" {
		return title
	}
	return title + "\n\n" + body
}

// Envelope is the JSON form of a batch.
//
// The version is part of the envelope rather than of each record: the contract
// is one contract for the batch, and repeating a version twenty thousand times
// would only give it twenty thousand chances to disagree.
type Envelope struct {
	// Version is the record contract's version. Zero means "not declared",
	// which is accepted: a bare array is a valid batch.
	Version int `json:"version,omitempty"`

	// Origin is the batch's origin service, applied to records that do not
	// name their own.
	Origin string `json:"origin,omitempty"`

	// Records are the imported records.
	Records []Record `json:"records"`
}

// truncate shortens s for a message without carrying a long value into a log.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
