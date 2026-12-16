package cli

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/jeefy/convergence/internal/config"
	"github.com/jeefy/convergence/internal/insights"
	"github.com/jeefy/convergence/internal/models"
)

var (
	insightsSince      string
	insightsCoach      bool
	insightsJSON       bool
	insightsDBDSN      string
	insightsGatewayURL string
	insightsRefModel   string
	insightsBudgetUSD  float64
)

var insightsCmd = &cobra.Command{
	Use:   "insights",
	Short: "Analyze prompt and response activity for usage patterns and coaching",
	Long: `Analyze recent prompts, completions, token usage, and tier routing recorded
in agentgateway's Postgres request log over 1d, 7d, or 30d.

Provides deterministic analysis (token volumes, tier skew, context bloat, retry loops),
and optional AI coaching advice (--coach) synthesized through the local Convergence gateway.

Requires a request-log database configured with full LLM logging (init --request-log-db
or cluster install --request-log-postgres / --request-log-db), or pass --db-dsn.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		duration, err := parseSince(insightsSince)
		if err != nil {
			return err
		}

		dsn := insightsDBDSN
		gatewayURL := insightsGatewayURL

		// Attempt to load default DSN and gateway URL from stack config if not passed via flag
		if dsn == "" || gatewayURL == "" {
			if s, err := loadStack(); err == nil && s != nil {
				if dsn == "" {
					dsn = s.cfg.RequestLogDB
				}
				if gatewayURL == "" {
					gatewayURL = fmt.Sprintf("http://127.0.0.1:%d", s.cfg.GatewayPort)
				}
			}
		}

		if dsn == "" {
			return errors.New("insights requires agentgateway's Postgres request log: run 'convergence init --request-log-db <postgres-dsn>' or pass --db-dsn")
		}

		ctx := cmd.Context()
		records, err := insights.FetchRequests(ctx, dsn, duration)
		if err != nil {
			return fmt.Errorf("fetching request logs: %w", err)
		}

		assessment := insights.Analyze(records, insightsSince)
		ref := insightsRefModel
		if ref == "" {
			ref = defaultReference()
		}
		subscription, err := subscriptionPassthrough()
		if err != nil {
			return err
		}
		if assessment.Cost, err = insights.ComputeCost(records, ref, subscription); err != nil {
			return err
		}
		assessment.Cost.Budget = insights.NewBudgetStatus(assessment.Cost.TotalCost, insightsBudgetUSD)

		var coachAdvice string
		if insightsCoach {
			if len(records) == 0 {
				coachAdvice = "No activity in this window to analyze."
			} else {
				advice, err := insights.GenerateCoachAdvice(ctx, gatewayURL, &assessment)
				if err != nil {
					coachAdvice = fmt.Sprintf("[Coaching generation unavailable: %v]", err)
				} else {
					coachAdvice = advice
				}
			}
		}

		out := cmd.OutOrStdout()
		if insightsJSON {
			return insights.PrintJSON(out, &assessment, coachAdvice)
		}
		return insights.PrintAssessment(out, &assessment, coachAdvice)
	},
}

// defaultReference is Copilot's heavy-tier model at Copilot's published rate
// (tier names do not depend on the configured provider).
func defaultReference() string {
	r, err := models.Resolve(config.ProviderCopilot, nil)
	if err != nil {
		return ""
	}
	return models.UpstreamCopilot + "/" + r.TierModel("heavy")
}

// subscriptionPassthrough returns the model names of the local models.yaml
// passthrough entries that use a subscription token (auth: oauth). They are
// billed by their plan and have no per-token price, so insights reports their
// rows apart from priced spend.
func subscriptionPassthrough() (map[string]bool, error) {
	passthrough, err := localPassthrough()
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, p := range passthrough {
		if p.Auth == models.AuthOAuth {
			names[p.Name] = true
		}
	}
	return names, nil
}

func parseSince(s string) (time.Duration, error) {
	switch s {
	case "1d":
		return 24 * time.Hour, nil
	case "7d":
		return 7 * 24 * time.Hour, nil
	case "30d":
		return 30 * 24 * time.Hour, nil
	case "month":
		now := time.Now()
		return now.Sub(time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())), nil
	default:
		// Also accept standard Go durations like 12h, 48h
		d, err := time.ParseDuration(s)
		if err == nil && d > 0 {
			return d, nil
		}
		return 0, fmt.Errorf("invalid --since %q: expected 1d, 7d, 30d, or a valid duration (e.g. 24h)", s)
	}
}

func init() {
	insightsCmd.Flags().StringVar(&insightsSince, "since", "7d", "Time window to analyze (1d, 7d, 30d, month = since the 1st of this month)")
	insightsCmd.Flags().Float64Var(&insightsBudgetUSD, "budget-usd", 0, "Report spend against this budget in the window (50/75/90/100% marks; informational, never blocks)")
	insightsCmd.Flags().BoolVar(&insightsCoach, "coach", false, "Generate AI-assisted coaching advice via the Convergence gateway")
	insightsCmd.Flags().BoolVar(&insightsJSON, "json", false, "Output insights in JSON format")
	insightsCmd.Flags().StringVar(&insightsDBDSN, "db-dsn", "", "Postgres DSN of the request-log database (falls back to config request_log_db)")
	insightsCmd.Flags().StringVar(&insightsGatewayURL, "gateway-url", "", "Convergence gateway URL for coaching generation (default: http://127.0.0.1:<port>)")
	insightsCmd.Flags().StringVar(&insightsRefModel, "reference-model", "", "Model to price savings against, as provider/model (default: Copilot's heavy-tier model); a bare model works when one provider prices it")
	rootCmd.AddCommand(insightsCmd)
}
