package sourceimport

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParse_ReadsTheThreeShapes(t *testing.T) {
	rec := `{"url":"https://example.com/a","title":"A","body":"Body text","published_at":"2026-12-16"}`

	tests := []struct {
		name    string
		format  Format
		payload string
		want    int
	}{
		{"an envelope", FormatAuto, `{"version":1,"origin":"phins-news-bot","records":[` + rec + `]}`, 1},
		{"a bare array", FormatAuto, `[` + rec + `]`, 1},
		{"a single record", FormatAuto, rec, 1},
		{"ndjson", FormatAuto, rec + "\n", 1},
		{"ndjson of two", FormatAuto, rec + "\n" + `{"url":"https://example.com/b","body":"Second"}` + "\n", 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := Parse([]byte(tt.payload), tt.format, "phins-news-bot")
			if tt.want == 0 {
				if err == nil {
					t.Fatalf("Parse(%q, %q) succeeded, want a refusal", tt.payload, tt.format)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if len(b.Records) != tt.want {
				t.Fatalf("got %d records (%v), want %d", len(b.Records), b.Rejections, tt.want)
			}
		})
	}
}

func TestParse_ReportsEveryRejectionWithoutFailingTheBatch(t *testing.T) {
	// A corpus of 26k records contains a malformed one; the batch must survive
	// it with 25,999 articles rather than fail with none.
	payload := strings.Join([]string{
		`{"url":"https://example.com/good","body":"Good"}`,
		`{"title":"no url","body":"Body"}`,
		`not json at all`,
		`{"url":"ftp://example.com/x","body":"Body"}`,
		`{"url":"https://example.com/empty","body":"   "}`,
		`{"url":"https://example.com/nodate","body":"Body","published_at":"yesterday"}`,
		`{"url":"https://example.com/other","body":"Other"}`,
	}, "\n")

	b, err := Parse([]byte(payload), FormatAuto, "phins-news-bot")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(b.Records) != 2 {
		t.Fatalf("got %d accepted records, want 2: %v", len(b.Records), b.Records)
	}
	if len(b.Rejections) != 5 {
		t.Fatalf("got %d rejections, want 5: %v", len(b.Rejections), b.Rejections)
	}

	codes := map[int]string{}
	for _, r := range b.Rejections {
		codes[r.Position] = r.Code
	}
	// NDJSON positions are line numbers, so they are 1-based here.
	want := map[int]string{
		2: RejectURLMissing,
		3: RejectUnparsable,
		4: RejectURLScheme,
		5: RejectBodyEmpty,
		6: RejectPublishedAtInvalid,
	}
	for pos, code := range want {
		if codes[pos] != code {
			t.Errorf("position %d: got %q, want %q", pos, codes[pos], code)
		}
	}
	// The good records are still in order after the bad ones.
	if b.Records[0].URL != "https://example.com/good" || b.Records[1].URL != "https://example.com/other" {
		t.Errorf("the accepted records lost their order: %v", b.Records)
	}
}

func TestParse_ForcingNDJSONOnAJSONArrayImportsNothing(t *testing.T) {
	// Forcing a format is the caller's decision, so the payload is read as
	// asked and the line is reported rather than quietly reinterpreted.
	b, err := Parse([]byte(`[{"url":"https://e.com/a","body":"b"}]`), FormatNDJSON, "origin")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(b.Records) != 0 {
		t.Fatalf("a JSON array was read as a record: %v", b.Records)
	}
	if len(b.Rejections) != 1 {
		t.Fatalf("got %v, want one rejection", b.Rejections)
	}
}

func TestParse_WithoutAnOriginRefusesEveryRecord(t *testing.T) {
	// Imported material with no origin service is material nobody can trace.
	// Refusing at the record is better than writing it with a blank field.
	b, err := Parse([]byte(`{"url":"https://e.com/a","body":"b"}`+"\n"), FormatAuto, "")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(b.Records) != 0 {
		t.Fatalf("a record with no origin was imported: %v", b.Records)
	}
	if len(b.Rejections) != 1 || b.Rejections[0].Code != RejectOriginMissing {
		t.Fatalf("got %v, want one origin_missing rejection", b.Rejections)
	}
}

func TestParse_RejectsADuplicateURLInTheSameBatch(t *testing.T) {
	payload := `{"url":"https://example.com/a","body":"First"}` + "\n" +
		`{"url":"https://example.com/a","body":"Corrected"}` + "\n"

	b, err := Parse([]byte(payload), FormatAuto, "phins-news-bot")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(b.Records) != 1 {
		t.Fatalf("got %d records, want 1", len(b.Records))
	}
	if len(b.Rejections) != 1 || b.Rejections[0].Code != RejectDuplicate {
		t.Fatalf("got %v, want one duplicate rejection", b.Rejections)
	}
	// The first wins: a collector that sends the same URL twice has not
	// promised which of the two is the correction.
	if b.Records[0].Body != "First" {
		t.Errorf("the duplicate replaced the original: %q", b.Records[0].Body)
	}
	if b.Rejections[0].Position != 1 {
		t.Errorf("the rejection is at position %d, want index 1 (the second value)", b.Rejections[0].Position)
	}
}

func TestParse_RefusesAnUnsupportedVersion(t *testing.T) {
	payload := `{"version":99,"records":[{"url":"https://example.com/a","body":"Body"}]}`
	_, err := Parse([]byte(payload), FormatAuto, "phins-news-bot")
	if err == nil {
		t.Fatal("an unknown version was read instead of refused")
	}
	if !strings.Contains(err.Error(), "version") {
		t.Errorf("the error does not say why: %v", err)
	}
}

func TestParse_AcceptsAnUndeclaredVersion(t *testing.T) {
	payload := `{"records":[{"url":"https://example.com/a","body":"Body"}]}`
	b, err := Parse([]byte(payload), FormatAuto, "phins-news-bot")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(b.Records) != 1 {
		t.Fatalf("got %d records, want 1", len(b.Records))
	}
}

func TestParse_AnEmptyPayloadIsNotASuccess(t *testing.T) {
	for _, payload := range []string{"", "   \n", "\n\n"} {
		if _, err := Parse([]byte(payload), FormatAuto, "phins-news-bot"); err == nil {
			t.Errorf("Parse(%q) succeeded, want a refusal", payload)
		}
	}
}

func TestParse_ARecordCarriesTheBatchOrigin(t *testing.T) {
	b, err := Parse([]byte(`{"origin":"phins-news-bot","records":[`+
		`{"url":"https://example.com/a","body":"Body"}]}`), FormatAuto, "phins-news-bot")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if b.Records[0].Origin != "phins-news-bot" {
		t.Errorf("origin = %q, want the batch's", b.Records[0].Origin)
	}

	// A record's own origin wins over the batch's.
	b2, err := Parse([]byte(`{"origin":"phins-news-bot","records":[`+
		`{"url":"https://example.com/a","body":"Body","origin":"other"}]}`), FormatAuto, "phins-news-bot")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if b2.Records[0].Origin != "other" {
		t.Errorf("origin = %q, want the record's own", b2.Records[0].Origin)
	}
}

func TestParse_ANDJSONLineThatIsAnEnvelopeIsRefused(t *testing.T) {
	payload := `{"version":1,"records":[{"url":"https://example.com/a","body":"Body"}]}` + "\n"
	b, err := Parse([]byte(payload), FormatNDJSON, "phins-news-bot")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(b.Records) != 0 {
		t.Fatalf("the envelope was imported as a record: %v", b.Records)
	}
	if len(b.Rejections) != 1 || b.Rejections[0].Code != RejectUnparsable {
		t.Fatalf("got %v, want one unparsable rejection", b.Rejections)
	}
}

func TestRecord_Published(t *testing.T) {
	tests := []struct {
		value string
		want  time.Time
		ok    bool
		bad   bool
	}{
		{value: "2026-12-16T08:30:00Z", want: time.Date(2026, 12, 16, 8, 30, 0, 0, time.UTC), ok: true},
		{value: "2026-12-16", want: time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC), ok: true},
		{value: "2026-12-16T08:30:00+02:00", want: time.Date(2026, 12, 16, 6, 30, 0, 0, time.UTC), ok: true},
		{value: "", ok: false},
		{value: "yesterday", bad: true},
		{value: "16/12/2026", bad: true},
	}

	for _, tt := range tests {
		got, ok, err := Record{PublishedAt: tt.value}.Published()
		switch {
		case tt.bad:
			if err == nil {
				t.Errorf("Published(%q) = %v, want an error", tt.value, got)
			}
		case tt.ok:
			if err != nil || !ok || !got.Equal(tt.want) {
				t.Errorf("Published(%q) = %v (%v, %v), want %v", tt.value, got, ok, err, tt.want)
			}
		default:
			if err != nil || ok {
				t.Errorf("Published(%q) = %v (%v, %v), want no date and no error", tt.value, got, ok, err)
			}
		}
	}
}

func TestRecord_DocumentTextLeadsWithTheTitle(t *testing.T) {
	got := Record{Title: "Dolphins trade a pick", Body: "  The body.  "}.DocumentText()
	if !strings.HasPrefix(got, "Dolphins trade a pick\n\nThe body.") {
		t.Errorf("DocumentText = %q, want the title first", got)
	}
	if only := (Record{Title: "Just a title"}).DocumentText(); only != "Just a title" {
		t.Errorf("DocumentText = %q, want the title alone", only)
	}
}

func TestRecord_ValidateBounds(t *testing.T) {
	big := strings.Repeat("x", MaxBodyBytes+1)
	tests := []struct {
		name string
		rec  Record
		code string
	}{
		{"a body over the ceiling", Record{URL: "https://e.com/a", Body: big}, RejectBodyTooLong},
		{"a title over the ceiling", Record{URL: "https://e.com/a", Title: strings.Repeat("t", MaxTitleBytes+1), Body: "b"}, RejectTitleTooLong},
		{"too many tags", Record{URL: "https://e.com/a", Body: "b", Tags: make([]string, MaxTags+1)}, RejectTagsTooMany},
		{"a relative url", Record{URL: "/articles/a", Body: "b"}, RejectURLInvalid},
		{"a url with no host", Record{URL: "https://", Body: "b"}, RejectURLInvalid},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, reason := tt.rec.Validate("origin")
			if code != tt.code {
				t.Fatalf("Validate = (%q, %q), want %q", code, reason, tt.code)
			}
			// A reason must not carry the body back to the caller.
			if strings.Contains(reason, big) {
				t.Error("the reason carries the record's body")
			}
		})
	}
}

func TestRecord_ValidateAcceptsAGoodRecord(t *testing.T) {
	rec := Record{URL: "https://e.com/a", Title: "T", Body: "B", PublishedAt: "2026-12-16", Tags: []string{"nfl"}}
	if code, reason := rec.Validate("origin"); code != "" {
		t.Fatalf("Validate = (%q, %q), want it accepted", code, reason)
	}
}

func TestBatchTotalCountsEverythingTheBatchCarried(t *testing.T) {
	b, err := Parse([]byte("not json\n{\"url\":\"https://e.com/a\",\"body\":\"b\"}\n"), FormatAuto, "phins-news-bot")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := b.Total(); got != 2 {
		t.Errorf("Total = %d, want 2 (one accepted, one rejected)", got)
	}
}

func TestRejection_StringNamesTheRecord(t *testing.T) {
	r := Rejection{Position: 7, URL: "https://e.com/a", Code: RejectBodyEmpty, Reason: "no body"}
	got := r.String()
	for _, want := range []string{"7", "https://e.com/a", "no body", RejectBodyEmpty} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not mention %q", got, want)
		}
	}
}

func TestEnvelope_RoundTripsThroughJSON(t *testing.T) {
	env := Envelope{Version: RecordVersion, Origin: "phins-news-bot", Records: []Record{
		{URL: "https://e.com/a", Title: "T", Body: "B", PublishedAt: "2026-12-16", SourceType: "rss", Tags: []string{"mia"}},
	}}
	data, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	b, err := Parse(data, FormatJSON, "phins-news-bot")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	rec := b.Records[0]
	if rec.SourceType != "rss" || len(rec.Tags) != 1 || rec.Tags[0] != "mia" {
		t.Errorf("the record did not survive the round trip: %+v", rec)
	}
}

// TestParseRefusesABatchOverTheRecordBound keeps one payload from becoming one
// enormous in-memory batch.
//
// The bound is counted before any record is validated, so a batch of twenty
// thousand records is refused as a batch rather than reported as twenty
// thousand rejections — which would be the same message twenty thousand times
// and would still have built the slice.
func TestParseRefusesABatchOverTheRecordBound(t *testing.T) {
	record := `{"url":"https://e.com/%06d","body":"The body of the article."}`

	var lines []string
	for i := 0; i <= MaxRecords; i++ {
		lines = append(lines, fmt.Sprintf(record, i))
	}

	t.Run("bare array", func(t *testing.T) {
		payload := "[" + strings.Join(lines, ",") + "]"
		if _, err := Parse([]byte(payload), FormatAuto, "bots"); !errors.Is(err, ErrRecordInvalid) {
			t.Errorf("err = %v, want ErrRecordInvalid", err)
		}
	})

	t.Run("envelope", func(t *testing.T) {
		payload := `{"version":1,"origin":"bots","records":[` + strings.Join(lines, ",") + `]}`
		if _, err := Parse([]byte(payload), FormatAuto, "bots"); !errors.Is(err, ErrRecordInvalid) {
			t.Errorf("err = %v, want ErrRecordInvalid", err)
		}
	})

	t.Run("one under the bound is accepted", func(t *testing.T) {
		payload := "[" + strings.Join(lines[:MaxRecords], ",") + "]"
		batch, err := Parse([]byte(payload), FormatAuto, "bots")
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if batch.Total() != MaxRecords {
			t.Errorf("batch total = %d, want %d", batch.Total(), MaxRecords)
		}
	})
}
