package models

import (
	"fmt"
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

// TestParseFailoverAcceptsThreeSteps: 3 steps is the limit, so a chain of 3 parses.
func TestParseFailoverAcceptsThreeSteps(t *testing.T) {
	f, err := ParseFailover([]byte("failover:\n  a:\n    - {provider: copilot, model: m1}\n    - {provider: copilot, model: m2}\n    - {provider: copilot, model: m3}\n"))
	if err != nil || len(f["a"]) != 3 {
		t.Fatalf("want 3 steps, got %v %+v", err, f)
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
		"reserved env":   {"failover:\n  a: [{provider: openai, model: m, api_key_env: OPENAI_API_KEY}]\n", "failover.a[0]: api_key_env must be an env var NAME"},
		"copilot url":    {"failover:\n  a: [{provider: copilot, model: m, base_url: 'https://x'}]\n", "failover.a[0]: base_url/api_key_env are not supported for provider copilot"},
		"outside anchor": {"passthrough:\n  b: &b {provider: copilot, model: m}\nfailover:\n  a: [*b]\n", "anchors used inside failover: must be defined inside it"},
		// yaml.v3 would drop these items, so the next step's error would name item 0.
		"null step":       {"failover:\n  a: [" + step + ", ~]\n", `models.yaml: failover.a[1]: empty step (~, or a "-" with nothing after it)`},
		"commented step":  {"failover:\n  a:\n    - # " + step + "\n    - {provider: gemini, model: m}\n", "failover.a[0]: empty step"},
		"user in url":     {"failover:\n  a: [{provider: openai, model: m, base_url: 'https://sk-abc@llm.example/v1', api_key_env: K}]\n", "models.yaml: failover.a[0]: base_url must not contain credentials (put the key in the env var api_key_env names)"},
		"password in url": {"failover:\n  a: [{provider: ollama, model: m, base_url: 'http://u:p@llm-host:8081'}]\n", "failover.a[0]: base_url must not contain credentials"},
		"only a password": {"failover:\n  a: [{provider: ollama, model: m, base_url: 'http://:sk-abc@llm-host:8081'}]\n", "failover.a[0]: base_url must not contain credentials"},
		"padded url":      {"failover:\n  a: [{provider: ollama, model: m, base_url: ' https://k@llm-host '}]\n", "failover.a[0]: base_url must not contain credentials"},
	} {
		_, err := ParseFailover([]byte(tc.yaml))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error containing %q", name, err, tc.want)
		}
	}
	// Chains are checked in sorted key order, so the first error is stable.
	// b is listed first: Go usually iterates a small map in insertion order,
	// so an unsorted loop would report b on most of the 20 parses.
	for range 20 {
		if _, err := ParseFailover([]byte("failover:\n  b: []\n  a: []\n")); err == nil || !strings.Contains(err.Error(), "failover.a:") {
			t.Fatalf("got %v, want the first key in sorted order", err)
		}
	}
}

// TestOAuthNeedsItsOwnKey: the shared OpenRouter provider reads
// OPENROUTER_API_KEY, so a subscription token there would reach OpenRouter.
func TestOAuthNeedsItsOwnKey(t *testing.T) {
	_, err := ParsePassthrough([]byte("passthrough:\n  sub: {provider: anthropic, model: m, api_key_env: OPENROUTER_API_KEY, auth: oauth}\n"))
	if want := "models.yaml: passthrough.sub: auth: oauth needs its own api_key_env, not OPENROUTER_API_KEY (the shared OpenRouter provider reads it)"; err == nil || err.Error() != want {
		t.Errorf("got %v, want %q", err, want)
	}
	if _, err := ParsePassthrough([]byte("passthrough:\n  or: {provider: openai, model: m, base_url: 'https://openrouter.ai/api/v1', api_key_env: OPENROUTER_API_KEY}\n")); err != nil {
		t.Errorf("an entry without auth may use the OpenRouter key: %v", err)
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

// liveModels gives the liveFailover keys their routes: claude-haiku-5.5 is a
// pool model and a passthrough, the others are pool models only.
const liveModels = `pinball:
  models:
    gemini-4-neon: {tier: heavy}
passthrough:
  claude-haiku-5.5: {provider: copilot, model: claude-haiku-5.5}
  glm: {provider: ollama, model: glm-5.2, base_url: 'https://ollama.com', api_key_env: OLLAMA_CLOUD_KEY}
  or-stub: {provider: openrouter, model: anthropic/claude-opus-5.5, base_url: 'http://stub:8080/v1'}
` + liveFailover

func copilotConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.Provider = config.ProviderCopilot
	return cfg
}

func TestApplyFailoverRoutesAndEndpoints(t *testing.T) {
	r, err := ForConfig(copilotConfig(), writeModels(t, liveModels))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range r.Failover {
		got = append(got, fmt.Sprintf("%s %s %t %s", c.Public, c.Key, c.Pinball, c.Tier))
	}
	want := []string{
		"pinball-claude-haiku-5.5 claude-haiku-5.5 true light",
		"claude-haiku-5.5 claude-haiku-5.5 false ",
		"pinball-claude-sonnet-5.5 claude-sonnet-5.5 true standard",
		"pinball-gemini-4-neon gemini-4-neon true heavy",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("chains:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	haiku, pass := r.Failover[0], r.Failover[1]
	if haiku.Steps[0].Name != "failover/pinball-claude-haiku-5.5/1" || haiku.Steps[1].Name != "failover/pinball-claude-haiku-5.5/2" || pass.Steps[0].Name != "failover/claude-haiku-5.5/1" {
		t.Errorf("step names: %+v %+v", haiku.Steps, pass.Steps)
	}
	// Passthrough endpoints keep their names; the local step gets one
	// completions-only endpoint shared by every chain that uses it; a step
	// with a passthrough's endpoint shares that endpoint.
	local := haiku.Steps[0]
	if !local.Completions || local.Endpoint != "ollama-ep3" || r.Failover[2].Steps[1].Endpoint != "ollama-ep3" || pass.Steps[0].Endpoint != "ollama-ep3" {
		t.Errorf("local step endpoints: %+v / %+v", local, r.Failover[2].Steps[1])
	}
	if local.BaseURL != "http://llm-host:8081" {
		t.Errorf("the Ollama URL must not replace a step's own base_url: %q", local.BaseURL)
	}
	if s := r.Failover[3].Steps[0]; s.Endpoint != "openrouter-ep2" {
		t.Errorf("gemini step must share or-stub's endpoint: %+v", s)
	}
	if s := haiku.Steps[1]; s.Endpoint != "" || s.Completions {
		t.Errorf("OpenRouter step without base_url must use openrouter-direct: %+v", s)
	}
	var eps []string
	for _, e := range r.Endpoints() {
		eps = append(eps, e.Endpoint)
	}
	if strings.Join(eps, " ") != "ollama-ep1 openrouter-ep2 ollama-ep3" {
		t.Errorf("Endpoints() = %v", eps)
	}
	if got := strings.Join(r.KeyEnvs(), " "); got != "OLLAMA_CLOUD_KEY OPENROUTER_API_KEY" {
		t.Errorf("KeyEnvs() = %s", got)
	}
	if !r.UsesFamily(UpstreamOpenRouter) || r.UsesFamily(UpstreamOllama) {
		t.Error("steps on endpoints must not render the shared ollama provider; the OpenRouter step needs openrouter-direct")
	}
	prices := map[string]string{}
	for _, p := range r.ModelCatalog() {
		for _, m := range p.Models {
			prices[p.Provider+"/"+m.Model] = usd(m.Price.Rate.Input)
		}
	}
	// A step is priced like a passthrough entry: by its provider and model, an
	// Ollama step at 0 on its own base_url too, and no rate ("") for another
	// provider's step or entry on its own base_url (the gemini step, or-stub).
	for k, v := range map[string]string{
		"ollama/qwen4-35b-a3b":                   "0",
		"ollama/glm-5.2":                         "0",
		"openrouter/anthropic/claude-haiku-5.5":  "0.10",
		"openrouter/anthropic/claude-sonnet-5.5": "2.00",
		"openrouter/google/gemini-4-neon":        "",
		"openrouter/anthropic/claude-opus-5.5":   "",
	} {
		if got, ok := prices[k]; got != v || ok != (v != "") {
			t.Errorf("catalog %s = %q (present %t), want %q", k, got, ok, v)
		}
	}
}

func TestApplyFailoverRejects(t *testing.T) {
	steps := Failover{"x": {{Passthrough: Passthrough{Provider: UpstreamOllama, Model: "m"}}}}
	for name, tc := range map[string]struct {
		res  *Resolved
		f    Failover
		want string
	}{
		"unknown key":      {&Resolved{}, steps, "failover.x: not a Pinball model or passthrough name"},
		"oauth key":        {&Resolved{Models: []Model{{PinballName: "x"}}, Passthrough: []Passthrough{{Name: "x", Provider: UpstreamAnthropic, KeyEnv: "K", Auth: AuthOAuth}}}, steps, "failover.x: an auth: oauth passthrough can't have a failover chain"},
		"ollama w/o url":   {&Resolved{Passthrough: []Passthrough{{Name: "x", Provider: UpstreamCopilot}}}, steps, "failover.x[0]: provider ollama needs base_url"},
		"shared anthropic": {&Resolved{Provider: config.ProviderCopilot, Passthrough: []Passthrough{{Name: "x", Provider: UpstreamCopilot}}}, Failover{"x": {{Passthrough: Passthrough{Provider: UpstreamAnthropic, Model: "m"}}}}, "failover.x[0]: provider anthropic needs api_key_env unless provider is direct"},
		"shared openai":    {&Resolved{Provider: config.ProviderOllama, Passthrough: []Passthrough{{Name: "x", Provider: UpstreamCopilot}}}, Failover{"x": {{Passthrough: Passthrough{Provider: UpstreamOpenAI, Model: "m"}}}}, "failover.x[0]: provider openai needs api_key_env unless provider is direct"},
		"oauth token":      {&Resolved{Passthrough: []Passthrough{{Name: "x", Provider: UpstreamCopilot}, {Name: "sub", Provider: UpstreamAnthropic, Model: "m", KeyEnv: "SUB_TOKEN", Auth: AuthOAuth, Endpoint: "anthropic-ep1"}}}, Failover{"x": {{Passthrough: Passthrough{Provider: UpstreamAnthropic, Model: "m", KeyEnv: "SUB_TOKEN"}}}}, "failover.x[0]: api_key_env SUB_TOKEN is an auth: oauth passthrough's token"},
		// copilot-api runs only under provider copilot.
		"copilot on direct": {&Resolved{Provider: config.ProviderDirect, Passthrough: []Passthrough{{Name: "x", Provider: UpstreamAnthropic}}}, Failover{"x": {{Passthrough: Passthrough{Provider: UpstreamCopilot, Model: "m"}}}}, "models.yaml: failover.x[0]: provider copilot is only available when provider is copilot"},
		"copilot on ollama": {&Resolved{Provider: config.ProviderOllama, Passthrough: []Passthrough{{Name: "x", Provider: UpstreamOllama}}}, Failover{"x": {{Passthrough: Passthrough{Provider: UpstreamCopilot, Model: "m"}}}}, "failover.x[0]: provider copilot is only available when provider is copilot"},
	} {
		if err := tc.res.ApplyFailover(tc.f, "", false); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
	r := &Resolved{Passthrough: []Passthrough{{Name: "x", Provider: UpstreamCopilot}}}
	if err := r.ApplyFailover(steps, "http://ollama:11434", false); err != nil || r.Failover[0].Steps[0].BaseURL != "http://ollama:11434" {
		t.Errorf("ollama steps default to the local Ollama URL: %v %+v", err, r.Failover)
	}
}

// TestApplyFailoverStepKeys covers what tells endpoints apart (completions-only,
// auth), a key only a step names, and steps that need no shared key.
func TestApplyFailoverStepKeys(t *testing.T) {
	r, err := ForConfig(copilotConfig(), writeModels(t, `passthrough:
  glm: {provider: ollama, model: glm-5.2, base_url: 'https://ollama.com', api_key_env: OLLAMA_CLOUD_KEY}
  sub: {provider: anthropic, model: m, api_key_env: K, auth: oauth}
  keyed: {provider: anthropic, model: m, api_key_env: K}
failover:
  glm:
    - {provider: ollama, model: glm-5.2, base_url: 'https://ollama.com', api_key_env: OLLAMA_CLOUD_KEY}
    - {provider: openrouter, model: anthropic/claude-haiku-5.5, api_key_env: OR_LIGHT_KEY}
`))
	if err != nil {
		t.Fatal(err)
	}
	ep := map[string]string{}
	for _, p := range r.Passthrough {
		ep[p.Name] = p.Endpoint
	}
	if ep["sub"] == ep["keyed"] {
		t.Errorf("entries that differ only in auth need two endpoints: %v", ep)
	}
	if s := r.Failover[0].Steps[0]; !s.Completions || s.Endpoint == ep["glm"] {
		t.Errorf("an ollama step needs a completions-only endpoint of its own, not %s: %+v", ep["glm"], s)
	}
	if got := strings.Join(r.KeyEnvs(), " "); got != "K OLLAMA_CLOUD_KEY OR_LIGHT_KEY" {
		t.Errorf("KeyEnvs() = %s, want the step-only OR_LIGHT_KEY too", got)
	}
	for name, tc := range map[string]struct {
		prov config.ProviderType
		step Passthrough
	}{
		"direct":           {config.ProviderDirect, Passthrough{Provider: UpstreamAnthropic, Model: "m"}},
		"own key":          {config.ProviderCopilot, Passthrough{Provider: UpstreamOpenAI, Model: "m", KeyEnv: "STEP_KEY"}},
		"keyless base_url": {config.ProviderOllama, Passthrough{Provider: UpstreamOpenAI, Model: "m", BaseURL: "http://llm-host:8081/v1"}},
		"copilot":          {config.ProviderCopilot, Passthrough{Provider: UpstreamCopilot, Model: "m"}},
	} {
		res := &Resolved{Provider: tc.prov, Passthrough: []Passthrough{{Name: "x", Provider: UpstreamCopilot}}}
		if err := res.ApplyFailover(Failover{"x": {{Passthrough: tc.step}}}, "", false); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestApplyFailoverEndpointKey: provider, base_url and api_key_env each tell
// endpoints apart, and one count numbers the blocks of every provider. A step
// equal to a passthrough shares its provider block, also when that block is
// not the first; a step that differs from it, or from an earlier step, in one
// of them gets its own.
func TestApplyFailoverEndpointKey(t *testing.T) {
	r, err := ForConfig(copilotConfig(), writeModels(t, `passthrough:
  a-first: {provider: anthropic, model: m, api_key_env: KEY_C}
  cloud: {provider: openai, model: m, base_url: 'https://llm.example/v1', api_key_env: KEY_A}
failover:
  claude-haiku-5.5: [{provider: openai, model: other, base_url: 'https://llm.example/v1', api_key_env: KEY_A}]
  cloud:
    - {provider: openai, model: m, base_url: 'https://llm.example/v1', api_key_env: KEY_B}
    - {provider: openai, model: m, base_url: 'https://other.example/v1', api_key_env: KEY_B}
    - {provider: anthropic, model: m, base_url: 'https://other.example/v1', api_key_env: KEY_B}
`))
	if err != nil {
		t.Fatal(err)
	}
	haiku, cloud := r.chain("pinball-claude-haiku-5.5"), r.chain("cloud")
	if haiku == nil || cloud == nil {
		t.Fatalf("want chains pinball-claude-haiku-5.5 and cloud, got %+v", r.Failover)
	}
	pass := map[string]string{}
	for _, p := range r.Passthrough {
		pass[p.Name] = p.Endpoint
	}
	got := strings.Join([]string{pass["a-first"], pass["cloud"], haiku.Steps[0].Endpoint, cloud.Steps[0].Endpoint, cloud.Steps[1].Endpoint, cloud.Steps[2].Endpoint}, " ")
	if want := "anthropic-ep1 openai-ep2 openai-ep2 openai-ep3 openai-ep4 anthropic-ep5"; got != want {
		t.Errorf("endpoints = %s, want %s", got, want)
	}
}

// TestForConfigOllamaURL: ForConfig gives an ollama step without base_url the
// config's ollama_url.
func TestForConfigOllamaURL(t *testing.T) {
	cfg := copilotConfig()
	cfg.OllamaURL = "http://llm-host:11434"
	r, err := ForConfig(cfg, writeModels(t, "failover:\n  claude-haiku-5.5: [{provider: ollama, model: qwen4}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s := r.Failover[0].Steps[0]; s.BaseURL != cfg.OllamaURL {
		t.Errorf("step base_url = %q, want the config ollama_url %q", s.BaseURL, cfg.OllamaURL)
	}
}

func TestCompletionsPath(t *testing.T) {
	for base, want := range map[string]string{
		"http://llm-host:8081":     "/v1/chat/completions",
		"http://llm-host:8081/":    "/v1/chat/completions",
		"http://llm-host:8081/v1":  "",
		"https://x.example/api/v1": "",
	} {
		if got := (Passthrough{BaseURL: base}).CompletionsPath(); got != want {
			t.Errorf("%s: got %q, want %q", base, got, want)
		}
	}
}
