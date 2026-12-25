package cli

import (
	"encoding/json"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/jeefy/convergence/internal/usage"
)

func init() {
	var since, source, dsn string
	var asJSON, asHTML bool
	var limits usage.ClaudeLimits
	cmd := &cobra.Command{
		Use:   "usage",
		Short: "Compare local agent usage with optional gateway request counts",
		Long: `Read local usage records and optionally agentgateway's Postgres request log.
Each source is a separate view: client and gateway records can describe the same call.
No prompts, completions or session titles are included in the report.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			duration, err := parseSince(since)
			if err != nil {
				return err
			}
			end := time.Now().UTC().Truncate(time.Millisecond)
			db := dsn
			if db == "" {
				db = os.Getenv("CONVERGENCE_USAGE_DSN")
			}
			report, err := usage.Collect(cmd.Context(), usage.Window{Start: end.Add(-duration), End: end}, source, db, limits)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			switch {
			case asJSON:
				return json.NewEncoder(out).Encode(report)
			case asHTML:
				return report.HTML(out)
			default:
				return report.Text(out)
			}
		},
	}
	cmd.Flags().StringVar(&since, "since", "7d", "Window (1d, 7d, 30d, month or a duration such as 12h)")
	cmd.Flags().StringVar(&source, "source", "", "Only claude, copilot, opencode, hermes, paseo or gateway (default: all available)")
	cmd.Flags().StringVar(&dsn, "db-dsn", "", "Include gateway usage from Postgres (or set CONVERGENCE_USAGE_DSN)")
	cmd.Flags().Int64Var(&limits.Requests, "claude-max-requests", 0, "Report Claude sessions above this distinct request count (0 disables)")
	cmd.Flags().Int64Var(&limits.Agents, "claude-max-agents", 0, "Report Claude sessions above this distinct agent count (0 disables)")
	cmd.Flags().Int64Var(&limits.Input, "claude-max-input", 0, "Report Claude sessions above this input token count in one message, including cache (0 disables)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print JSON")
	cmd.Flags().BoolVar(&asHTML, "html", false, "Print a self-contained HTML dashboard")
	cmd.MarkFlagsMutuallyExclusive("json", "html")
	rootCmd.AddCommand(cmd)
}
