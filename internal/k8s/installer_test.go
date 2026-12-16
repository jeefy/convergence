package k8s

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"text/template"

	"github.com/jeefy/convergence/internal/config"
	"github.com/jeefy/convergence/internal/prompts"
	"github.com/jeefy/convergence/internal/templates"
	"gopkg.in/yaml.v3"
)

func TestRenderManifestsCopilot(t *testing.T) {
	opts := &ClusterOptions{
		Namespace:    "convergence-test",
		Provider:     "copilot",
		CopilotToken: "test_token_copilot",
		StandinSalt:  "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
	}

	manifests, err := RenderManifests(opts)
	if err != nil {
		t.Fatalf("RenderManifests failed: %v", err)
	}

	if !strings.Contains(manifests, "name: convergence-test") {
		t.Errorf("manifests missing namespace")
	}
	if !strings.Contains(manifests, "name: convergence-copilot") {
		t.Errorf("manifests missing copilot secret")
	}
	if !strings.Contains(manifests, "stand-in.convergence-test.svc.cluster.local:9101") {
		t.Errorf("manifests missing stand-in extProc")
	}
	if !strings.Contains(manifests, "image: cr.agentgateway.dev/agentgateway:v1.8.1") {
		t.Errorf("manifests missing agentgateway image")
	}
}

func TestRenderManifestsDirect(t *testing.T) {
	opts := &ClusterOptions{
		Namespace:    "convergence-direct",
		Provider:     "direct",
		OpenAIKey:    "sk-test-direct",
		AnthropicKey: "sk-ant-direct",
	}

	manifests, err := RenderManifests(opts)
	if err != nil {
		t.Fatalf("RenderManifests failed: %v", err)
	}

	if strings.Contains(manifests, "name: convergence-copilot") {
		t.Errorf("direct provider should not have copilot secret")
	}
	if !strings.Contains(manifests, "sk-ant-direct") {
		t.Errorf("manifests missing Anthropic key (default direct mapping is anthropic)")
	}
}

func renderDocs(t *testing.T, opts *ClusterOptions) []map[string]any {
	t.Helper()
	out, err := RenderManifests(opts)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	dec := yaml.NewDecoder(strings.NewReader(out))
	var docs []map[string]any
	for {
		var d map[string]any
		if err := dec.Decode(&d); err != nil {
			if errors.Is(err, io.EOF) {
				return docs
			}
			t.Fatalf("invalid YAML: %v", err)
		}
		if d != nil {
			docs = append(docs, d)
		}
	}
}

func findKind(docs []map[string]any, kind string) map[string]any {
	for _, d := range docs {
		if d["kind"] == kind {
			return d
		}
	}
	return nil
}

func TestRenderValidYAMLMatrix(t *testing.T) {
	for _, prov := range []string{"copilot", "direct"} {
		for _, dsn := range []string{"", "postgres://u:p@h/db"} {
			docs := renderDocs(t, &ClusterOptions{Namespace: "x", Provider: prov, OptimizerDSN: dsn})
			if len(docs) == 0 {
				t.Fatalf("%s/%q: no docs", prov, dsn)
			}
			if (findKind(docs, "CronJob") != nil) != (dsn != "") {
				t.Errorf("%s/%q: CronJob presence wrong", prov, dsn)
			}
			if (findKind(docs, "PersistentVolumeClaim") != nil) != (dsn != "") {
				t.Errorf("%s/%q: PVC presence wrong", prov, dsn)
			}
		}
	}
}

func TestOptSchedule(t *testing.T) {
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", OptimizerDSN: "d", OptSchedule: "5 4 * * 1"})
	if err != nil || !strings.Contains(out, `schedule: "5 4 * * 1"`) {
		t.Fatalf("schedule override not honored: %v", err)
	}
	out, _ = RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", OptimizerDSN: "d"})
	if !strings.Contains(out, `schedule: "0 3 * * 0"`) {
		t.Errorf("default schedule missing")
	}
}

func TestInvalidProviderRejected(t *testing.T) {
	if _, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "ollama"}); err == nil {
		t.Fatal("expected error for ollama")
	}
}

func TestNoCommandOverridesEntrypoint(t *testing.T) {
	out, _ := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot"})
	if strings.Contains(out, `command: ["-f"`) {
		t.Error("agentgateway must use args")
	}
}

func cfgData(t *testing.T, opts *ClusterOptions) string {
	t.Helper()
	return configOf(t, renderDocs(t, opts))
}

// configOf returns the agentgateway config.yaml of rendered manifests.
func configOf(t *testing.T, docs []map[string]any) string {
	t.Helper()
	for _, d := range docs {
		if d["kind"] == "Secret" {
			if sd, ok := d["stringData"].(map[string]any); ok {
				if c, ok := sd["config.yaml"].(string); ok {
					return c
				}
			}
		}
	}
	t.Fatal("agentgateway config not found")
	return ""
}

func TestStandInFailureModeDefaultsClosed(t *testing.T) {
	closed := cfgData(t, &ClusterOptions{Namespace: "x", Provider: "direct"})
	if !strings.Contains(closed, "failureMode: failClosed") || strings.Contains(closed, "failureMode: failOpen") {
		t.Errorf("default must be failClosed:\n%s", closed)
	}
	open := cfgData(t, &ClusterOptions{Namespace: "x", Provider: "direct", FailOpen: true})
	if !strings.Contains(open, "failureMode: failOpen") || strings.Contains(open, "failureMode: failClosed") {
		t.Errorf("FailOpen must flip to failOpen")
	}
	if !strings.Contains(closed, "failureMode: allow") {
		t.Errorf("pinball ext_authz must stay allow")
	}
}

func TestMatrixNoSecretsInConfigMaps(t *testing.T) {
	for _, prov := range []string{"copilot", "direct"} {
		for _, dsn := range []string{"", "postgres://u:p@h/db"} {
			for _, fo := range []bool{false, true} {
				docs := renderDocs(t, &ClusterOptions{
					Namespace: "x", Provider: prov, OptimizerDSN: dsn, FailOpen: fo,
					CopilotToken: "SECRETCOPILOT", OpenAIKey: "SECRETOPENAI", AnthropicKey: "SECRETANTHROPIC",
				})
				for _, d := range docs {
					if d["kind"] != "ConfigMap" {
						continue
					}
					raw, _ := yaml.Marshal(d)
					for _, s := range []string{"SECRETCOPILOT", "SECRETOPENAI", "SECRETANTHROPIC", "postgres://"} {
						if strings.Contains(string(raw), s) {
							t.Errorf("%s/%q/%v: ConfigMap contains %s", prov, dsn, fo, s)
						}
					}
				}
			}
		}
	}
}

func TestModelsFileOverrideAndErrors(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "m.yaml")
	if err := os.WriteFile(good, []byte("direct:\n  claude-haiku-5.5: \"openai:my-mini\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", ModelsFile: good, OpenAIKey: "k", AnthropicKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "model: my-mini") || !strings.Contains(out, "name: openai-direct") || !strings.Contains(out, "name: anthropic-direct") {
		t.Errorf("override not applied:\n%s", out)
	}
	if _, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", ModelsFile: filepath.Join(dir, "nope.yaml")}); err == nil {
		t.Error("missing models file must error")
	}
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("direct:\n  not-a-model: foo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", ModelsFile: bad}); err == nil {
		t.Error("unknown pinball model must error")
	}
}

func TestNoHardcodedModelNamesAndMappingSync(t *testing.T) {
	tmpl, err := k8sAssets.ReadFile("assets/manifests.yaml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"claude-", "gemini-", "gpt-"} {
		if strings.Contains(string(tmpl), name) {
			t.Errorf("template hardcodes model name %q", name)
		}
	}
	out, _ := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot"})
	for _, n := range []string{"claude-haiku-5.5", "claude-sonnet-5.5", "claude-opus-5.5"} {
		if strings.Count(out, n) < 3 {
			t.Errorf("%s should appear in pinball.yaml and gateway config", n)
		}
	}
}

func TestOptimizerModelTwins(t *testing.T) {
	out, _ := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot"})
	if strings.Contains(out, "name: opt-") {
		t.Error("opt- twins must not render without the optimizer")
	}
	const dsn = "postgres://u:pw@db:5432/ag" //nolint:gosec // fake DSN fixture
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot", RequestLogDB: dsn})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"claude-haiku-5.5", "claude-sonnet-5.5", "claude-opus-5.5"} {
		if !strings.Contains(out, "- name: opt-"+n+"\n") {
			t.Errorf("missing opt-%s twin for PINBALL_OPT_MODEL_PREFIX", n)
		}
	}
	if !strings.Contains(out, `value: "heavy"`) || !strings.Contains(out, "PINBALL_OPT_JUDGES") {
		t.Error("optimizer must judge with a rendered alias (PINBALL_OPT_JUDGES=heavy)")
	}
}

func TestOpenAIBaseURL(t *testing.T) {
	c := cfgData(t, &ClusterOptions{Namespace: "x", Provider: "direct", ModelsFile: openaiModels(t), OpenAIBaseURL: "http://s:1/v1"})
	if !strings.Contains(c, `baseUrl: "http://s:1/v1"`) {
		t.Error("base url not rendered")
	}
	if strings.Contains(cfgData(t, &ClusterOptions{Namespace: "x", Provider: "direct", ModelsFile: openaiModels(t)}), "baseUrl") {
		t.Error("baseUrl must be absent by default")
	}
}

func TestKubectlWrappersReportErrors(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := ApplyManifests("a: b"); err == nil {
		t.Error("apply without kubectl must error")
	}
	if err := DeleteManifests("a: b"); err == nil {
		t.Error("delete without kubectl must error")
	}
	if err := DeleteNamespace("x"); err == nil {
		t.Error("delete namespace without kubectl must error")
	}
}

func openaiModels(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "m.yaml")
	y := "direct:\n  claude-haiku-5.5: \"openai:a\"\n  claude-sonnet-5.5: \"openai:a\"\n  claude-opus-5.5: \"openai:a\"\n"
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
func TestAgentgatewayUsesLongFileFlag(t *testing.T) {
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `args: ["--file", "/etc/agentgateway/config.yaml"]`) {
		t.Error("agentgateway must be started with --file; with -f it exits: configuration is required when running in Kubernetes")
	}
}

// agentgateway migrates the request-log schema before it binds :3000 (v1.8
// backfills every existing row), so liveness must wait for a startupProbe.
func TestAgentgatewayStartupProbeCoversMigrations(t *testing.T) {
	for _, d := range renderDocs(t, &ClusterOptions{Namespace: "x", Provider: "copilot"}) {
		meta, _ := d["metadata"].(map[string]any)
		if d["kind"] != "Deployment" || meta["name"] != "agentgateway" {
			continue
		}
		spec, _ := d["spec"].(map[string]any)
		tmpl, _ := spec["template"].(map[string]any)
		podSpec, _ := tmpl["spec"].(map[string]any)
		containers, _ := podSpec["containers"].([]any)
		if len(containers) == 0 {
			t.Fatal("agentgateway Deployment has no containers")
		}
		c, _ := containers[0].(map[string]any)
		probe, ok := c["startupProbe"].(map[string]any)
		if !ok {
			t.Fatal("agentgateway container has no startupProbe")
		}
		tcp, _ := probe["tcpSocket"].(map[string]any)
		if tcp["port"] != 3000 {
			t.Errorf("startupProbe tcpSocket port = %v, want 3000", tcp["port"])
		}
		period, _ := probe["periodSeconds"].(int)
		failures, _ := probe["failureThreshold"].(int)
		if period*failures < 600 {
			t.Errorf("startupProbe allows %ds (periodSeconds %d x failureThreshold %d), want at least 600s", period*failures, period, failures)
		}
		return
	}
	t.Fatal("agentgateway Deployment not found")
}

func TestClusterCustomImageOverrides(t *testing.T) {
	customAGW := "ghcr.io/agentgateway/agentgateway:sha-mario4140"
	customStandIn := "ghcr.io/jeefy/stand-in:v0.4.2-test"
	customPinball := "ghcr.io/jeefy/pinball:dev-custom"
	customCopilot := "ghcr.io/ericc-ch/copilot-api:edge-custom"

	opts := &ClusterOptions{
		Namespace:         "custom-ns",
		Provider:          "copilot",
		ImageAgentGateway: customAGW,
		ImageStandIn:      customStandIn,
		ImagePinball:      customPinball,
		ImageCopilotAPI:   customCopilot,
	}

	manifests, err := RenderManifests(opts)
	if err != nil {
		t.Fatalf("RenderManifests failed: %v", err)
	}

	for _, expected := range []string{customAGW, customStandIn, customPinball, customCopilot} {
		if !strings.Contains(manifests, expected) {
			t.Errorf("manifests do not contain overridden image %s", expected)
		}
	}
}

func TestClusterIngressAndPDB(t *testing.T) {
	opts := &ClusterOptions{
		Namespace:   "ingress-test",
		Provider:    "direct",
		OpenAIKey:   "sk-test",
		IngressHost: "ai.example.com",
		EnablePDB:   true,
	}
	manifests, err := RenderManifests(opts)
	if err != nil {
		t.Fatalf("RenderManifests failed: %v", err)
	}
	if !strings.Contains(manifests, "kind: Ingress") || !strings.Contains(manifests, "host: ai.example.com") {
		t.Errorf("missing Ingress resource for ai.example.com")
	}
	if !strings.Contains(manifests, "kind: PodDisruptionBudget") || !strings.Contains(manifests, "name: agentgateway-pdb") {
		t.Errorf("missing PodDisruptionBudget resources")
	}
}

func TestCopilotAPIIdleTimeoutShim(t *testing.T) {
	manifests, err := RenderManifests(&ClusterOptions{
		Namespace:    "convergence-test",
		Provider:     "copilot",
		CopilotToken: "test_token_copilot",
		StandinSalt:  "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
	})
	if err != nil {
		t.Fatalf("RenderManifests failed: %v", err)
	}
	for _, want := range []string{
		"name: copilot-api-idle-timeout",
		"idleTimeout: options.idleTimeout ?? 0",
		"delete body.max_completion_tokens",
		`preload = ["/etc/copilot-api/idle-timeout.js"]`,
		"mountPath: /app/bunfig.toml",
	} {
		if !strings.Contains(manifests, want) {
			t.Errorf("manifests missing %q", want)
		}
	}
}

func TestModelsFilePinballOverride(t *testing.T) {
	f := filepath.Join(t.TempDir(), "m.yaml")
	y := "pinball:\n  thresholds: {standard: 2, heavy: 5}\n  scoring: {tools: 0}\n"
	if err := os.WriteFile(f, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot", ModelsFile: f})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"standard: 2", "heavy: 5", "scoring:\n      tools: 0"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	out, _ = RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot"})
	if strings.Contains(out, "scoring:") || !strings.Contains(out, "standard: 1") {
		t.Error("defaults changed")
	}
}

func TestRenderManifestsExposesPinballHeaders(t *testing.T) {
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `x-pinball-model: 'default(extauthz.model, "")'`) {
		t.Error("missing x-pinball-model response header")
	}
}

func TestModelsFilePassthrough(t *testing.T) {
	f := filepath.Join(t.TempDir(), "m.yaml")
	y := "passthrough:\n  fable: {provider: copilot, model: claude-fable-5}\n"
	if err := os.WriteFile(f, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot", ModelsFile: f})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "- name: fable\n          provider: {reference: copilot-completions}\n          params: {model: claude-fable-5}") {
		t.Errorf("passthrough missing:\n%s", out)
	}
	if !strings.Contains(out, `in ["auto", "pinball"]`) {
		t.Error("pinball condition changed")
	}
	// copilot passthrough on a direct install has no provider to serve it
	if _, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", ModelsFile: f}); err == nil {
		t.Error("want error for copilot passthrough on direct")
	}
}

func TestAccessLogPinballAttributes(t *testing.T) {
	c := cfgData(t, &ClusterOptions{Namespace: "x", Provider: "direct"})
	for _, k := range []string{"pinball.model:", "pinball.tier:", "pinball.reason:"} {
		if !strings.Contains(c, k) {
			t.Errorf("missing %s in:\n%s", k, c)
		}
	}
	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(c), &parsed); err != nil {
		t.Fatal(err)
	}
}

func TestOTelTracing(t *testing.T) {
	if strings.Contains(cfgData(t, &ClusterOptions{Namespace: "x", Provider: "direct"}), "tracing:") {
		t.Errorf("tracing must not render without otel endpoint")
	}
	c := cfgData(t, &ClusterOptions{Namespace: "x", Provider: "direct", OTel: config.OTel{Endpoint: "otel.mon.svc:4317"}})
	for _, want := range []string{"frontendPolicies:", "host: otel.mon.svc:4317", "protocol: grpc", `service.name: '"convergence"'`, `pinball.est_tokens: 'default(string(extauthz.est_tokens), "")'`} {
		if !strings.Contains(c, want) {
			t.Errorf("missing %q in:\n%s", want, c)
		}
	}
	if _, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", OTel: config.OTel{Endpoint: "c:1", Sample: 2}}); err == nil {
		t.Errorf("sample > 1 must fail")
	}
}

func TestStandinPatternsConfigMap(t *testing.T) {
	f := filepath.Join(t.TempDir(), "p.yaml")
	if err := os.WriteFile(f, []byte("tier_a:\n  - pattern: 'x'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot", StandinPatternsFile: f})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"name: stand-in-patterns", "  patterns.yaml: |\n    tier_a:\n      - pattern: 'x'",
		"name: STANDIN_PATTERNS_FILE\n              value: /etc/stand-in/patterns.yaml", "name: stand-in-patterns\n---",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	out, _ = RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot"})
	if strings.Contains(out, "stand-in-patterns") {
		t.Error("unset must not render patterns")
	}
}

func TestRequestLogPostgres(t *testing.T) {
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", RequestLogPostgres: true, RequestLogPGPassword: "s3cret", OptSchedule: "0 3 * * *"})
	if err != nil {
		t.Fatal(err)
	}
	docs := renderDocs(t, &ClusterOptions{Namespace: "x", Provider: "direct", RequestLogPostgres: true})
	if findKind(docs, "StatefulSet") == nil || findKind(docs, "CronJob") == nil {
		t.Fatal("missing StatefulSet/CronJob")
	}
	for _, want := range []string{"name: request-log-postgres", "REQUEST_LOG_DB_URL", `url: "$REQUEST_LOG_DB_URL"`, "llm: full", "app: pinball-optimize", `schedule: "0 3 * * *"`, "request-log-postgres.x.svc.cluster.local"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	// The DSN must live in the Secret only, never in the gateway config.
	cfg := cfgData(t, &ClusterOptions{Namespace: "x", Provider: "direct", RequestLogPostgres: true, RequestLogPGPassword: "s3cret"})
	if strings.Contains(cfg, "s3cret") || strings.Contains(cfg, "postgres://") {
		t.Error("DSN leaked into agentgateway config")
	}
}

func TestRequestLogDBExternalAndExclusive(t *testing.T) {
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", RequestLogDB: "postgres://h/db"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "llm: full") || strings.Contains(out, "kind: StatefulSet") || !strings.Contains(out, "kind: CronJob") {
		t.Error("external DSN: expected log+CronJob, no StatefulSet")
	}
	if _, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", RequestLogDB: "d", RequestLogPostgres: true}); err == nil {
		t.Error("expected mutual-exclusion error")
	}
	out, _ = RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct"})
	if strings.Contains(out, "llm: full") || strings.Contains(out, "REQUEST_LOG_DB_URL") {
		t.Error("request log must be off by default")
	}
}

func TestModelsFilePassthroughEndpoint(t *testing.T) {
	f := filepath.Join(t.TempDir(), "m.yaml")
	y := "passthrough:\n  glm-5.2: {provider: ollama, model: glm-5.2, base_url: 'https://ollama.com', api_key_env: OLLAMA_CLOUD_KEY}\n"
	if err := os.WriteFile(f, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot", ModelsFile: f})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"- name: ollama-ep1\n          provider: ollama\n          params:\n            baseUrl: https://ollama.com\n            apiKey: \"${OLLAMA_CLOUD_KEY}\"",
		"provider: {reference: ollama-ep1}",
		"- name: OLLAMA_CLOUD_KEY\n              valueFrom:\n                secretKeyRef:\n                  name: convergence-passthrough\n                  key: OLLAMA_CLOUD_KEY",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	// plain ollama (no base_url) is still rejected on a cluster
	g := filepath.Join(t.TempDir(), "n.yaml")
	_ = os.WriteFile(g, []byte("passthrough:\n  g: {provider: ollama, model: g}\n"), 0o600)
	if _, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot", ModelsFile: g}); err == nil {
		t.Error("want error for ollama without base_url")
	}
	pm := filepath.Join(t.TempDir(), "pm.yaml")
	_ = os.WriteFile(pm, []byte("pinball:\n  models:\n    gemini-4-neon: {tier: heavy, provider: copilot, model: gemini-4-neon, primary: true}\n"), 0o600)
	out, err = RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot", ModelsFile: pm, RequestLogPostgres: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"heavy: [gemini-4-neon, claude-opus-5.5]",
		"- {model: pinball-gemini-4-neon}",
		"gemini-4-neon: {prompt_tokens: 200000}",
		"- name: pinball-gemini-4-neon",
		"- name: opt-gemini-4-neon",
		`when: 'default(extauthz.model, "") == "gemini-4-neon"', model: pinball-gemini-4-neon`,
		`modelCatalog:`,
		`"gemini-4-neon": {rates: {input: "3.00", output: "15.00", cacheRead: "0.15"}}`,
		`"claude-haiku-5.5": {rates: {input: "0.10", output: "0.50", cacheRead: "0.01", cacheWrite: "0.125"}, tiers: [{contextOver: 100000, rates: {input: "0.50", output: "2.50", cacheRead: "0.05", cacheWrite: "0.625"}}]}`,
		`ms[0].with(first, `,
		`has(m.copilot_cache_control)`,
		`{"type": "ephemeral"}`,
		`{"role": m == first ? "system" : "user", "content":`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if _, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", ModelsFile: pm, AnthropicKey: "k"}); err == nil {
		t.Error("copilot pinball.models entry must fail when cluster provider is direct")
	}
	// A pool model has no base_url, so an ollama one is rejected, whether it
	// comes from pinball.models or from a tier mapping.
	for y, name := range map[string]string{
		"pinball:\n  models:\n    qwen: {tier: heavy, provider: ollama, model: qwen4}\n": "qwen",
		"copilot:\n  claude-haiku-5.5: ollama:qwen4\n":                                   "claude-haiku-5.5",
	} {
		_, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot", ModelsFile: modelsFile(t, y)})
		if want := "models.yaml: pinball model " + name + ": provider ollama is not available on this cluster install"; err == nil || err.Error() != want {
			t.Errorf("ollama pool model: err = %v, want %q", err, want)
		}
	}
}

func TestModelsFileTwoClaudeAccounts(t *testing.T) {
	f := filepath.Join(t.TempDir(), "m.yaml")
	y := "passthrough:\n  claude-lf-sonnet: {provider: anthropic, model: claude-sonnet-4-5, api_key_env: CLAUDE_LF_TOKEN, auth: oauth}\n  claude-jeefy-sonnet: {provider: anthropic, model: claude-sonnet-4-5, api_key_env: CLAUDE_JEEFY_TOKEN, auth: oauth}\n"
	if err := os.WriteFile(f, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot", ModelsFile: f, SystemPrompt: prompts.Settings{Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	if i := strings.Index(out, "- name: claude-lf-sonnet"); i < 0 || strings.Contains(out[i:i+200], "transformation:") {
		t.Error("oauth model must not get the system prompt transformation")
	}
	for _, want := range []string{
		"- name: anthropic-ep1\n          provider: anthropic\n",
		"value: \"${CLAUDE_JEEFY_TOKEN}\"",
		"- name: anthropic-ep2\n          provider: anthropic\n",
		"value: \"${CLAUDE_LF_TOKEN}\"",
		`anthropic-beta: 'json(request.body).model in ["claude-jeefy-sonnet", "claude-lf-sonnet"] ? `,
		"- name: claude-lf-sonnet\n          provider: {reference: anthropic-ep2}",
		"- name: claude-jeefy-sonnet\n          provider: {reference: anthropic-ep1}",
		"key: CLAUDE_LF_TOKEN",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestModelsFileOAuthKeepsClientBetas(t *testing.T) {
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "anthropic-beta") {
		t.Error("no oauth passthrough: anthropic-beta must not be touched")
	}
}

func TestManifestsCopilotProviderOverride(t *testing.T) {
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "providerOverride: copilot") || strings.Contains(out, "providerOverride: openai") {
		t.Errorf("copilot-completions must use providerOverride: copilot (cost catalog key)")
	}
}

func TestReuseExistingSecrets(t *testing.T) {
	bin := t.TempDir()
	// Fake kubectl: answers "get secret <name>" with a base64 value per name, fails for unknown.
	script := `#!/bin/sh
case "$*" in
  *"secret stand-in"*) printf 'b2xkLXNhbHQ=' ;;
  *"secret convergence-copilot"*) printf 'Z2hwX29sZA==' ;;
  *) echo "not found" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o700); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	opts := &ClusterOptions{Namespace: "n", Provider: "copilot", RequestLogPostgres: true}
	ReuseExistingSecrets(opts)
	if opts.StandinSalt != "old-salt" || opts.CopilotToken != "ghp_old" {
		t.Fatalf("existing secrets not reused: salt=%q token=%q", opts.StandinSalt, opts.CopilotToken)
	}
	if opts.RequestLogPGPassword != "" {
		t.Fatalf("missing secret must stay empty, got %q", opts.RequestLogPGPassword)
	}

	// Explicit values win over existing Secrets.
	opts = &ClusterOptions{Namespace: "n", Provider: "copilot", StandinSalt: "new", CopilotToken: "ghp_new"}
	ReuseExistingSecrets(opts)
	if opts.StandinSalt != "new" || opts.CopilotToken != "ghp_new" {
		t.Fatalf("explicit values overwritten: salt=%q token=%q", opts.StandinSalt, opts.CopilotToken)
	}

	// Direct provider never asks for the Copilot token.
	opts = &ClusterOptions{Namespace: "n", Provider: "direct"}
	ReuseExistingSecrets(opts)
	if opts.CopilotToken != "" {
		t.Fatal("direct provider must not pick up a Copilot token")
	}
}

func TestRequestLogRetention(t *testing.T) {
	// RenderManifests mutates its options, so build each one fresh.
	off, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", RequestLogPostgres: true})
	if err != nil || strings.Contains(off, "name: request-log-retention") {
		t.Fatalf("retention CronJob rendered while off: %v", err)
	}
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", RequestLogPostgres: true, RequestLogRetention: "720h"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"name: request-log-retention", `schedule: "17 2 * * *"`, "secs => 2592000", "completed_at <", "LIMIT 5000"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, bad := range []ClusterOptions{
		{Namespace: "x", Provider: "direct", RequestLogPostgres: true, RequestLogRetention: "12h"},
		{Namespace: "x", Provider: "direct", RequestLogPostgres: true, RequestLogRetention: "30d"},
		{Namespace: "x", Provider: "direct", RequestLogRetention: "720h"},
	} {
		if _, err := RenderManifests(&bad); err == nil {
			t.Errorf("expected error for %+v", bad)
		}
	}
}

func TestServiceMonitor(t *testing.T) {
	base := func() *ClusterOptions {
		return &ClusterOptions{Namespace: "sm-test", Provider: "direct", OpenAIKey: "sk-test"}
	}

	off, err := RenderManifests(base())
	if err != nil {
		t.Fatalf("RenderManifests failed: %v", err)
	}
	if strings.Contains(off, "kind: ServiceMonitor") || strings.Contains(off, "allow-monitoring-to-metrics") {
		t.Errorf("ServiceMonitor resources rendered without opts.ServiceMonitor")
	}

	opts := base()
	opts.ServiceMonitor = true
	on, err := RenderManifests(opts)
	if err != nil {
		t.Fatalf("RenderManifests failed: %v", err)
	}
	if got := strings.Count(on, "kind: ServiceMonitor"); got != 3 {
		t.Errorf("want 3 ServiceMonitors, got %d", got)
	}
	for _, want := range []string{
		"    release: prometheus-operator\n",
		"    - port: stats\n",
		"    - port: metrics\n",
		"    - port: http\n      path: /metrics\n",
		"name: allow-monitoring-to-metrics",
		"kubernetes.io/metadata.name: monitoring",
		"kind: Service\nmetadata:\n  name: stand-in\n  namespace: sm-test\n  labels:\n    app: stand-in\n",
	} {
		if !strings.Contains(on, want) {
			t.Errorf("rendered manifests missing %q", want)
		}
	}

	opts = base()
	opts.ServiceMonitor = true
	opts.ServiceMonitorLabels = []string{"release=kps", "team=platform"}
	opts.MonitoringNamespace = "observability"
	custom, err := RenderManifests(opts)
	if err != nil {
		t.Fatalf("RenderManifests failed: %v", err)
	}
	for _, want := range []string{"    release: kps\n", "    team: platform\n", "kubernetes.io/metadata.name: observability"} {
		if !strings.Contains(custom, want) {
			t.Errorf("custom ServiceMonitor options missing %q", want)
		}
	}
	if strings.Contains(custom, "prometheus-operator") {
		t.Errorf("default label rendered despite explicit --service-monitor-label")
	}

	for _, bad := range []string{"nolabel", "bad label=x", "k=", "=v"} {
		opts = base()
		opts.ServiceMonitor = true
		opts.ServiceMonitorLabels = []string{bad}
		if _, err := RenderManifests(opts); err == nil {
			t.Errorf("label %q accepted, want error", bad)
		}
	}
}

func TestCheckServiceMonitorCRDMissing(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "kubectl")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho 'Error from server (NotFound): customresourcedefinitions.apiextensions.k8s.io \"servicemonitors.monitoring.coreos.com\" not found' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	err := CheckServiceMonitorCRD()
	if err == nil || !strings.Contains(err.Error(), "kube-prometheus-stack") {
		t.Fatalf("want CRD-missing error with hint, got %v", err)
	}
}

func TestCheckPassthroughSecret(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls.log")
	// Fake kubectl: Secret "full" has both keys, "partial" only A_KEY (and
	// writes to stderr, which must not count as key names), "empty" none,
	// "broken" fails without NotFound, anything else is NotFound. It prints what
	// the real template prints: the non-empty key names, one per line.
	script := `#!/bin/sh
printf '%s\n' "$*" >>` + calls + `
case "$*" in
  *"get secret full "*) printf 'A_KEY\nB_KEY\n' ;;
  *"get secret partial "*) printf 'A_KEY\n'; echo 'Warning: not a key name: B_KEY' >&2 ;;
  *"get secret empty "*) ;;
  *"get secret broken "*) echo 'Unable to connect to the server' >&2; exit 1 ;;
  *) echo 'Error from server (NotFound): secrets "gone" not found' >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	keys := []string{"A_KEY", "B_KEY"}

	if err := CheckPassthroughSecret("n", "full", keys); err != nil {
		t.Fatalf("Secret with every key: %v", err)
	}
	// The one call: these arguments, and a template that prints the names of
	// the non-empty keys only (run here with text/template, as kubectl does).
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "-n n get secret full -o go-template="
	call, ok := strings.CutPrefix(strings.TrimSuffix(string(log), "\n"), prefix)
	if !ok || strings.Contains(call, "\n") {
		t.Fatalf("want one call kubectl %s<template>, got %q", prefix, log)
	}
	tmpl, err := template.New("keys").Parse(call)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		secret map[string]any
		want   string
	}{
		{map[string]any{"data": map[string]any{"B_KEY": "Yg==", "A_KEY": "YQ==", "C_KEY": ""}}, "A_KEY\nB_KEY\n"},
		{map[string]any{}, ""},
	} {
		var b strings.Builder
		if err := tmpl.Execute(&b, c.secret); err != nil || b.String() != c.want {
			t.Errorf("template on %v: got %q (%v), want %q", c.secret, b.String(), err, c.want)
		}
	}

	err = CheckPassthroughSecret("n", "partial", keys)
	if err == nil || !strings.Contains(err.Error(), "n/partial lacks B_KEY, which --models-file needs (an empty value counts as missing); set it before installing") ||
		strings.Contains(err.Error(), "A_KEY") ||
		!strings.HasSuffix(err.Error(), `: kubectl -n n patch secret partial --type merge -p '{"stringData":{"B_KEY":"<value>"}}'`) {
		t.Fatalf("want a missing-key error naming only B_KEY, with a patch hint, got %v", err)
	}
	err = CheckPassthroughSecret("n", "empty", keys)
	if err == nil || !strings.Contains(err.Error(), "n/empty lacks A_KEY, B_KEY, which --models-file needs") ||
		!strings.Contains(err.Error(), "; set them before installing: kubectl -n n patch secret empty --type merge -p '") {
		t.Fatalf("want an error naming both keys, got %v", err)
	}
	// The patch hint is a JSON merge patch that sets both keys.
	_, p, _ := strings.Cut(err.Error(), " -p '")
	var patch struct {
		StringData map[string]string `json:"stringData"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSuffix(p, "'")), &patch); err != nil ||
		len(patch.StringData) != 2 || patch.StringData["A_KEY"] != "<value>" || patch.StringData["B_KEY"] != "<value>" {
		t.Fatalf("want a merge patch setting A_KEY and B_KEY, got %q (%v)", p, err)
	}
	err = CheckPassthroughSecret("n", "gone", keys)
	if err == nil || !strings.Contains(err.Error(), "n/gone (--passthrough-secret) not found, but --models-file needs A_KEY, B_KEY from it") ||
		!strings.HasSuffix(err.Error(), "(run kubectl create namespace n first if the namespace is new): kubectl -n n create secret generic gone --from-literal=A_KEY=<value> --from-literal=B_KEY=<value>") {
		t.Fatalf("want a not-found error with a create hint, got %v", err)
	}
	err = CheckPassthroughSecret("n", "broken", keys)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || !strings.Contains(err.Error(), "Unable to connect to the server") || strings.Contains(err.Error(), "create secret") {
		t.Fatalf("want the kubectl failure wrapped with its output, got %v", err)
	}

	before, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckPassthroughSecret("n", "gone", nil); err != nil {
		t.Fatalf("no keys: want nil, got %v", err)
	}
	after, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("no keys must not call kubectl, got %q", after[len(before):])
	}
}

func TestSystemPromptTransformation(t *testing.T) {
	if strings.Contains(cfgData(t, &ClusterOptions{Namespace: "x", Provider: "direct"}), "transformation:") {
		t.Errorf("prompt transformation must not render by default")
	}
	sp := prompts.Settings{Enabled: true, Extra: "key: looks like yaml"}
	mf := filepath.Join(t.TempDir(), "m.yaml")
	if err := os.WriteFile(mf, []byte("passthrough:\n  gpt: {provider: openai, model: gpt-5}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := cfgData(t, &ClusterOptions{Namespace: "x", Provider: "direct", OpenAIKey: "k", ModelsFile: mf, SystemPrompt: sp, OptimizerDSN: "postgres://db/x"})
	var parsed struct {
		LLM struct {
			Models []struct {
				Name           string
				Transformation map[string]string
			}
		} `yaml:"llm"`
	}
	if err := yaml.Unmarshal([]byte(c), &parsed); err != nil {
		t.Fatalf("agentgateway config is not YAML: %v\n%s", err, c)
	}
	if len(parsed.LLM.Models) == 0 {
		t.Fatalf("no models in:\n%s", c)
	}
	optTwins, passthrough := 0, false
	for _, m := range parsed.LLM.Models {
		passthrough = passthrough || m.Name == "gpt"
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
	if optTwins == 0 || !passthrough {
		t.Errorf("expected opt- twin and passthrough models to be rendered (twins=%d passthrough=%v)", optTwins, passthrough)
	}
	if _, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", SystemPrompt: prompts.Settings{Enabled: true, Extra: "$X"}}); err == nil {
		t.Errorf("'$' in system prompt must fail")
	}
}

// Models served by Copilot normalise system text to plain-text system messages; others do not.
func TestCopilotSystemTextNormalised(t *testing.T) {
	c := cfgData(t, &ClusterOptions{Namespace: "x", Provider: "copilot", CopilotToken: "ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
	var parsed struct {
		LLM struct {
			Models []struct {
				Name                string
				FinalTransformation map[string]string `yaml:"finalTransformation"`
			}
		} `yaml:"llm"`
	}
	if err := yaml.Unmarshal([]byte(c), &parsed); err != nil {
		t.Fatalf("agentgateway config is not YAML: %v\n%s", err, c)
	}
	if len(parsed.LLM.Models) == 0 {
		t.Fatalf("no models in:\n%s", c)
	}
	for _, m := range parsed.LLM.Models {
		expr := m.FinalTransformation["messages"]
		for _, want := range []string{`m.role in ["system", "developer"]`, `{"type": "ephemeral"}`, `{"role": m == first ? "system" : "user", "content":`, `.join("\n\n")`, `tail && m == last`} {
			if !strings.Contains(expr, want) {
				t.Errorf("model %s: missing %q in system text normalisation: %q", m.Name, want, expr)
			}
		}
	}
	// The local stack renders the expression from its own template copy: the two must not drift.
	lc := config.DefaultConfig()
	lc.Provider = config.ProviderCopilot
	lc.StandinSalt = "salt-0123456789abcdef"
	lc.CopilotToken = "ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	dir := t.TempDir()
	if err := templates.RenderAssets(lc, dir); err != nil {
		t.Fatalf("local render: %v", err)
	}
	lb, err := os.ReadFile(filepath.Join(dir, "agentgateway.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	local := parsed
	local.LLM.Models = nil
	if err := yaml.Unmarshal(lb, &local); err != nil {
		t.Fatalf("local agentgateway config is not YAML: %v", err)
	}
	if len(local.LLM.Models) == 0 {
		t.Fatalf("no models in the local config:\n%s", lb)
	}
	if l, k := local.LLM.Models[0].FinalTransformation["messages"], parsed.LLM.Models[0].FinalTransformation["messages"]; l != k {
		t.Errorf("Copilot messages expression differs between the local and Kubernetes templates:\nlocal: %s\nk8s:   %s", l, k)
	}
	// Non-Copilot models must not rewrite messages (light tier still clamps output tokens).
	var directParsed struct {
		LLM struct {
			Models []struct {
				Name                string
				FinalTransformation map[string]string `yaml:"finalTransformation"`
			}
		} `yaml:"llm"`
	}
	dc := cfgData(t, &ClusterOptions{Namespace: "x", Provider: "direct", OpenAIKey: "k"})
	if err := yaml.Unmarshal([]byte(dc), &directParsed); err != nil {
		t.Fatalf("direct agentgateway config is not YAML: %v\n%s", err, dc)
	}
	for _, m := range directParsed.LLM.Models {
		if m.FinalTransformation["messages"] != "" {
			t.Errorf("non-Copilot model %s must not rewrite messages", m.Name)
		}
	}
}

// With the request log on, the x-agw-caller header is stored as request_logs.agentgateway_user.
func TestRequestLogRecordsCaller(t *testing.T) {
	var parsed struct {
		Config struct {
			StandardAttributes struct{ User string } `yaml:"standardAttributes"`
		}
	}
	c := cfgData(t, &ClusterOptions{Namespace: "x", Provider: "direct", OpenAIKey: "k", RequestLogDB: "postgres://db/x"})
	if err := yaml.Unmarshal([]byte(c), &parsed); err != nil {
		t.Fatalf("agentgateway config is not YAML: %v", err)
	}
	if want := `default(request.headers["x-agw-caller"], null)`; parsed.Config.StandardAttributes.User != want {
		t.Errorf("standardAttributes.user = %q, want %q", parsed.Config.StandardAttributes.User, want)
	}
	if strings.Contains(cfgData(t, &ClusterOptions{Namespace: "x", Provider: "direct", OpenAIKey: "k"}), "standardAttributes:") {
		t.Errorf("standardAttributes must only render with the request log")
	}
}

func TestPinballConfigHasKeywords(t *testing.T) {
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"    heavy_keywords:", `      - "architecture"`, "    light_keywords:", `      - "tl;dr"`} {
		if !strings.Contains(out, want) {
			t.Errorf("pinball-config missing %q", want)
		}
	}
}

func TestDiscoverModels(t *testing.T) {
	off, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"PINBALL_DISCOVERY", "pinball-live", "discovery-cache"} {
		if strings.Contains(off, s) {
			t.Errorf("renders %q without --discover-models", s)
		}
	}
	const dsn = "postgres://u:pw@db:5432/ag" //nolint:gosec // fake DSN fixture
	on, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot", DiscoverModels: true, RequestLogDB: dsn})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"http://copilot-api.x.svc.cluster.local:4141/v1/models",
		"/var/cache/pinball/discovery.json",
		"name: discovery-cache",
		"model: pinball-live",
		`- name: "opt-*"`,
		`- name: "*"`,
	} {
		if !strings.Contains(on, want) {
			t.Errorf("manifests missing %q", want)
		}
	}
	if strings.Contains(on, "- name: opt-claude") {
		t.Error("copilot opt- twins duplicate the opt-* route")
	}
	if _, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", DiscoverModels: true}); err == nil ||
		!strings.Contains(err.Error(), "discover-models needs --provider copilot") {
		t.Errorf("direct + --discover-models: err = %v", err)
	}
}

func TestPinballKeywordsRenderedFromModelsFile(t *testing.T) {
	f := modelsFile(t, "pinball:\n  heavy_keywords: [refactor]\n  light_keywords: []\n  scoring: {large_context_tokens: 60000, heavy_min_output_tokens: 0}\n")
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot", CopilotToken: "t", ModelsFile: f})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"heavy_keywords:\n      - \"refactor\"\n    light_keywords: []\n", "large_context_tokens: 60000",
		"    scoring:\n      heavy_min_output_tokens: 0\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestPinballStickyAndWrappedRenderedFromModelsFile(t *testing.T) {
	base := &ClusterOptions{Namespace: "x", Provider: "copilot", CopilotToken: "t"}
	off, err := RenderManifests(base)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(off, "sticky:") || strings.Contains(off, "wrapped_user_messages:") {
		t.Error("sticky and wrapped_user_messages must not be rendered by default")
	}
	base.ModelsFile = modelsFile(t, "pinball:\n  sticky: {sessions: 200}\n  wrapped_user_messages: [{prefix: \"<skill>\"}]\n")
	on, err := RenderManifests(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"    sticky:\n      sessions: 200\n      ttl_seconds: 3600\n", "    wrapped_user_messages:\n      - {\"prefix\":\"<skill>\"}\n    heavy_keywords:"} {
		if !strings.Contains(on, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestNormalizeReasoningEffortRendered(t *testing.T) {
	opts := func(models string) *ClusterOptions {
		o := &ClusterOptions{Namespace: "x", Provider: "copilot", CopilotToken: "t"}
		if models != "" {
			o.ModelsFile = modelsFile(t, models)
		}
		return o
	}
	def, err := RenderManifests(opts(""))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(def, "extauthz.reasoning_effort") {
		t.Error("extauthz.reasoning_effort must not be rendered by default")
	}
	// Light tier always gets the low reasoning_effort and 4096 output clamp.
	if !strings.Contains(def, `reasoning_effort: 'has(llmRequest.reasoning_effort) ? "low" : llmRequest.reasoning_effort'`) {
		t.Error("default copilot render missing light-tier reasoning_effort clamp")
	}
	if !strings.Contains(def, "max_completion_tokens: 'has(llmRequest.max_completion_tokens) && llmRequest.max_completion_tokens > 4096 ? 4096 : llmRequest.max_completion_tokens'") {
		t.Error("default copilot render missing light-tier max_completion_tokens clamp")
	}
	on, err := RenderManifests(opts("pinball:\n  normalize_reasoning_effort: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(on, "reasoning_effort: 'json(response.body).reasoning_effort'") {
		t.Error("extAuthz metadata must copy reasoning_effort")
	}
	if n, m := strings.Count(on, "finalTransformation:"), strings.Count(on, "\n            reasoning_effort:"); n == 0 || n != m {
		t.Errorf("finalTransformation blocks %d, with reasoning_effort %d", n, m)
	}
	if !strings.Contains(on, `default(extauthz.reasoning_effort, "") != "" ? extauthz.reasoning_effort : (has(llmRequest.reasoning_effort) ? "low" : llmRequest.reasoning_effort)`) {
		t.Error("light tier with normalize_reasoning_effort must merge extauthz and low clamp")
	}
	if !strings.Contains(on, "messages: |-\n") {
		t.Error("copilot messages transformation lost")
	}
	// Direct (Anthropic) light tier clamps thinking budget and max_tokens.
	dir, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", AnthropicKey: "sk-ant-test"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dir, `thinking: 'has(llmRequest.thinking) && has(llmRequest.thinking.budget_tokens) && llmRequest.thinking.budget_tokens > 1024 ? {"type": llmRequest.thinking.type, "budget_tokens": 1024} : llmRequest.thinking'`) {
		t.Error("direct render missing light-tier Anthropic thinking clamp")
	}
	if !strings.Contains(dir, "max_tokens: 'has(llmRequest.max_tokens) && llmRequest.max_tokens > 4096 ? 4096 : llmRequest.max_tokens'") {
		t.Error("direct render missing light-tier max_tokens clamp")
	}
}

func TestModelsFileImages(t *testing.T) {
	f := filepath.Join(t.TempDir(), "m.yaml")
	if err := os.WriteFile(f, []byte("images: [gpt-image-2.5-flare]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	off, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(off, "copilot-native") {
		t.Error("images must be off by default")
	}
	out, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "copilot", ModelsFile: f})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"- name: copilot-native\n          provider: copilot",
		"- name: gpt-image-2.5-flare\n          provider: {reference: copilot-native}",
		"- name: GH_COPILOT_TOKEN\n              valueFrom:\n                secretKeyRef:\n                  name: convergence-copilot",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if _, err := RenderManifests(&ClusterOptions{Namespace: "x", Provider: "direct", ModelsFile: f}); err == nil {
		t.Error("want error for images on direct")
	}
}
