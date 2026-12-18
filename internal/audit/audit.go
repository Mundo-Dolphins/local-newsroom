// Package audit records what the newsroom was asked over Telegram and what it
// answered (issue #253).
//
// A run leaves a manifest. The conversation that produced it leaves nothing at
// all: after the fact an operator can read that a run exists and what state it
// reached, but not who asked for it, from which chat, with which command, or
// what the newsroom said back. A finished run with no record of the request is
// a run that cannot be explained to anybody who was not in the room.
//
// Two sinks, because one is not enough:
//
//   - a **log line**, one per update, greppable and free of secrets, for the
//     operator watching the process;
//   - a **durable record** in the workspace, which survives log rotation, for
//     the question asked a week later.
//
// # Why the record is not a table
//
// The workspace is the newsroom's own store for everything that belongs to no
// single run, it is already open wherever a Telegram surface runs, and its
// writes are atomic, permissioned 0600 and **sanitized fail-closed**: a payload
// that still contains a configured secret after sanitization is refused rather
// than written. A SQLite table in the corpus archive would have meant the
// conversation depended on `archive.db_path` being configured and on a corpus
// existing — a newsroom that never archives would record nothing.
//
// # What is recorded and what is not
//
// The message text **is** the question, so it is recorded, after redaction.
// The bot token, a webhook secret and the contents of profile secrets never are:
// the recorder redacts by pattern before writing and the workspace store redacts
// the exact configured values on the way out, and refuses the write if anything
// is left.
package audit

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Outcome is what the newsroom did with an inbound update.
//
// The set is closed and every recorded update carries exactly one. An update
// with no outcome is an update the reader cannot explain, which is the whole
// thing this record is for.
type Outcome string

const (
	// OutcomeStarted means the update started a run. It is the only outcome
	// that costs model time, so it is the one an operator counts.
	OutcomeStarted Outcome = "started"

	// OutcomeAnswered means the newsroom answered the update and acted on
	// nothing that costs a run: a read, an approval, a cancellation.
	OutcomeAnswered Outcome = "answered"

	// OutcomeRefused means the newsroom declined the update and said why: an
	// unbound chat, an argument it could not read, a run that is not this
	// chat's.
	OutcomeRefused Outcome = "refused"

	// OutcomeUnhandled means no route handled the update at all. This is the
	// outcome worth looking at: a command the newsroom does not know is either
	// a typo or a command somebody expected to exist.
	OutcomeUnhandled Outcome = "unhandled"
)

// AllOutcomes lists every valid outcome, in the order a reader expects them.
var AllOutcomes = []Outcome{OutcomeStarted, OutcomeAnswered, OutcomeRefused, OutcomeUnhandled}

// Valid reports whether o is one of AllOutcomes.
func (o Outcome) Valid() bool {
	for _, v := range AllOutcomes {
		if v == o {
			return true
		}
	}
	return false
}

// SourceChat names the transport the recorded updates arrived on: the
// long-polling chat surface of #251.
//
// # Why only that surface is recorded
//
// A record answers "who asked, from which chat, about which run, and what was
// the answer". The chat surface is the only transport that can: it receives a
// full update, with the conversation and the person in it.
//
// The review surface of #250 answers button presses over HTTP, and its request
// body is a bare signed token — no chat and no user behind it. A press from
// there could be written down only as an event that names nobody, and a history
// full of events that name nobody is not a history. Those presses are already
// attributable in the place that matters: an approval carries its method and
// note on the run it decided (publication.ApprovalMethodTelegram).
//
// A second surface that does carry a chat gets its own constant and its own
// record file, because two processes writing one file lose half of each other's
// records.
const SourceChat = "telegram-chat"

// RecordFileName is the workspace state file the record is kept in.
const RecordFileName = "telegram-chat.json"

// Kind is what an update carried.
type Kind string

const (
	// KindMessage is a chat message.
	KindMessage Kind = "message"

	// KindCallback is a button press.
	KindCallback Kind = "callback"
)

// Limits on the recorded fields.
//
// The record is read on a terminal and grepped in a log, so a field that could
// grow to the size of an article would defeat both. The message text is the one
// field that is genuinely unbounded, and it is the one that is clamped.
const (
	// MaxPayloadRunes bounds the recorded message text.
	MaxPayloadRunes = 500

	// MaxDetailRunes bounds the one-line summary of what happened.
	MaxDetailRunes = 200
)

// Event is one inbound update the newsroom acted on.
//
// It is written once, when the update has been answered, and read back by the
// command that answers "what did this chat ask, and what happened".
type Event struct {
	// Time is when the update arrived, in the newsroom's local zone.
	Time time.Time `json:"time"`

	// Source names the transport it arrived on (SourceChat).
	Source string `json:"source"`

	// UpdateID is Telegram's sequence number for the update (0 for a press the
	// endpoint answered over HTTP, which has no poll offset).
	UpdateID int64 `json:"update_id,omitempty"`

	// Kind is whether the update carried a message or a button press.
	Kind Kind `json:"kind"`

	// Command is the command the update asked for, as it was typed: a leading
	// slash, lowercased ("/new"). It is empty for free text, which is not a
	// command, and for a button press, which has no command.
	Command string `json:"command,omitempty"`

	// Payload is the message text or the callback data, after redaction.
	//
	// The text is recorded because it *is* the question. A callback carries a
	// signed token, and the token is recorded too: it is not a credential, it is
	// an HMAC over a run id keyed with the bot token, and reading one tells a
	// reader which button was pressed and nothing about the key.
	Payload string `json:"payload,omitempty"`

	// ChatID is the conversation the update arrived in.
	ChatID string `json:"chat_id"`

	// UserID is who sent it ("" when the transport did not say).
	UserID string `json:"user_id,omitempty"`

	// Profile is the author layer the chat resolved to ("" when the chat is not
	// bound, which is itself worth recording).
	Profile string `json:"profile,omitempty"`

	// RunID is the run the update maps to, once the newsroom knows it.
	RunID string `json:"run_id,omitempty"`

	// Outcome is what the newsroom did.
	Outcome Outcome `json:"outcome"`

	// Detail is one line: what was answered, or why it was refused.
	Detail string `json:"detail,omitempty"`

	// Redacted counts the secrets removed from Payload. A count above zero means
	// somebody typed something that looked like a credential; the value itself is
	// nowhere in this record.
	Redacted int `json:"redacted,omitempty"`
}

// Validate checks the fields a reader relies on.
//
// It is deliberately narrow: an event with no source, no chat and no outcome is
// a record that cannot be filtered or explained, and writing one would put a
// row in the store that the read path has to explain away.
func (e Event) Validate() error {
	var errs []error
	if e.Source != SourceChat {
		errs = append(errs, fmt.Errorf("audit: unknown source %q", e.Source))
	}
	if e.Kind != KindMessage && e.Kind != KindCallback {
		errs = append(errs, fmt.Errorf("audit: unknown update kind %q", e.Kind))
	}
	if strings.TrimSpace(e.ChatID) == "" {
		errs = append(errs, errors.New("audit: an event with no chat_id records nobody asking"))
	}
	if !e.Outcome.Valid() {
		errs = append(errs, fmt.Errorf("audit: unknown outcome %q", e.Outcome))
	}
	if e.Time.IsZero() {
		errs = append(errs, errors.New("audit: an event with no time cannot be placed in a window"))
	}
	return errors.Join(errs...)
}

// Query filters a read of the record.
type Query struct {
	// Source limits the read to one transport ("" for every transport).
	Source string
	// ChatID limits the read to one conversation ("" for every chat).
	ChatID string
	// UserID limits the read to one person ("" for everybody).
	UserID string
	// Outcome limits the read to one outcome ("" for every outcome).
	Outcome Outcome
	// Since drops records older than this instant.
	Since time.Time
	// Until drops records at or after this instant.
	Until time.Time
	// Limit bounds the number of records returned, newest first. Zero means
	// every record the window holds.
	Limit int
}

// RecordSet is one source's retained records, newest first.
type RecordSet struct {
	// Source is the transport the records came from.
	Source string
	// Events are the retained records, newest first.
	Events []Event
	// Dropped counts the records the retention window removed. It is reported so
	// a reader who sees a gap knows the record was pruned and not never written.
	Dropped int
}
