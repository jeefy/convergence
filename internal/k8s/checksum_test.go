package k8s

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"text/template"

	"github.com/jeefy/convergence/internal/prompts"
)

// Pod-template annotations that make `cluster install` roll a Deployment whose
// process reads a mounted ConfigMap only at startup.
const (
	pinballSumKey = "checksum/pinball-config"
	standinSumKey = "checksum/stand-in-patterns"
	copilotSumKey = "checksum/copilot-api-idle-timeout"
)

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// podAnnotations returns the pod-template annotations of the named Deployment.
func podAnnotations(t *testing.T, docs []map[string]any, name string) map[string]any {
	t.Helper()
	for _, d := range docs {
		meta, _ := d["metadata"].(map[string]any)
		if d["kind"] != "Deployment" || meta["name"] != name {
			continue
		}
		spec, _ := d["spec"].(map[string]any)
		tmpl, _ := spec["template"].(map[string]any)
		tmeta, _ := tmpl["metadata"].(map[string]any)
		ann, _ := tmeta["annotations"].(map[string]any)
		return ann
	}
	t.Fatalf("Deployment %s not found", name)
	return nil
}

// configMapData returns the data of the named ConfigMap.
func configMapData(t *testing.T, docs []map[string]any, name string) map[string]any {
	t.Helper()
	for _, d := range docs {
		meta, _ := d["metadata"].(map[string]any)
		if d["kind"] != "ConfigMap" || meta["name"] != name {
			continue
		}
		data, _ := d["data"].(map[string]any)
		return data
	}
	t.Fatalf("ConfigMap %s not found", name)
	return nil
}

// checksumOpts returns fresh options (RenderManifests mutates them) for a
// copilot install; patterns and models are file contents, "" leaves them unset.
func checksumOpts(t *testing.T, patterns, models string) *ClusterOptions {
	t.Helper()
	o := &ClusterOptions{Namespace: "x", Provider: "copilot", CopilotToken: "ghp_" + strings.Repeat("a", 36)}
	if patterns != "" {
		o.StandinPatternsFile = filepath.Join(t.TempDir(), "patterns.yaml")
		if err := os.WriteFile(o.StandinPatternsFile, []byte(patterns), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if models != "" {
		o.ModelsFile = modelsFile(t, models)
	}
	return o
}

// Pinball reads PINBALL_CONFIG once at startup, so a changed pinball-config
// ConfigMap must change the pod template or the running pods keep the old one.
func TestPinballConfigChecksum(t *testing.T) {
	render := func(models string, mod func(*ClusterOptions)) (sum, cfg string) {
		t.Helper()
		o := checksumOpts(t, "", models)
		if mod != nil {
			mod(o)
		}
		docs := renderDocs(t, o)
		sum, _ = podAnnotations(t, docs, "pinball")[pinballSumKey].(string)
		cfg, _ = configMapData(t, docs, "pinball-config")["pinball.yaml"].(string)
		return sum, cfg
	}

	base, baseCfg := render("", nil)
	if !sha256Hex.MatchString(base) {
		t.Fatalf("pinball pod template annotation %s = %q, want a sha256 hex string", pinballSumKey, base)
	}
	if again, _ := render("", nil); again != base {
		t.Errorf("same inputs gave %q, then %q", base, again)
	}

	// Every change to the rendered pinball.yaml gives a new checksum.
	seen := map[string]string{base: "defaults"}
	for name, models := range map[string]string{
		"thresholds":     "pinball:\n  thresholds: {standard: 2, heavy: 5}\n",
		"light_keywords": "pinball:\n  light_keywords: [\"auto-remediation:\"]\n",
		"heavy_keywords": "pinball:\n  heavy_keywords: [refactor]\n",
		"scoring":        "pinball:\n  scoring: {tools: 0, code: 2, large_context_tokens: 60000}\n",
		"sticky":         "pinball:\n  sticky: {sessions: 200}\n",
		"wrapped":        "pinball:\n  wrapped_user_messages: [{prefix: \"<skill>\"}]\n",
	} {
		sum, cfg := render(models, nil)
		if cfg == baseCfg {
			t.Fatalf("%s: fixture does not change pinball.yaml", name)
		}
		if !sha256Hex.MatchString(sum) {
			t.Errorf("%s: annotation = %q, want a sha256 hex string", name, sum)
		}
		if other, dup := seen[sum]; dup {
			t.Errorf("%s: checksum equals that of %s although pinball.yaml differs", name, other)
		}
		seen[sum] = name
		if again, _ := render(models, nil); again != sum {
			t.Errorf("%s: same inputs gave %q, then %q", name, sum, again)
		}
	}

	// A re-install that changes only other settings must not restart Pinball.
	for name, mod := range map[string]func(*ClusterOptions){
		"stand-in cpu limit": func(o *ClusterOptions) { o.StandinCPULimit = "2" },
		"stand-in patterns": func(o *ClusterOptions) {
			o.StandinPatternsFile = checksumOpts(t, "tier_a:\n  - pattern: 'x'\n", "").StandinPatternsFile
		},
		"fail-open":        func(o *ClusterOptions) { o.FailOpen = true },
		"ext_proc timeout": func(o *ClusterOptions) { o.ExtProcTimeout = "60s" },
		"system prompt":    func(o *ClusterOptions) { o.SystemPrompt = prompts.Settings{Enabled: true} },
		"passthrough model": func(o *ClusterOptions) {
			o.ModelsFile = modelsFile(t, "passthrough:\n  extra: {provider: copilot, model: some-model}\n")
		},
		"pdb and ingress": func(o *ClusterOptions) { o.EnablePDB, o.IngressHost = true, "ai.example.com" },
		"namespace":       func(o *ClusterOptions) { o.Namespace = "y" },
		"copilot token":   func(o *ClusterOptions) { o.CopilotToken = "ghp_" + strings.Repeat("b", 36) },
	} {
		sum, cfg := render("", mod)
		if cfg != baseCfg {
			t.Fatalf("%s: fixture changes pinball.yaml", name)
		}
		if sum != base {
			t.Errorf("%s: checksum went from %q to %q although pinball.yaml is the same", name, base, sum)
		}
	}
}

// Stand-In loads STANDIN_PATTERNS_FILE once at startup.
func TestStandinPatternsChecksum(t *testing.T) {
	render := func(patterns, models string, mod func(*ClusterOptions)) map[string]any {
		t.Helper()
		o := checksumOpts(t, patterns, models)
		if mod != nil {
			mod(o)
		}
		return podAnnotations(t, renderDocs(t, o), "stand-in")
	}

	// No patterns file, no ConfigMap: the pod template stays as it was.
	if ann := render("", "", nil); len(ann) != 0 {
		t.Errorf("stand-in pod template has annotations %v without a patterns file", ann)
	}

	const patterns = "tier_a:\n  - pattern: 'x'\n"
	base, _ := render(patterns, "", nil)[standinSumKey].(string)
	if !sha256Hex.MatchString(base) {
		t.Fatalf("stand-in pod template annotation %s = %q, want a sha256 hex string", standinSumKey, base)
	}
	if again := render(patterns, "", nil)[standinSumKey]; again != base {
		t.Errorf("same patterns gave %q, then %q", base, again)
	}
	changed, _ := render(patterns+"  - pattern: 'y'\n", "", nil)[standinSumKey].(string)
	if !sha256Hex.MatchString(changed) || changed == base {
		t.Errorf("changed patterns gave %q, want a sha256 different from %q", changed, base)
	}
	if got := render(patterns, "", func(o *ClusterOptions) { o.StandinCPULimit = "2" })[standinSumKey]; got != base {
		t.Errorf("stand-in cpu limit changed the checksum from %q to %q", base, got)
	}
	if got := render(patterns, "pinball:\n  thresholds: {standard: 2, heavy: 5}\n", nil)[standinSumKey]; got != base {
		t.Errorf("pinball config changed the stand-in checksum from %q to %q", base, got)
	}
}

// copilot-api mounts its shim with subPath (never refreshed) and Bun preloads
// it at startup. The shim is static per convergence version.
func TestCopilotAPIShimChecksum(t *testing.T) {
	render := func(patterns, models string, mod func(*ClusterOptions)) string {
		t.Helper()
		o := checksumOpts(t, patterns, models)
		if mod != nil {
			mod(o)
		}
		sum, _ := podAnnotations(t, renderDocs(t, o), "copilot-api")[copilotSumKey].(string)
		return sum
	}

	base := render("", "", nil)
	if !sha256Hex.MatchString(base) {
		t.Fatalf("copilot-api pod template annotation %s = %q, want a sha256 hex string", copilotSumKey, base)
	}
	for name, got := range map[string]string{
		"same inputs":       render("", "", nil),
		"pinball config":    render("", "pinball:\n  thresholds: {standard: 2, heavy: 5}\n", nil),
		"stand-in patterns": render("tier_a:\n  - pattern: 'x'\n", "", nil),
		"namespace":         render("", "", func(o *ClusterOptions) { o.Namespace = "y" }),
		"copilot token":     render("", "", func(o *ClusterOptions) { o.CopilotToken = "ghp_" + strings.Repeat("b", 36) }),
	} {
		if got != base {
			t.Errorf("%s: checksum went from %q to %q although the shim is the same", name, base, got)
		}
	}
}

// agentgateway reloads its mounted config file itself, so rolling it on a
// config change would only cut streams; its config is also a Secret. No
// checksum may depend on secret material either: an annotation is readable by
// anyone who can read the Deployment.
func TestChecksumsSkipGatewayAndSecrets(t *testing.T) {
	sums := func(o *ClusterOptions) map[string]string {
		t.Helper()
		got := map[string]string{}
		for _, d := range renderDocs(t, o) {
			if d["kind"] != "Deployment" {
				continue
			}
			meta, _ := d["metadata"].(map[string]any)
			name, _ := meta["name"].(string)
			for k, v := range podAnnotations(t, []map[string]any{d}, name) {
				got[name+" "+k], _ = v.(string)
			}
		}
		return got
	}
	for _, prov := range []string{"copilot", "direct"} {
		secrets := func(c string) *ClusterOptions {
			o := checksumOpts(t, "tier_a:\n  - pattern: 'x'\n", "")
			o.Provider, o.RequestLogPostgres = prov, true
			o.CopilotToken = "ghp_" + strings.Repeat(c, 36)
			o.OpenAIKey, o.AnthropicKey = "sk-"+c, "sk-ant-"+c
			o.StandinSalt, o.RequestLogPGPassword = strings.Repeat(c, 64), "pw-"+c
			return o
		}
		a, b := sums(secrets("a")), sums(secrets("b"))
		if !maps.Equal(a, b) {
			t.Errorf("%s: checksums depend on secrets: %v vs %v", prov, a, b)
		}
		want := map[string]bool{"pinball " + pinballSumKey: true, "stand-in " + standinSumKey: true}
		if prov == "copilot" {
			want["copilot-api "+copilotSumKey] = true
		}
		for k := range a {
			if !want[k] {
				t.Errorf("%s: unexpected pod-template annotation %q", prov, k)
			}
			delete(want, k)
		}
		for k := range want {
			t.Errorf("%s: missing pod-template annotation %q", prov, k)
		}
	}
}

func TestConfigSumUnknownBlock(t *testing.T) {
	d := &templateData{tmpl: template.Must(template.New("k8s").Parse("x"))}
	if _, err := d.ConfigSum("missing"); err == nil || !strings.Contains(err.Error(), "rendering missing for its checksum") {
		t.Fatalf("err = %v, want it to name the block", err)
	}
}
