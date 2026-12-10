package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/charmbracelet/bubbletea"
	isatty "github.com/mattn/go-isatty"
	"github.com/spf13/cobra"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/tui"
)

// tuiCmd is the "newsroom tui" subcommand: the keyboard-first terminal
// interface for daily use.
//
// It is a presentation layer over the shared, UI-agnostic application
// service (internal/app, issue #172): it shows runs, stages, warnings, and
// artifacts, and starts, resumes, retries, and cancels runs through that
// service — it contains no pipeline logic of its own. The service is the
// same one `newsroom run` uses and the one `newsroom serve` will expose.
var tuiCmd = &cobra.Command{
	Use:   "tui",
	Short: "Open the keyboard-first terminal interface",
	Long: `Open the newsroom terminal interface for daily use:

  • list and inspect recent runs (stages, warnings, errors, artifacts)
  • start a new run: topic, profile, output format, source mode, URLs
  • watch stage progress of the running run
  • resume failed or interrupted runs, retry a stage, cancel with
    confirmation, and open rendered artifacts in $EDITOR
  • publish a completed run: review its publication plans (exact
    destinations, dry-run rehearsals) and approve explicitly before
    anything is published (v0.6)

The TUI runs locally and uses the configured remote endpoints (oMLX for the
LLM, SearXNG for search) exactly as the ` + "`run`" + ` command does; it starts
no additional daemon. Run ` + "`newsroom run`" + ` for the non-interactive
equivalent.`,
	Example: `  newsroom tui
  newsroom tui --workspace-root ~/.local/share/newsroom --workspace main`,
	RunE: doTui,
}

// tuiFlags holds the flags for the tui command.
type tuiFlags struct {
	workspace     string
	workspaceRoot string
	dataRoot      string
}

// tf are the tui command flags.
var tf tuiFlags

func init() {
	f := tuiCmd.Flags()
	f.StringVar(&tf.workspace, "workspace", "default", "workspace name whose runs are shown")
	f.StringVar(&tf.workspaceRoot, "workspace-root", ".newsroom", "workspace root directory")
	f.StringVar(&tf.dataRoot, "data-root", "", "root directory of persisted v0.8 artifacts (datasets, evaluations, comparisons, workflow state); enables the v0.8 screen")
	rootCmd.AddCommand(tuiCmd)
}

// tuiApp adapts the shared application service (internal/app) to the TUI
// session: it forwards every run capability to the service and adds the
// publication screen's own lifecycle state. The service implementation is
// UI-agnostic and shared with every other front end (issue #172).
type tuiApp struct {
	*app.App
	mu           sync.Mutex
	pubCtx       context.Context
	cancelPub    context.CancelFunc
	pubDone      chan struct{} // closed when the publication cycle reaches its terminal state
	pubRunningID string
	pubErr       string // why the last publication cycle stopped (redacted) — "" when it completed cleanly
}

// newTuiApp opens the application service over the configured workspace.
func newTuiApp() (*tuiApp, error) {
	a, err := app.New(app.Options{
		Config:        appConfig,
		WorkspaceRoot: tf.workspaceRoot,
		WorkspaceName: tf.workspace,
	})
	if err != nil {
		return nil, err
	}
	return &tuiApp{App: a}, nil
}

// warningText renders one warning for display (code + message).
func warningText(w run.Warning) string { return app.WarningText(w) }

// errorText renders one error summary for display (code + message).
func errorText(e run.ErrorSummary) string { return app.ErrorText(e) }

// doTui opens the terminal interface.
func doTui(cmd *cobra.Command, _ []string) error {
	if !isatty.IsTerminal(os.Stdin.Fd()) || !isatty.IsTerminal(os.Stdout.Fd()) {
		return errors.New("the tui requires an interactive terminal; use `newsroom run` for non-interactive execution")
	}
	a, err := newTuiApp()
	if err != nil {
		return err
	}
	// The memory & feedback screen (v0.7) is optional: a memory store that
	// cannot be opened degrades the TUI (no "m" entry point), never fails it.
	var memApp *tuiMemoryApp
	var mem tui.MemoryService
	if app2, err := newTuiMemoryApp(cmd); err != nil {
		fmt.Fprintf(os.Stderr, "warning: memory screen unavailable: %v\n", err)
	} else {
		memApp = app2
		mem = memApp
		defer func() { _ = memApp.Close() }()
	}
	// The v0.8 screen (issue #169) is optional too: without --data-root (or
	// with an unreadable root) there is simply no "d" entry point.
	var v08 tui.StructuredService
	if strings.TrimSpace(tf.dataRoot) != "" {
		if v08App, err := newTuiStructuredApp(cmd, tf.dataRoot, memoryForTui(memApp), a.StartNewRun); err != nil {
			fmt.Fprintf(os.Stderr, "warning: v0.8 screen unavailable: %v\n", err)
		} else {
			v08 = v08App
		}
	}
	program := tea.NewProgram(&teaAdapter{m: tui.NewWithStructured(a, a, mem, v08)}, tea.WithAltScreen(), tea.WithContext(cmd.Context()))
	if _, err := program.Run(); err != nil {
		return fmt.Errorf("tui: %w", err)
	}
	// Stop any in-flight run and give the runner a bounded grace period to
	// persist the final (cancelled) state before the process exits.
	a.WaitInFlight()
	a.waitInFlightPublication()
	return nil
}

// teaAdapter adapts tui.Model to the bubbletea tea.Model interface.
//
// The TUI's Update returns the concrete Model (which keeps unit tests
// trivially able to assert on the full state); bubbletea's tea.Model
// interface requires an interface-typed return, so the program receives this
// thin adapter, which re-wraps the Model on every update.
type teaAdapter struct{ m tui.Model }

// Init implements tea.Model.
func (a *teaAdapter) Init() tea.Cmd { return a.m.Init() }

// Update implements tea.Model.
func (a *teaAdapter) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	nm, cmd := a.m.Update(msg)
	return &teaAdapter{m: nm}, cmd
}

// View implements tea.Model.
func (a *teaAdapter) View() string { return a.m.View() }
