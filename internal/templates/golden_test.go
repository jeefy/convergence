package templates

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jeefy/convergence/internal/config"
	"github.com/jeefy/convergence/internal/golden"
	"github.com/jeefy/convergence/internal/prompts"
)

// goldenModels turns on the models.yaml features on Copilot: normalized
// reasoning effort, passthrough on the shared family providers and on custom
// endpoints, an oauth entry and image models.
const goldenModels = `pinball:
  normalize_reasoning_effort: true
passthrough:
  fable:
    provider: copilot
    model: claude-fable-5
  gemma4:
    provider: ollama
    model: gemma4
  glm-5.2:
    provider: ollama
    model: glm-5.2
    base_url: https://ollama.com
    api_key_env: OLLAMA_CLOUD_KEY
  claude-max:
    provider: anthropic
    model: claude-opus-5-5
    api_key_env: CLAUDE_MAX_TOKEN
    auth: oauth
images: [gpt-image-2]
`

// goldenLightOpenAI puts an OpenAI model on the light tier (the OpenAI clamp
// outside Copilot) and adds a pool model with its own provider.
const goldenLightOpenAI = `direct:
  claude-haiku-5.5: openai:gpt-x-mini
pinball:
  normalize_reasoning_effort: true
  models:
    gpt-x:
      tier: standard
      provider: openai
`

// goldenOpenRouter serves a tier, a pool model and two passthroughs from
// OpenRouter: the shared provider and a custom base URL.
const goldenOpenRouter = `copilot:
  claude-haiku-5.5: openrouter:anthropic/claude-haiku-5.5
pinball:
  normalize_reasoning_effort: true
  models:
    neon: {tier: heavy, provider: openrouter, model: google/gemini-4-neon}
passthrough:
  or-sonnet: {provider: openrouter, model: anthropic/claude-sonnet-5.5}
  or-stub: {provider: openrouter, model: anthropic/claude-opus-5.5, base_url: 'http://stub:8080/v1'}
`

type goldenCase struct {
	name   string
	models string // models.yaml content ("" = no file)
	mutate func(*config.Config)
}

var goldenCases = []goldenCase{
	{name: "copilot", mutate: func(c *config.Config) { c.Provider = config.ProviderCopilot }},
	{name: "direct", mutate: func(c *config.Config) { c.Provider = config.ProviderDirect }},
	{name: "ollama", mutate: func(c *config.Config) { c.Provider = config.ProviderOllama }},
	{name: "direct-norm", models: "pinball:\n  normalize_reasoning_effort: true\n", mutate: func(c *config.Config) { c.Provider = config.ProviderDirect }},
	{name: "copilot-full", models: goldenModels, mutate: func(c *config.Config) {
		c.Provider = config.ProviderCopilot
		c.RequestLogDB = "postgres://db/x"
		c.DiscoverModels = true
		c.SystemPrompt = prompts.Settings{Enabled: true}
	}},
	{name: "direct-light-openai-norm", models: goldenLightOpenAI, mutate: func(c *config.Config) {
		c.Provider = config.ProviderDirect
		c.RequestLogDB = "postgres://db/x"
		c.SystemPrompt = prompts.Settings{Enabled: true}
	}},
	{name: "openrouter", models: goldenOpenRouter, mutate: func(c *config.Config) { c.Provider = config.ProviderCopilot }},
}

// TestGoldenAgentgateway pins the rendered agentgateway.yaml byte for byte, so
// template refactors prove they change nothing. Regenerate after an intended
// change with: go test ./internal/templates -run TestGolden -update
func TestGoldenAgentgateway(t *testing.T) {
	for _, tc := range goldenCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.models != "" {
				if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte(tc.models), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cfg := config.DefaultConfig()
			cfg.StandinSalt = salt
			cfg.CopilotToken = copilotTok
			cfg.OpenAIKey = openAIKey
			cfg.AnthropicKey = anthropicKey
			tc.mutate(cfg)
			if err := RenderAssets(cfg, dir); err != nil {
				t.Fatalf("RenderAssets: %v", err)
			}
			got, err := os.ReadFile(filepath.Join(dir, "agentgateway.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			golden.Check(t, filepath.Join("testdata", "golden", tc.name+".agentgateway.yaml"), got)
		})
	}
}
