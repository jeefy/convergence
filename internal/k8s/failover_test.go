package k8s

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"text/template"

	"github.com/jeefy/convergence/internal/prompts"
	"gopkg.in/yaml.v3"
)

const failoverTok = "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"

// TestClusterFailoverRules checks that the models package rules for failover
// steps hold on a cluster install, which has no ollama_url to fall back on,
// and that under --provider direct a step without base_url or api_key_env
// needs its flag key.
func TestClusterFailoverRules(t *testing.T) {
	for name, tc := range map[string]struct{ provider, file, want string }{
		"ollama without base_url": {"copilot", "failover:\n  claude-haiku-5.5: [{provider: ollama, model: m}]\n",
			"models.yaml: failover.claude-haiku-5.5[0]: provider ollama needs base_url"},
		"copilot on direct": {"direct", "failover:\n  claude-haiku-5.5:\n    - {provider: openrouter, model: a/b}\n    - {provider: copilot, model: gpt-x}\n",
			"models.yaml: failover.claude-haiku-5.5[1]: provider copilot is only available when provider is copilot"},
		"unknown key": {"copilot", "failover:\n  nope: [{provider: openrouter, model: a/b}]\n",
			"models.yaml: failover.nope: not a Pinball model or passthrough name"},
		"auth on a step": {"copilot", "failover:\n  claude-haiku-5.5: [{provider: anthropic, model: c, api_key_env: K, auth: oauth}]\n",
			"auth is not supported on failover steps"},
		"keyless openai on copilot": {"copilot", "failover:\n  claude-haiku-5.5: [{provider: openai, model: gpt-x}]\n",
			"models.yaml: failover.claude-haiku-5.5[0]: provider openai needs api_key_env unless provider is direct"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := RenderManifests(&ClusterOptions{Namespace: "n", Provider: tc.provider, CopilotToken: failoverTok, OpenAIKey: "k", AnthropicKey: "k", ModelsFile: modelsFile(t, tc.file)})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	ok := modelsFile(t, "failover:\n  claude-sonnet-5.5: [{provider: copilot, model: gpt-x}, {provider: ollama, model: m, base_url: 'http://llm-host:8081'}]\n")
	if _, err := RenderManifests(&ClusterOptions{Namespace: "n", Provider: "copilot", CopilotToken: failoverTok, ModelsFile: ok}); err != nil {
		t.Errorf("copilot step with --provider copilot and ollama step with base_url: %v", err)
	}
	// Under --provider direct a step with neither base_url nor api_key_env
	// uses the direct provider and so needs its flag key.
	keyless := "failover:\n  claude-haiku-5.5: [{provider: anthropic, model: c}]\n  claude-sonnet-5.5: [{provider: openai, model: gpt-x}]\n"
	keyed := "failover:\n  claude-haiku-5.5: [{provider: anthropic, model: c, api_key_env: STEP_KEY}]\n  claude-sonnet-5.5: [{provider: openai, model: gpt-x, base_url: 'http://llm-host:8081/v1'}]\n"
	for _, tc := range []struct {
		provider, file string
		opts           ClusterOptions
		want           string
	}{
		{"direct", keyless, ClusterOptions{OpenAIKey: "k"}, "models.yaml: failover.claude-haiku-5.5[0]: provider anthropic needs api_key_env or --anthropic-key"},
		{"direct", keyless, ClusterOptions{AnthropicKey: "k"}, "models.yaml: failover.claude-sonnet-5.5[0]: provider openai needs api_key_env or --openai-key"},
		{"direct", keyless, ClusterOptions{AnthropicKey: "k", OpenAIKey: "k"}, ""},
		{"direct", keyless, ClusterOptions{AnthropicKey: "k", OpenAIBaseURL: "http://llm-host:8081/v1"}, ""},
		{"direct", keyed, ClusterOptions{}, ""},
		// Other providers reject keyless steps in the models package.
		{"copilot", keyless, ClusterOptions{CopilotToken: failoverTok}, "models.yaml: failover.claude-haiku-5.5[0]: provider anthropic needs api_key_env unless provider is direct"},
	} {
		o := tc.opts
		o.Namespace, o.Provider, o.ModelsFile = "n", tc.provider, modelsFile(t, tc.file)
		_, err := RenderManifests(&o)
		if (tc.want == "" && err != nil) || (tc.want != "" && (err == nil || err.Error() != tc.want)) {
			t.Errorf("%s %q with keys %q/%q/%q: err = %v, want %q", tc.provider, tc.file, tc.opts.AnthropicKey, tc.opts.OpenAIKey, tc.opts.OpenAIBaseURL, err, tc.want)
		}
	}
	// Keys are checked in sorted order, so the first error is stable: in the
	// installer's --provider direct key check and in the models package.
	// ParseFailover fills its map in key order, and Go usually iterates a
	// small map in insertion order: an unsorted loop in either place would
	// report claude-sonnet-5.5 on only about 1 render in 8, so render 200 times.
	for _, tc := range []struct {
		provider, step string
		opts           ClusterOptions
	}{
		// The installer: a keyless anthropic step needs --anthropic-key.
		{"direct", "{provider: anthropic, model: c}", ClusterOptions{OpenAIKey: "k"}},
		// The models package: an ollama step needs base_url.
		{"copilot", "{provider: ollama, model: m}", ClusterOptions{CopilotToken: failoverTok}},
	} {
		two := modelsFile(t, "failover:\n  claude-sonnet-5.5: ["+tc.step+"]\n  claude-haiku-5.5: ["+tc.step+"]\n")
		for range 200 {
			o := tc.opts
			o.Namespace, o.Provider, o.ModelsFile = "n", tc.provider, two
			_, err := RenderManifests(&o)
			if err == nil || !strings.Contains(err.Error(), "failover.claude-haiku-5.5[0]") {
				t.Fatalf("%s: err = %v, want the first key in sorted order", tc.provider, err)
			}
		}
	}
}

// TestClusterFailoverKeys: step keys come from the passthrough Secret, and
// RenderManifests reports them for the install pre-check.
func TestClusterFailoverKeys(t *testing.T) {
	f := modelsFile(t, "failover:\n  claude-opus-5.5:\n    - {provider: openrouter, model: anthropic/claude-opus-5.5}\n    - {provider: openai, model: gpt-x, base_url: 'https://llm.example/v1', api_key_env: EXAMPLE_KEY}\n")
	for secret, name := range map[string]string{"": "convergence-passthrough", "llm-keys": "llm-keys"} {
		opts := &ClusterOptions{Namespace: "n", Provider: "copilot", CopilotToken: failoverTok, ModelsFile: f, PassthroughSecret: secret}
		out, err := RenderManifests(opts)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"EXAMPLE_KEY", "OPENROUTER_API_KEY"}; !slices.Equal(opts.PassthroughKeys, want) {
			t.Errorf("PassthroughKeys = %v, want %v", opts.PassthroughKeys, want)
		}
		for _, k := range opts.PassthroughKeys {
			if !strings.Contains(out, "- name: "+k+"\n              valueFrom:\n                secretKeyRef:\n                  name: "+name+"\n                  key: "+k) {
				t.Errorf("%s must come from the passthrough Secret %s", k, name)
			}
		}
		for _, want := range []string{
			"- name: openrouter-direct\n          provider: openrouter\n",
			"- name: openai-ep1\n          provider: openAI\n          params:\n            baseUrl: https://llm.example/v1\n            apiKey: \"${EXAMPLE_KEY}\"",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q", want)
			}
		}
	}
	plain := &ClusterOptions{Namespace: "n", Provider: "copilot", CopilotToken: failoverTok}
	if _, err := RenderManifests(plain); err != nil || len(plain.PassthroughKeys) != 0 {
		t.Errorf("no models file: PassthroughKeys = %v, err = %v", plain.PassthroughKeys, err)
	}
	// A render that fails sets no keys: the install pre-check runs only on a render it got.
	broken := &ClusterOptions{Namespace: "n", Provider: "copilot", CopilotToken: failoverTok, ModelsFile: f, StandinPatternsFile: filepath.Join(t.TempDir(), "missing.yaml")}
	if _, err := RenderManifests(broken); err == nil || broken.PassthroughKeys != nil {
		t.Errorf("failed render: PassthroughKeys = %v, err = %v; want an error and no keys", broken.PassthroughKeys, err)
	}
}

// TestTransformDefinesMatchLocal: the cluster template's defines, from the
// first to the end of the last, are the local template's. Template actions,
// comments and blank lines are the same; every other line is indented 4 more
// spaces for the config Secret. A change to one must reach the other.
func TestTransformDefinesMatchLocal(t *testing.T) {
	defines := func(path string) []string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		start := strings.Index(s, `{{- define "`)
		last := strings.LastIndex(s, `{{- define "`)
		if start < 0 {
			t.Fatalf("%s: no defines", path)
		}
		n := strings.Index(s[last:], "{{- end }}")
		if n < 0 {
			t.Fatalf("%s: the last define has no end", path)
		}
		// Parsing the block alone catches a nested {{- end }} in the last
		// define: the block would end there, with that define still open.
		block := s[start : last+n+len("{{- end }}")]
		if _, err := template.New(path).Parse(block); err != nil {
			t.Fatalf("%s: the defines do not parse on their own: %v", path, err)
		}
		return strings.Split(block, "\n")
	}
	local := defines(filepath.Join("..", "templates", "assets", "agentgateway.yaml.tmpl"))
	cluster := defines(filepath.Join("assets", "manifests.yaml.tmpl"))
	if len(local) != len(cluster) {
		t.Fatalf("%d lines of defines, the local template has %d", len(cluster), len(local))
	}
	comment := false
	for i := range local {
		want := "    " + local[i]
		if comment || local[i] == "" || strings.HasPrefix(local[i], "{{") {
			want = local[i]
		}
		comment = (comment || strings.HasPrefix(local[i], "{{- /*")) && !strings.Contains(local[i], "*/}}")
		if cluster[i] != want {
			t.Errorf("define line %d:\n%s\nwant:\n%s", i+1, cluster[i], want)
		}
	}
}

// TestClusterFailoverDiscover: with --discover-models a Pinball pick outside
// the pool goes to the discovered model, which has no chain, so only requests
// without a pick are retried on the chained fallback.
func TestClusterFailoverDiscover(t *testing.T) {
	f := modelsFile(t, "failover:\n  claude-sonnet-5.5: [{provider: openrouter, model: anthropic/claude-sonnet-5.5}]\n")
	clause := map[bool]string{
		false: `!(default(extauthz.model, "") in [`,
		true:  `default(extauthz.model, "") == ""`,
	}
	for _, discover := range []bool{false, true} {
		cfg := cfgData(t, &ClusterOptions{Namespace: "n", Provider: "copilot", CopilotToken: failoverTok, DiscoverModels: discover, ModelsFile: f})
		var doc struct {
			LLM struct{ Policies map[string]any }
		}
		if err := yaml.Unmarshal([]byte(cfg), &doc); err != nil {
			t.Fatal(err)
		}
		retry, _ := doc.LLM.Policies["retry"].(map[string]any)
		precondition, _ := retry["precondition"].(string)
		if !strings.Contains(precondition, clause[discover]) || strings.Contains(precondition, clause[!discover]) {
			t.Errorf("discover %v: precondition = %q", discover, precondition)
		}
	}
}

// TestClusterFailoverRendering checks the shape the golden pins: chained
// public names are virtual models over internal failover/ members, and every
// member carries the health rule.
func TestClusterFailoverRendering(t *testing.T) {
	cfg := cfgData(t, &ClusterOptions{
		Namespace: "n", Provider: "copilot", CopilotToken: failoverTok, StandinSalt: goldenSalt,
		SystemPrompt: prompts.Settings{Enabled: true, Defaults: new(bool), Extra: "Be brief."},
		ModelsFile:   modelsFile(t, goldenFailoverFile),
	})
	var doc struct {
		LLM struct {
			Policies      map[string]any
			Models        []map[string]any
			VirtualModels []map[string]any `yaml:"virtualModels"`
		}
	}
	if err := yaml.Unmarshal([]byte(cfg), &doc); err != nil {
		t.Fatal(err)
	}
	retry, _ := doc.LLM.Policies["retry"].(map[string]any)
	precondition, _ := retry["precondition"].(string)
	if retry["attempts"] != 2 || retry["backoff"] != "200ms" || !strings.Contains(precondition, `"pinball-claude-haiku-5.5"`) {
		t.Errorf("retry = %v", retry)
	}
	vms := map[string]bool{}
	for _, v := range doc.LLM.VirtualModels {
		name, _ := v["name"].(string)
		vms[name] = true
	}
	for _, m := range doc.LLM.Models {
		name, _ := m["name"].(string)
		_, health := m["health"]
		member := strings.HasPrefix(name, "failover/")
		if health != member {
			t.Errorf("%s: health = %v, want %v", name, health, member)
		}
		if member && m["visibility"] != "internal" {
			t.Errorf("%s must be internal", name)
		}
		if _, ok := m["transformation"]; !ok {
			t.Errorf("%s has no system prompt transformation", name)
		}
		if vms[name] {
			t.Errorf("%s is both a model and a virtual model", name)
		}
	}
	for _, public := range []string{"pinball-claude-haiku-5.5", "claude-haiku-5.5", "pinball-claude-sonnet-5.5", "pinball-gemini-4-neon", "failover/claude-haiku-5.5/all"} {
		if !vms[public] {
			t.Errorf("%s must be a virtual model", public)
		}
	}
	if !strings.Contains(cfg, "- name: pinball-claude-opus-5.5\n") || !strings.Contains(cfg, "- name: or-stub\n") {
		t.Error("unchained models keep their names")
	}
}
