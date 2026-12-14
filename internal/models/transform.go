package models

import "strings"

// Transform says which request transforms a concrete agentgateway model gets.
// Both templates render it with their "transforms" define.
type Transform struct {
	Family string // upstream family serving the model (UpstreamCopilot, ...)
	Light  bool   // light tier: clamp reasoning and output tokens
	Norm   bool   // send Pinball's normalized reasoning_effort upstream
	// CacheDefault adds a top-level cache_control to a Messages or chat
	// completions request that has none anywhere (OpenRouter's automatic
	// prompt caching for anthropic/* models). Bodies without messages, such
	// as Responses, keep what the client sent.
	CacheDefault bool
}

// transform builds the Transform of a model of family serving model; light
// and pinballRoute describe the route it is on. OpenRouter gets no normalized
// reasoning effort: Pinball's per-model values are for the native families.
func (r *Resolved) transform(family, model string, light, pinballRoute bool) Transform {
	return Transform{
		Family:       family,
		Light:        light,
		Norm:         pinballRoute && r.NormalizeReasoningEffort && family != UpstreamOpenRouter,
		CacheDefault: family == UpstreamOpenRouter && strings.HasPrefix(model, "anthropic/"),
	}
}

// ModelTransform is the transform of Pinball model m (the pinball-<name> model).
func (r *Resolved) ModelTransform(m Model) Transform {
	return r.transform(m.UpstreamProvider, m.UpstreamModel, m.Tier == TierLight, true)
}

// PassthroughTransform is the transform of passthrough p: no tier and no
// Pinball, so only the family's own transforms.
func (r *Resolved) PassthroughTransform(p Passthrough) Transform {
	return r.transform(p.Provider, p.Model, false, false)
}
