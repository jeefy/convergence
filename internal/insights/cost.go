package insights

import (
	"fmt"
	"sort"
	"strings"

	"github.com/jeefy/convergence/internal/models"
)

// Price is USD per million tokens. Tiers, ordered by increasing ContextOver,
// replace both rates for a request whose prompt is over the threshold.
type Price struct {
	Input, Output float64
	Tiers         []PriceTier
}

// PriceTier is the price of a request with more than ContextOver prompt tokens.
type PriceTier struct {
	ContextOver   int64
	Input, Output float64
}

// Rates returns the input and output rate for a prompt of promptTokens tokens
// (input tokens including cache reads and writes, as the request log stores them).
func (p Price) Rates(promptTokens int64) (input, output float64) {
	input, output = p.Input, p.Output
	for _, t := range p.Tiers {
		if promptTokens > t.ContextOver {
			input, output = t.Input, t.Output
		}
	}
	return input, output
}

// DefaultPrices is the reference price table, keyed by provider and then by
// model: the input and output rates of models.CatalogRates, which names the
// sources. They are published rates, not invoices. Pinball's optimizer carries
// the same table as PROVIDER_PRICES (src/pinball/optimize/settings.py);
// TestPriceTableDigest keeps the two in sync.
var DefaultPrices = defaultPrices()

func defaultPrices() map[string]map[string]Price {
	out := make(map[string]map[string]Price, len(models.CatalogRates))
	for provider, byModel := range models.CatalogRates {
		out[provider] = make(map[string]Price, len(byModel))
		for model, cp := range byModel {
			p := Price{Input: cp.Rate.Input, Output: cp.Rate.Output}
			for _, t := range cp.Tiers {
				p.Tiers = append(p.Tiers, PriceTier{ContextOver: t.ContextOver, Input: t.Rate.Input, Output: t.Rate.Output})
			}
			out[provider][model] = p
		}
	}
	return out
}

// OriginalModelAttr is the request-log attribute agentgateway sets to the
// model name the client asked for (a tier alias or a passthrough name).
const OriginalModelAttr = "agw.ai.original_model"

// LookupReference resolves the model the savings line compares against. ref is
// "provider/model"; a bare model is accepted when exactly one provider prices
// it. A pair without a published price is an error: it never takes another
// provider's rate.
func LookupReference(ref string) (provider, model string, p Price, err error) {
	if provider, model, ok := strings.Cut(ref, "/"); ok {
		if p, ok := DefaultPrices[provider][model]; ok {
			return provider, model, p, nil
		}
		return "", "", Price{}, fmt.Errorf("no published price for reference model %q (known: %v)", ref, knownReferences())
	}
	var providers []string
	for provider, byModel := range DefaultPrices {
		if _, ok := byModel[ref]; ok {
			providers = append(providers, provider)
		}
	}
	sort.Strings(providers)
	switch len(providers) {
	case 0:
		return "", "", Price{}, fmt.Errorf("no published price for reference model %q (known: %v)", ref, knownReferences())
	case 1:
		return providers[0], ref, DefaultPrices[providers[0]][ref], nil
	}
	return "", "", Price{}, fmt.Errorf("reference model %q is priced by several providers: pass %s", ref, strings.Join(prefixed(providers, ref), " or "))
}

func prefixed(providers []string, model string) []string {
	out := make([]string, 0, len(providers))
	for _, p := range providers {
		out = append(out, p+"/"+model)
	}
	return out
}

func knownReferences() []string {
	var names []string
	for provider, byModel := range DefaultPrices {
		for model := range byModel {
			names = append(names, provider+"/"+model)
		}
	}
	sort.Strings(names)
	return names
}

// CostSummary is the cost section of an Assessment. All money is USD.
type CostSummary struct {
	TotalCost            float64            `json:"total_cost"`
	CostByTier           map[string]float64 `json:"cost_by_tier"`
	CostByProvider       map[string]float64 `json:"cost_by_provider"`
	PricedRowsByProvider map[string]int     `json:"priced_rows_by_provider"`
	PricedRows           int                `json:"priced_rows"`
	TotalRows            int                `json:"total_rows"`
	ReferenceProvider    string             `json:"reference_provider"`
	ReferenceModel       string             `json:"reference_model"`
	ReferenceCost        float64            `json:"reference_cost"`
	Savings              float64            `json:"savings"`
	// SubscriptionRows counts requests served by a subscription passthrough
	// (auth: oauth), which is billed by its plan and has no per-token price.
	// SubscriptionListCost is what the gateway logged for them at the provider's
	// list rate: a list-price equivalent, not spend. Neither is part of
	// PricedRows, TotalCost, CostByTier, CostByProvider, PricedRowsByProvider,
	// ReferenceCost or Savings.
	SubscriptionRows     int     `json:"subscription_rows,omitempty"`
	SubscriptionListCost float64 `json:"subscription_list_cost,omitempty"`
	// Budget is set only with --budget-usd; it is informational and never blocks anything.
	Budget *BudgetStatus `json:"budget,omitempty"`
}

// BudgetThresholds are the spend shares (percent of the budget) that get reported.
var BudgetThresholds = []int{50, 75, 90, 100}

// BudgetStatus compares spend with a budget over the same window.
type BudgetStatus struct {
	BudgetUSD float64 `json:"budget_usd"`
	UsedPct   float64 `json:"used_pct"`
	Crossed   int     `json:"crossed_pct"` // highest threshold reached, 0 = none
}

// NewBudgetStatus returns nil for a non-positive budget.
func NewBudgetStatus(spent, budget float64) *BudgetStatus {
	if budget <= 0 {
		return nil
	}
	b := &BudgetStatus{BudgetUSD: budget, UsedPct: spent / budget * 100}
	for _, t := range BudgetThresholds {
		if b.UsedPct >= float64(t) {
			b.Crossed = t
		}
	}
	return b
}

// ComputeCost sums the logged cost and estimates what the same tokens would
// have cost on the reference model (see LookupReference). Reference cost and
// savings only cover priced rows, so both sides compare the same requests.
// subscription holds the client-visible model names of subscription passthroughs;
// their rows are counted apart and never priced.
func ComputeCost(records []RequestRecord, reference string, subscription map[string]bool) (*CostSummary, error) {
	provider, model, p, err := LookupReference(reference)
	if err != nil {
		return nil, err
	}
	c := &CostSummary{
		CostByTier:           map[string]float64{},
		CostByProvider:       map[string]float64{},
		PricedRowsByProvider: map[string]int{},
		TotalRows:            len(records),
		ReferenceProvider:    provider,
		ReferenceModel:       model,
	}
	for i := range records {
		r := &records[i]
		if name, _ := r.Attributes[OriginalModelAttr].(string); subscription[name] {
			c.SubscriptionRows++
			c.SubscriptionListCost += r.Cost
			continue
		}
		if !r.Priced {
			continue
		}
		tier := r.PinballTier
		if tier == "" {
			tier = "unrouted"
		}
		// The provider that served the row, with the same fallback label as
		// Assessment.Providers in analyze.go.
		served := r.GenAIProviderName
		if served == "" {
			served = "default"
		}
		c.PricedRows++
		c.TotalCost += r.Cost
		c.CostByTier[tier] += r.Cost
		c.CostByProvider[served] += r.Cost
		c.PricedRowsByProvider[served]++
		in, out := p.Rates(r.InputTokens)
		c.ReferenceCost += (float64(r.InputTokens)*in + float64(r.OutputTokens)*out) / 1e6
	}
	c.Savings = c.ReferenceCost - c.TotalCost
	return c, nil
}
