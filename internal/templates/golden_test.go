package templates

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/jeefy/convergence/internal/config"
	"github.com/jeefy/convergence/internal/golden"
	"github.com/jeefy/convergence/internal/prompts"
	"gopkg.in/yaml.v3"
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

// goldenFailover has the live chain shapes: a key on both routes, a size
// guard, completions-only local steps with and without a base path, and
// OpenRouter steps on the shared provider and on a passthrough's endpoint.
const goldenFailover = `pinball:
  normalize_reasoning_effort: true
  models:
    gemini-4-neon: {tier: heavy}
passthrough:
  claude-haiku-5.5: {provider: copilot, model: claude-haiku-5.5}
  or-stub: {provider: openrouter, model: anthropic/claude-opus-5.5, base_url: 'http://stub:8080/v1'}
failover:
  claude-haiku-5.5:
    - &local {provider: ollama, model: qwen4-35b-a3b, base_url: 'http://llm-host:8081', prompt_tokens: 48000}
    - {provider: openrouter, model: anthropic/claude-haiku-5.5}
  claude-sonnet-5.5: [{provider: openrouter, model: anthropic/claude-sonnet-5.5}, *local]
  gemini-4-neon:
    - {provider: openrouter, model: google/gemini-4-neon, base_url: 'http://stub:8080/v1'}
    - {provider: ollama, model: qwen4-35b-a3b, base_url: 'http://llm-host:8081/v1'}
`

// shortPrompt is a one-line system prompt, so goldens show where it renders
// without repeating the shipped text.
var shortPrompt = prompts.Settings{Enabled: true, Defaults: new(bool), Extra: "Be brief."}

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
	{name: "failover", models: goldenFailover, mutate: func(c *config.Config) {
		c.Provider = config.ProviderCopilot
		c.RequestLogDB = "postgres://db/x"
		c.SystemPrompt = shortPrompt
	}},
}

// renderGolden renders tc into a temporary directory and returns it.
func renderGolden(t *testing.T, tc goldenCase) string {
	t.Helper()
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
	return dir
}

// TestGoldenAgentgateway pins the rendered agentgateway.yaml byte for byte, so
// template refactors prove they change nothing. Regenerate after an intended
// change with: go test ./internal/templates -run TestGolden -update
func TestGoldenAgentgateway(t *testing.T) {
	for _, tc := range goldenCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := os.ReadFile(filepath.Join(renderGolden(t, tc), "agentgateway.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			golden.Check(t, filepath.Join("testdata", "golden", tc.name+".agentgateway.yaml"), got)
		})
	}
}

// agentgateway expands $NAME and ${NAME} anywhere in its config, comments
// included, and refuses to start when a name is unset. In every golden
// scenario, compose must pass the gateway each variable its config reads.
func TestGoldenEnvReferencesArePassed(t *testing.T) {
	ref := regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)
	for _, tc := range goldenCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := renderGolden(t, tc)
			ag, err := os.ReadFile(filepath.Join(dir, "agentgateway.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(dir, ComposeFile))
			if err != nil {
				t.Fatal(err)
			}
			var compose struct {
				Services struct {
					Agentgateway struct {
						Environment map[string]string `yaml:"environment"`
					} `yaml:"agentgateway"`
				} `yaml:"services"`
			}
			if err := yaml.Unmarshal(b, &compose); err != nil {
				t.Fatalf("%s: %v", ComposeFile, err)
			}
			for _, m := range ref.FindAllStringSubmatch(string(ag), -1) {
				if _, ok := compose.Services.Agentgateway.Environment[m[1]]; !ok {
					t.Errorf("agentgateway.yaml reads $%s, which compose does not pass to the gateway", m[1])
				}
			}
		})
	}
}
