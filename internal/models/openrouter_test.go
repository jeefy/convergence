package models

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jeefy/convergence/internal/config"
)

func TestOpenRouterSpecKeepsModelSuffix(t *testing.T) {
	for _, p := range []config.ProviderType{config.ProviderCopilot, config.ProviderDirect, config.ProviderOllama} {
		f, m, err := splitSpec(p, "openrouter:anthropic/claude-haiku-5.5:free")
		if err != nil || f != UpstreamOpenRouter || m != "anthropic/claude-haiku-5.5:free" {
			t.Errorf("%s: splitSpec = %q, %q, %v", p, f, m, err)
		}
	}
	_, _, err := splitSpec(config.ProviderDirect, "gemini:m")
	if err == nil || !strings.Contains(err.Error(), "openrouter:") {
		t.Errorf("unsupported family error must list openrouter: %v", err)
	}
}

func TestOpenRouterPassthroughUsesSharedProviderOrEndpoint(t *testing.T) {
	ps, err := ParsePassthrough([]byte(`passthrough:
  or-shared: {provider: openrouter, model: google/gemini-4-neon}
  or-custom: {provider: openrouter, model: anthropic/claude-haiku-5.5, base_url: 'http://stub:8080/v1'}
`))
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Passthrough{}
	for _, p := range ps {
		byName[p.Name] = p
	}
	if c := byName["or-custom"]; c.KeyEnv != OpenRouterKeyEnv || c.Endpoint != "openrouter-ep1" {
		t.Errorf("a custom base_url keeps the OpenRouter key: %+v", c)
	}
	if s := byName["or-shared"]; s.KeyEnv != "" || s.Endpoint != "" {
		t.Errorf("no base_url uses the shared provider: %+v", s)
	}
	r := &Resolved{Passthrough: ps}
	if !r.UsesFamily(UpstreamOpenRouter) {
		t.Error("or-shared needs the shared openrouter-direct provider")
	}
	if got := r.KeyEnvs(); !reflect.DeepEqual(got, []string{OpenRouterKeyEnv}) {
		t.Errorf("KeyEnvs = %v, want [%s] once", got, OpenRouterKeyEnv)
	}
	if got := (&Resolved{}).KeyEnvs(); len(got) != 0 {
		t.Errorf("no OpenRouter use, no key: %v", got)
	}
}

func TestOpenRouterPinballModelsPricesAndTransforms(t *testing.T) {
	r, err := Resolve(config.ProviderCopilot, &Overrides{"copilot": {"claude-haiku-5.5": "openrouter:anthropic/claude-haiku-5.5"}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParsePinball([]byte("pinball:\n  normalize_reasoning_effort: true\n  models:\n    neon: {tier: heavy, provider: openrouter, model: google/gemini-4-neon}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.ApplyPinball(p); err != nil {
		t.Fatal(err)
	}
	var or CatalogProvider
	for _, c := range r.ModelCatalog() {
		if c.Provider == UpstreamOpenRouter {
			or = c
		}
	}
	if len(or.Models) != 2 {
		t.Fatalf("openrouter catalog: %+v", or)
	}
	// OpenRouter's own rates: the prompt-length tier and the 1h cache write for
	// Haiku 5.5, and no cache-write rate for Gemini (see CatalogRates).
	if got := or.Models[0].Model + " " + or.Models[0].Price.YAML(); got != `anthropic/claude-haiku-5.5 {rates: {input: "0.10", output: "0.50", cacheRead: "0.01", cacheWrite: "0.125", cacheWriteDetails: {"1h": "0.20"}}, tiers: [{contextOver: 100000, rates: {input: "0.50", output: "2.50", cacheRead: "0.05", cacheWrite: "0.625", cacheWriteDetails: {"1h": "1.00"}}}]}` {
		t.Errorf("haiku price: %s", got)
	}
	if got := or.Models[1].Model + " " + or.Models[1].Price.YAML(); got != `google/gemini-4-neon {rates: {input: "3.00", output: "15.00", cacheRead: "0.15"}}` {
		t.Errorf("neon price: %s", got)
	}
	model := func(name string) Model {
		for _, m := range r.Models {
			if m.PinballName == name {
				return m
			}
		}
		t.Fatalf("no pool model %s in %+v", name, r.Models)
		return Model{}
	}
	// Light clamp and the anthropic/* cache default; never the normalized effort.
	if got := r.ModelTransform(model("claude-haiku-5.5")); got != (Transform{Family: UpstreamOpenRouter, Light: true, CacheDefault: true}) {
		t.Errorf("light openrouter model: %+v", got)
	}
	if got := r.ModelTransform(model("neon")); got != (Transform{Family: UpstreamOpenRouter}) {
		t.Errorf("gemini via openrouter gets no cache default: %+v", got)
	}
	if got := r.ModelTransform(model("claude-sonnet-5.5")); got != (Transform{Family: UpstreamCopilot, Norm: true}) {
		t.Errorf("copilot models keep the normalized effort: %+v", got)
	}
}
