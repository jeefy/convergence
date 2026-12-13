package k8s

import (
	"path/filepath"
	"testing"

	"github.com/jeefy/convergence/internal/golden"
	"github.com/jeefy/convergence/internal/prompts"
)

const goldenSalt = "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"

// goldenModelsFile turns on the models.yaml features on a Copilot cluster:
// normalized reasoning effort, passthrough on the shared providers and on
// custom endpoints, an oauth entry and image models.
const goldenModelsFile = `pinball:
  normalize_reasoning_effort: true
passthrough:
  fable:
    provider: copilot
    model: claude-fable-5
  my-gpt:
    provider: openai
    model: gpt-x
    base_url: https://llm.example.com/v1
    api_key_env: EXAMPLE_KEY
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

// goldenLightOpenAIFile puts an OpenAI model on the light tier and adds a pool
// model with its own provider.
const goldenLightOpenAIFile = `direct:
  claude-haiku-5.5: openai:gpt-x-mini
pinball:
  normalize_reasoning_effort: true
  models:
    gpt-x:
      tier: standard
      provider: openai
`

// TestGoldenConfig pins the agentgateway config (Secret agentgateway-config)
// byte for byte, so template refactors prove they change nothing. Regenerate
// after an intended change with: go test ./internal/k8s -run TestGolden -update
func TestGoldenConfig(t *testing.T) {
	for name, opts := range map[string]func() *ClusterOptions{
		"copilot": func() *ClusterOptions {
			return &ClusterOptions{Namespace: "convergence", Provider: "copilot", CopilotToken: "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789", StandinSalt: goldenSalt}
		},
		"direct": func() *ClusterOptions {
			return &ClusterOptions{Namespace: "convergence", Provider: "direct", OpenAIKey: "sk-test-openai", AnthropicKey: "sk-ant-test", StandinSalt: goldenSalt}
		},
		"direct-norm": func() *ClusterOptions {
			return &ClusterOptions{
				Namespace: "convergence", Provider: "direct", OpenAIKey: "sk-test-openai", AnthropicKey: "sk-ant-test", StandinSalt: goldenSalt,
				ModelsFile: modelsFile(t, "pinball:\n  normalize_reasoning_effort: true\n"),
			}
		},
		"copilot-full": func() *ClusterOptions {
			return &ClusterOptions{
				Namespace: "convergence", Provider: "copilot", CopilotToken: "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789", StandinSalt: goldenSalt,
				DiscoverModels: true, SystemPrompt: prompts.Settings{Enabled: true}, RequestLogDB: "postgres://db/x",
				ModelsFile: modelsFile(t, goldenModelsFile),
			}
		},
		"direct-light-openai": func() *ClusterOptions {
			return &ClusterOptions{
				Namespace: "convergence", Provider: "direct", OpenAIKey: "sk-test-openai", AnthropicKey: "sk-ant-test", StandinSalt: goldenSalt,
				ModelsFile: modelsFile(t, "direct:\n  claude-haiku-5.5: openai:gpt-x-mini\n"),
			}
		},
		"direct-light-openai-norm": func() *ClusterOptions {
			return &ClusterOptions{
				Namespace: "convergence", Provider: "direct", OpenAIKey: "sk-test-openai", AnthropicKey: "sk-ant-test", StandinSalt: goldenSalt,
				SystemPrompt: prompts.Settings{Enabled: true}, RequestLogDB: "postgres://db/x",
				ModelsFile: modelsFile(t, goldenLightOpenAIFile),
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			golden.Check(t, filepath.Join("testdata", "golden", name+".config.yaml"), []byte(cfgData(t, opts())))
		})
	}
}
