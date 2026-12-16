package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/jeefy/convergence/internal/config"
	"github.com/jeefy/convergence/internal/models"
)

// writeStarterModels creates dir/models.yaml only when it does not exist.
func writeStarterModels(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, models.FileName), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if os.IsExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("writing starter models.yaml: %w", err)
	}
	defer func() { _ = f.Close() }() // write error is returned below; close is best-effort
	_, err = f.WriteString(models.StarterFile())
	return err
}

var modelsCmd = &cobra.Command{
	Use:   "models",
	Short: "Show the active pinball tier -> upstream model mapping",
	Long: `Prints which upstream model serves each pinball tier for the configured
provider. Defaults come from the binary; override per provider in
~/.convergence/models.yaml (see 'convergence models init'). Failover chains
from the models.yaml failover: block follow the table, each listing the
models the gateway tries in order.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.LoadConfig()
		if err != nil {
			return err
		}
		dir, err := config.GetConfigDir()
		if err != nil {
			return err
		}
		res, err := models.ForConfig(cfg, dir)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Provider: %s\n", res.Provider)
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "TIER\tPINBALL MODEL\tUPSTREAM")
		for _, m := range res.Models {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s/%s\n", m.Tier, m.PinballName, m.UpstreamProvider, m.UpstreamModel)
		}
		if err := w.Flush(); err != nil {
			return err
		}
		return printFailover(cmd.OutOrStdout(), res)
	},
}

// printFailover lists each failover chain: the public model name, then the
// models the gateway tries in order, starting with the primary. It writes
// nothing when models.yaml has no failover: block. The section is built in
// memory first, so a chain without a primary fails before any of the section
// is written.
func printFailover(out io.Writer, res *models.Resolved) error {
	if len(res.Failover) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("\nFAILOVER\n")
	for _, c := range res.Failover {
		primary, err := chainPrimary(res, c)
		if err != nil {
			return err
		}
		hops := []string{primary}
		for _, s := range c.Steps {
			hop := s.Provider + "/" + s.Model
			if s.PromptTokens > 0 {
				hop += fmt.Sprintf(" (prompt_tokens %d)", s.PromptTokens)
			}
			hops = append(hops, hop)
		}
		fmt.Fprintf(&b, "%s: %s\n", c.Public, strings.Join(hops, " -> "))
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// chainPrimary returns provider/model of the model a chain tries first: the
// Pinball model for a pinball-<name> chain, else the passthrough entry. Chain
// validation guarantees the entry exists, so an error means a bug there.
func chainPrimary(res *models.Resolved, c models.Chain) (string, error) {
	if c.Pinball {
		for _, m := range res.Models {
			if m.PinballName == c.Key {
				return m.UpstreamProvider + "/" + m.UpstreamModel, nil
			}
		}
		return "", fmt.Errorf("failover chain %s: no Pinball model %s (a bug)", c.Public, c.Key)
	}
	for _, p := range res.Passthrough {
		if p.Name == c.Key {
			return p.Provider + "/" + p.Model, nil
		}
	}
	return "", fmt.Errorf("failover chain %s: no passthrough %s (a bug)", c.Public, c.Key)
}

var modelsInitCmd = &cobra.Command{
	Use:   "init",
	Short: "Write a commented starter ~/.convergence/models.yaml (never overwrites)",
	RunE: func(cmd *cobra.Command, args []string) error {
		dir, err := config.GetConfigDir()
		if err != nil {
			return err
		}
		path := filepath.Join(dir, models.FileName)
		if _, err := os.Stat(path); err == nil {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s already exists; leaving it untouched\n", path)
			return nil
		}
		if err := writeStarterModels(dir); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Wrote %s\n", path)
		return nil
	},
}

func init() {
	modelsCmd.AddCommand(modelsInitCmd)
	rootCmd.AddCommand(modelsCmd)
}
