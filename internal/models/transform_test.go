package models

import (
	"testing"

	"github.com/jeefy/convergence/internal/config"
)

func TestTransforms(t *testing.T) {
	r, err := Resolve(config.ProviderDirect, nil)
	if err != nil {
		t.Fatal(err)
	}
	light, heavy := r.Models[0], r.Models[2]
	if got := r.ModelTransform(light); got != (Transform{Family: UpstreamAnthropic, Light: true}) {
		t.Errorf("light model: %+v", got)
	}
	if got := r.ModelTransform(heavy); got != (Transform{Family: UpstreamAnthropic}) {
		t.Errorf("heavy model: %+v", got)
	}
	r.NormalizeReasoningEffort = true
	if got := r.ModelTransform(heavy); !got.Norm {
		t.Errorf("normalize must reach Pinball models: %+v", got)
	}
	p := Passthrough{Name: "x", Provider: UpstreamCopilot, Model: "m"}
	if got := r.PassthroughTransform(p); got != (Transform{Family: UpstreamCopilot}) {
		t.Errorf("passthrough gets no tier clamp or normalized effort: %+v", got)
	}
}
