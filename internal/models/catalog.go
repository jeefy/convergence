package models

import (
	"fmt"
	"sort"
)

// CatalogRate is USD per 1M tokens for agentgateway's inline modelCatalog.
// Values are formatted as decimal strings because agentgateway v1.8.1 requires
// string money fields.
type CatalogRate struct {
	Input      string
	Output     string
	CacheRead  string
	CacheWrite string
}

// CatalogEntry is one provider/model entry rendered into config.modelCatalog.
type CatalogEntry struct {
	Model string
	Rate  CatalogRate
}

// CatalogProvider groups CatalogEntry items under one agentgateway provider key
// (matches gen_ai_system: copilot, anthropic, openai, ollama, openrouter).
type CatalogProvider struct {
	Provider string
	Models   []CatalogEntry
}

// knownCatalogRates holds notional list-price rates (USD per 1M tokens) for
// configured models. agentgateway (v1.8.1) applies the inline modelCatalog as
// an overlay on its built-in catalog, so these rates replace built-in ones for
// the same provider and model. Rates are estimates aligned with
// internal/insights/cost.go and carrier's inline modelCatalog.
var knownCatalogRates = map[string]CatalogRate{
	"claude-haiku-5.5":           {Input: "1.00", Output: "5.00", CacheRead: "0.10", CacheWrite: "1.25"},
	"claude-haiku-5-5":           {Input: "1.00", Output: "5.00", CacheRead: "0.10", CacheWrite: "1.25"},
	"claude-haiku-4.5":           {Input: "1.00", Output: "5.00", CacheRead: "0.10", CacheWrite: "1.25"},
	"claude-haiku-4-5-20251001":  {Input: "1.00", Output: "5.00", CacheRead: "0.10", CacheWrite: "1.25"},
	"claude-sonnet-5.5":          {Input: "3.00", Output: "15.00", CacheRead: "0.30", CacheWrite: "3.75"},
	"claude-sonnet-5-5":          {Input: "3.00", Output: "15.00", CacheRead: "0.30", CacheWrite: "3.75"},
	"claude-sonnet-5":            {Input: "3.00", Output: "15.00", CacheRead: "0.30", CacheWrite: "3.75"},
	"claude-sonnet-4-6":          {Input: "3.00", Output: "15.00", CacheRead: "0.30", CacheWrite: "3.75"},
	"claude-sonnet-4-5":          {Input: "3.00", Output: "15.00", CacheRead: "0.30", CacheWrite: "3.75"},
	"claude-sonnet-4-5-20250929": {Input: "3.00", Output: "15.00", CacheRead: "0.30", CacheWrite: "3.75"},
	"claude-opus-5.5":            {Input: "15.00", Output: "75.00", CacheRead: "1.50", CacheWrite: "18.75"},
	"claude-opus-5-5":            {Input: "15.00", Output: "75.00", CacheRead: "1.50", CacheWrite: "18.75"},
	"claude-opus-5":              {Input: "15.00", Output: "75.00", CacheRead: "1.50", CacheWrite: "18.75"},
	"claude-opus-4.8":            {Input: "15.00", Output: "75.00", CacheRead: "1.50", CacheWrite: "18.75"},
	"claude-opus-4-8":            {Input: "15.00", Output: "75.00", CacheRead: "1.50", CacheWrite: "18.75"},
	"claude-opus-4-7":            {Input: "15.00", Output: "75.00", CacheRead: "1.50", CacheWrite: "18.75"},
	"claude-opus-4-6":            {Input: "15.00", Output: "75.00", CacheRead: "1.50", CacheWrite: "18.75"},
	"claude-opus-4-5-20251101":   {Input: "15.00", Output: "75.00", CacheRead: "1.50", CacheWrite: "18.75"},
	"claude-fable-5.2":           {Input: "15.00", Output: "75.00", CacheRead: "1.50", CacheWrite: "18.75"},
	"claude-fable-5-2":           {Input: "15.00", Output: "75.00", CacheRead: "1.50", CacheWrite: "18.75"},
	"claude-fable-5.1":           {Input: "15.00", Output: "75.00", CacheRead: "1.50", CacheWrite: "18.75"},
	"claude-fable-5-1":           {Input: "15.00", Output: "75.00", CacheRead: "1.50", CacheWrite: "18.75"},
	"claude-fable-5":             {Input: "15.00", Output: "75.00", CacheRead: "1.50", CacheWrite: "18.75"},
	"gemini-4-neon":              {Input: "3.00", Output: "15.00", CacheRead: "0.30"},
	"gemini-4-argon":             {Input: "4.00", Output: "20.00", CacheRead: "0.40"},
	"gemini-4-carbon":            {Input: "2.00", Output: "10.00", CacheRead: "0.20"},
	"gemini-4-hydrogen":          {Input: "1.50", Output: "7.50", CacheRead: "0.15"},
	"gemini-3.8-flash":           {Input: "1.00", Output: "4.00", CacheRead: "0.10"},
	"kimi-k3":                    {Input: "1.00", Output: "4.00", CacheRead: "0.10", CacheWrite: "1.00"},
}

// openRouterRates are OpenRouter's published prices (USD per 1M tokens,
// fetched 2026-12-13), keyed by OpenRouter model id. Estimates, like
// knownCatalogRates.
var openRouterRates = map[string]CatalogRate{
	"anthropic/claude-haiku-5.5":  {Input: "0.10", Output: "0.50", CacheRead: "0.01", CacheWrite: "0.125"},
	"anthropic/claude-sonnet-5.5": {Input: "2.00", Output: "10.00", CacheRead: "0.10", CacheWrite: "2.50"},
	"anthropic/claude-opus-5.5":   {Input: "4.00", Output: "20.00", CacheRead: "0.20", CacheWrite: "5.00"},
	"google/gemini-4-neon":        {Input: "3.00", Output: "15.00", CacheRead: "0.15", CacheWrite: "0.0833"},
}

// ModelCatalog builds the inline agentgateway modelCatalog entries for the
// upstream models actually configured on r (pool, passthrough and failover
// steps). Local Ollama models get 0/0 rates so agentgateway logs 0 instead of
// Missing/NULL.
func (r *Resolved) ModelCatalog() []CatalogProvider {
	byProv := map[string]map[string]CatalogRate{}
	add := func(provider, model string) {
		if provider == "" || model == "" {
			return
		}
		var rate CatalogRate
		if provider == UpstreamOllama {
			rate = CatalogRate{Input: "0", Output: "0"}
		} else {
			rates := knownCatalogRates
			if provider == UpstreamOpenRouter {
				rates = openRouterRates
			}
			var ok bool
			rate, ok = rates[model]
			if !ok {
				return
			}
		}
		if byProv[provider] == nil {
			byProv[provider] = map[string]CatalogRate{}
		}
		byProv[provider][model] = rate
	}
	for _, m := range r.Models {
		add(m.UpstreamProvider, m.UpstreamModel)
	}
	for _, p := range r.allEntries() {
		add(p.Provider, p.Model)
	}
	provs := make([]string, 0, len(byProv))
	for p := range byProv {
		provs = append(provs, p)
	}
	sort.Strings(provs)
	out := make([]CatalogProvider, 0, len(provs))
	for _, p := range provs {
		names := make([]string, 0, len(byProv[p]))
		for m := range byProv[p] {
			names = append(names, m)
		}
		sort.Strings(names)
		entries := make([]CatalogEntry, 0, len(names))
		for _, m := range names {
			entries = append(entries, CatalogEntry{Model: m, Rate: byProv[p][m]})
		}
		out = append(out, CatalogProvider{Provider: p, Models: entries})
	}
	return out
}

// RatesYAML formats r as a YAML flow map `{input: "...", output: "...", ...}`.
func (r CatalogRate) RatesYAML() string {
	s := fmt.Sprintf(`input: "%s", output: "%s"`, r.Input, r.Output)
	if r.CacheRead != "" {
		s += fmt.Sprintf(`, cacheRead: "%s"`, r.CacheRead)
	}
	if r.CacheWrite != "" {
		s += fmt.Sprintf(`, cacheWrite: "%s"`, r.CacheWrite)
	}
	return "{" + s + "}"
}
