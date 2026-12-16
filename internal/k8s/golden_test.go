package k8s

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/jeefy/convergence/internal/golden"
	"github.com/jeefy/convergence/internal/prompts"
	"gopkg.in/yaml.v3"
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

// goldenLightOpenAIFile puts an OpenAI model on the light tier, turns on
// normalized reasoning effort and adds a pool model with its own provider.
const goldenLightOpenAIFile = `direct:
  claude-haiku-5.5: openai:gpt-x-mini
pinball:
  normalize_reasoning_effort: true
  models:
    gpt-x:
      tier: standard
      provider: openai
`

// goldenOpenRouterFile serves a tier, a pool model and two passthroughs from
// OpenRouter: the shared provider and a custom base URL.
const goldenOpenRouterFile = `copilot:
  claude-haiku-5.5: openrouter:anthropic/claude-haiku-5.5
pinball:
  normalize_reasoning_effort: true
  models:
    neon: {tier: heavy, provider: openrouter, model: google/gemini-4-neon}
passthrough:
  or-sonnet: {provider: openrouter, model: anthropic/claude-sonnet-5.5}
  or-stub: {provider: openrouter, model: anthropic/claude-opus-5.5, base_url: 'http://stub:8080/v1'}
`

// goldenFailoverFile has the live chain shapes: a key on both routes, a size
// guard, completions-only local steps with and without a base path, and
// OpenRouter steps on the shared provider and on a passthrough's endpoint.
const goldenFailoverFile = `pinball:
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

// goldenOptions are the install options of each golden scenario.
func goldenOptions(t *testing.T) map[string]func() *ClusterOptions {
	return map[string]func() *ClusterOptions{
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
		"openrouter": func() *ClusterOptions {
			return &ClusterOptions{
				Namespace: "convergence", Provider: "copilot", CopilotToken: "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789", StandinSalt: goldenSalt,
				ModelsFile: modelsFile(t, goldenOpenRouterFile),
			}
		},
		"failover": func() *ClusterOptions {
			return &ClusterOptions{
				Namespace: "convergence", Provider: "copilot", CopilotToken: "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789", StandinSalt: goldenSalt,
				SystemPrompt: prompts.Settings{Enabled: true, Defaults: new(bool), Extra: "Be brief."}, RequestLogDB: "postgres://db/x",
				ModelsFile: modelsFile(t, goldenFailoverFile),
			}
		},
	}
}

// TestGoldenConfig pins the agentgateway config (Secret agentgateway-config)
// byte for byte, so template refactors prove they change nothing. Regenerate
// after an intended change with: go test ./internal/k8s -run TestGolden -update
func TestGoldenConfig(t *testing.T) {
	for name, opts := range goldenOptions(t) {
		t.Run(name, func(t *testing.T) {
			golden.Check(t, filepath.Join("testdata", "golden", name+".config.yaml"), []byte(cfgData(t, opts())))
		})
	}
}

// agentgateway expands $NAME and ${NAME} anywhere in its config, comments
// included, and refuses to start when a name is unset. In every golden
// scenario, the gateway container must set each variable its config reads,
// and no comment in the config has a $.
func TestGoldenEnvReferencesAreSet(t *testing.T) {
	ref := regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)
	for name, opts := range goldenOptions(t) {
		t.Run(name, func(t *testing.T) {
			// One render: a second RenderManifests of the same options fails
			// once a scenario sets RequestLogPostgres.
			docs := renderDocs(t, opts())
			cfg := configOf(t, docs)
			env := map[string]bool{}
			for _, n := range gatewayEnv(t, docs) {
				env[n] = true
			}
			for _, m := range ref.FindAllStringSubmatch(cfg, -1) {
				if !env[m[1]] {
					t.Errorf("the gateway config reads $%s, which the agentgateway container does not set", m[1])
				}
			}
			for i, line := range strings.Split(cfg, "\n") {
				if _, comment, ok := strings.Cut(line, "#"); ok && strings.Contains(comment, "$") {
					t.Errorf("config line %d: $ in a comment: %s", i+1, strings.TrimSpace(line))
				}
			}
		})
	}
}

// TestGoldenFailoverMatchesLocal: a cluster serves the same chains as the
// local stack. Both failover goldens render the same models file (the local
// goldenFailover has goldenFailoverFile's body), so their retry policies,
// providers, virtual models and models are equal. Only the copilot-api
// address and the comments differ.
func TestGoldenFailoverMatchesLocal(t *testing.T) {
	local := readGoldenLLM(t, filepath.Join("..", "templates", "testdata", "golden", "failover.agentgateway.yaml"))
	cluster := readGoldenLLM(t, filepath.Join("testdata", "golden", "failover.config.yaml"))
	if local.Policies["retry"] == nil || len(local.Providers) == 0 || len(local.VirtualModels) == 0 || len(local.Models) == 0 {
		t.Fatal("the local failover golden has no retry policy, providers, virtual models or models")
	}
	if !reflect.DeepEqual(cluster.Policies["retry"], local.Policies["retry"]) {
		t.Errorf("retry = %v, local has %v", cluster.Policies["retry"], local.Policies["retry"])
	}
	for _, kind := range []struct {
		name           string
		cluster, local []map[string]any
	}{
		{"provider", withoutCopilotURL(cluster.Providers), withoutCopilotURL(local.Providers)},
		{"virtual model", cluster.VirtualModels, local.VirtualModels},
		{"model", cluster.Models, local.Models},
	} {
		if len(kind.cluster) != len(kind.local) {
			t.Errorf("%d %ss, local has %d", len(kind.cluster), kind.name, len(kind.local))
		}
		for i := range min(len(kind.cluster), len(kind.local)) {
			if !reflect.DeepEqual(kind.cluster[i], kind.local[i]) {
				t.Errorf("%s %d differs from the local one:\ncluster: %v\nlocal:   %v", kind.name, i, kind.cluster[i], kind.local[i])
			}
		}
	}
}

// goldenLLM is the llm: section of a golden gateway config.
type goldenLLM struct {
	Policies      map[string]any
	Providers     []map[string]any
	VirtualModels []map[string]any `yaml:"virtualModels"`
	Models        []map[string]any
}

// readGoldenLLM reads the llm: section of a golden gateway config.
func readGoldenLLM(t *testing.T, path string) goldenLLM {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ LLM goldenLLM }
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return doc.LLM
}

// withoutCopilotURL drops the copilot-api address, a compose service locally
// and a Service name on a cluster.
func withoutCopilotURL(providers []map[string]any) []map[string]any {
	for _, p := range providers {
		if params, ok := p["params"].(map[string]any); ok && p["name"] == "copilot-completions" {
			delete(params, "baseUrl")
		}
	}
	return providers
}

// gatewayEnv lists the env names of the agentgateway container.
func gatewayEnv(t *testing.T, docs []map[string]any) []string {
	t.Helper()
	for _, d := range docs {
		meta, _ := d["metadata"].(map[string]any)
		if d["kind"] != "Deployment" || meta["name"] != "agentgateway" {
			continue
		}
		spec, _ := d["spec"].(map[string]any)
		tmpl, _ := spec["template"].(map[string]any)
		pod, _ := tmpl["spec"].(map[string]any)
		containers, _ := pod["containers"].([]any)
		for _, c := range containers {
			container, _ := c.(map[string]any)
			if container["name"] != "agentgateway" {
				continue
			}
			var names []string
			env, _ := container["env"].([]any)
			for _, e := range env {
				entry, _ := e.(map[string]any)
				if name, ok := entry["name"].(string); ok {
					names = append(names, name)
				}
			}
			return names
		}
	}
	t.Fatal("agentgateway container not found")
	return nil
}
