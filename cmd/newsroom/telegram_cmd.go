package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/archive"
	"github.com/Mundo-Dolphins/local-newsroom/internal/audit"
	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/telegram"
	telegramfactory "github.com/Mundo-Dolphins/local-newsroom/internal/telegram/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// telegramCmd is the "newsroom telegram" command: the chat surface (issue #251).
//
// It is a companion to the review surface of #250 rather than a second
// notification path. #250 pushes a message when a run finishes and answers its
// buttons; this listens for what the operator asks. Both share one bot
// credential and one rule: the newsroom reads and decides, and it never
// publishes.
var telegramCmd = &cobra.Command{
	Use:   "telegram",
	Short: "Run the Telegram chat surface (ask for an article or a thread)",
	Long: `Run the Telegram chat surface.

The newsroom listens for messages from the chats bound in the configuration
and answers them: ask for an article or a thread, read a run's state, follow
it while it runs, approve or reject it, retry a stage, cancel it.

  newsroom telegram              Listen for bound chats until interrupted
  newsroom telegram --dry-run    Answer each bound chat once and list the table

A chat resolves to one profile, so the voice, the curated examples and the
recipes a run uses are the ones that author layer wrote. A chat with no row is
refused and told what it would need, and it never falls back to the
newsroom's own default profile.

A run starts only from an explicit command or a confirmed button. Free text is
never a topic on its own, so a message that arrives minutes into a run costs
nothing.

Every command and every button press is recorded: which chat, which person, what
they asked, which run it maps to and what the newsroom answered. An update that
matches no route is recorded as unhandled rather than dropped. The record lives
in the workspace and survives log rotation, bounded by telegram.audit_retain_days
and telegram.audit_max_records:

  newsroom telegram history [--days N] [--chat ID] [--outcome unhandled]

  /new <topic>            start a run on a topic
  /recipe <id> key=value  start a run on a recipe
  /suggest <topic>        what a recipe would ask for, without spending a run
  /runs                   the recent runs of this profile
  /status [run]           read one run
  /follow [run]           watch one run, editing one message as it moves
  /approve [run]          mark one run approved
  /reject [run]           withdraw every approval a run holds
  /retry <stage> [run]    re-run one stage
  /cancel [run]           stop the run in flight
  /profiles  /recipes  /help

The newsroom does not publish. Approving a run marks it approved; another
service reads the approved artifact from this newsroom's API and publishes it
with its own checks.

The bot credential is the one the review surface already uses, and notify.enabled
is the switch that turns Telegram on for both of them. The credential is an
environment reference and never a literal:

  notify:
    enabled: true
    bot_token: {env: NEWSROOM_TELEGRAM_BOT_TOKEN}

  telegram:
    poll_timeout: 25
    bindings:
      - chat_id: "191239431"
        profile: mundodolphins
        default_format: article

This command long polls, which means it and a webhook cannot both receive this
bot's updates: Telegram delivers each update to exactly one place. A newsroom
that registered a webhook for the review surface must remove it to use the
chat, and this command says so instead of sitting there answering nothing.`,
	RunE: doTelegram,
}

// tgFlags are the telegram command's flags.
var tgFlags telegramFlags

type telegramFlags struct {
	workspace string
	root      string
	dryRun    bool
}

func init() {
	f := telegramCmd.Flags()
	f.StringVar(&tgFlags.workspace, "workspace", "default", "workspace name the runs started from a chat belong to")
	f.StringVar(&tgFlags.root, "workspace-root", ".newsroom", "workspace root directory")
	f.BoolVar(&tgFlags.dryRun, "dry-run", false, "answer one message per bound chat and list the bindings, without listening or starting a run")
	rootCmd.AddCommand(telegramCmd)
}

// doTelegram listens for bound chats until a shutdown signal.
func doTelegram(cmd *cobra.Command, _ []string) error {
	settings, err := telegramfactory.FromConfig(appConfig, nil)
	if err != nil {
		return err
	}
	bot, table, err := telegramfactory.Build(settings)
	if err != nil {
		// Build's refusals already carry the fix: an error that names the key to
		// set is worth more than one that says the surface could not start.
		return err
	}
	if table.Len() == 0 {
		// Refused before the banner is printed: "listening for 0 bound chats" is
		// true, and reading it as a running newsroom is exactly wrong.
		return fmt.Errorf("telegram: %s", settings.Hint())
	}

	if tgFlags.dryRun {
		return dryRunTelegram(cmd, bot, table)
	}

	a, err := app.New(app.Options{
		Config:        appConfig,
		WorkspaceRoot: tgFlags.root,
		WorkspaceName: tgFlags.workspace,
	})
	if err != nil {
		return err
	}

	// One session drives the chat and the publication cycles it starts, so
	// shutdown waits for the cycles this command owns — the same arrangement
	// newsroom serve uses.
	session := &tuiApp{App: a}

	// The record of what this surface is asked (issue #253). It gets a store of
	// its own rather than the app's, because the app's store carries the
	// configured secret values as exact sanitizer values and the record is a list
	// of who asked: a chat id is a routing key, and a store that replaced every
	// configured value wherever it appeared would redact the one field the record
	// exists to keep. The values that do matter are handed to the recorder, which
	// replaces them in the two fields that carry what a person typed.
	logf := func(format string, args ...any) { telegramLogf(cmd, format, args...) }
	recordStore, err := workspace.NewStore(tgFlags.root)
	if err != nil {
		return err
	}
	recorder, err := audit.NewRecorder(recordStore, audit.SourceChat, logf, audit.Policy{
		RetainDays: settings.AuditRetainDays,
		MaxRecords: settings.AuditMaxRecords,
	})
	if err != nil {
		return err
	}
	recorder.WithSecrets(appConfig.SecretValues(nil)...)

	material, closeMaterial, err := chatMaterial(logf)
	if err != nil {
		return err
	}
	defer closeMaterial()

	chat, err := telegram.NewChat(telegram.Config{
		Table:       table,
		Service:     session,
		Publisher:   newChatPublication(session),
		Bot:         bot,
		Logf:        logf,
		Recorder:    recorder,
		Material:    material,
		FlowTimeout: settings.FlowTimeout,
	})
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// What the newsroom is going to say about listening comes from the surface
	// itself, through Logf, and only once it has checked how the bot delivers:
	// a banner printed before that check would claim a newsroom that then stops.
	// What is printed here is a fact about the configuration, true either way.
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "newsroom telegram: %d bound chat(s), workspace %q\n", table.Len(), tgFlags.workspace)
	for _, p := range table.Profiles() {
		_, _ = fmt.Fprintf(out, "  profile %s\n", p)
	}
	if err := chat.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	_, _ = fmt.Fprintln(out, "newsroom telegram: stopped")
	return nil
}

// dryRunTelegram answers every bound chat once and lists the table.
//
// It exists so the wiring can be checked without a workspace, a profile tree or
// a run: the credential is used, each chat id is proven reachable, and the row
// the newsroom read for each chat is printed. Nothing here listens, so the
// surface that is already running keeps receiving the bot's updates.
func dryRunTelegram(cmd *cobra.Command, bot telegram.Bot, table *telegram.Table) error {
	out := cmd.OutOrStdout()
	ctx := cmd.Context()
	rows := table.Rows()
	sent := 0
	var failed []string
	for _, row := range rows {
		if _, err := bot.SendText(ctx, row.ChatID, telegram.DryRun(row), 0); err != nil {
			// One unreachable chat is reported and the rest are still tried: an
			// operator fixing a table wants to know about every bad row at once.
			telegramLogf(cmd, "telegram: %s could not be reached: %v", row.Describe(), err)
			failed = append(failed, row.Describe())
			continue
		}
		sent++
		_, _ = fmt.Fprintf(out, "sent to %s (profile %s)\n", row.Describe(), row.Profile)
	}
	if len(failed) > 0 {
		// The dry run exists to prove the wiring, so a table the newsroom could
		// not reach is a failed check rather than a quiet success.
		return fmt.Errorf("telegram: %d of %d bound chat(s) could not be reached", len(failed), len(rows))
	}
	_, _ = fmt.Fprintf(out, "newsroom telegram --dry-run: %d message(s) sent, no run started\n", sent)
	return nil
}

// telegramLogf writes a line of the chat surface's own log to stderr.
//
// The log goes to stderr so the operator piping the surface's own output
// somewhere still sees what it did, and so a log line can never end up in a
// file the operator believes holds something else.
func telegramLogf(cmd *cobra.Command, format string, args ...any) {
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", args...)
}

// chatMaterial opens the imported archive the day menu reads (issue #254).
//
// # Why the archive is opened only when the file is already there
//
// Opening an archive creates it. A newsroom that has never run newsroom import
// has no archive, and a chat surface that created one on startup would leave an
// empty database behind and answer the day menu with a corpus that does not
// exist. So the file is looked for first, and a newsroom without one is offered
// the only source it can read: the source question then has one button instead of
// two, which is a better answer than an empty calendar.
//
// The returned close is always safe to call, including when nothing was opened.
func chatMaterial(logf func(string, ...any)) (telegram.Material, func(), error) {
	nothing := func() {}
	dbPath, _, err := appConfig.GetString(config.SettingArchiveDBPath, config.Override{})
	if err != nil {
		return nil, nothing, err
	}
	if strings.TrimSpace(dbPath) == "" {
		logf("telegram: no imported corpus is configured, so the day menu reads live search only")
		return nil, nothing, nil
	}
	if _, statErr := os.Stat(dbPath); statErr != nil {
		logf("telegram: %s does not exist yet, so the day menu reads live search only; run newsroom import first", dbPath)
		return nil, nothing, nil
	}
	// #nosec G304 -- the path is the operator's own configured archive, read to answer their own question
	store, err := archive.NewSQLiteStore(dbPath)
	if err != nil {
		return nil, nothing, fmt.Errorf("telegram: the imported corpus at %s could not be opened: %w", dbPath, err)
	}
	return store, func() {
		// #nosec G104 -- closing an archive on the way out has nothing to recover
		// from, and the caller's cleanup runs on every path including a refused one
		_ = store.Close()
	}, nil
}
