package models

import (
	"testing"

	"github.com/jeefy/convergence/internal/config"
)

// TestTransforms: in the copilot, direct and ollama pools, a Pinball model gets
// its own family, the light clamp on the light tier only, and the normalized
// effort when it is turned on. A passthrough gets neither. OpenRouter models
// get no normalized effort and anthropic/* ones the cache default: see
// TestOpenRouterPinballModelsPricesAndTransforms.
func TestTransforms(t *testing.T) {
	for _, tc := range []struct {
		prov   config.ProviderType
		family string
	}{
		{config.ProviderCopilot, UpstreamCopilot},
		{config.ProviderDirect, UpstreamAnthropic},
		{config.ProviderOllama, UpstreamOllama},
	} {
		for _, norm := range []bool{false, true} {
			r, err := Resolve(tc.prov, nil)
			if err != nil {
				t.Fatal(err)
			}
			r.NormalizeReasoningEffort = norm
			tiers := map[Tier]bool{}
			for _, m := range r.Models {
				tiers[m.Tier] = true
				want := Transform{Family: tc.family, Light: m.Tier == TierLight, Norm: norm}
				if got := r.ModelTransform(m); got != want {
					t.Errorf("%s, %s tier, normalize %v: %+v, want %+v", tc.prov, m.Tier, norm, got, want)
				}
			}
			if len(tiers) != 3 {
				t.Errorf("%s: want models on all three tiers, got %v", tc.prov, tiers)
			}
			p := Passthrough{Name: "x", Provider: UpstreamCopilot, Model: "m"}
			if got := r.PassthroughTransform(p); got != (Transform{Family: UpstreamCopilot}) {
				t.Errorf("%s, normalize %v: a passthrough gets no tier clamp or normalized effort: %+v", tc.prov, norm, got)
			}
		}
	}
}
