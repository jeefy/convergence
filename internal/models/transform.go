package models

// Transform says which request transforms a concrete agentgateway model gets.
// Both templates render it with their "transforms" define.
type Transform struct {
	Family string // upstream family serving the model (UpstreamCopilot, ...)
	Light  bool   // light tier: clamp reasoning and output tokens
	Norm   bool   // send Pinball's normalized reasoning_effort upstream
}

func (r *Resolved) transform(family string, light, pinballRoute bool) Transform {
	return Transform{Family: family, Light: light, Norm: pinballRoute && r.NormalizeReasoningEffort}
}

// ModelTransform is the transform of Pinball model m (the pinball-<name> model).
func (r *Resolved) ModelTransform(m Model) Transform {
	return r.transform(m.UpstreamProvider, m.Tier == TierLight, true)
}

// PassthroughTransform is the transform of passthrough p: no tier and no
// Pinball, so only the family's own transforms.
func (r *Resolved) PassthroughTransform(p Passthrough) Transform {
	return r.transform(p.Provider, false, false)
}
