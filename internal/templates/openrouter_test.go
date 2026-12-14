package templates

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeefy/convergence/internal/config"
)

func TestOpenRouterKeyReachesGatewayEnvOnly(t *testing.T) {
	dir := t.TempDir()
	y := "passthrough:\n  or-neon: {provider: openrouter, model: google/gemini-4-neon}\n"
	if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENROUTER_API_KEY", "sk-or-secret")
	cfg := config.DefaultConfig()
	cfg.StandinSalt = salt
	cfg.CopilotToken = copilotTok
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatal(err)
	}
	read := func(f string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	ag, comp, env := read("agentgateway.yaml"), read("docker-compose.yaml"), read(".env")
	if !strings.Contains(ag, "- name: openrouter-direct\n      provider: openrouter\n      params:\n        apiKey: \"$OPENROUTER_API_KEY\"") {
		t.Error("agentgateway.yaml must declare openrouter-direct reading the key from env")
	}
	if !strings.Contains(ag, "- name: or-neon\n      provider: {reference: openrouter-direct}") {
		t.Error("or-neon must use the shared provider")
	}
	if !strings.Contains(comp, "OPENROUTER_API_KEY: ${OPENROUTER_API_KEY:-}") || !strings.Contains(env, "OPENROUTER_API_KEY='sk-or-secret'") {
		t.Error("env plumbing missing")
	}
	if strings.Contains(ag, "sk-or-secret") || strings.Contains(comp, "sk-or-secret") {
		t.Error("key leaked into a public file")
	}
}
