package models

import (
	"strings"
	"testing"

	"github.com/jeefy/convergence/internal/config"
)

// liveFailover is the shape of the live chains: an anchored local step reused
// by later chains, and OpenRouter steps.
const liveFailover = `failover:
  claude-haiku-5.5:
    - &local {provider: ollama, model: qwen4-35b-a3b, base_url: 'http://llm-host:8081', prompt_tokens: 48000}
    - {provider: openrouter, model: anthropic/claude-haiku-5.5}
  claude-sonnet-5.5: [{provider: openrouter, model: anthropic/claude-sonnet-5.5}, *local]
  gemini-4-neon: [{provider: openrouter, model: google/gemini-4-neon, base_url: 'http://stub:8080/v1'}]
`

func TestParseFailoverLiveShape(t *testing.T) {
	f, err := ParseFailover([]byte(liveFailover))
	if err != nil {
		t.Fatal(err)
	}
	if len(f) != 3 {
		t.Fatalf("want 3 chains, got %+v", f)
	}
	local := Step{Passthrough: Passthrough{Provider: UpstreamOllama, Model: "qwen4-35b-a3b", BaseURL: "http://llm-host:8081"}, PromptTokens: 48000}
	if got := f["claude-haiku-5.5"]; len(got) != 2 || got[0] != local || got[1] != (Step{Passthrough: Passthrough{Provider: UpstreamOpenRouter, Model: "anthropic/claude-haiku-5.5"}}) {
		t.Errorf("haiku chain = %+v", got)
	}
	if got := f["claude-sonnet-5.5"]; len(got) != 2 || got[1] != local {
		t.Errorf("the alias must resolve to the anchored step: %+v", got)
	}
	// A custom OpenRouter base URL still needs the key, as in passthrough.
	if got := f["gemini-4-neon"][0]; got.KeyEnv != OpenRouterKeyEnv || got.PromptTokens != 0 {
		t.Errorf("gemini step = %+v", got)
	}
	if _, err := ParseOverrides([]byte(liveFailover)); err != nil {
		t.Errorf("failover must not be read as a provider override: %v", err)
	}
	for _, y := range []string{"passthrough:\n  a: {provider: copilot, model: m}\n", "failover:\n  # a: [{provider: copilot, model: m}]\n"} {
		if got, err := ParseFailover([]byte(y)); err != nil || got != nil {
			t.Errorf("%q: want no chains, got %v %v", y, err, got)
		}
	}
}

func TestParseFailoverRejects(t *testing.T) {
	step := "{provider: copilot, model: m}"
	for name, tc := range map[string]struct{ yaml, want string }{
		"empty list":     {"failover:\n  a: []\n", "failover.a: needs 1 to 3 steps, got 0"},
		"four steps":     {"failover:\n  a: [" + strings.Repeat(step+", ", 3) + step + "]\n", "failover.a: needs 1 to 3 steps, got 4"},
		"auth":           {"failover:\n  a: [{provider: anthropic, model: m, api_key_env: K, auth: oauth}]\n", "failover.a[0]: auth is not supported on failover steps"},
		"zero tokens":    {"failover:\n  a: [{provider: copilot, model: m, prompt_tokens: 0}]\n", "failover.a[0]: prompt_tokens must be greater than 0"},
		"negative":       {"failover:\n  a: [" + step + ", {provider: copilot, model: m, prompt_tokens: -5}]\n", "failover.a[1]: prompt_tokens must be greater than 0"},
		"unknown field":  {"failover:\n  a: [{provider: copilot, model: m, foo: 1}]\n", "field foo not found"},
		"not a list":     {"failover:\n  a: " + step + "\n", "models.yaml: failover:"},
		"bad provider":   {"failover:\n  a: [{provider: gemini, model: m}]\n", `failover.a[0]: unknown provider "gemini"`},
		"empty model":    {"failover:\n  a: [{provider: copilot, model: ' '}]\n", "failover.a[0]: empty model"},
		"bad base_url":   {"failover:\n  a: [{provider: ollama, model: m, base_url: llm-host}]\n", `failover.a[0]: base_url "llm-host" must be an http(s) URL`},
		"reserved env":   {"failover:\n  a: [{provider: openai, model: m, api_key_env: OPENAI_API_KEY}]\n", `failover.a[0]: api_key_env "OPENAI_API_KEY" must be an env var NAME`},
		"copilot url":    {"failover:\n  a: [{provider: copilot, model: m, base_url: 'https://x'}]\n", "failover.a[0]: base_url/api_key_env are not supported for provider copilot"},
		"outside anchor": {"passthrough:\n  b: &b {provider: copilot, model: m}\nfailover:\n  a: [*b]\n", "anchors used inside failover: must be defined inside it"},
	} {
		_, err := ParseFailover([]byte(tc.yaml))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error containing %q", name, err, tc.want)
		}
	}
}

func TestFailoverPrefixIsReserved(t *testing.T) {
	if _, err := ParsePassthrough([]byte("passthrough:\n  failover/x: {provider: copilot, model: m}\n")); err == nil || !strings.Contains(err.Error(), "reserved failover/ prefix") {
		t.Errorf("passthrough: got %v", err)
	}
	if _, err := ParseImages([]byte("images: [failover/x]\n")); err == nil {
		t.Error("images: want an error")
	}
	p, err := ParsePinball([]byte("pinball:\n  models:\n    failover/x: {tier: heavy}\n"))
	if err != nil {
		t.Fatal(err)
	}
	r, _ := Resolve(config.ProviderCopilot, nil)
	if err := r.ApplyPinball(p); err == nil || !strings.Contains(err.Error(), "pinball.models.failover/x: uses the reserved failover/ prefix") {
		t.Errorf("pinball.models: got %v", err)
	}
}
