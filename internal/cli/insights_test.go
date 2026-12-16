package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeefy/convergence/internal/insights"
	"github.com/jeefy/convergence/internal/models"
	"github.com/jeefy/convergence/internal/testhome"
)

func TestParseSince(t *testing.T) {
	cases := []struct {
		input   string
		wantErr bool
	}{
		{"1d", false},
		{"7d", false},
		{"30d", false},
		{"24h", false},
		{"bad", true},
		{"-1d", true},
	}

	for _, c := range cases {
		_, err := parseSince(c.input)
		if (err != nil) != c.wantErr {
			t.Errorf("parseSince(%q) error = %v, wantErr %v", c.input, err, c.wantErr)
		}
	}
}

func TestInsightsCmdNoDB(t *testing.T) {
	testhome.New(t)
	err := runCLI(t, "insights", "--since", "1d")
	if err == nil {
		t.Fatal("expected error when no DB is configured")
	}
	if !strings.Contains(err.Error(), "requires agentgateway's Postgres request log") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

func TestSubscriptionPassthrough(t *testing.T) {
	home := testhome.New(t)
	if names, err := subscriptionPassthrough(); err != nil || len(names) != 0 {
		t.Fatalf("no models.yaml: got %v, %v", names, err)
	}
	dir := filepath.Join(home, ".convergence")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	y := "passthrough:\n" +
		"  claude-max-opus: {provider: anthropic, model: claude-opus-5-5, api_key_env: CLAUDE_MAX_TOKEN, auth: oauth}\n" +
		"  api-opus: {provider: anthropic, model: claude-opus-5-5}\n" +
		"  copilot-fable: {provider: copilot, model: claude-fable-5.2}\n"
	if err := os.WriteFile(filepath.Join(dir, models.FileName), []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	names, err := subscriptionPassthrough()
	if err != nil || len(names) != 1 || !names["claude-max-opus"] {
		t.Fatalf("got %v, %v; want only claude-max-opus", names, err)
	}
	if err := os.WriteFile(filepath.Join(dir, models.FileName), []byte("::: [bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := subscriptionPassthrough(); err == nil {
		t.Fatal("a broken models.yaml must be reported, not read as no subscription passthrough")
	}
}

// insights fails without a price for the reference model, so the default one
// (Copilot's heavy-tier model) must keep a published Copilot rate.
func TestDefaultReferenceIsPriced(t *testing.T) {
	ref := defaultReference()
	provider, model, _, err := insights.LookupReference(ref)
	if err != nil {
		t.Fatalf("default reference %q: %v", ref, err)
	}
	if provider != models.UpstreamCopilot || model == "" {
		t.Errorf("default reference %q resolved to %s/%s", ref, provider, model)
	}
}
