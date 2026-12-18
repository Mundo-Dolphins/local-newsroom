package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

func TestOutcome_KnowsExactlyTheFourItLists(t *testing.T) {
	if len(AllOutcomes) != 4 {
		t.Fatalf("AllOutcomes lists %d outcomes, expected 4", len(AllOutcomes))
	}
	for _, o := range AllOutcomes {
		if !o.Valid() {
			t.Errorf("%q is listed but not valid", o)
		}
	}
	if !(OutcomeStarted.Valid() && OutcomeAnswered.Valid() &&
		OutcomeRefused.Valid() && OutcomeUnhandled.Valid()) {
		t.Error("one of the four outcomes does not report itself valid")
	}
	if Outcome("something else").Valid() {
		t.Error("an outcome this package never wrote reports itself valid")
	}
	if Outcome("").Valid() {
		t.Error("the empty outcome reports itself valid")
	}
}

func TestEventValidate_RefusesARecordThatNamesNobody(t *testing.T) {
	now := time.Now()
	good := Event{Time: now, Source: SourceChat, Kind: KindMessage, ChatID: "42", Outcome: OutcomeAnswered}
	if err := good.Validate(); err != nil {
		t.Fatalf("a complete event was refused: %v", err)
	}

	cases := []struct {
		name  string
		event Event
		want  string
	}{
		{"no source", Event{Time: now, Kind: KindMessage, ChatID: "42", Outcome: OutcomeAnswered}, `unknown source ""`},
		{"no kind", Event{Time: now, Source: SourceChat, ChatID: "42", Outcome: OutcomeAnswered}, "unknown update kind"},
		{"no chat", Event{Time: now, Source: SourceChat, Kind: KindMessage, Outcome: OutcomeAnswered}, "no chat_id"},
		{"a blank chat", Event{Time: now, Source: SourceChat, Kind: KindMessage, ChatID: "   ", Outcome: OutcomeAnswered}, "no chat_id"},
		{"no outcome", Event{Time: now, Source: SourceChat, Kind: KindMessage, ChatID: "42"}, "unknown outcome"},
		{"no time", Event{Source: SourceChat, Kind: KindMessage, ChatID: "42", Outcome: OutcomeAnswered}, "no time"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.event.Validate()
			if err == nil {
				t.Fatalf("an event with %s was accepted", tc.name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestEventValidate_ReportsEveryFaultAtOnce(t *testing.T) {
	// An operator fixing a record wants one error that names all of it, the way
	// the binding table reports every bad row at once.
	err := Event{}.Validate()
	for _, want := range []string{"unknown source", "unknown update kind", "no chat_id", "unknown outcome", "no time"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to mention %q", err, want)
		}
	}
}

func TestNewRecorder_RefusesWhatItCannotRecord(t *testing.T) {
	store, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if _, err := NewRecorder(nil, SourceChat, nil, Policy{}); err == nil {
		t.Error("a recorder with no store was built")
	}
	if _, err := NewRecorder(store, "some-other-transport", nil, Policy{}); err == nil {
		t.Error("a recorder for a transport with no record file was built")
	}
	if _, err := NewRecorder(store, SourceChat, nil, Policy{RetainDays: -1}); err == nil {
		t.Error("a negative retention window was accepted")
	}
	if _, err := NewRecorder(store, SourceChat, nil, Policy{MaxRecords: -1}); err == nil {
		t.Error("a negative record bound was accepted")
	}
}

func TestPolicy_FillsInTheDefaultsAndReportsThem(t *testing.T) {
	store, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rec, err := NewRecorder(store, SourceChat, nil, Policy{})
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	if rec.RetainDays() != DefaultRetainDays {
		t.Errorf("retention = %d, want the default %d", rec.RetainDays(), DefaultRetainDays)
	}
	if rec.MaxRecords() != DefaultMaxRecords {
		t.Errorf("bound = %d, want the default %d", rec.MaxRecords(), DefaultMaxRecords)
	}
	rec, err = NewRecorder(store, SourceChat, nil, Policy{RetainDays: 3, MaxRecords: 7})
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	if rec.RetainDays() != 3 || rec.MaxRecords() != 7 {
		t.Errorf("policy = %d days / %d records, want 3 / 7", rec.RetainDays(), rec.MaxRecords())
	}
}

// newTestRecorder builds a recorder over a fresh workspace.
func newTestRecorder(t *testing.T, logf func(string, ...any), policy Policy) *Recorder {
	t.Helper()
	store, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rec, err := NewRecorder(store, SourceChat, logf, policy)
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	return rec
}

func TestRecord_WritesALineAndARecord(t *testing.T) {
	var lines []string
	rec := newTestRecorder(t, func(format string, args ...any) {
		lines = append(lines, fmt.Sprintf(format, args...))
	}, Policy{})

	e := Event{
		Time: time.Now(), Source: SourceChat, UpdateID: 7, Kind: KindMessage,
		Command: "/new", Payload: "a dolphin runs a marathon", ChatID: "42", UserID: "7",
		Profile: "javi", Outcome: OutcomeStarted, Detail: "run abc started",
	}
	if err := rec.Record(context.Background(), e); err != nil {
		t.Fatalf("Record: %v", err)
	}

	if len(lines) != 1 {
		t.Fatalf("the log took %d line(s), want exactly one per update", len(lines))
	}
	line := lines[0]
	for _, want := range []string{"update=7", "chat=42", "user=7", "command=/new", "outcome=started", "run=\"\""} {
		if !strings.Contains(line, want) {
			t.Errorf("log line %q does not mention %q", line, want)
		}
	}

	set, err := rec.Read(context.Background(), Query{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(set.Events) != 1 {
		t.Fatalf("the record holds %d event(s), want 1", len(set.Events))
	}
	got := set.Events[0]
	if got.ChatID != "42" || got.UserID != "7" || got.Command != "/new" || got.Outcome != OutcomeStarted {
		t.Errorf("recorded %+v, want the chat, the person, the command and the outcome", got)
	}
}

func TestRecord_RedactsATokenShapedThingInThePayload(t *testing.T) {
	rec := newTestRecorder(t, nil, Policy{})
	// The message text is the question, so it is recorded — but a credential
	// typed into it is not.
	err := rec.Record(context.Background(), Event{
		Time: time.Now(), Source: SourceChat, Kind: KindMessage,
		Payload: "look at this token=sk-abcdefghij0123456789 and this api_key: ABCDEF012345",
		ChatID:  "42", Outcome: OutcomeRefused,
	})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	set, err := rec.Read(context.Background(), Query{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	got := set.Events[0]
	if got.Redacted == 0 {
		t.Error("a payload holding two credentials was recorded with nothing redacted")
	}
	for _, leak := range []string{"sk-abcdefghij0123456789", "ABCDEF012345"} {
		if strings.Contains(got.Payload, leak) {
			t.Errorf("the record still holds %q: %q", leak, got.Payload)
		}
	}
	if !strings.Contains(got.Payload, run.RedactedPlaceholder) {
		t.Errorf("the record does not say something was removed: %q", got.Payload)
	}
	// The rest of the question survives: redaction is not deletion.
	if !strings.Contains(got.Payload, "look at this") {
		t.Errorf("the question itself was lost: %q", got.Payload)
	}
}

func TestRecord_BoundsThePayloadAndTheDetail(t *testing.T) {
	rec := newTestRecorder(t, nil, Policy{})
	long := strings.Repeat("x", MaxPayloadRunes+500)
	err := rec.Record(context.Background(), Event{
		Time: time.Now(), Source: SourceChat, Kind: KindMessage,
		Payload: long, Detail: strings.Repeat("y", MaxDetailRunes+100),
		ChatID: "42", Outcome: OutcomeAnswered,
	})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	set, err := rec.Read(context.Background(), Query{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	got := set.Events[0]
	if n := len([]rune(got.Payload)); n != MaxPayloadRunes+1 {
		t.Errorf("the payload was kept at %d runes, want the bound plus an ellipsis", n)
	}
	if n := len([]rune(got.Detail)); n != MaxDetailRunes+1 {
		t.Errorf("the detail was kept at %d runes, want the bound plus an ellipsis", n)
	}
}

func TestRecord_RefusesAnEventItCouldNotExplain(t *testing.T) {
	rec := newTestRecorder(t, nil, Policy{})
	err := rec.Record(context.Background(), Event{Source: SourceChat, Kind: KindMessage})
	if err == nil {
		t.Fatal("an event with no chat and no outcome was recorded")
	}
	// The line is written anyway: an operator watching the process should see
	// what arrived even when the durable record refuses it.
	_ = err
}

func TestRecord_KeepsTheWindowAndTheCount(t *testing.T) {
	now := time.Now().UTC()
	store, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rec, err := NewRecorder(store, SourceChat, nil, Policy{RetainDays: 10, MaxRecords: 2})
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	// A clock the test moves, so the window is exercised without waiting.
	clock := now
	rec.now = func() time.Time { return clock }

	old := Event{Time: now.AddDate(0, 0, -30), Source: SourceChat, Kind: KindMessage, ChatID: "42", Outcome: OutcomeAnswered, Payload: "old"}
	if err := rec.Record(context.Background(), old); err != nil {
		t.Fatalf("Record: %v", err)
	}
	for i := 0; i < 3; i++ {
		e := Event{Time: now.Add(-time.Duration(i) * time.Second), Source: SourceChat, Kind: KindMessage,
			ChatID: "42", Outcome: OutcomeAnswered, Payload: string(rune('a' + i))}
		if err := rec.Record(context.Background(), e); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}

	set, err := rec.Read(context.Background(), Query{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(set.Events) != 2 {
		t.Fatalf("the record holds %d event(s), want the bound of 2", len(set.Events))
	}
	if set.Dropped != 2 {
		t.Errorf("dropped = %d, want 2 (the stale one and the one past the bound)", set.Dropped)
	}
	// The count survives in the document: the log line that first reported it is
	// long rotated away by the time anyone asks.
	data, err := store.LoadState(RecordFileName)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if !strings.Contains(string(data), `"dropped": 2`) {
		t.Errorf("the document does not carry the pruned count: %s", data)
	}
	for _, e := range set.Events {
		if e.Payload == "old" {
			t.Error("a record thirty days old survived a ten day window")
		}
	}
	if !set.Events[0].Time.After(set.Events[1].Time) {
		t.Error("the record is not newest first")
	}
	// The bound keeps the newest records and lets the superseded ones go: a
	// reader asking "what did this chat ask" wants the last thing asked.
	kept := map[string]bool{}
	for _, e := range set.Events {
		kept[e.Payload] = true
	}
	if !kept["a"] || !kept["b"] {
		t.Errorf("the bound kept %v, want the two newest records", kept)
	}
	// The order the document is written in is the order the bound cuts, so the
	// document itself has to be newest first and not merely read back that way.
	var doc record
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("unmarshalling the document: %v", err)
	}
	if len(doc.Events) != 2 {
		t.Fatalf("the document holds %d record(s), want the bound of 2", len(doc.Events))
	}
	if !doc.Events[0].Time.After(doc.Events[1].Time) {
		t.Error("the document is not newest first, so the bound would keep the oldest records")
	}
}

func TestRecord_WritesTheTimeInOneZone(t *testing.T) {
	// Every record is placed in UTC, because the record is read weeks later by a
	// reader that knows nothing of the zone the chat surface ran in. A document
	// mixing offsets is a document whose window cannot be checked.
	store, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rec, err := NewRecorder(store, SourceChat, nil, Policy{})
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	ahead := time.FixedZone("ahead", 10*60*60)
	stamped := time.Now().In(ahead)
	e := Event{Time: stamped, Source: SourceChat, Kind: KindMessage, ChatID: "42",
		Outcome: OutcomeAnswered, Payload: "hola"}
	if err := rec.Record(context.Background(), e); err != nil {
		t.Fatalf("Record: %v", err)
	}

	data, err := store.LoadState(RecordFileName)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if !strings.Contains(string(data), "Z\"") {
		t.Errorf("the document does not carry the time in UTC: %s", data)
	}
	if strings.Contains(string(data), "+10:00") {
		t.Errorf("the document carries the writing zone: %s", data)
	}

	set, err := rec.Read(context.Background(), Query{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	got := set.Events[0].Time
	if !got.Equal(stamped.UTC()) {
		t.Errorf("read back %s, want the instant %s", got.UTC(), stamped.UTC())
	}
	if got.Location() != time.UTC {
		t.Errorf("the record came back in %s, want UTC", got.Location())
	}
}

func TestRecord_DropsWhatTheWindowNoLongerKeeps(t *testing.T) {
	clock := time.Now().UTC()
	store, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rec, err := NewRecorder(store, SourceChat, nil, Policy{RetainDays: 5})
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	rec.now = func() time.Time { return clock }

	stale := Event{Time: clock.AddDate(0, 0, -40), Source: SourceChat, Kind: KindMessage, ChatID: "42", Outcome: OutcomeAnswered}
	if err := rec.Record(context.Background(), stale); err != nil {
		t.Fatalf("Record: %v", err)
	}
	fresh := Event{Time: clock, Source: SourceChat, Kind: KindMessage, ChatID: "42", Outcome: OutcomeAnswered}
	if err := rec.Record(context.Background(), fresh); err != nil {
		t.Fatalf("Record: %v", err)
	}

	set, err := rec.Read(context.Background(), Query{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(set.Events) != 1 || !set.Events[0].Time.Equal(clock) {
		t.Fatalf("the record holds %+v, want only the fresh one", set.Events)
	}
	if set.Dropped != 1 {
		t.Errorf("dropped = %d, want the one the window let go of", set.Dropped)
	}
}

func TestRead_FiltersByChatPersonOutcomeAndWindow(t *testing.T) {
	now := time.Now()
	rec := newTestRecorder(t, nil, Policy{})
	records := []Event{
		{Time: now.Add(-3 * time.Hour), Source: SourceChat, Kind: KindMessage, ChatID: "1", UserID: "10", Outcome: OutcomeStarted, Payload: "first"},
		{Time: now.Add(-2 * time.Hour), Source: SourceChat, Kind: KindMessage, ChatID: "2", UserID: "20", Outcome: OutcomeRefused, Payload: "second"},
		{Time: now.Add(-1 * time.Hour), Source: SourceChat, Kind: KindMessage, ChatID: "1", UserID: "10", Outcome: OutcomeUnhandled, Payload: "third"},
	}
	for _, e := range records {
		if err := rec.Record(context.Background(), e); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}

	cases := []struct {
		name  string
		q     Query
		want  []string
		wantD int
	}{
		{"everything", Query{}, []string{"third", "second", "first"}, 0},
		{"one chat", Query{ChatID: "1"}, []string{"third", "first"}, 0},
		{"one person", Query{UserID: "20"}, []string{"second"}, 0},
		{"one outcome", Query{Outcome: OutcomeUnhandled}, []string{"third"}, 0},
		{"a window that keeps only the newest", Query{Since: now.Add(-90 * time.Minute)}, []string{"third"}, 2},
		{"an until that keeps only the older", Query{Until: now.Add(-90 * time.Minute)}, []string{"second", "first"}, 1},
		{"a limit", Query{Limit: 1}, []string{"third"}, 2},
		{"a chat and an outcome that do not meet", Query{ChatID: "2", Outcome: OutcomeStarted}, nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			set, err := rec.Read(context.Background(), tc.q)
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			var got []string
			for _, e := range set.Events {
				got = append(got, e.Payload)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("read %v, want %v", got, tc.want)
			}
			if set.Dropped != tc.wantD {
				t.Errorf("dropped = %d, want %d", set.Dropped, tc.wantD)
			}
		})
	}
}

func TestRead_OnANewsroomThatNeverHeardOfTelegram(t *testing.T) {
	rec := newTestRecorder(t, nil, Policy{})
	set, err := rec.Read(context.Background(), Query{})
	if err != nil {
		t.Fatalf("Read on an empty workspace: %v", err)
	}
	if len(set.Events) != 0 {
		t.Errorf("read %d event(s) from a newsroom with no record", len(set.Events))
	}
	if set.Source != SourceChat {
		t.Errorf("source = %q, want %q", set.Source, SourceChat)
	}
}

func TestRead_RefusesARecordWrittenBySomethingElse(t *testing.T) {
	store, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	// A document that is not this package's record: a version from the future,
	// or another transport's file. Reading it silently would report an empty
	// history for a record that is in fact there.
	future := []byte(`{"version":99,"source":"telegram-chat","events":[]}`)
	other := []byte(`{"version":1,"source":"something-else","events":[]}`)
	broken := []byte(`not json`)
	for name, data := range map[string][]byte{"a future version": future, "another transport": other, "unreadable": broken} {
		t.Run(name, func(t *testing.T) {
			if _, err := store.SaveState(RecordFileName, data); err != nil {
				t.Fatalf("SaveState: %v", err)
			}
			rec, err := NewRecorder(store, SourceChat, nil, Policy{})
			if err != nil {
				t.Fatalf("NewRecorder: %v", err)
			}
			if _, err := rec.Read(context.Background(), Query{}); err == nil {
				t.Error("a record this newsroom cannot read was read as an empty history")
			}
			if err := rec.Record(context.Background(), Event{Time: time.Now(), Source: SourceChat, Kind: KindMessage, ChatID: "42", Outcome: OutcomeAnswered}); err == nil {
				t.Error("a record this newsroom cannot read was overwritten without a word")
			}
		})
	}
}

func TestRecord_SurvivesTwoGoroutinesAskingAtOnce(t *testing.T) {
	rec := newTestRecorder(t, nil, Policy{})
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			e := Event{Time: time.Now(), Source: SourceChat, Kind: KindMessage, ChatID: "42",
				Outcome: OutcomeAnswered, Payload: string(rune('a' + i))}
			if err := rec.Record(context.Background(), e); err != nil {
				t.Errorf("Record: %v", err)
			}
		}(i)
	}
	wg.Wait()
	set, err := rec.Read(context.Background(), Query{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(set.Events) != 12 {
		t.Errorf("the record holds %d event(s) after 12 concurrent writes, want 12: a record that loses writes is worse than none", len(set.Events))
	}
}

func TestRecord_NeverWritesTheBotToken(t *testing.T) {
	// A configured secret value is handed to the recorder rather than to the
	// store, because the store's pass would replace it wherever it appeared —
	// including the chat id, which is a routing key and not a credential. The
	// recorder replaces it in what a person typed, which is the layer that
	// catches a token no pattern recognises: "use SEKRET-TOKEN-VALUE please" has
	// no key=value shape for run.RedactSecrets to see.
	store, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rec, err := NewRecorder(store, SourceChat, nil, Policy{})
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	rec.WithSecrets("SEKRET-TOKEN-VALUE")
	if err := rec.Record(context.Background(), Event{
		Time: time.Now(), Source: SourceChat, Kind: KindMessage,
		Payload: "use SEKRET-TOKEN-VALUE please", ChatID: "42", Outcome: OutcomeAnswered,
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	data, err := store.LoadState(RecordFileName)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if strings.Contains(string(data), "SEKRET-TOKEN-VALUE") {
		t.Errorf("the bot token reached the record file: %s", data)
	}
	if !strings.Contains(string(data), "use ") {
		t.Errorf("the record lost the question with the token: %s", data)
	}
}

func TestRecord_KeepsTheChatItIsAbout(t *testing.T) {
	// The chat id of a surface whose own chat is the configured notify.chat_id is
	// a configured secret value by the config's own marking. The record is a list
	// of who asked, so that id has to survive: a record that redacted the person
	// asking would answer nobody's question but its own.
	store, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rec, err := NewRecorder(store, SourceChat, nil, Policy{})
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	rec.WithSecrets("191239431", "sk-live-abcdef")
	if err := rec.Record(context.Background(), Event{
		Time: time.Now(), Source: SourceChat, Kind: KindMessage,
		Payload: "/new dolphins", ChatID: "191239431", UserID: "191239431",
		Outcome: OutcomeStarted, Detail: "run started",
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	set, err := rec.Read(context.Background(), Query{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(set.Events) != 1 {
		t.Fatalf("the record holds %d event(s), want 1", len(set.Events))
	}
	got := set.Events[0]
	if got.ChatID != "191239431" || got.UserID != "191239431" {
		t.Errorf("the record redacted who asked: chat %q user %q", got.ChatID, got.UserID)
	}
	if got.Payload != "/new dolphins" {
		t.Errorf("payload = %q, want the question as typed", got.Payload)
	}
}

func TestRecord_RedactsAConfiguredValueInTheDetailToo(t *testing.T) {
	// A refusal quotes the error that caused it, and an error can carry a value
	// from a URL or a header. The detail is as good as typed by a person, so it
	// gets the same pass as the question.
	store, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rec, err := NewRecorder(store, SourceChat, nil, Policy{})
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	rec.WithSecrets("SEKRET-TOKEN-VALUE")
	if err := rec.Record(context.Background(), Event{
		Time: time.Now(), Source: SourceChat, Kind: KindMessage,
		Payload: "/status", ChatID: "42", Outcome: OutcomeRefused,
		Detail: "the run could not be read: SEKRET-TOKEN-VALUE",
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	set, err := rec.Read(context.Background(), Query{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(set.Events) != 1 {
		t.Fatalf("the record holds %d event(s), want 1", len(set.Events))
	}
	if strings.Contains(set.Events[0].Detail, "SEKRET-TOKEN-VALUE") {
		t.Errorf("a configured secret reached the detail: %q", set.Events[0].Detail)
	}
	if set.Events[0].Redacted != 1 {
		t.Errorf("redacted = %d, want the one replacement the detail held", set.Events[0].Redacted)
	}
}

func TestRecorder_Sanitizer_AnswersWithThePolicyItRedactsWith(t *testing.T) {
	// A reader prints what the record holds, so it needs the policy the writer
	// used rather than a rule of its own. A recorder that was never given values
	// still answers with a redactor: the pattern detectors, which is what the
	// writer falls back to as well.
	store, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rec, err := NewRecorder(store, SourceChat, nil, Policy{})
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	plain, n := rec.Sanitizer().Sanitize("hola token=abcd1234Efggh5678")
	if n != 1 || strings.Contains(plain, "abcd1234Efggh5678") {
		t.Errorf("a recorder with no values redacted %q (%d replacement(s)), want the shape caught", plain, n)
	}
	// A value nobody named is not a credential by shape, so a recorder that was
	// never told it leaves it alone: this is exactly the case WithSecrets is for.
	untouched, n := rec.Sanitizer().Sanitize("use SEKRET-TOKEN-VALUE please")
	if n != 0 || untouched != "use SEKRET-TOKEN-VALUE please" {
		t.Errorf("Sanitize = %q (%d replacement(s)), want it untouched", untouched, n)
	}

	rec.WithSecrets("SEKRET-TOKEN-VALUE")
	out, n := rec.Sanitizer().Sanitize("use SEKRET-TOKEN-VALUE please")
	if n != 1 {
		t.Errorf("Sanitizer replaced %d thing(s), want the one value", n)
	}
	if strings.Contains(out, "SEKRET-TOKEN-VALUE") {
		t.Errorf("a configured value survived the policy the recorder redacts with: %q", out)
	}
	if !strings.Contains(out, "use ") {
		t.Errorf("the policy took more than the value: %q", out)
	}
}

func TestQuote_KeepsAKeyValueLineReadable(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", `""`},
		{"42", "42"},
		{"a b", `"a b"`},
		{"say \"hi\"", `"say \"hi\""`},
		{"one\ntwo", `"one\ntwo"`},
		{"plain", "plain"},
	}
	for _, tc := range cases {
		if got := quote(tc.in); got != tc.want {
			t.Errorf("quote(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestClamp_CutsOnARuneBoundary(t *testing.T) {
	// A message in Spanish or Japanese cut mid-rune would put invalid UTF-8 in
	// the record, and a record that will not decode is not a record.
	got := clamp(strings.Repeat("é", 10), 4)
	if len([]rune(got)) != 5 {
		t.Errorf("clamp kept %d runes, want 4 plus an ellipsis", len([]rune(got)))
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("clamped text = %q, want an ellipsis at the cut", got)
	}
	if clamp("short", 10) != "short" {
		t.Error("clamp shortened text that fits")
	}
}

func TestRecordFileName_IsInTheWorkspaceStateDirectory(t *testing.T) {
	store, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rec, err := NewRecorder(store, SourceChat, nil, Policy{})
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	if err := rec.Record(context.Background(), Event{Time: time.Now(), Source: SourceChat, Kind: KindMessage, ChatID: "42", Outcome: OutcomeAnswered}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	// The record is a workspace state file, so it is where every other piece of
	// newsroom-owned state is: permissioned, inside the root, and found by the
	// same reader.
	path := filepath.Join(store.StateDir(), RecordFileName)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("the record was not written to %s: %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("the record is mode %o, want 0600", perm)
	}
	data, err := store.LoadState(RecordFileName)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	var doc struct {
		Version int     `json:"version"`
		Source  string  `json:"source"`
		Events  []Event `json:"events"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("the record does not decode: %v", err)
	}
	if doc.Version != recordSchemaVersion || doc.Source != SourceChat || len(doc.Events) != 1 {
		t.Errorf("the record holds %+v", doc)
	}
	if errors.Is(err, workspace.ErrStateNotFound) {
		t.Error("the record is reported missing")
	}
}
