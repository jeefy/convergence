package templates

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeefy/convergence/internal/config"
	"gopkg.in/yaml.v3"
)

// gatewayLLM renders the stack with models.yaml = models and returns the llm
// section of agentgateway.yaml.
func gatewayLLM(t *testing.T, models string, mutate func(*config.Config)) map[string]any {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte(models), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.StandinSalt = salt
	cfg.CopilotToken = copilotTok
	mutate(cfg)
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatalf("RenderAssets: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "agentgateway.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		LLM map[string]any `yaml:"llm"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatalf("agentgateway.yaml: %v", err)
	}
	return doc.LLM
}

// byName indexes a list of named maps by name. The test fails on any other
// shape.
func byName(t *testing.T, list any) map[string]map[string]any {
	t.Helper()
	items, ok := list.([]any)
	if !ok {
		t.Fatalf("want a list, got %v", list)
	}
	out := map[string]map[string]any{}
	for _, e := range items {
		m, _ := e.(map[string]any)
		name, ok := m["name"].(string)
		if !ok {
			t.Fatalf("want a named map, got %v", e)
		}
		out[name] = m
	}
	return out
}

// routes is a virtual model's routing on one line: "failover: model@priority
// ..." or "conditional: [when]->model ...".
func routes(vm map[string]any) string {
	routing, _ := vm["routing"].(map[string]any)
	for _, kind := range []string{"conditional", "failover"} {
		r, ok := routing[kind].(map[string]any)
		if !ok {
			continue
		}
		targets, _ := r["targets"].([]any)
		line := kind + ":"
		for _, e := range targets {
			target, _ := e.(map[string]any)
			if kind == "failover" {
				line += fmt.Sprintf(" %v@%v", target["model"], target["priority"])
			} else {
				when, _ := target["when"].(string)
				line += fmt.Sprintf(" [%s]->%v", when, target["model"])
			}
		}
		return line
	}
	return fmt.Sprint(routing)
}

func TestFailoverRendering(t *testing.T) {
	llm := gatewayLLM(t, goldenFailover, func(c *config.Config) {
		c.Provider = config.ProviderCopilot
		c.SystemPrompt = shortPrompt
	})
	policies, _ := llm["policies"].(map[string]any)
	retry, _ := policies["retry"].(map[string]any)
	precondition, _ := retry["precondition"].(string)
	if retry["attempts"] != 2 || retry["backoff"] != "200ms" || fmt.Sprint(retry["codes"]) != "[401 402 403 408 429 500 502 503 504 529]" || !strings.Contains(precondition, `"pinball-claude-haiku-5.5"`) {
		t.Errorf("retry = %v", retry)
	}
	models := byName(t, llm["models"])
	for name, m := range models {
		member := strings.HasPrefix(name, "failover/")
		if member != (m["health"] != nil) {
			t.Errorf("%s: health must be on chain members only", name)
		}
		if member && m["visibility"] != "internal" {
			t.Errorf("%s: chain members must be internal", name)
		}
		if m["transformation"] == nil {
			t.Errorf("%s: system_prompt must apply to every model, steps included", name)
		}
	}
	vms := byName(t, llm["virtualModels"])
	for _, public := range []string{"claude-haiku-5.5", "pinball-claude-haiku-5.5", "pinball-claude-sonnet-5.5", "pinball-gemini-4-neon"} {
		if models[public] != nil || vms[public] == nil {
			t.Errorf("%s must be a virtual model, not a model", public)
		}
	}
	// Prompts over the limit skip the limited step. Members fall through in
	// step order, and a chain without a limit is one failover group.
	for _, r := range []struct{ name, want string }{
		{"pinball-claude-haiku-5.5", "conditional: [size(request.body) * 2 / 7 > 48000]->failover/pinball-claude-haiku-5.5/over-48000 []->failover/pinball-claude-haiku-5.5/all"},
		{"failover/pinball-claude-haiku-5.5/over-48000", "failover: failover/pinball-claude-haiku-5.5/0@0 failover/pinball-claude-haiku-5.5/2@2"},
		{"failover/pinball-claude-haiku-5.5/all", "failover: failover/pinball-claude-haiku-5.5/0@0 failover/pinball-claude-haiku-5.5/1@1 failover/pinball-claude-haiku-5.5/2@2"},
		{"pinball-gemini-4-neon", "failover: failover/pinball-gemini-4-neon/0@0 failover/pinball-gemini-4-neon/1@1 failover/pinball-gemini-4-neon/2@2"},
	} {
		if got := routes(vms[r.name]); got != r.want {
			t.Errorf("%s routes %s, want %s", r.name, got, r.want)
		}
	}
	if models["pinball-claude-opus-5.5"] == nil || models["or-stub"] == nil {
		t.Error("models without a chain must keep their names")
	}
	providers := byName(t, llm["providers"])
	for name, want := range map[string]string{"ollama-ep2": "/v1/chat/completions", "ollama-ep3": ""} {
		p, _ := providers[name]["provider"].(map[string]any)
		custom, _ := p["custom"].(map[string]any)
		formats, _ := custom["formats"].([]any)
		if len(formats) != 1 {
			t.Errorf("%s: want one completions format, got %v", name, providers[name])
			continue
		}
		format, _ := formats[0].(map[string]any)
		if custom["providerOverride"] != "ollama" || format["type"] != "completions" || (format["path"] != nil) != (want != "") || (want != "" && format["path"] != want) {
			t.Errorf("%s: want a completions-only ollama provider with path %q, got %v", name, want, custom)
		}
	}
}

func TestNoFailoverRendersNoRetryOrHealth(t *testing.T) {
	llm := gatewayLLM(t, goldenModels, func(c *config.Config) { c.Provider = config.ProviderCopilot })
	policies, ok := llm["policies"].(map[string]any)
	if !ok {
		t.Fatalf("llm.policies = %v, want a map", llm["policies"])
	}
	if _, ok := policies["retry"]; ok {
		t.Error("retry is global: render it only with a failover block")
	}
	for name, m := range byName(t, llm["models"]) {
		if m["health"] != nil {
			t.Errorf("%s: health without a chain", name)
		}
	}
}

func TestFailoverStepsCountAsUsage(t *testing.T) {
	dir := t.TempDir()
	y := "failover:\n  claude-opus-5.5:\n    - {provider: openrouter, model: anthropic/claude-opus-5.5}\n    - {provider: openai, model: gpt-x, base_url: 'https://llm.example/v1', api_key_env: EXAMPLE_KEY}\n"
	if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Provider = config.ProviderCopilot
	cfg.StandinSalt = salt
	cfg.CopilotToken = copilotTok
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	compose, ag := read("docker-compose.yaml"), read("agentgateway.yaml")
	for _, want := range []string{"OPENROUTER_API_KEY: ${OPENROUTER_API_KEY:-}", "EXAMPLE_KEY: ${EXAMPLE_KEY:-}"} {
		if !strings.Contains(compose, want) {
			t.Errorf("compose is missing %q", want)
		}
	}
	for _, want := range []string{"- name: openrouter-direct", "- name: openai-ep1", `"anthropic/claude-opus-5.5": {rates:`} {
		if !strings.Contains(ag, want) {
			t.Errorf("agentgateway.yaml is missing %q", want)
		}
	}
}
