package models

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jeefy/convergence/internal/config"
)

func liveResolved(t *testing.T, discover bool) *Resolved {
	t.Helper()
	cfg := copilotConfig()
	cfg.DiscoverModels = discover
	r, err := ForConfig(cfg, writeModels(t, liveModels))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// vmLines prints virtual models one per line: name, then its targets.
func vmLines(vms []VirtualModel) string {
	var b strings.Builder
	for _, v := range vms {
		b.WriteString(v.Name + ":")
		for _, c := range v.Conditional {
			fmt.Fprintf(&b, " [%s]->%s", c.When, c.Model)
		}
		for _, f := range v.Failover {
			fmt.Fprintf(&b, " %s@%d", f.Model, f.Priority)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// mustRetry is r's retry policy; the test fails when there is none.
func mustRetry(t *testing.T, r *Resolved) *FailoverRetry {
	t.Helper()
	got := r.FailoverRetry()
	if got == nil {
		t.Fatal("want a retry policy, got nil")
	}
	return got
}

func TestChainedAndModelName(t *testing.T) {
	r := liveResolved(t, false)
	for public, want := range map[string]string{
		"pinball-claude-haiku-5.5": "failover/pinball-claude-haiku-5.5/0",
		"claude-haiku-5.5":         "failover/claude-haiku-5.5/0",
		"pinball-claude-opus-5.5":  "pinball-claude-opus-5.5",
		"or-stub":                  "or-stub",
	} {
		if got := r.ModelName(public); got != want {
			t.Errorf("ModelName(%s) = %s, want %s", public, got, want)
		}
		if r.Chained(public) != (want != public) {
			t.Errorf("Chained(%s) wrong", public)
		}
	}
}

func TestFailoverVirtualModels(t *testing.T) {
	r := liveResolved(t, false)
	want := `pinball-claude-haiku-5.5: [size(request.body) * 2 / 7 > 48000]->failover/pinball-claude-haiku-5.5/over-48000 []->failover/pinball-claude-haiku-5.5/all
failover/pinball-claude-haiku-5.5/over-48000: failover/pinball-claude-haiku-5.5/0@0 failover/pinball-claude-haiku-5.5/2@2
failover/pinball-claude-haiku-5.5/all: failover/pinball-claude-haiku-5.5/0@0 failover/pinball-claude-haiku-5.5/1@1 failover/pinball-claude-haiku-5.5/2@2
claude-haiku-5.5: [size(request.body) * 2 / 7 > 48000]->failover/claude-haiku-5.5/over-48000 []->failover/claude-haiku-5.5/all
failover/claude-haiku-5.5/over-48000: failover/claude-haiku-5.5/0@0 failover/claude-haiku-5.5/2@2
failover/claude-haiku-5.5/all: failover/claude-haiku-5.5/0@0 failover/claude-haiku-5.5/1@1 failover/claude-haiku-5.5/2@2
pinball-claude-sonnet-5.5: [size(request.body) * 2 / 7 > 48000]->failover/pinball-claude-sonnet-5.5/over-48000 []->failover/pinball-claude-sonnet-5.5/all
failover/pinball-claude-sonnet-5.5/over-48000: failover/pinball-claude-sonnet-5.5/0@0 failover/pinball-claude-sonnet-5.5/1@1
failover/pinball-claude-sonnet-5.5/all: failover/pinball-claude-sonnet-5.5/0@0 failover/pinball-claude-sonnet-5.5/1@1 failover/pinball-claude-sonnet-5.5/2@2
pinball-gemini-4-neon: failover/pinball-gemini-4-neon/0@0 failover/pinball-gemini-4-neon/1@1
`
	if got := vmLines(r.FailoverVirtualModels()); got != want {
		t.Errorf("virtual models:\n%s\nwant:\n%s", got, want)
	}
}

func TestFailoverSizeGuardBranches(t *testing.T) {
	r := &Resolved{Provider: config.ProviderCopilot, Passthrough: []Passthrough{{Name: "x", Provider: UpstreamCopilot}, {Name: "y", Provider: UpstreamCopilot}}}
	f := Failover{
		"x": {
			{Passthrough: Passthrough{Provider: UpstreamCopilot, Model: "a"}, PromptTokens: 1000},
			{Passthrough: Passthrough{Provider: UpstreamCopilot, Model: "b"}, PromptTokens: 5000},
		},
		"y": {
			{Passthrough: Passthrough{Provider: UpstreamCopilot, Model: "a"}, PromptTokens: 1000},
			{Passthrough: Passthrough{Provider: UpstreamCopilot, Model: "b"}, PromptTokens: 1000},
			{Passthrough: Passthrough{Provider: UpstreamCopilot, Model: "c"}},
		},
	}
	if err := r.ApplyFailover(f, "", false); err != nil {
		t.Fatal(err)
	}
	// Over 5000 only x's primary is left, so that branch targets it directly.
	// y's two limits are equal, so y has a single branch.
	want := `x: [size(request.body) * 2 / 7 > 5000]->failover/x/0 [size(request.body) * 2 / 7 > 1000]->failover/x/over-1000 []->failover/x/all
failover/x/over-1000: failover/x/0@0 failover/x/2@2
failover/x/all: failover/x/0@0 failover/x/1@1 failover/x/2@2
y: [size(request.body) * 2 / 7 > 1000]->failover/y/over-1000 []->failover/y/all
failover/y/over-1000: failover/y/0@0 failover/y/3@3
failover/y/all: failover/y/0@0 failover/y/1@1 failover/y/2@2 failover/y/3@3
`
	if got := vmLines(r.FailoverVirtualModels()); got != want {
		t.Errorf("virtual models:\n%s\nwant:\n%s", got, want)
	}
}

func TestFailoverModelsTransforms(t *testing.T) {
	r := liveResolved(t, false)
	r.NormalizeReasoningEffort = true
	got := map[string]Transform{}
	for _, m := range r.FailoverModels() {
		got[m.Name] = m.Transform
	}
	for name, want := range map[string]Transform{
		// Pinball light route: the tier clamp and the normalized effort.
		"failover/pinball-claude-haiku-5.5/1": {Family: UpstreamOllama, Light: true, Norm: true},
		"failover/pinball-claude-haiku-5.5/2": {Family: UpstreamOpenRouter, Light: true, CacheDefault: true},
		// Passthrough route: no tier, no Pinball.
		"failover/claude-haiku-5.5/1": {Family: UpstreamOllama},
		"failover/claude-haiku-5.5/2": {Family: UpstreamOpenRouter, CacheDefault: true},
		// Gemini gets no cache default.
		"failover/pinball-gemini-4-neon/1": {Family: UpstreamOpenRouter},
	} {
		if got[name] != want {
			t.Errorf("%s: %+v, want %+v", name, got[name], want)
		}
	}
	if n := len(r.FailoverModels()); n != 7 {
		t.Errorf("want 7 step models, got %d", n)
	}
}

func TestFailoverRetry(t *testing.T) {
	if (&Resolved{}).FailoverRetry() != nil {
		t.Error("no chains: want no retry policy")
	}
	r := liveResolved(t, false)
	got := mustRetry(t, r)
	if got.Attempts != 2 || got.Backoff != "200ms" || got.Codes != "401, 402, 403, 408, 429, 500, 502, 503, 504, 529" {
		t.Errorf("retry = %+v", got)
	}
	// standard's model (and the fallback) is chained; heavy's is not.
	chained := `(json(request.body).model in ["pinball-claude-haiku-5.5", "claude-haiku-5.5", "pinball-claude-sonnet-5.5", "pinball-gemini-4-neon", "light", "standard"])` +
		` || (json(request.body).model in ["auto", "pinball"] && default(extauthz.model, "") in ["claude-haiku-5.5", "claude-sonnet-5.5", "gemini-4-neon"])`
	want := chained + ` || (json(request.body).model in ["auto", "pinball"] && !(default(extauthz.model, "") in ["claude-haiku-5.5", "claude-sonnet-5.5", "claude-opus-5.5", "gemini-4-neon"]))`
	if r.Fallback != "claude-sonnet-5.5" || got.Precondition != want {
		t.Errorf("fallback %s, precondition:\n%s\nwant:\n%s", r.Fallback, got.Precondition, want)
	}
	// With discover_models a pick outside the pool goes to pinball-live, so
	// only an empty pick reaches the fallback.
	wantDiscover := chained + ` || (json(request.body).model in ["auto", "pinball"] && default(extauthz.model, "") == "")`
	if d := mustRetry(t, liveResolved(t, true)).Precondition; d != wantDiscover {
		t.Errorf("discover precondition:\n%s\nwant:\n%s", d, wantDiscover)
	}
	// heavy's model is chained and the fallback is not: heavy is a chained
	// tier alias, auto or pinball requests that reach the unchained fallback
	// are not retried, and attempts is the longest chain's step count.
	h, err := ForConfig(copilotConfig(), writeModels(t, `failover:
  claude-haiku-5.5: [{provider: openrouter, model: anthropic/claude-haiku-5.5}]
  claude-opus-5.5:
    - {provider: openrouter, model: anthropic/claude-opus-5.5}
    - {provider: openrouter, model: openai/gpt-5.5}
    - {provider: ollama, model: qwen4, base_url: 'http://llm-host:8081'}
`))
	if err != nil {
		t.Fatal(err)
	}
	if h.Fallback != "claude-sonnet-5.5" || h.Chained("pinball-"+h.Fallback) {
		t.Fatalf("fallback %q must be set and unchained", h.Fallback)
	}
	wantHeavy := `(json(request.body).model in ["pinball-claude-haiku-5.5", "pinball-claude-opus-5.5", "light", "heavy"])` +
		` || (json(request.body).model in ["auto", "pinball"] && default(extauthz.model, "") in ["claude-haiku-5.5", "claude-opus-5.5"])`
	if got := mustRetry(t, h); got.Attempts != 3 || got.Precondition != wantHeavy {
		t.Errorf("heavy retry = %+v\nwant attempts 3, precondition:\n%s", got, wantHeavy)
	}
	// A passthrough-only chain never matches auto or pinball.
	p := &Resolved{Provider: config.ProviderCopilot, Passthrough: []Passthrough{{Name: "x", Provider: UpstreamCopilot}}}
	if err := p.ApplyFailover(Failover{"x": {{Passthrough: Passthrough{Provider: UpstreamCopilot, Model: "a"}}}}, "", false); err != nil {
		t.Fatal(err)
	}
	if got := mustRetry(t, p); got.Attempts != 1 || got.Precondition != `(json(request.body).model in ["x"])` {
		t.Errorf("passthrough-only retry = %+v", got)
	}
}

func TestFailoverHealth(t *testing.T) {
	r := &Resolved{}
	if got := r.FailoverUnhealthyCEL(); got != "default(response.code, 0) == 0 || response.code in [401, 402, 403, 408, 429, 500, 502, 503, 504, 529]" {
		t.Errorf("unhealthy CEL: %s", got)
	}
	if r.FailoverEviction() != "30s" {
		t.Errorf("eviction: %s", r.FailoverEviction())
	}
}
