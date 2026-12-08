package clientconfig

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jeefy/convergence/internal/models"
	"github.com/jeefy/convergence/internal/testhome"
)

const gw = "http://localhost:3000"

type fixture struct {
	client   string
	rel      string
	existing string
	keep     []string // substrings that must survive configuring
	want     []string // substrings expected after configuring
	edit     func(string) string
}

var fixtures = []fixture{
	{"opencode", ".config/opencode/opencode.json",
		"{\n  // my comment\n  \"model\": \"x/y\",\n  \"provider\": {\n    \"other\": {\"a\": 1,},\n  },\n}\n",
		[]string{"// my comment", `"model": "x/y"`, `"other": {"a": 1,}`},
		[]string{`"convergence"`, "http://localhost:3000/v1", "@ai-sdk/openai-compatible", `"pinball"`, `"light"`, `"heavy"`}, nil},
	{"claude-code", ".claude/settings.json",
		"{\n  // c\n  \"theme\": \"dark\",\n  \"env\": {\"FOO\": \"bar\"}\n}\n",
		[]string{"// c", `"theme": "dark"`, `"FOO": "bar"`},
		[]string{`"ANTHROPIC_BASE_URL": "http://localhost:3000"`, `"ANTHROPIC_AUTH_TOKEN": "convergence"`}, nil},
	{"aider", ".aider.conf.yml", "# keep me\ndark-mode: true\n",
		[]string{"# keep me", "dark-mode: true"},
		[]string{"openai-api-base: http://localhost:3000/v1", "model: openai/auto"}, nil},
	{"goose", ".config/goose/config.yaml", "# top\nGOOSE_MODE: auto\n",
		[]string{"# top", "GOOSE_MODE: auto"},
		[]string{"OPENAI_HOST: http://localhost:3000", "GOOSE_PROVIDER: openai"}, nil},
	{"hermes", ".hermes/config.yaml", "# h\nmodel:\n  default: foo\nproviders:\n  custom:\n    name: x\n",
		[]string{"# h", "default: foo", "name: x"},
		[]string{"convergence:", "base_url: http://localhost:3000/v1"}, nil},
	{"continue", ".continue/config.yaml",
		"name: Mine\nversion: 2.0.0\nschema: v1\n# c\nmodels:\n  - name: Other\n    provider: ollama\n    model: x\n",
		[]string{"name: Mine", "# c", "name: Other"},
		[]string{"Convergence (Auto)", "apiBase: http://localhost:3000/v1"}, nil},
	{"zed", ".config/zed/settings.json",
		"{\n  // zed config\n  \"theme\": \"One Dark\"\n}\n",
		[]string{"// zed config", `"theme": "One Dark"`},
		[]string{`"api_url": "http://localhost:3000/v1"`, `"Convergence Auto"`}, nil},
	{"cline", ".config/Code/User/settings.json",
		"{\n  // vscode config\n  \"editor.fontSize\": 14\n}\n",
		[]string{"// vscode config", `"editor.fontSize": 14`},
		[]string{`"cline.openAiBaseUrl": "http://localhost:3000/v1"`, `"cline.openAiApiKey": "convergence"`}, nil},
	{"paseo", ".paseo/config.json",
		"{\n  \"daemon\": {\"listen\": \"127.0.0.1:6767\"},\n  \"agents\": {\"providers\": {\"claude\": {\"env\": {\"FOO\": \"bar\"}}}}\n}\n",
		[]string{`"listen": "127.0.0.1:6767"`, `"claude": {"env": {"FOO": "bar"}}`},
		[]string{`"convergence-claude"`, `"extends": "claude"`, `"ANTHROPIC_BASE_URL": "http://localhost:3000"`,
			`"ANTHROPIC_DEFAULT_HAIKU_MODEL": "light"`, `"convergence-opencode"`, `"id": "convergence/auto"`}, nil},
	{"openclaw", ".openclaw/openclaw.json",
		"{\n  // my comment\n  \"agents\": {\"defaults\": {\"model\": {\"primary\": \"x/y\"}}},\n  \"models\": {\"providers\": {\"other\": {\"api\": \"x\",},},},\n}\n",
		[]string{"// my comment", `"primary": "x/y"`, `"other": {"api": "x",}`},
		[]string{`"convergence"`, "http://localhost:3000/v1", `"openai-completions"`, `"id": "auto"`, `"id": "heavy"`}, nil},
	{"omp", ".omp/agent/models.yml",
		"# omp custom models\nproviders:\n  other:\n    baseUrl: http://example.com/v1\n",
		[]string{"# omp custom models", "baseUrl: http://example.com/v1"},
		[]string{"convergence:", "baseUrl: http://localhost:3000/v1", "api: openai-completions", "id: auto", "id: heavy", "contextWindow: 128000", "reasoning: false"}, nil},
}

func setup(t *testing.T, f fixture, withFile bool) string {
	t.Helper()
	h := t.TempDir()
	testhome.Set(t, h)
	p := filepath.Join(h, f.rel)
	if withFile {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f.existing), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFreshFileAndRestoreDeletes(t *testing.T) {
	for _, f := range fixtures {
		t.Run(f.client, func(t *testing.T) {
			p := setup(t, f, false)
			if _, err := Configure(f.client, Options{GatewayURL: gw}); err != nil {
				t.Fatal(err)
			}
			got := read(t, p)
			for _, w := range f.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in:\n%s", w, got)
				}
			}
			if strings.Contains(got, "sk-") {
				t.Error("unexpected secret")
			}
			if _, err := Restore(f.client, Options{}); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("file should be removed, err=%v", err)
			}
		})
	}
}

func TestExistingPreservedIdempotentRoundTrip(t *testing.T) {
	for _, f := range fixtures {
		t.Run(f.client, func(t *testing.T) {
			p := setup(t, f, true)
			if _, err := Configure(f.client, Options{GatewayURL: gw}); err != nil {
				t.Fatal(err)
			}
			first := read(t, p)
			for _, k := range append(f.keep, f.want...) {
				if !strings.Contains(first, k) {
					t.Errorf("missing %q in:\n%s", k, first)
				}
			}
			st, _ := os.Stat(p)
			if runtime.GOOS != "windows" && st.Mode().Perm() != 0o640 {
				t.Errorf("mode = %v, want 0640", st.Mode().Perm())
			}
			res, err := Configure(f.client, Options{GatewayURL: gw})
			if err != nil || res.Changed || read(t, p) != first {
				t.Fatalf("second run not idempotent: changed=%v err=%v", res.Changed, err)
			}
			if _, err := Restore(f.client, Options{}); err != nil {
				t.Fatal(err)
			}
			if got := read(t, p); got != f.existing {
				t.Errorf("restore not byte-exact:\n%q\n!=\n%q", got, f.existing)
			}
			if _, err := os.Stat(p + backupSuffix); !os.IsNotExist(err) {
				t.Error("backup should be cleaned up")
			}
		})
	}
}

func TestRestoreRefusesAfterExternalEditThenForceKeepsUserEdit(t *testing.T) {
	for _, f := range fixtures {
		t.Run(f.client, func(t *testing.T) {
			p := setup(t, f, true)
			if _, err := Configure(f.client, Options{GatewayURL: gw}); err != nil {
				t.Fatal(err)
			}
			edited := read(t, p) + "\n# user-added\n"
			if strings.HasSuffix(f.rel, ".json") {
				edited = read(t, p) + "\n// user-added\n"
			}
			if err := os.WriteFile(p, []byte(edited), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Restore(f.client, Options{}); err == nil || !strings.Contains(err.Error(), "--force") {
				t.Fatalf("expected refusal mentioning --force, got %v", err)
			}
			if read(t, p) != edited {
				t.Fatal("refused restore must not touch the file")
			}
			if _, err := Restore(f.client, Options{Force: true}); err != nil {
				t.Fatal(err)
			}
			got := read(t, p)
			if !strings.Contains(got, "user-added") && f.client != "continue" && !strings.HasSuffix(f.rel, ".yml") && !strings.HasSuffix(f.rel, ".yaml") {
				t.Errorf("user edit lost:\n%s", got)
			}
			for _, k := range f.keep {
				if !strings.Contains(got, k) {
					t.Errorf("lost %q:\n%s", k, got)
				}
			}
			if strings.Contains(got, "convergence") && f.client != "hermes" {
				t.Errorf("convergence keys remain:\n%s", got)
			}
		})
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	for _, f := range fixtures {
		t.Run(f.client, func(t *testing.T) {
			p := setup(t, f, true)
			res, err := Configure(f.client, Options{GatewayURL: gw, DryRun: true})
			if err != nil || !res.Changed || res.Diff == "" {
				t.Fatalf("dry-run: changed=%v err=%v", res.Changed, err)
			}
			if read(t, p) != f.existing {
				t.Error("file modified")
			}
			if _, err := os.Stat(p + manifestSuffix); !os.IsNotExist(err) {
				t.Error("manifest written during dry-run")
			}
		})
	}
}

func TestHermesDefaultModelOnlyWithFlag(t *testing.T) {
	f := fixtures[4]
	p := setup(t, f, true)
	if _, err := Configure("hermes", Options{GatewayURL: gw}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); !strings.Contains(got, "default: foo") || strings.Contains(got, "provider: convergence") {
		t.Errorf("default model changed without --set-default:\n%s", got)
	}
	if _, err := Configure("hermes", Options{GatewayURL: gw, SetDefault: true}); err != nil {
		t.Fatal(err)
	}
	got := read(t, p)
	for _, w := range []string{"provider: convergence", "default: auto", "base_url: http://localhost:3000/v1"} {
		if !strings.Contains(got, w) {
			t.Errorf("--set-default: missing %q in:\n%s", w, got)
		}
	}
	if _, err := Restore("hermes", Options{}); err != nil {
		t.Fatal(err)
	}
	if read(t, p) != f.existing {
		t.Error("round trip after set-default not exact")
	}
}

func TestOpenCodeDefaultModelOnlyWithFlag(t *testing.T) {
	f := fixtures[0]
	p := setup(t, f, true)
	if _, err := Configure("opencode", Options{GatewayURL: gw}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, p), `"model": "x/y"`) {
		t.Error("default model changed without --set-default")
	}
	if _, err := Configure("opencode", Options{GatewayURL: gw, SetDefault: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, p), `"model": "convergence/auto"`) {
		t.Error("--set-default not applied")
	}
	if _, err := Restore("opencode", Options{}); err != nil {
		t.Fatal(err)
	}
	if read(t, p) != f.existing {
		t.Error("round trip after set-default not exact")
	}
}

func TestClaudeCodeStripsV1AndKeepsExistingAPIKey(t *testing.T) {
	f := fixtures[1]
	p := setup(t, f, true)
	if _, err := Configure("claude-code", Options{GatewayURL: gw + "/v1/"}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); !strings.Contains(got, `"ANTHROPIC_BASE_URL": "http://localhost:3000"`) {
		t.Errorf("v1 not stripped:\n%s", got)
	}
}

func TestListReportsPointed(t *testing.T) {
	f := fixtures[2]
	setup(t, f, true)
	if _, err := Configure("aider", Options{GatewayURL: gw}); err != nil {
		t.Fatal(err)
	}
	sts, err := List()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sts {
		if s.Client == "aider" && (!s.Present || !s.Pointed) {
			t.Errorf("aider status wrong: %+v", s)
		}
		if s.Client == "goose" && s.Present {
			t.Error("goose should be absent")
		}
	}
}

func TestOpenClawDefaultModelOnlyWithFlag(t *testing.T) {
	var f fixture
	for _, fix := range fixtures {
		if fix.client == "openclaw" {
			f = fix
			break
		}
	}
	p := setup(t, f, true)
	if _, err := Configure("openclaw", Options{GatewayURL: gw}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, p), `"primary": "x/y"`) || strings.Contains(read(t, p), "pinball") {
		t.Error("default changed without --set-default or pinball added")
	}
	if _, err := Configure("openclaw", Options{GatewayURL: gw, SetDefault: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, p), `"primary": "convergence/auto"`) {
		t.Error("--set-default not applied")
	}
	if _, err := Restore("openclaw", Options{}); err != nil {
		t.Fatal(err)
	}
	if read(t, p) != f.existing {
		t.Error("round trip after set-default not exact")
	}
}

func TestPaseoHomeModeAndPassthrough(t *testing.T) {
	h := t.TempDir()
	testhome.Set(t, h)
	d := filepath.Join(h, "elsewhere")
	t.Setenv("PASEO_HOME", d)
	p := filepath.Join(d, "config.json")
	o := Options{GatewayURL: gw + "/v1", Passthrough: []models.Passthrough{{Name: "glm-5.2", Provider: models.UpstreamOllama, Model: "glm-5.2"}}}
	if _, err := Configure("paseo", o); err != nil {
		t.Fatal(err)
	}
	got := read(t, p)
	for _, w := range []string{`"id": "glm-5.2"`, `"id": "convergence/glm-5.2"`, `"ANTHROPIC_BASE_URL": "http://localhost:3000"`, `"isDefault": true`} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("fresh paseo config mode = %o, want 600", st.Mode().Perm())
		}
	}

	// An existing file keeps its own mode.
	t.Setenv("PASEO_HOME", "")
	p = filepath.Join(h, ".paseo", "config.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := Configure("paseo", o); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
			t.Errorf("existing paseo config mode = %o, want 640", st.Mode().Perm())
		}
	}
	sts, err := List()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sts {
		if s.Client == "paseo" && (!s.Pointed || s.Path != p) {
			t.Errorf("paseo status = %+v", s)
		}
	}
}

func TestPaseoClaudeAccountsAndCopilot(t *testing.T) {
	testhome.Set(t, t.TempDir())
	pt := []models.Passthrough{
		{Name: "glm-5.2", Provider: models.UpstreamOllama, Model: "glm-5.2"},
		{Name: "claude-jeefy-opus-4-5", Provider: models.UpstreamAnthropic, Model: "claude-opus-4-5-20251101", KeyEnv: "CLAUDE_JEEFY_TOKEN", Auth: models.AuthOAuth},
		{Name: "claude-jeefy-opus-5-5", Provider: models.UpstreamAnthropic, Model: "claude-opus-5-5", KeyEnv: "CLAUDE_JEEFY_TOKEN", Auth: models.AuthOAuth},
		{Name: "claude-jeefy-haiku-5-5", Provider: models.UpstreamAnthropic, Model: "claude-haiku-5-5", KeyEnv: "CLAUDE_JEEFY_TOKEN", Auth: models.AuthOAuth},
		{Name: "claude-lf-sonnet", Provider: models.UpstreamAnthropic, Model: "claude-sonnet-4-5", KeyEnv: "CLAUDE_LF_TOKEN", Auth: models.AuthOAuth},
	}
	if _, err := Configure("paseo", Options{GatewayURL: gw, Passthrough: pt}); err != nil {
		t.Fatal(err)
	}
	d, err := jsonGet([]byte(read(t, filepath.Join(PaseoHome(os.Getenv("HOME")), "config.json"))))
	if err != nil {
		t.Fatal(err)
	}
	env := func(prov, k string) string { return lookupString(d, "agents", "providers", prov, "env", k) }
	j := PaseoClaude + "-jeefy"
	if env(j, "ANTHROPIC_DEFAULT_OPUS_MODEL") != "claude-jeefy-opus-5-5" || env(j, "ANTHROPIC_DEFAULT_HAIKU_MODEL") != "claude-jeefy-haiku-5-5" {
		t.Errorf("jeefy aliases: opus=%q haiku=%q", env(j, "ANTHROPIC_DEFAULT_OPUS_MODEL"), env(j, "ANTHROPIC_DEFAULT_HAIKU_MODEL"))
	}
	if env(j, "ANTHROPIC_DEFAULT_SONNET_MODEL") != "" {
		t.Error("sonnet alias set without a sonnet model")
	}
	if env(PaseoClaude+"-lf", "ANTHROPIC_DEFAULT_SONNET_MODEL") != "claude-lf-sonnet" {
		t.Error("lf account provider missing")
	}
	if env(PaseoCopilot, "COPILOT_PROVIDER_BASE_URL") != gw+"/v1" || env(PaseoCopilot, "COPILOT_PROVIDER_API_KEY") != Key {
		t.Error("copilot provider env wrong")
	}
	if env(PaseoCopilot, "COPILOT_MODEL") != "standard" {
		t.Error("copilot default model must not be auto (reserved by the Copilot CLI)")
	}
	raw := read(t, filepath.Join(PaseoHome(os.Getenv("HOME")), "config.json"))
	shared, _ := lookup(d, "agents", "providers", PaseoClaude, "models")
	for _, m := range shared.([]any) {
		if strings.HasPrefix(m.(map[string]any)["id"].(string), "claude-jeefy") {
			t.Error("subscription model listed on the shared provider")
		}
	}
	if !strings.Contains(raw, `"glm-5.2"`) {
		t.Error("shared passthrough missing")
	}
}

func TestPaseoAccountID(t *testing.T) {
	for in, want := range map[string]string{"CLAUDE_JEEFY_TOKEN": "jeefy", "ANTHROPIC_WORK_KEY": "work", "MY_ACCT": "my-acct", "CLAUDE_TOKEN": "token"} {
		if got := paseoAccountID(in); got != want {
			t.Errorf("%s: %q want %q", in, got, want)
		}
	}
}

func TestSharedPassthroughAcrossClientWriters(t *testing.T) {
	testhome.Set(t, t.TempDir())
	pt := []models.Passthrough{
		{Name: "gemini-4-neon", Provider: models.UpstreamCopilot, Model: "gemini-4-neon"},
		{Name: "claude-jeefy-opus-5-5", Provider: models.UpstreamAnthropic, Model: "claude-opus-5-5", KeyEnv: "CLAUDE_JEEFY_TOKEN", Auth: models.AuthOAuth},
	}
	o := Options{GatewayURL: gw, Passthrough: pt}
	for _, name := range []string{"opencode", "hermes", "openclaw", "omp", "paseo"} {
		res, err := Configure(name, o)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := read(t, res.Path)
		if !strings.Contains(got, "gemini-4-neon") {
			t.Errorf("%s missing shared passthrough model:\n%s", name, got)
		}
		if name != "paseo" && strings.Contains(got, "claude-jeefy-opus-5-5") {
			t.Errorf("%s unexpectedly listed oauth subscription model:\n%s", name, got)
		}
	}
}
