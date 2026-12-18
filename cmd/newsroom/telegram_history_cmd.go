package main

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Mundo-Dolphins/local-newsroom/internal/audit"
	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// telegramHistoryCmd is "newsroom telegram history": what the bound chats asked
// the newsroom, and what it answered (issue #253).
//
// It reads the record the chat surface keeps. The runs are already readable with
// newsroom runs; what was not readable anywhere was the conversation that
// produced them, which is the half an operator needs when somebody asks why a
// run exists.
var telegramHistoryCmd = &cobra.Command{
	Use:   "history",
	Short: "Read the record of what the bound Telegram chats asked",
	Long: `Read the record of what the bound Telegram chats asked, and what happened.

  newsroom telegram history                 the last 7 days
  newsroom telegram history --days 30       the last 30 days
  newsroom telegram history --chat 191239431
  newsroom telegram history --outcome unhandled

Every command and every button press the chat surface acted on is recorded:
which chat, which person, what they asked, which run it maps to and what the
newsroom answered. An update that matched no route is recorded as unhandled
rather than dropped, so a command somebody expected to exist leaves a trace.

The record lives in the workspace, under state/, and it survives log rotation.
It is bounded by telegram.audit_retain_days and telegram.audit_max_records; the
summary at the end says how many records the window dropped, so a gap in the
list is a record that was pruned and not one that was never written.

Message text is recorded because it is the question. Anything that looks like a
credential inside it is replaced before the record is written, and so is any
configured secret value appearing verbatim — the bot token among them. What is
not replaced is the chat and the user, which name who asked and are routing keys
rather than credentials.`,
	RunE: doTelegramHistory,
}

// historyFlags are the history command's flags.
var historyFlags telegramHistoryFlags

type telegramHistoryFlags struct {
	workspace string
	root      string
	days      int
	chat      string
	user      string
	outcome   string
	limit     int
}

func init() {
	f := telegramHistoryCmd.Flags()
	f.StringVar(&historyFlags.workspace, "workspace", "default", "workspace name whose record is read")
	f.StringVar(&historyFlags.root, "workspace-root", ".newsroom", "workspace root directory")
	f.IntVar(&historyFlags.days, "days", defaultHistoryDays, "how many days back to read")
	f.StringVar(&historyFlags.chat, "chat", "", "read only this chat")
	f.StringVar(&historyFlags.user, "user", "", "read only this person")
	f.StringVar(&historyFlags.outcome, "outcome", "", "read only records with this outcome (started, answered, refused, unhandled)")
	f.IntVar(&historyFlags.limit, "limit", 0, "read at most this many records, newest first (0 reads every record in the window)")
	telegramCmd.AddCommand(telegramHistoryCmd)
}

// defaultHistoryDays is how far back "the history" reaches when nothing was
// named. It is a week rather than the whole retention window because the question
// behind the command is usually recent, and because printing a quarter of a busy
// group's conversation is not a readable answer.
const defaultHistoryDays = 7

// doTelegramHistory reads and prints the conversation record.
func doTelegramHistory(cmd *cobra.Command, _ []string) error {
	outcome := audit.Outcome(strings.TrimSpace(historyFlags.outcome))
	if historyFlags.outcome != "" && !outcome.Valid() {
		return fmt.Errorf("telegram history: %q is not an outcome; expected one of started, answered, refused, unhandled", historyFlags.outcome)
	}
	if historyFlags.days < 0 {
		return fmt.Errorf("telegram history: --days cannot be negative, got %d", historyFlags.days)
	}

	rec, err := historyRecorder(cmd)
	if err != nil {
		return err
	}

	q := audit.Query{
		Source:  audit.SourceChat,
		ChatID:  historyFlags.chat,
		UserID:  historyFlags.user,
		Outcome: outcome,
		Since:   time.Now().AddDate(0, 0, -historyFlags.days),
		Limit:   historyFlags.limit,
	}
	set, err := rec.Read(cmd.Context(), q)
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	if len(set.Events) == 0 {
		// Said as a fact rather than as an empty table: "nothing was asked" and
		// "the record could not be read" look the same on a terminal otherwise.
		_, _ = fmt.Fprintf(out, "newsroom telegram history: nothing recorded in the last %d day(s)\n", historyFlags.days)
		return nil
	}
	for _, e := range set.Events {
		// Redacted again on the way out. The newsroom redacted the question where
		// it was written, and a record this newsroom did not write — a file an
		// operator edited by hand, or one an older build left behind — is not a
		// record this newsroom can vouch for. The routing keys are printed as
		// they are: they name who asked, and they are not credentials.
		question, _ := rec.Sanitizer().Sanitize(asked(e))
		whatHappened, _ := rec.Sanitizer().Sanitize(happened(e))
		_, _ = fmt.Fprintf(out, "%s  chat %s  user %s  %s  %s\n",
			e.Time.Format(time.RFC3339), e.ChatID, orDash(e.UserID), question, whatHappened)
	}
	_, _ = fmt.Fprintf(out, "newsroom telegram history: %d record(s) in the last %d day(s)", len(set.Events), historyFlags.days)
	if set.Dropped > 0 {
		_, _ = fmt.Fprintf(out, ", %d not shown (outside the window or past --limit)", set.Dropped)
	}
	_, _ = fmt.Fprintln(out)
	if set.Dropped > 0 {
		_, _ = fmt.Fprintf(out, "the record keeps %d day(s) and %d record(s); older ones were pruned\n", rec.RetainDays(), rec.MaxRecords())
	}
	return nil
}

// historyRecorder opens the workspace and builds the reader.
//
// The store is a plain one, exactly as the writer's is: the record is a list of
// who asked, and a chat id is a routing key rather than a credential, so a store
// that replaced every configured secret value wherever it appeared would redact
// the field the record exists to keep. What the record carries that a person
// typed is redacted by the recorder and again where it is printed.
func historyRecorder(cmd *cobra.Command) (*audit.Recorder, error) {
	root, err := filepath.Abs(historyFlags.root)
	if err != nil {
		return nil, fmt.Errorf("resolving workspace root: %w", err)
	}
	store, err := workspace.NewStore(root)
	if err != nil {
		return nil, fmt.Errorf("creating workspace store: %w", err)
	}
	days, _, err := appConfig.Resolve(config.SettingTelegramAuditRetainDays, config.Override{})
	if err != nil {
		return nil, err
	}
	maxRecords, _, err := appConfig.Resolve(config.SettingTelegramAuditMaxRecords, config.Override{})
	if err != nil {
		return nil, err
	}
	rec, err := audit.NewRecorder(store, audit.SourceChat, nil, audit.Policy{
		RetainDays: numberOr(days, audit.DefaultRetainDays, "telegram.audit_retain_days"),
		MaxRecords: numberOr(maxRecords, audit.DefaultMaxRecords, "telegram.audit_max_records"),
	})
	if err != nil {
		return nil, err
	}
	rec.WithSecrets(appConfig.SecretValues(nil)...)
	return rec, nil
}

// numberOr parses a setting that bounds the record, falling back to the
// built-in bound when the newsroom never set one.
//
// Zero is the configuration's way of saying "not configured", so it is the
// default rather than a bound of nothing: a record kept for zero days is a
// record that is never read.
func numberOr(raw string, fallback int, name string) int {
	if strings.TrimSpace(raw) == "" {
		return fallback
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

// asked names what the record says was asked.
func asked(e audit.Event) string {
	if e.Command != "" {
		return e.Command
	}
	if e.Payload == "" {
		return "(empty)"
	}
	// The payload is the question, so it is shown — clipped, because a message
	// can be long and this is a list.
	const show = 60
	r := []rune(e.Payload)
	if len(r) > show {
		return string(r[:show]) + "…"
	}
	return string(r)
}

// happened summarises the outcome and the run it maps to.
func happened(e audit.Event) string {
	s := string(e.Outcome)
	if e.RunID != "" {
		s += " run " + e.RunID
	}
	if e.Detail != "" {
		s += " — " + e.Detail
	}
	return s
}
