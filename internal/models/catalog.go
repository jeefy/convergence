package models

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// CatalogRate is USD per 1M tokens. A cache field left at zero means the
// source publishes no such rate; the key is then left out of the rendered
// catalog.
type CatalogRate struct {
	Input        float64
	Output       float64
	CacheRead    float64
	CacheWrite   float64 // 5-minute cache write
	CacheWrite1h float64 // 1-hour cache write
}

// CatalogTier holds the rates of a request whose prompt (input tokens,
// including cache reads and writes) is over ContextOver tokens. The whole
// request is priced at these rates, not only the tokens above the threshold.
type CatalogTier struct {
	ContextOver int64
	Rate        CatalogRate
}

// CatalogPrice is the published price of one model at one provider. Tiers are
// ordered by increasing ContextOver.
type CatalogPrice struct {
	Rate  CatalogRate
	Tiers []CatalogTier
}

// CatalogEntry is one provider/model entry rendered into config.modelCatalog.
type CatalogEntry struct {
	Model string
	Price CatalogPrice
}

// CatalogProvider groups CatalogEntry items under one agentgateway provider
// key, the provider name agentgateway logs (copilot, anthropic, openai, ollama,
// openrouter).
type CatalogProvider struct {
	Provider string
	Models   []CatalogEntry
}

// CatalogRates holds published per-token rates (USD per 1M tokens), keyed by
// upstream provider and then by that provider's model id. A price belongs to
// the provider that bills it: a pair without an entry here is never given
// another provider's rate, even when the model name matches.
//
// Sources, all read on 2026-12-16:
//
//   - copilot: https://docs.github.com/en/copilot/reference/copilot-billing/models-and-pricing
//     (per-token rates of Copilot's usage-based billing; a plan's included AI
//     credits are not subtracted)
//   - anthropic: https://platform.claude.com/docs/en/about-claude/pricing
//     (API list prices; batch, fast mode and data residency pricing are not
//     modelled)
//   - openrouter: https://openrouter.ai/api/v1/models (the public model list;
//     its pricing fields are USD per token, multiplied by 1,000,000 here, and
//     a pricing.overrides entry with min_prompt_tokens is a tier; only the
//     four models below are covered)
//
// A model the source lists no rate for is left out. On that date this was the
// case for Copilot's gemini-4-argon, gemini-3.8-flash, claude-opus-5 and
// claude-fable-5. When a rate changes, change it here and in Pinball's
// PROVIDER_PRICES (src/pinball/optimize/settings.py), then update the digest
// pinned in both repos (TestPriceTableDigest in internal/insights).
//
// OpenRouter's google/gemini-4-neon has no cache-write rate here. The list
// gives about 0.0833 per 1M as its input_cache_write, below its input rate,
// and OpenRouter's prompt caching guide
// (https://openrouter.ai/docs/guides/best-practices/prompt-caching) charges a
// Gemini cache write the input price plus a storage price, so that figure is
// not the price of a written token. Without a cache-write rate agentgateway
// prices written tokens at the input rate.
//
// agentgateway (v1.8.1) lays the rendered entries over its built-in catalog
// per provider and model, so a pair that is missing here keeps the built-in
// rate of the same provider if agentgateway has one, and is logged without a
// cost otherwise.
var CatalogRates = map[string]map[string]CatalogPrice{
	UpstreamCopilot: {
		"claude-haiku-4.5": {Rate: CatalogRate{Input: 1, Output: 5, CacheRead: 0.10, CacheWrite: 1.25}},
		"claude-haiku-5.5": {
			Rate: CatalogRate{Input: 0.10, Output: 0.50, CacheRead: 0.01, CacheWrite: 0.125},
			Tiers: []CatalogTier{
				{ContextOver: 100000, Rate: CatalogRate{Input: 0.50, Output: 2.50, CacheRead: 0.05, CacheWrite: 0.625}},
			},
		},
		"claude-sonnet-4.6": {Rate: CatalogRate{Input: 3, Output: 15, CacheRead: 0.30, CacheWrite: 3.75}},
		"claude-sonnet-5":   {Rate: CatalogRate{Input: 2, Output: 10, CacheRead: 0.20, CacheWrite: 2.50}},
		"claude-sonnet-5.5": {Rate: CatalogRate{Input: 2, Output: 10, CacheRead: 0.10, CacheWrite: 2.50}},
		"claude-opus-4.8":   {Rate: CatalogRate{Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 6.25}},
		"claude-opus-5.5":   {Rate: CatalogRate{Input: 4, Output: 20, CacheRead: 0.20, CacheWrite: 5}},
		"claude-fable-5.1":  {Rate: CatalogRate{Input: 10, Output: 50, CacheRead: 0.25, CacheWrite: 12.50}},
		"claude-fable-5.2":  {Rate: CatalogRate{Input: 8, Output: 40, CacheRead: 0.20, CacheWrite: 10}},
		"gemini-4-carbon":   {Rate: CatalogRate{Input: 4, Output: 20, CacheRead: 0.20}},
		"gemini-4-hydrogen": {Rate: CatalogRate{Input: 1.50, Output: 7.50, CacheRead: 0.075}},
		"gemini-4-neon":     {Rate: CatalogRate{Input: 3, Output: 15, CacheRead: 0.15}},
		"kimi-k3":           {Rate: CatalogRate{Input: 3, Output: 15, CacheRead: 0.30}},
	},
	UpstreamAnthropic: {
		"claude-haiku-4-5":          {Rate: CatalogRate{Input: 1, Output: 5, CacheRead: 0.10, CacheWrite: 1.25, CacheWrite1h: 2}},
		"claude-haiku-4-5-20251001": {Rate: CatalogRate{Input: 1, Output: 5, CacheRead: 0.10, CacheWrite: 1.25, CacheWrite1h: 2}},
		"claude-haiku-5-5": {
			Rate: CatalogRate{Input: 0.10, Output: 0.50, CacheRead: 0.01, CacheWrite: 0.125, CacheWrite1h: 0.20},
			Tiers: []CatalogTier{
				{ContextOver: 100000, Rate: CatalogRate{Input: 0.50, Output: 2.50, CacheRead: 0.05, CacheWrite: 0.625, CacheWrite1h: 1}},
			},
		},
		"claude-sonnet-4-5":          {Rate: CatalogRate{Input: 3, Output: 15, CacheRead: 0.30, CacheWrite: 3.75, CacheWrite1h: 6}},
		"claude-sonnet-4-5-20250929": {Rate: CatalogRate{Input: 3, Output: 15, CacheRead: 0.30, CacheWrite: 3.75, CacheWrite1h: 6}},
		"claude-sonnet-4-6":          {Rate: CatalogRate{Input: 3, Output: 15, CacheRead: 0.30, CacheWrite: 3.75, CacheWrite1h: 6}},
		"claude-sonnet-5":            {Rate: CatalogRate{Input: 2, Output: 10, CacheRead: 0.20, CacheWrite: 2.50, CacheWrite1h: 4}},
		"claude-sonnet-5-5":          {Rate: CatalogRate{Input: 2, Output: 10, CacheRead: 0.10, CacheWrite: 2.50, CacheWrite1h: 4}},
		"claude-opus-4-5":            {Rate: CatalogRate{Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 6.25, CacheWrite1h: 10}},
		"claude-opus-4-5-20251101":   {Rate: CatalogRate{Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 6.25, CacheWrite1h: 10}},
		"claude-opus-4-6":            {Rate: CatalogRate{Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 6.25, CacheWrite1h: 10}},
		"claude-opus-4-7":            {Rate: CatalogRate{Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 6.25, CacheWrite1h: 10}},
		"claude-opus-4-8":            {Rate: CatalogRate{Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 6.25, CacheWrite1h: 10}},
		"claude-opus-5":              {Rate: CatalogRate{Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 6.25, CacheWrite1h: 10}},
		"claude-opus-5-5":            {Rate: CatalogRate{Input: 4, Output: 20, CacheRead: 0.20, CacheWrite: 5, CacheWrite1h: 8}},
		"claude-fable-5":             {Rate: CatalogRate{Input: 10, Output: 50, CacheRead: 1, CacheWrite: 12.50, CacheWrite1h: 20}},
		"claude-fable-5-1":           {Rate: CatalogRate{Input: 10, Output: 50, CacheRead: 0.25, CacheWrite: 12.50, CacheWrite1h: 20}},
		"claude-fable-5-2":           {Rate: CatalogRate{Input: 8, Output: 40, CacheRead: 0.20, CacheWrite: 10, CacheWrite1h: 16}},
	},
	UpstreamOpenRouter: {
		"anthropic/claude-haiku-5.5": {
			Rate: CatalogRate{Input: 0.10, Output: 0.50, CacheRead: 0.01, CacheWrite: 0.125, CacheWrite1h: 0.20},
			Tiers: []CatalogTier{
				{ContextOver: 100000, Rate: CatalogRate{Input: 0.50, Output: 2.50, CacheRead: 0.05, CacheWrite: 0.625, CacheWrite1h: 1}},
			},
		},
		"anthropic/claude-sonnet-5.5": {Rate: CatalogRate{Input: 2, Output: 10, CacheRead: 0.10, CacheWrite: 2.50, CacheWrite1h: 4}},
		"anthropic/claude-opus-5.5":   {Rate: CatalogRate{Input: 4, Output: 20, CacheRead: 0.20, CacheWrite: 5, CacheWrite1h: 8}},
		"google/gemini-4-neon":        {Rate: CatalogRate{Input: 3, Output: 15, CacheRead: 0.15}},
	},
}

// ModelCatalog builds the inline agentgateway modelCatalog entries for the
// upstream models configured on r (pool, passthrough and failover steps),
// looked up by provider and model in CatalogRates. A pair without a published
// rate gets no entry. Local Ollama models get 0/0 rates so agentgateway logs 0
// instead of NULL.
//
// Two kinds of entry get no rate because the provider's per-token list rate
// does not describe them: a custom base_url (another party's endpoint) and
// auth: oauth (a Claude subscription token, billed by its plan and not by the
// API price list).
func (r *Resolved) ModelCatalog() []CatalogProvider {
	byProv := map[string]map[string]CatalogPrice{}
	add := func(provider, model string) {
		if provider == "" || model == "" {
			return
		}
		price, ok := CatalogPrice{}, provider == UpstreamOllama
		if !ok {
			price, ok = CatalogRates[provider][model]
		}
		if !ok {
			return
		}
		if byProv[provider] == nil {
			byProv[provider] = map[string]CatalogPrice{}
		}
		byProv[provider][model] = price
	}
	for _, m := range r.Models {
		add(m.UpstreamProvider, m.UpstreamModel)
	}
	for _, p := range r.allEntries() {
		if p.Provider != UpstreamOllama && (p.BaseURL != "" || p.Auth == AuthOAuth) {
			continue
		}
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
			entries = append(entries, CatalogEntry{Model: m, Price: byProv[p][m]})
		}
		out = append(out, CatalogProvider{Provider: p, Models: entries})
	}
	return out
}

// usd formats a rate as the decimal string agentgateway requires for money
// fields: at least two decimals, more only when the rate needs them.
func usd(v float64) string {
	if v == 0 {
		return "0"
	}
	s := strconv.FormatFloat(v, 'f', -1, 64)
	switch i := strings.IndexByte(s, '.'); {
	case i < 0:
		return s + ".00"
	case len(s)-i == 2:
		return s + "0"
	}
	return s
}

// RatesYAML formats r as a YAML flow map `{input: "...", output: "...", ...}`.
func (r CatalogRate) RatesYAML() string {
	s := fmt.Sprintf(`input: "%s", output: "%s"`, usd(r.Input), usd(r.Output))
	if r.CacheRead > 0 {
		s += fmt.Sprintf(`, cacheRead: "%s"`, usd(r.CacheRead))
	}
	if r.CacheWrite > 0 {
		s += fmt.Sprintf(`, cacheWrite: "%s"`, usd(r.CacheWrite))
	}
	if r.CacheWrite1h > 0 {
		s += fmt.Sprintf(`, cacheWriteDetails: {"1h": "%s"}`, usd(r.CacheWrite1h))
	}
	return "{" + s + "}"
}

// YAML formats p as the flow map of one modelCatalog model: `{rates: {...}}`,
// plus `tiers: [{contextOver: N, rates: {...}}]` when the price depends on the
// prompt length.
func (p CatalogPrice) YAML() string {
	s := "rates: " + p.Rate.RatesYAML()
	if len(p.Tiers) > 0 {
		tiers := make([]string, 0, len(p.Tiers))
		for _, t := range p.Tiers {
			tiers = append(tiers, fmt.Sprintf("{contextOver: %d, rates: %s}", t.ContextOver, t.Rate.RatesYAML()))
		}
		s += ", tiers: [" + strings.Join(tiers, ", ") + "]"
	}
	return "{" + s + "}"
}
