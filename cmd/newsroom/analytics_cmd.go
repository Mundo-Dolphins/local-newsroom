package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/analytics"
	"github.com/spf13/cobra"
)

// analyticsCmd is the top-level analytics command.
var analyticsCmd = &cobra.Command{
	Use:   "analytics",
	Short: "Derive local editorial analytics from persisted runs, memory and evaluations",
	Long: "Analytics derived from local persisted data only: recipe execution memory, " +
		"editorial feedback and persisted recipe evaluation reports. " +
		"No external telemetry: nothing leaves this machine.",
	RunE: runAnalytics,
}

func init() {
	cmd := analyticsCmd
	cmd.Flags().String("from", "", "window start date (YYYY-MM-DD, default: unbounded)")
	cmd.Flags().String("to", "", "window end date (YYYY-MM-DD, default: unbounded)")
	cmd.Flags().StringArray("eval-dir", []string{}, "directories holding persisted recipe evaluation reports (recipe-eval-*.json)")
	cmd.Flags().String("format", "text", "output format: text or json")
	cmd.Flags().String("author", "", "author whose memory profile is analyzed (optional override)")
	cmd.Flags().String("profile-root", "", "profile root override")
	cmd.Flags().String("db-path", "", "memory database path override (defaults to editorial.memory.db_path)")
	rootCmd.AddCommand(analyticsCmd)
}

func runAnalytics(cmd *cobra.Command, _ []string) error {
	format, err := cmd.Flags().GetString("format")
	if err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "text", "json":
		format = strings.ToLower(strings.TrimSpace(format))
	default:
		return fmt.Errorf("analytics: --format must be text or json")
	}
	from, err := parseAnalyticsDate(cmd, "from")
	if err != nil {
		return err
	}
	to, err := parseAnalyticsDate(cmd, "to")
	if err != nil {
		return err
	}
	store, err := memoryStore(cmd)
	if err != nil {
		return err
	}
	evalDirs, err := cmd.Flags().GetStringArray("eval-dir")
	if err != nil {
		return err
	}
	// pflag resets StringArray flags to the literal "[]" sentinel; skip it.
	var dirs []string
	for _, d := range evalDirs {
		if d != "[]" && d != "" {
			dirs = append(dirs, d)
		}
	}
	rep, err := analytics.Build(context.Background(), analytics.Input{
		Store:    store,
		EvalDirs: dirs,
		From:     from,
		To:       to,
	})
	if err != nil {
		return err
	}
	if format == "json" {
		data, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), string(data))
		return err
	}
	_, err = fmt.Fprint(cmd.OutOrStdout(), rep.RenderText())
	return err
}

func parseAnalyticsDate(cmd *cobra.Command, name string) (time.Time, error) {
	raw, err := cmd.Flags().GetString(name)
	if err != nil {
		return time.Time{}, err
	}
	if raw == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse("2006-01-02", raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("analytics: --%s must be YYYY-MM-DD", name)
	}
	t = t.UTC()
	if name == "to" {
		// The end date is inclusive: extend to the end of that day.
		t = t.Add(24*time.Hour - time.Nanosecond)
	}
	return t, nil
}
