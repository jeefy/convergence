package templates

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/jeefy/convergence/internal/config"
	"github.com/jeefy/convergence/internal/prompts"
	"gopkg.in/yaml.v3"
)

const (
	salt         = "salt-0123456789abcdef"
	copilotTok   = "gho_secretcopilot"
	openAIKey    = "sk-secret-openai"
	anthropicKey = "sk-ant-secret"
)

func render(t *testing.T, mutate func(*config.Config)) (string, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.StandinSalt = salt
	cfg.CopilotToken = copilotTok
	cfg.OpenAIKey = openAIKey
	cfg.AnthropicKey = anthropicKey
	mutate(cfg)
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatalf("RenderAssets: %v", err)
	}
	files := map[string]string{}
	for _, f := range append(publicFiles, EnvFile) {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		files[f] = string(b)
	}
	return dir, files
}

func TestRenderAllProvidersAndEngines(t *testing.T) {
	for _, engine := range []string{"docker", "podman"} {
		for _, prov := range []config.ProviderType{config.ProviderCopilot, config.ProviderDirect, config.ProviderOllama} {
			t.Run(engine+"/"+string(prov), func(t *testing.T) {
				dir, files := render(t, func(c *config.Config) { c.Engine = engine; c.Provider = prov })

				for _, f := range publicFiles {
					for _, secret := range []string{salt, copilotTok, openAIKey, anthropicKey} {
						if strings.Contains(files[f], secret) {
							t.Errorf("%s leaks a secret", f)
						}
					}
					assertPerm(t, filepath.Join(dir, f), 0o644)
				}
				assertPerm(t, filepath.Join(dir, EnvFile), 0o600)
				assertPerm(t, dir, 0o755)

				compose, env := files[ComposeFile], files[EnvFile]
				if !strings.Contains(env, "STANDIN_SALT='"+salt+"'") {
					t.Errorf(".env missing salt")
				}
				hasCopilot := strings.Contains(compose, "copilot-api:")
				if hasCopilot && !strings.Contains(compose, "./copilot-api-bunfig.toml:/app/bunfig.toml:ro") {
					t.Errorf("copilot-api must preload the idle-timeout shim")
				}
				if hasCopilot != (prov == config.ProviderCopilot) {
					t.Errorf("copilot-api service present=%v for provider %s", hasCopilot, prov)
				}
				if (prov == config.ProviderCopilot) != strings.Contains(env, "GH_TOKEN='"+copilotTok+"'") {
					t.Errorf(".env GH_TOKEN presence wrong for %s", prov)
				}
				if (prov == config.ProviderDirect) != strings.Contains(env, "OPENAI_API_KEY='"+openAIKey+"'") {
					t.Errorf(".env OPENAI_API_KEY presence wrong for %s", prov)
				}
				if prov == config.ProviderDirect && !strings.Contains(files["agentgateway.yaml"], `apiKey: "$ANTHROPIC_API_KEY"`) {
					t.Errorf("agentgateway.yaml must reference keys via env")
				}
			})
		}
	}
}

func TestRenderOpenShellSandbox(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Sandbox = config.SandboxOpenShell
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatalf("RenderAssets with openshell: %v", err)
	}

	composeData, err := os.ReadFile(filepath.Join(dir, ComposeFile))
	if err != nil {
		t.Fatalf("read compose file: %v", err)
	}
	if !strings.Contains(string(composeData), "openshell:") {
		t.Errorf("expected openshell service in compose file")
	}

	tomlData, err := os.ReadFile(filepath.Join(dir, "openshell.toml"))
	if err != nil {
		t.Fatalf("read openshell.toml: %v", err)
	}
	if !strings.Contains(string(tomlData), "version = 2") {
		t.Errorf("expected schema version 2 in openshell.toml")
	}
	if !strings.Contains(string(tomlData), `compute_driver = "docker"`) || strings.Contains(string(composeData), "label=disable") {
		t.Error("Docker must retain its driver and SELinux labeling")
	}
}

func TestRenderOpenShellSocket(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Sandbox = config.SandboxOpenShell
	dir := t.TempDir()
	socket := "/run/user/1000/podman/$special.sock"
	if err := RenderAssetsWithSocket(cfg, dir, "podman", socket); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, ComposeFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `source: "/run/user/1000/podman/$$special.sock"`) ||
		!strings.Contains(string(data), "target: /var/run/docker.sock") {
		t.Fatalf("OpenShell socket not rendered correctly:\n%s", data)
	}
	if runtime.GOOS == "linux" && !strings.Contains(string(data), "label=disable") {
		t.Fatal("Podman OpenShell must be able to access the host socket on SELinux")
	}
	toml, err := os.ReadFile(filepath.Join(dir, "openshell.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(toml), `compute_driver = "podman"`) ||
		!strings.Contains(string(toml), "[openshell.drivers.podman]") ||
		strings.Contains(string(toml), "sandbox_label") {
		t.Fatalf("unexpected Podman driver config:\n%s", toml)
	}
}

func TestRenderBindsLoopbackByDefault(t *testing.T) {
	_, files := render(t, func(c *config.Config) { c.Provider = config.ProviderCopilot })
	for _, want := range []string{"127.0.0.1:3000:3000", "127.0.0.1:15020:15020", "127.0.0.1:9102:9102", "127.0.0.1:9201:9201", "127.0.0.1:4141:4141"} {
		if !strings.Contains(files[ComposeFile], `"`+want+`"`) {
			t.Errorf("compose missing port mapping %s", want)
		}
	}
}

func TestRenderHonorsBindAddressAndPort(t *testing.T) {
	_, files := render(t, func(c *config.Config) { c.BindAddress = "0.0.0.0"; c.GatewayPort = 8080 })
	if !strings.Contains(files[ComposeFile], `"0.0.0.0:8080:3000"`) {
		t.Errorf("compose missing 0.0.0.0:8080:3000")
	}
	if strings.Contains(files[ComposeFile], `"127.0.0.1:`) {
		t.Errorf("compose still binds loopback")
	}
}

func TestRenderTightensExistingPerms(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agentgateway.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, EnvFile), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RenderAssets(config.DefaultConfig(), dir); err != nil {
		t.Fatal(err)
	}
	assertPerm(t, dir, 0o755)
	assertPerm(t, filepath.Join(dir, "agentgateway.yaml"), 0o644)
	assertPerm(t, filepath.Join(dir, EnvFile), 0o600)
}

func assertPerm(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); runtime.GOOS != "windows" && got != want {
		t.Errorf("%s: perm %o, want %o", filepath.Base(path), got, want)
	}
}

// agentgateway expands $NAME anywhere in its config, comments included, and
// fails on unset names: only the provider key variables may appear.
func TestAgentgatewayOnlyReferencesProvidedEnv(t *testing.T) {
	_, files := render(t, func(c *config.Config) { c.Provider = config.ProviderDirect })
	allowed := map[string]bool{"$OPENAI_API_KEY": true, "$ANTHROPIC_API_KEY": true, "$REQUEST_LOG_DB_URL": true}
	for _, m := range regexp.MustCompile(`\$[A-Za-z_{][A-Za-z0-9_]*`).FindAllString(files["agentgateway.yaml"], -1) {
		if !allowed[m] {
			t.Errorf("unexpected env reference %s in agentgateway.yaml", m)
		}
	}
}

// The gateway template takes model names only from internal/models, and a $
// in one of its comments would be expanded, whichever branch renders it.
func TestAgentgatewayTemplateSource(t *testing.T) {
	src, err := assetsFS.ReadFile("assets/agentgateway.yaml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"claude-", "gemini-", "gpt-"} {
		if strings.Contains(string(src), name) {
			t.Errorf("template hardcodes model name %q", name)
		}
	}
	for i, line := range strings.Split(string(src), "\n") {
		if _, comment, ok := strings.Cut(line, "#"); ok && strings.Contains(comment, "$") {
			t.Errorf("agentgateway.yaml.tmpl:%d: $ in a comment: %s", i+1, strings.TrimSpace(line))
		}
	}
}

func TestFailClosedByDefaultAndFailOpenOptIn(t *testing.T) {
	_, files := render(t, func(c *config.Config) {})
	ag := files["agentgateway.yaml"]
	if !strings.Contains(ag, "failureMode: failClosed") || strings.Contains(ag, "failureMode: failOpen") {
		t.Errorf("default must be failClosed:\n%s", ag)
	}
	if !strings.Contains(ag, "failureMode: allow") {
		t.Errorf("pinball ext_authz must stay allow")
	}
	_, files = render(t, func(c *config.Config) { c.FailOpen = true })
	if !strings.Contains(files["agentgateway.yaml"], "failureMode: failOpen") {
		t.Errorf("fail_open must render failOpen")
	}
}

// Model names/ids come only from internal/models: a models.yaml override must
// show up in both generated files, and the defaults of other providers must not.
func TestTemplatesDrivenByModels(t *testing.T) {
	dir, _ := render(t, func(c *config.Config) { c.Provider = config.ProviderOllama })
	if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte("ollama:\n  claude-haiku-5.5: tiny:1b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Provider = config.ProviderOllama
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatal(err)
	}
	ag, _ := os.ReadFile(filepath.Join(dir, "agentgateway.yaml"))
	pb, _ := os.ReadFile(filepath.Join(dir, "pinball.yaml"))
	if !strings.Contains(string(ag), "params: {model: tiny:1b}") {
		t.Errorf("override missing from agentgateway.yaml")
	}
	for _, f := range []string{string(ag), string(pb)} {
		for _, stale := range []string{"gemini", "gpt-4o", "claude-3", "llama3.2"} {
			if strings.Contains(f, stale) {
				t.Errorf("stale hardcoded name %q rendered", stale)
			}
		}
	}
	for _, want := range []string{"light: [claude-haiku-5.5]", "standard: [claude-sonnet-5.5]", "heavy: [claude-opus-5.5]", "standard: 1", "heavy: 3"} {
		if !strings.Contains(string(pb), want) {
			t.Errorf("pinball.yaml missing %q:\n%s", want, pb)
		}
	}
}

func TestMissingMappingFailsRender(t *testing.T) {
	cfg := config.DefaultConfig()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte("gemini:\n  x: y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RenderAssets(cfg, dir); err == nil {
		t.Fatal("gemini override must fail rendering")
	}
}

func TestComposeHasLoggingAndHealthDeps(t *testing.T) {
	_, files := render(t, func(c *config.Config) { c.Provider = config.ProviderCopilot })
	c := files[ComposeFile]
	if n := strings.Count(c, "max-size"); n != 4 {
		t.Errorf("logging on %d services, want 4", n)
	}
	if n := strings.Count(c, "condition: service_healthy"); n != 2 {
		t.Errorf("healthy deps %d, want 2", n)
	}
	if !strings.Contains(c, "stand-in:\n        condition: service_started") {
		t.Errorf("expected stand-in to have condition: service_started")
	}
}

// Some podman versions split healthcheck CMD arguments on whitespace, turning
// `python3 -c "import x; ..."` into a SyntaxError (seen on the CI runner:
// containers stayed unhealthy). The inline python must contain no spaces.
func TestHealthcheckPythonHasNoWhitespace(t *testing.T) {
	_, files := render(t, func(c *config.Config) { c.Provider = config.ProviderCopilot })
	re := regexp.MustCompile(`"python3", "-c", "([^"]*)"`)
	m := re.FindAllStringSubmatch(files[ComposeFile], -1)
	if len(m) != 1 {
		t.Fatalf("found %d python healthchecks, want 1", len(m))
	}
	for _, g := range m {
		if strings.ContainsAny(g[1], " \t;") {
			t.Errorf("healthcheck code must not contain whitespace or ';': %q", g[1])
		}
	}
}

func TestCustomImageOverrides(t *testing.T) {
	customAGW := "ghcr.io/agentgateway/agentgateway:sha-1234567"
	customStandIn := "ghcr.io/jeefy/stand-in:sha-abcdef"
	customPinball := "ghcr.io/jeefy/pinball:dev"
	customCopilot := "ghcr.io/ericc-ch/copilot-api:edge"

	_, files := render(t, func(c *config.Config) {
		c.Provider = config.ProviderCopilot
		c.ImageAgentGateway = customAGW
		c.ImageStandIn = customStandIn
		c.ImagePinball = customPinball
		c.ImageCopilotAPI = customCopilot
	})

	compose := files[ComposeFile]
	for _, expected := range []string{customAGW, customStandIn, customPinball, customCopilot} {
		if !strings.Contains(compose, expected) {
			t.Errorf("compose file does not contain overridden image %s", expected)
		}
	}
}

func TestAgentgatewayExposesPinballPickAsResponseHeaders(t *testing.T) {
	_, files := render(t, func(c *config.Config) { c.Provider = config.ProviderCopilot })
	for _, h := range []string{"x-pinball-model", "x-pinball-tier", "x-pinball-reason"} {
		if !strings.Contains(files["agentgateway.yaml"], h+`: 'default(extauthz.`) {
			t.Errorf("agentgateway config missing response header %s", h)
		}
	}
}

func TestPassthroughRendered(t *testing.T) {
	dir, _ := render(t, func(c *config.Config) { c.Provider = config.ProviderCopilot })
	y := "passthrough:\n  glm-5.2: {provider: ollama, model: glm-5.2}\n  fable: {provider: copilot, model: claude-fable-5}\n"
	if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Provider = config.ProviderCopilot
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "agentgateway.yaml"))
	ag := string(b)
	for _, want := range []string{
		"- name: glm-5.2\n      provider: {reference: ollama-local}\n      params: {model: glm-5.2}",
		"- name: fable\n      provider: {reference: copilot-completions}\n      params: {model: claude-fable-5}",
		"- name: ollama-local",   // provider rendered because a passthrough uses it
		`in ["auto", "pinball"]`, // pinball only runs for these names
	} {
		if !strings.Contains(ag, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(ag, "- name: fable\n      visibility") {
		t.Error("passthrough must be public")
	}
}

func TestAccessLogPinballAttributes(t *testing.T) {
	_, files := render(t, func(c *config.Config) {})
	var parsed struct {
		FrontendPolicies struct {
			AccessLog struct {
				Add map[string]string `yaml:"add"`
			} `yaml:"accessLog"`
		} `yaml:"frontendPolicies"`
	}
	if err := yaml.Unmarshal([]byte(files["agentgateway.yaml"]), &parsed); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"pinball.model", "pinball.tier", "pinball.reason"} {
		if !strings.Contains(parsed.FrontendPolicies.AccessLog.Add[k], "extauthz.") {
			t.Errorf("accessLog.add[%s] missing: %v", k, parsed.FrontendPolicies.AccessLog.Add)
		}
	}
}

func TestRequestLogDBOffByDefaultAndSecretWhenSet(t *testing.T) {
	_, files := render(t, func(c *config.Config) {})
	if strings.Contains(files["agentgateway.yaml"], "database") || strings.Contains(files[EnvFile], "REQUEST_LOG_DB_URL") {
		t.Errorf("request log database must be off by default")
	}
	const dsn = "postgres://u:pw@db:5432/ag" //nolint:gosec // fake DSN fixture
	_, files = render(t, func(c *config.Config) { c.RequestLogDB = dsn })
	ag := files["agentgateway.yaml"]
	if !strings.Contains(ag, "llm: full") || !strings.Contains(ag, `url: "$REQUEST_LOG_DB_URL"`) {
		t.Errorf("database not rendered:\n%s", ag)
	}
	if strings.Contains(ag, dsn) || strings.Contains(files[ComposeFile], dsn) {
		t.Errorf("DSN must live only in .env")
	}
	if !strings.Contains(files[EnvFile], "REQUEST_LOG_DB_URL='"+dsn+"'") || !strings.Contains(files[ComposeFile], "REQUEST_LOG_DB_URL:") {
		t.Errorf("DSN not wired through .env/compose")
	}
}

// The optimizer replays candidates as opt-<pinball id> (PINBALL_OPT_MODEL_PREFIX);
// pinball-<id> is visibility internal, so public twins must exist iff the
// request log (and thus the optimizer) is configured.
func TestOptimizerModelTwins(t *testing.T) {
	_, files := render(t, func(c *config.Config) {})
	if strings.Contains(files["agentgateway.yaml"], "name: opt-") {
		t.Errorf("opt- twins must not render without request_log_db")
	}
	_, files = render(t, func(c *config.Config) { c.RequestLogDB = "postgres://u:pw@db:5432/ag" })
	ag := files["agentgateway.yaml"]
	for _, n := range []string{"claude-haiku-5.5", "claude-sonnet-5.5", "claude-opus-5.5"} {
		if !strings.Contains(ag, "- name: opt-"+n+"\n") {
			t.Errorf("missing opt-%s twin:\n%s", n, ag)
		}
	}
}

func TestOTelTracingOffByDefaultAndRenderedWhenSet(t *testing.T) {
	_, files := render(t, func(c *config.Config) {})
	if strings.Contains(files["agentgateway.yaml"], "tracing:") {
		t.Errorf("tracing must not render without otel.endpoint")
	}
	_, files = render(t, func(c *config.Config) { c.OTel = config.OTel{Endpoint: "collector:4317"} })
	ag := files["agentgateway.yaml"]
	for _, want := range []string{"frontendPolicies:", "host: collector:4317", "protocol: grpc", "randomSampling: 1", `service.name: '"convergence"'`, "caller:", "pinball.tier:"} {
		if !strings.Contains(ag, want) {
			t.Errorf("missing %q in:\n%s", want, ag)
		}
	}
	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(ag), &parsed); err != nil {
		t.Fatalf("rendered config is not YAML: %v", err)
	}
	_, files = render(t, func(c *config.Config) { c.OTel = config.OTel{Endpoint: "c:4318", Protocol: "http", Sample: 0.25} })
	if ag := files["agentgateway.yaml"]; !strings.Contains(ag, "protocol: http") || !strings.Contains(ag, "randomSampling: 0.25") {
		t.Errorf("protocol/sample not rendered:\n%s", ag)
	}
}

func TestOTelInvalidRejected(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.OTel = config.OTel{Endpoint: "c:1", Protocol: "udp"}
	if err := RenderAssets(cfg, t.TempDir()); err == nil {
		t.Errorf("invalid protocol must fail")
	}
}

func TestStandinPatternsFile(t *testing.T) {
	_, files := render(t, func(c *config.Config) { c.StandinPatternsFile = "/tmp/p.yaml" })
	for _, want := range []string{"STANDIN_PATTERNS_FILE: /etc/stand-in/patterns.yaml", "- /tmp/p.yaml:/etc/stand-in/patterns.yaml:ro"} {
		if !strings.Contains(files["docker-compose.yaml"], want) {
			t.Errorf("compose missing %q", want)
		}
	}
	_, files = render(t, func(c *config.Config) {})
	if strings.Contains(files["docker-compose.yaml"], "PATTERNS") {
		t.Error("unset must not render patterns")
	}
}

func TestPassthroughEndpointRendered(t *testing.T) {
	dir, _ := render(t, func(c *config.Config) { c.Provider = config.ProviderCopilot })
	y := "passthrough:\n  glm-5.2: {provider: ollama, model: glm-5.2, base_url: 'https://ollama.com', api_key_env: OLLAMA_CLOUD_KEY}\n  glm-5.1: {provider: ollama, model: glm-5.1, base_url: 'https://ollama.com', api_key_env: OLLAMA_CLOUD_KEY}\n  gemma4: {provider: ollama, model: gemma4}\n"
	if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OLLAMA_CLOUD_KEY", "secret-value")
	cfg := config.DefaultConfig()
	cfg.Provider = config.ProviderCopilot
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatal(err)
	}
	read := func(f string) string { b, _ := os.ReadFile(filepath.Join(dir, f)); return string(b) }
	ag, comp, env := read("agentgateway.yaml"), read("docker-compose.yaml"), read(".env")
	for _, want := range []string{
		"- name: ollama-ep1\n      provider: ollama\n      params:\n        baseUrl: https://ollama.com\n        apiKey: \"${OLLAMA_CLOUD_KEY}\"",
		"- name: glm-5.2\n      provider: {reference: ollama-ep1}",
		"- name: glm-5.1\n      provider: {reference: ollama-ep1}",
		"- name: gemma4\n      provider: {reference: ollama-local}",
	} {
		if !strings.Contains(ag, want) {
			t.Errorf("agentgateway.yaml missing %q", want)
		}
	}
	if strings.Count(ag, "- name: ollama-ep") != 1 {
		t.Error("same endpoint must render one provider")
	}
	if strings.Contains(ag, "secret-value") || strings.Contains(comp, "secret-value") {
		t.Error("key leaked into a public file")
	}
	if !strings.Contains(comp, "OLLAMA_CLOUD_KEY: ${OLLAMA_CLOUD_KEY:-}") || !strings.Contains(env, "OLLAMA_CLOUD_KEY='secret-value'") {
		t.Error("env plumbing missing")
	}
}

func TestExtProcTimeoutRendered(t *testing.T) {
	_, files := render(t, func(c *config.Config) {})
	if !strings.Contains(files["agentgateway.yaml"], "requestTimeout: 5s") {
		t.Errorf("default must render requestTimeout: 5s")
	}
	_, files = render(t, func(c *config.Config) { c.ExtProcTimeout = "60s" })
	ag := files["agentgateway.yaml"]
	if !strings.Contains(ag, "requestTimeout: 60s") || strings.Contains(ag, "requestTimeout: 5s") {
		t.Errorf("override must render requestTimeout: 60s:\n%s", ag)
	}
}

// system_prompt renders a CEL request transformation on every model whose
// embedded prompt literal decodes back to the exact configured text.
func TestSystemPromptOffByDefaultAndRenderedWhenSet(t *testing.T) {
	_, files := render(t, func(c *config.Config) {})
	if strings.Contains(files["agentgateway.yaml"], "transformation:") {
		t.Errorf("prompt transformation must not render by default")
	}
	sp := prompts.Settings{Enabled: true, Extra: "key: looks like yaml\n- and a \"quoted\" list # with comment"}
	_, files = render(t, func(c *config.Config) {
		c.SystemPrompt = sp
		c.RequestLogDB = "postgres://u:p@db/x"
	})
	ag := files["agentgateway.yaml"]
	var parsed struct {
		LLM struct {
			Models []struct {
				Name           string
				Transformation map[string]string
			}
		} `yaml:"llm"`
	}
	if err := yaml.Unmarshal([]byte(ag), &parsed); err != nil {
		t.Fatalf("rendered config is not YAML: %v\n%s", err, ag)
	}
	if len(parsed.LLM.Models) < 2 {
		t.Fatalf("expected models in:\n%s", ag)
	}
	optTwins := 0
	for _, m := range parsed.LLM.Models {
		// optimizer replays come from the request log, which already holds the prompt
		if strings.HasPrefix(m.Name, "opt-") {
			optTwins++
			if len(m.Transformation) != 0 {
				t.Errorf("model %s: opt- twins must not prepend the prompt again", m.Name)
			}
			continue
		}
		for _, k := range []string{"messages", "system", "instructions"} {
			if !strings.Contains(m.Transformation[k], sp.CELString()) {
				t.Errorf("model %s: transformation %s missing prompt literal: %q", m.Name, k, m.Transformation[k])
			}
		}
	}
	if optTwins == 0 {
		t.Errorf("expected opt- twin models to be rendered")
	}
	bad := config.DefaultConfig()
	bad.StandinSalt = salt
	bad.SystemPrompt = prompts.Settings{Enabled: true, Extra: "use $HOME"}
	if err := RenderAssets(bad, t.TempDir()); err == nil {
		t.Errorf("'$' in system prompt must be rejected")
	}
}

// Passthrough models are served to clients like the tier models, so they get the prompt too.
func TestSystemPromptOnPassthroughModels(t *testing.T) {
	dir, _ := render(t, func(c *config.Config) { c.Provider = config.ProviderCopilot })
	y := "passthrough:\n  fable: {provider: copilot, model: claude-fable-5}\n"
	if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Provider = config.ProviderCopilot
	cfg.SystemPrompt = prompts.Settings{Enabled: true}
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "agentgateway.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		LLM struct {
			Models []struct {
				Name           string
				Transformation map[string]string
			}
		} `yaml:"llm"`
	}
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("rendered config is not YAML: %v", err)
	}
	for _, m := range parsed.LLM.Models {
		if m.Name != "fable" {
			continue
		}
		for _, k := range []string{"messages", "system", "instructions"} {
			if !strings.Contains(m.Transformation[k], cfg.SystemPrompt.CELString()) {
				t.Errorf("passthrough model: transformation %s missing prompt literal: %q", k, m.Transformation[k])
			}
		}
		return
	}
	t.Fatalf("passthrough model not rendered:\n%s", raw)
}

// Copilot ignores, for Claude models, system text sent as content parts or as
// the developer role. Every model served by Copilot must normalise it; other
// providers must be left alone.
func TestCopilotSystemTextNormalised(t *testing.T) {
	type parsedModels struct {
		LLM struct {
			Models []struct {
				Name                string
				Provider            struct{ Reference string }
				FinalTransformation map[string]string `yaml:"finalTransformation"`
			}
		} `yaml:"llm"`
	}
	_, files := render(t, func(c *config.Config) {
		c.Provider = config.ProviderCopilot
		c.RequestLogDB = "postgres://db/x"
	})
	var p parsedModels
	if err := yaml.Unmarshal([]byte(files["agentgateway.yaml"]), &p); err != nil {
		t.Fatalf("rendered config is not YAML: %v", err)
	}
	if len(p.LLM.Models) < 6 {
		t.Fatalf("expected tier models and opt- twins, got %d", len(p.LLM.Models))
	}
	for _, m := range p.LLM.Models {
		expr := m.FinalTransformation["messages"]
		if m.Provider.Reference != "copilot-completions" {
			t.Fatalf("copilot render has model %s on %s", m.Name, m.Provider.Reference)
		}
		for _, want := range []string{
			// leading system/developer text becomes one plain-text system message,
			// later system/developer messages go to user role
			`m.role in ["system", "developer"]`,
			`{"role": m == first ? "system" : "user", "content":`,
			`.join("\n\n")`,
			"m.content != null",
			// a client breakpoint is kept, also on a demoted message; the first
			// message defaults to one unless the client already sends four
			`has(m.copilot_cache_control) ? {"copilot_cache_control": m.copilot_cache_control}`,
			`m == first && marks < 4 ? {"copilot_cache_control": {"type": "ephemeral"}}`,
			// default breakpoint on the last message: only when the client sent
			// none, never on an assistant message, only on a continuing or agentic
			// request, and never where it would be a fifth marker
			`marks == 0 && last.role in ["user", "tool", "system", "developer"]`,
			`type(last.content) == string ? last.content != "" : type(last.content) == list && size(last.content) > 0`,
			`ms.exists(x, x.role in ["assistant", "tool"])`,
			`has(llmRequest.tools) && llmRequest.tools.with(t, type(t) == list && size(t) > 0)`,
			`size(ms.filter(x, x == first || x == last)) <= 4`,
			`tail && m == last ? n.merge({"copilot_cache_control": {"type": "ephemeral"}}) : n`,
		} {
			if !strings.Contains(expr, want) {
				t.Errorf("model %s: finalTransformation lacks %q: %q", m.Name, want, expr)
			}
		}
		// The first and last message are bound once. Indexing the list inside
		// the map body walks it for every message (quadratic on long histories).
		if n := strings.Count(expr, "llmRequest.messages") + strings.Count(expr, "ms["); n != 3 {
			t.Errorf("model %s: finalTransformation indexes the message list %d times, want ms[0] and ms[size(ms) - 1] once each: %q", m.Name, n-1, expr)
		}
	}
	// Non-Copilot models must not get the Copilot messages transformation
	// (light-tier models still carry output/reasoning clamps).
	_, files = render(t, func(c *config.Config) {})
	var nonCopilot parsedModels
	if err := yaml.Unmarshal([]byte(files["agentgateway.yaml"]), &nonCopilot); err != nil {
		t.Fatalf("rendered non-copilot config is not YAML: %v", err)
	}
	for _, m := range nonCopilot.LLM.Models {
		if m.FinalTransformation["messages"] != "" {
			t.Errorf("non-Copilot model %s must not rewrite messages", m.Name)
		}
	}
}

func TestLightTierOutputClamp(t *testing.T) {
	type parsedModels struct {
		LLM struct {
			Models []struct {
				Name                string
				FinalTransformation map[string]string `yaml:"finalTransformation"`
			}
		} `yaml:"llm"`
	}
	// Copilot: light tier clamps reasoning_effort to "low" and output tokens to 4096;
	// standard/heavy/opt- twins stay unclamped.
	_, files := render(t, func(c *config.Config) {
		c.Provider = config.ProviderCopilot
		c.RequestLogDB = "postgres://db/x"
	})
	var p parsedModels
	if err := yaml.Unmarshal([]byte(files["agentgateway.yaml"]), &p); err != nil {
		t.Fatalf("rendered copilot config is not YAML: %v", err)
	}
	var sawLight, sawStandard bool
	for _, m := range p.LLM.Models {
		ft := m.FinalTransformation
		switch m.Name {
		case "pinball-claude-haiku-5.5":
			sawLight = true
			if !strings.Contains(ft["reasoning_effort"], `"low"`) {
				t.Errorf("light model missing reasoning_effort clamp: %q", ft["reasoning_effort"])
			}
			if !strings.Contains(ft["max_completion_tokens"], "4096") || !strings.Contains(ft["max_tokens"], "4096") {
				t.Errorf("light model missing max token clamps: %+v", ft)
			}
			if ft["thinking"] != "" {
				t.Errorf("copilot light model should not set Anthropic thinking clamp: %q", ft["thinking"])
			}
		case "pinball-claude-sonnet-5.5", "pinball-claude-opus-5.5", "opt-claude-haiku-5.5":
			sawStandard = true
			if ft["reasoning_effort"] != "" || ft["max_completion_tokens"] != "" || ft["max_tokens"] != "" {
				t.Errorf("non-light model %s must not carry light-tier clamps: %+v", m.Name, ft)
			}
		}
	}
	if !sawLight || !sawStandard {
		t.Fatalf("expected light and standard models, got %+v", p.LLM.Models)
	}

	// Direct (Anthropic): light tier clamps thinking.budget_tokens to 1024 and max_tokens to 4096.
	_, directFiles := render(t, func(c *config.Config) {
		c.Provider = config.ProviderDirect
		c.AnthropicKey = "sk-ant-test"
	})
	var dp parsedModels
	if err := yaml.Unmarshal([]byte(directFiles["agentgateway.yaml"]), &dp); err != nil {
		t.Fatalf("rendered direct config is not YAML: %v", err)
	}
	for _, m := range dp.LLM.Models {
		ft := m.FinalTransformation
		if m.Name == "pinball-claude-haiku-5.5" {
			if !strings.Contains(ft["thinking"], "1024") {
				t.Errorf("anthropic light model missing thinking budget clamp: %+v", ft)
			}
			if !strings.Contains(ft["max_tokens"], "4096") {
				t.Errorf("anthropic light model missing max_tokens clamp: %+v", ft)
			}
		} else if len(ft) > 0 {
			t.Errorf("direct non-light model %s must not have finalTransformation: %+v", m.Name, ft)
		}
	}
}

// With the request log on, the x-agw-caller header is stored as
// request_logs.agentgateway_user, which Pinball's optimizer and insights read.
func TestRequestLogRecordsCaller(t *testing.T) {
	type parsed struct {
		Config struct {
			StandardAttributes struct{ User string } `yaml:"standardAttributes"`
		}
	}
	_, files := render(t, func(c *config.Config) { c.RequestLogDB = "postgres://db/x" })
	var p parsed
	if err := yaml.Unmarshal([]byte(files["agentgateway.yaml"]), &p); err != nil {
		t.Fatalf("rendered config is not YAML: %v", err)
	}
	if want := `default(request.headers["x-agw-caller"], null)`; p.Config.StandardAttributes.User != want {
		t.Errorf("standardAttributes.user = %q, want %q", p.Config.StandardAttributes.User, want)
	}
	_, files = render(t, func(c *config.Config) {})
	if strings.Contains(files["agentgateway.yaml"], "standardAttributes:") {
		t.Errorf("standardAttributes must only render with the request log")
	}
}

// pinball falls back to its packaged pool unless PINBALL_CONFIG names the mounted file,
// so models.yaml overrides would be ignored. Keyword lists must be rendered: the mounted
// file replaces the packaged one, keywords included.
func TestPinballLoadsRenderedConfig(t *testing.T) {
	_, files := render(t, func(*config.Config) {})
	if !strings.Contains(files[ComposeFile], "PINBALL_CONFIG: /etc/pinball/pinball.yaml") {
		t.Error("pinball service must set PINBALL_CONFIG to the mounted pinball.yaml")
	}
	pb := files["pinball.yaml"]
	for _, want := range []string{"heavy_keywords:", `  - "architecture"`, `  - "race condition"`, "light_keywords:", `  - "tl;dr"`} {
		if !strings.Contains(pb, want) {
			t.Errorf("pinball.yaml missing %q:\n%s", want, pb)
		}
	}
}

func TestDiscoverModels(t *testing.T) {
	_, off := render(t, func(c *config.Config) { c.Provider = config.ProviderCopilot })
	for _, f := range []string{"agentgateway.yaml", "docker-compose.yaml"} {
		for _, s := range []string{"PINBALL_DISCOVERY", "pinball-live", `name: "*"`} {
			if strings.Contains(off[f], s) {
				t.Errorf("%s renders %q without discover_models", f, s)
			}
		}
	}

	_, on := render(t, func(c *config.Config) {
		c.Provider = config.ProviderCopilot
		c.DiscoverModels = true
		c.RequestLogDB = "postgres://u:pw@db:5432/ag"
	})
	ag, dc := on["agentgateway.yaml"], on["docker-compose.yaml"]
	for _, want := range []string{"model: pinball-live", "- name: pinball-live", `- name: "opt-*"`, `- name: "*"`, "llmRequest.model.substring(4)"} {
		if !strings.Contains(ag, want) {
			t.Errorf("agentgateway.yaml missing %q", want)
		}
	}
	if strings.Contains(ag, "- name: opt-claude") {
		t.Errorf("copilot opt- twins duplicate the opt-* route:\n%s", ag)
	}
	for _, want := range []string{"PINBALL_DISCOVERY_URL: http://copilot-api:4141/v1/models", "PINBALL_DISCOVERY_CACHE: /tmp/pinball-discovery.json"} {
		if !strings.Contains(dc, want) {
			t.Errorf("docker-compose.yaml missing %q", want)
		}
	}

	_, ol := render(t, func(c *config.Config) {
		c.Provider = config.ProviderOllama
		c.OllamaURL = "http://host.docker.internal:11434/"
		c.DiscoverModels = true
		c.RequestLogDB = "postgres://u:pw@db:5432/ag"
	})
	if !strings.Contains(ol["docker-compose.yaml"], "PINBALL_DISCOVERY_URL: http://host.docker.internal:11434/v1/models") {
		t.Errorf("ollama discovery URL not rendered:\n%s", ol["docker-compose.yaml"])
	}
	if !strings.Contains(ol["agentgateway.yaml"], "- name: opt-") {
		t.Error("ollama opt- twins (pool name differs from upstream id) must stay")
	}

	cfg := config.DefaultConfig()
	cfg.Provider = config.ProviderDirect
	cfg.DiscoverModels = true
	if err := RenderAssets(cfg, t.TempDir()); err == nil || !strings.Contains(err.Error(), "discover_models needs provider copilot or ollama") {
		t.Errorf("direct + discover_models: err = %v", err)
	}
}

func TestTracingCarriesPinballScoreAndEstTokens(t *testing.T) {
	_, files := render(t, func(c *config.Config) {
		c.OTel = config.OTel{Endpoint: "localhost:4317"}
	})
	for _, k := range []string{`pinball.score: 'default(string(extauthz.score), "")'`, `pinball.est_tokens: 'default(string(extauthz.est_tokens), "")'`} {
		if !strings.Contains(files["agentgateway.yaml"], k) {
			t.Errorf("tracing attributes missing %s", k)
		}
	}
}

func TestPinballStickyAndWrappedRendered(t *testing.T) {
	_, off := render(t, func(*config.Config) {})
	if strings.Contains(off["pinball.yaml"], "sticky") || strings.Contains(off["pinball.yaml"], "wrapped_user_messages") {
		t.Error("sticky and wrapped_user_messages must not be rendered by default")
	}
	dir, _ := render(t, func(*config.Config) {})
	y := "pinball:\n  sticky: {sessions: 200, ttl_seconds: 600}\n  wrapped_user_messages: [{prefix: \"<skill>\"}]\n"
	if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RenderAssets(config.DefaultConfig(), dir); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "pinball.yaml"))
	for _, want := range []string{"sticky:\n  sessions: 200\n  ttl_seconds: 600\n", "wrapped_user_messages:\n  - {\"prefix\":\"<skill>\"}\nheavy_keywords:"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("pinball.yaml missing %q:\n%s", want, b)
		}
	}
}

func TestOAuthPassthroughAppendsBeta(t *testing.T) {
	dir, _ := render(t, func(c *config.Config) { c.Provider = config.ProviderCopilot })
	y := "passthrough:\n  claude-a: {provider: anthropic, model: claude-sonnet-4-5, api_key_env: CLAUDE_A_TOKEN, auth: oauth}\n  claude-b: {provider: anthropic, model: claude-sonnet-4-5, api_key_env: CLAUDE_B_TOKEN, auth: oauth}\n"
	if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Provider = config.ProviderCopilot
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "agentgateway.yaml"))
	ag := string(b)
	for _, want := range []string{
		`anthropic-beta: 'json(request.body).model in ["claude-a", "claude-b"] ? `,
		`request.headers["anthropic-beta"] + ",oauth-2025-04-20"`,
		"value: \"${CLAUDE_A_TOKEN}\"",
		"value: \"${CLAUDE_B_TOKEN}\"",
	} {
		if !strings.Contains(ag, want) {
			t.Errorf("missing %q", want)
		}
	}
	// A fixed provider header would replace Claude Code's own betas.
	if strings.Contains(ag, "set: {anthropic-beta:") {
		t.Error("oauth endpoints must not set a fixed anthropic-beta")
	}
	var parsed map[string]any
	if err := yaml.Unmarshal(b, &parsed); err != nil {
		t.Fatalf("agentgateway.yaml is not valid YAML: %v", err)
	}
}

func TestNormalizeReasoningEffort(t *testing.T) {
	off, files := render(t, func(c *config.Config) { c.Provider = config.ProviderCopilot })
	if strings.Contains(files["agentgateway.yaml"], "extauthz.reasoning_effort") {
		t.Error("extauthz.reasoning_effort must not be rendered by default")
	}
	y := "pinball:\n  normalize_reasoning_effort: true\n"
	if err := os.WriteFile(filepath.Join(off, "models.yaml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Provider = config.ProviderCopilot
	if err := RenderAssets(cfg, off); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(off, "agentgateway.yaml"))
	ag := string(b)
	if !strings.Contains(ag, "reasoning_effort: 'json(response.body).reasoning_effort'") {
		t.Error("extAuthz metadata must copy reasoning_effort")
	}
	// merged into the Copilot finalTransformation, not a second key; light tier
	// prefers extauthz.reasoning_effort and falls back to capping to "low".
	if strings.Count(ag, "finalTransformation:") != strings.Count(ag, "\n        reasoning_effort:") {
		t.Errorf("every finalTransformation must carry reasoning_effort:\n%s", ag)
	}
	if !strings.Contains(ag, `default(extauthz.reasoning_effort, "") != "" ? extauthz.reasoning_effort : (has(llmRequest.reasoning_effort) ? "low" : llmRequest.reasoning_effort)`) {
		t.Errorf("light tier with normalize_reasoning_effort must merge extauthz and low clamp:\n%s", ag)
	}
	if !strings.Contains(ag, "messages: |-\n") {
		t.Error("copilot messages transformation lost")
	}
}

func TestImagesRendered(t *testing.T) {
	dir, _ := render(t, func(c *config.Config) { c.Provider = config.ProviderCopilot })
	cfg := config.DefaultConfig()
	cfg.Provider = config.ProviderCopilot
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatal(err)
	}
	ag, _ := os.ReadFile(filepath.Join(dir, "agentgateway.yaml"))
	dc, _ := os.ReadFile(filepath.Join(dir, "docker-compose.yaml"))
	if strings.Contains(string(ag), "copilot-native") || strings.Contains(string(dc), "GH_COPILOT_TOKEN") {
		t.Error("images must be off by default")
	}
	if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte("images: [gpt-image-2.5-flare]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatal(err)
	}
	ag, _ = os.ReadFile(filepath.Join(dir, "agentgateway.yaml"))
	dc, _ = os.ReadFile(filepath.Join(dir, "docker-compose.yaml"))
	for _, want := range []string{
		"- name: copilot-native\n      provider: copilot",
		"- name: gpt-image-2.5-flare\n      provider: {reference: copilot-native}",
	} {
		if !strings.Contains(string(ag), want) {
			t.Errorf("agentgateway.yaml missing %q", want)
		}
	}
	if !strings.Contains(string(dc), "GH_COPILOT_TOKEN: ${GH_TOKEN:?") {
		t.Error("compose agentgateway lacks GH_COPILOT_TOKEN")
	}
	// images on a non-copilot provider is an error
	cfg.Provider = config.ProviderOllama
	if err := RenderAssets(cfg, dir); err == nil {
		t.Error("want error for images without provider copilot")
	}
}

func TestReadEnv(t *testing.T) {
	dir := t.TempDir()
	if got, err := ReadEnv(filepath.Join(dir, "missing")); err != nil || len(got) != 0 {
		t.Fatalf("missing file: %v, %v", got, err)
	}
	if _, err := ReadEnv(dir); err == nil || !strings.HasPrefix(err.Error(), "reading .env: ") {
		t.Fatalf("reading a directory: got %v, want a .env read error", err)
	}
	p := filepath.Join(dir, EnvFile)
	if err := os.WriteFile(p, []byte("# comment\nA='x'\r\nB=''\r\nC='y=z'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadEnv(p)
	if err != nil || len(got) != 3 || got["A"] != "x" || got["B"] != "" || got["C"] != "y=z" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// An existing .env that cannot be read stops the render instead of blanking
// the passthrough keys it holds.
func TestRenderReportsAnUnreadableEnv(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, EnvFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RenderAssets(config.DefaultConfig(), dir); err == nil || !strings.HasPrefix(err.Error(), "reading .env: ") {
		t.Fatalf("got %v, want the .env read error", err)
	}
}

// ReadEnv reads back what RenderAssets writes. A render without the export
// keeps a passthrough key from the existing .env, and an export replaces it.
func TestReadEnvRoundTrip(t *testing.T) {
	dir := t.TempDir()
	y := "passthrough:\n  glm-5.2: {provider: ollama, model: glm-5.2, base_url: 'https://ollama.com', api_key_env: OLLAMA_CLOUD_KEY}\n"
	if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Provider, cfg.StandinSalt, cfg.AnthropicKey = config.ProviderDirect, salt, anthropicKey
	t.Setenv("OLLAMA_CLOUD_KEY", "fake-cloud-key")
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OLLAMA_CLOUD_KEY", "")
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatal(err)
	}
	got, err := ReadEnv(filepath.Join(dir, EnvFile))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"STANDIN_SALT": salt, "ANTHROPIC_API_KEY": anthropicKey, "OPENAI_API_KEY": "", "OLLAMA_CLOUD_KEY": "fake-cloud-key"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d keys, want %d: %q", len(got), len(want), got)
	}
	t.Setenv("OLLAMA_CLOUD_KEY", "fake-rotated-key")
	if err := RenderAssets(cfg, dir); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadEnv(filepath.Join(dir, EnvFile)); err != nil || got["OLLAMA_CLOUD_KEY"] != "fake-rotated-key" {
		t.Errorf("after an export: OLLAMA_CLOUD_KEY = %q, %v, want the exported key", got["OLLAMA_CLOUD_KEY"], err)
	}
}
