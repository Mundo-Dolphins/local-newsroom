package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	notifyfactory "github.com/Mundo-Dolphins/local-newsroom/internal/notify/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// notifyCmd is the "newsroom notify" command group (issue #250): the remote
// review surface that reports a finished run and answers its buttons.
//
// The surface reads and decides. It never publishes: the newsroom holds no
// publication credential, and approving a run from a phone marks the run
// approved for another service to pick up. That is why there is no
// `newsroom notify publish`, and why there will not be one.
var notifyCmd = &cobra.Command{
	Use:   "notify",
	Short: "Inspect the remote review surface (Telegram)",
	Long: `Inspect and test the remote review surface.

The review surface sends one message per finished run — topic, recipe, the
readiness verdict, the deterministic findings per post and the article text —
with buttons that map to the API endpoints that already exist. It is for
reviewing a run from somewhere other than the LAN the newsroom lives on.

  newsroom notify test    Send one message to check the wiring

The newsroom does not publish. The surface approves nothing and posts nothing:
approving a run marks it approved, and another service reads the approved
artifact from this newsroom's API and publishes it with its own checks. The
buttons are reads and lifecycle calls (open, review, retry a stage, cancel);
publication is deliberately not among them.

The bot token and the chat id are environment references, never literals:

  notify:
    enabled: true
    bot_token: {env: NEWSROOM_TELEGRAM_BOT_TOKEN}
    chat_id: {env: NEWSROOM_TELEGRAM_CHAT_ID}`,
}

// notifyTestCmd is "newsroom notify test": one message, no run.
var notifyTestCmd = &cobra.Command{
	Use:   "test",
	Short: "Send one message to verify the review surface is wired",
	Long: `Send one message to verify the review surface is wired.

It sends exactly one message and runs no pipeline: the point is to find out
whether the bot token resolves, the chat exists and the Bot API is reachable
before a run finishes and the message matters. The message says plainly that
it is a test, because an operator who cannot tell a test from a run will act
on it.

Exit status is 0 when the message was accepted and non-zero otherwise; a
configuration that is off or incomplete is a non-zero exit with the keys to
set, not a silent success.`,
	Example: `  newsroom notify test`,
	RunE:    doNotifyTest,
}

func init() {
	notifyCmd.AddCommand(notifyTestCmd)
	rootCmd.AddCommand(notifyCmd)
}

// doNotifyTest builds the notifier and sends the test message.
func doNotifyTest(cmd *cobra.Command, _ []string) error {
	n, err := notifyfactory.FromConfig(appConfig, nil)
	if err != nil {
		switch {
		case errors.Is(err, notifyfactory.ErrDisabled):
			return fmt.Errorf("%w", err)
		case errors.Is(err, notifyfactory.ErrIncomplete):
			return err
		default:
			return err
		}
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), notifyTestTimeout)
	defer cancel()

	id, err := n.SendTest(ctx)
	if err != nil {
		// The error never carries the request URL, and the request URL is the
		// only place the bot token appears. Printing it is safe by
		// construction rather than by filtering.
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "sent: the review surface is wired (message %s, chat %s)\n", id, n.ChatID())
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "buttons stay pressable for %s\n", n.TTL())
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), "the newsroom does not publish; approving a run marks it approved for another service")
	return nil
}

// reviewWarnf reports a non-fatal review-surface problem on stderr. A run that
// finished is not undone because a message could not be sent, so the command
// says so and continues.
func reviewWarnf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "warning: review surface: "+format+"\n", args...)
}

// notifyTestTimeout bounds the check. It is shorter than a run's own timeout
// because the operator is waiting on it interactively.
const notifyTestTimeout = 45 * time.Second

// notifyFinished reports a finished run to the review surface, if the surface
// is on. It is called from the run commands after the run has finished and its
// record is on disk.
//
// A failure to report is a stderr warning and never a failed command: the run
// happened, its record is written, and losing either because Telegram was
// down would be the wrong trade.
func notifyFinished(ctx context.Context, store *workspace.Store, id run.RunID, logf func(string, ...any)) {
	if store == nil || id == "" {
		return
	}
	n, err := notifyfactory.FromConfig(appConfig, nil)
	if err != nil {
		// Off is the normal state, not a problem worth a warning on every
		// run; only a surface that is on but broken is worth saying.
		if !errors.Is(err, notifyfactory.ErrDisabled) && logf != nil {
			logf("review surface: %v", err)
		}
		return
	}
	m, _, err := store.LoadManifest(id)
	if err != nil || m == nil {
		return
	}
	if err := app.ReportFinishedRun(ctx, store, n, m, logf); err != nil && logf != nil {
		logf("review surface: %v", err)
	}
}
