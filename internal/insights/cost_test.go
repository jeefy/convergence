package insights

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

func f64(v float64) *float64 { return &v }

func init() {
	now := time.Now().Add(-time.Minute)
	row := func(id, attrs, provider string, in, out int64, cost *float64) mockRow {
		return mockRow{
			id: id, startedAt: now, completedAt: now, httpStatus: 200, providerName: provider,
			inTokens: in, outTokens: out, totTokens: in + out, cost: cost,
			attributesJSON: []byte(attrs),
		}
	}
	sql.Register("mock_pg_cost", &mockDriver{rows: []mockRow{
		row("a", `{"pinball.tier":"light"}`, "openai", 1_000_000, 0, f64(0.5)),
		row("b", `{"pinball.tier":"heavy"}`, "", 0, 1_000_000, f64(20)), // no provider name: "default"
		row("c", `{"pinball.tier":"heavy"}`, "openai", 500, 500, nil),   // unpriced: NULL cost
		// Served by a subscription passthrough: the gateway logged the list price.
		// It is the only anthropic row, so no anthropic row is priced.
		row("d", `{"agw.ai.original_model":"claude-max-opus"}`, "anthropic", 2_000_000, 1_000_000, f64(28)),
	}})
}

func costRecords(t *testing.T) []RequestRecord {
	t.Helper()
	db, err := sql.Open("mock_pg_cost", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	recs, err := QueryRequests(context.Background(), db, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func costFixture(t *testing.T) *CostSummary {
	t.Helper()
	c, err := ComputeCost(costRecords(t), "copilot/claude-opus-5.5", map[string]bool{"claude-max-opus": true})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestComputeCostPricedAndUnpriced(t *testing.T) {
	c := costFixture(t)
	if c.PricedRows != 2 || c.TotalRows != 4 {
		t.Fatalf("coverage = %d of %d, want 2 of 4", c.PricedRows, c.TotalRows)
	}
	if c.TotalCost != 20.5 || c.CostByTier["light"] != 0.5 || c.CostByTier["heavy"] != 20 || len(c.CostByTier) != 2 {
		t.Fatalf("unexpected costs: %+v", c)
	}
	// Only priced rows count: the unpriced row "c" (openai) and the subscription row "d" (anthropic) add nothing.
	if len(c.CostByProvider) != 2 || c.CostByProvider["openai"] != 0.5 || c.CostByProvider["default"] != 20 {
		t.Fatalf("unexpected cost by provider: %+v", c.CostByProvider)
	}
	if len(c.PricedRowsByProvider) != 2 || c.PricedRowsByProvider["openai"] != 1 || c.PricedRowsByProvider["default"] != 1 {
		t.Fatalf("unexpected priced rows by provider: %+v", c.PricedRowsByProvider)
	}
	// Copilot's opus-5.5 is $4 in / $20 out per 1M: 4 + 20 = 24 for the two priced rows.
	if math.Abs(c.ReferenceCost-24) > 1e-9 || math.Abs(c.Savings-3.5) > 1e-9 {
		t.Fatalf("reference=%v savings=%v, want 24 and 3.5", c.ReferenceCost, c.Savings)
	}
	if c.ReferenceProvider != "copilot" || c.ReferenceModel != "claude-opus-5.5" {
		t.Fatalf("reference = %s/%s", c.ReferenceProvider, c.ReferenceModel)
	}
	// The subscription row has no per-token price: counted and labeled, never part of the priced figures.
	if c.SubscriptionRows != 1 || c.SubscriptionListCost != 28 {
		t.Fatalf("subscription = %d rows, %v", c.SubscriptionRows, c.SubscriptionListCost)
	}
}

func TestComputeCostWithoutSubscriptionPassthrough(t *testing.T) {
	c, err := ComputeCost(costRecords(t), "copilot/claude-opus-5.5", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.PricedRows != 3 || c.TotalCost != 48.5 || c.CostByTier["unrouted"] != 28 || c.SubscriptionRows != 0 || c.SubscriptionListCost != 0 {
		t.Fatalf("unexpected summary: %+v", c)
	}
	// Row "d" is then an ordinary priced row of its provider.
	if len(c.CostByProvider) != 3 || c.CostByProvider["anthropic"] != 28 || c.PricedRowsByProvider["anthropic"] != 1 {
		t.Fatalf("unexpected provider maps: %+v %+v", c.CostByProvider, c.PricedRowsByProvider)
	}
}

func TestLookupReference(t *testing.T) {
	for ref, want := range map[string]string{
		"copilot/claude-opus-5.5":   "copilot/claude-opus-5.5",
		"anthropic/claude-opus-5-5": "anthropic/claude-opus-5-5",
		"copilot/claude-sonnet-5":   "copilot/claude-sonnet-5",
		"anthropic/claude-sonnet-5": "anthropic/claude-sonnet-5",
		// An OpenRouter model id has a slash of its own: the provider is the part before the first one.
		"openrouter/anthropic/claude-opus-5.5": "openrouter/anthropic/claude-opus-5.5",
		"openrouter/google/gemini-4-neon":      "openrouter/google/gemini-4-neon",
		// A bare model resolves when exactly one provider prices it.
		"claude-opus-5.5":  "copilot/claude-opus-5.5",
		"claude-fable-5-2": "anthropic/claude-fable-5-2",
		"gemini-4-neon":    "copilot/gemini-4-neon",
		"claude-opus-5":    "anthropic/claude-opus-5",
	} {
		provider, model, p, err := LookupReference(ref)
		if err != nil || provider+"/"+model != want || p.Input <= 0 || p.Output <= 0 {
			t.Errorf("LookupReference(%q) = %s/%s %+v, %v; want %s", ref, provider, model, p, err, want)
		}
	}
	for ref, wantErr := range map[string]string{
		"nope":         "no published price",
		"copilot/nope": "no published price",
		// A pair without a price never takes another provider's rate.
		"anthropic/claude-opus-5.5": "no published price",
		"copilot/claude-opus-5-5":   "no published price",
		"copilot/claude-opus-5":     "no published price",
		"ollama/qwen2.5-coder:7b":   "no published price",
		// OpenRouter prices its own ids only, and an OpenRouter id needs the openrouter/ prefix.
		"openrouter/claude-opus-5.5":  "no published price",
		"google/gemini-4-neon":        "no published price",
		"anthropic/claude-sonnet-5.5": "no published price",
		// Priced by two providers: the caller has to say which one.
		"claude-sonnet-5": "pass anthropic/claude-sonnet-5 or copilot/claude-sonnet-5",
	} {
		if _, _, _, err := LookupReference(ref); err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("LookupReference(%q) error = %v, want %q", ref, err, wantErr)
		}
	}
	if _, err := ComputeCost(nil, "nope", nil); err == nil {
		t.Error("expected error for unknown reference model")
	}
}

func TestReferenceCostUsesPromptLengthTier(t *testing.T) {
	recs := []RequestRecord{
		{InputTokens: 100_000, OutputTokens: 1_000_000, Priced: true}, // at the threshold: base rates
		{InputTokens: 100_001, OutputTokens: 1_000_000, Priced: true}, // over it: the whole request at the tier
	}
	for ref, want := range map[string]float64{
		"copilot/claude-haiku-5.5":              0.01 + 0.50 + 0.0500005 + 2.50,
		"anthropic/claude-haiku-5-5":            0.01 + 0.50 + 0.0500005 + 2.50,
		"openrouter/anthropic/claude-haiku-5.5": 0.01 + 0.50 + 0.0500005 + 2.50,
		"copilot/claude-sonnet-5.5":             (200_001*2 + 2_000_000*10) / 1e6,
	} {
		c, err := ComputeCost(recs, ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(c.ReferenceCost-want) > 1e-9 {
			t.Errorf("%s: reference cost %v, want %v", ref, c.ReferenceCost, want)
		}
	}
}

// priceTableDigest is the SHA-256 of the canonical text of the price table:
// one line per provider/model, sorted, as "provider/model input output" plus
// " >contextOver input output" per tier, numbers with up to six decimals and
// no trailing zeros. Pinball pins the same value for PROVIDER_PRICES
// (tests/test_optimize_prices.py in jeefy/pinball), which is how the two
// tables are kept in sync without either test suite reaching the network.
// When a price changes, change both tables and both digests.
const priceTableDigest = "8144695c0bc9c4cfca48958b5218529fef1944e7da00997d6b83526f445763b7"

func TestPriceTableDigest(t *testing.T) {
	num := func(v float64) string {
		return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(v, 'f', 6, 64), "0"), ".")
	}
	var lines []string
	for provider, byModel := range DefaultPrices {
		for model, p := range byModel {
			line := fmt.Sprintf("%s/%s %s %s", provider, model, num(p.Input), num(p.Output))
			for _, tier := range p.Tiers {
				line += fmt.Sprintf(" >%d %s %s", tier.ContextOver, num(tier.Input), num(tier.Output))
			}
			lines = append(lines, line)
		}
	}
	sort.Strings(lines)
	text := strings.Join(lines, "\n") + "\n"
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(text))); got != priceTableDigest {
		t.Errorf("price table digest = %s, want %s\nUpdate Pinball's PROVIDER_PRICES and both pinned digests together. Canonical table:\n%s", got, priceTableDigest, text)
	}
}

func TestCostPrintAndJSONGolden(t *testing.T) {
	// As in insights.go: Analyze and ComputeCost over the same rows. The provider lines take M from a.Providers.
	a := Analyze(costRecords(t), "1d")
	a.Cost = costFixture(t)
	var b bytes.Buffer
	if err := PrintAssessment(&b, &a, ""); err != nil {
		t.Fatal(err)
	}
	// The whole section, so the provider lines stay under the estimate heading.
	// The subscription row "d" is anthropic's only row: no anthropic line.
	section := "Cost (estimate, USD; 2 of 4 rows priced):\n" +
		"  Total:       $20.5000\n" +
		"  heavy:     $20.0000\n" +
		"  light:     $0.5000\n" +
		"  By provider:\n" +
		"    default:     $20.0000 (1 of 1 rows priced)\n" +
		"    openai:      $0.5000 (1 of 2 rows priced)\n" +
		"  Same tokens on copilot/claude-opus-5.5: $24.0000, savings: $3.5000\n" +
		"  Subscription passthrough rows: 1 (no per-token price, not in the total; list-price equivalent $28.0000)\n\n"
	if !strings.Contains(b.String(), section) {
		t.Errorf("text cost section differs, want:\n%s\ngot:\n%s", section, b.String())
	}
	b.Reset()
	if err := PrintJSON(&b, &a, ""); err != nil {
		t.Fatal(err)
	}
	golden := `  "cost": {
    "total_cost": 20.5,
    "cost_by_tier": {
      "heavy": 20,
      "light": 0.5
    },
    "cost_by_provider": {
      "default": 20,
      "openai": 0.5
    },
    "priced_rows_by_provider": {
      "default": 1,
      "openai": 1
    },
    "priced_rows": 2,
    "total_rows": 4,
    "reference_provider": "copilot",
    "reference_model": "claude-opus-5.5",
    "reference_cost": 24,
    "savings": 3.5,
    "subscription_rows": 1,
    "subscription_list_cost": 28
  },`
	if !strings.Contains(b.String(), golden) {
		t.Errorf("json cost block differs:\n%s", b.String())
	}
}

func TestCostNoPricedRows(t *testing.T) {
	recs := []RequestRecord{{GenAIProviderName: "openrouter", PinballTier: "heavy"}} // unpriced
	a := Analyze(recs, "1d")
	c, err := ComputeCost(recs, "copilot/claude-opus-5.5", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.CostByProvider == nil || len(c.CostByProvider) != 0 || c.PricedRowsByProvider == nil || len(c.PricedRowsByProvider) != 0 {
		t.Fatalf("want two empty maps, got %#v and %#v", c.CostByProvider, c.PricedRowsByProvider)
	}
	a.Cost = c
	var b bytes.Buffer
	if err = PrintAssessment(&b, &a, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "By provider") {
		t.Errorf("no priced rows must print no By provider block:\n%s", b.String())
	}
	b.Reset()
	if err = PrintJSON(&b, &a, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "\"cost_by_provider\": {},\n    \"priced_rows_by_provider\": {},\n") {
		t.Errorf("json must keep both provider maps, empty:\n%s", b.String())
	}
}

func TestCostOnePricedProvider(t *testing.T) {
	// Without failover chains a stack usually logs one provider; it still gets its line.
	recs := []RequestRecord{{GenAIProviderName: "copilot", PinballTier: "light", Cost: 1, Priced: true}}
	a := Analyze(recs, "1d")
	c, err := ComputeCost(recs, "copilot/claude-opus-5.5", nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Cost = c
	var b bytes.Buffer
	if err = PrintAssessment(&b, &a, ""); err != nil {
		t.Fatal(err)
	}
	want := "  By provider:\n    copilot:     $1.0000 (1 of 1 rows priced)\n  Same tokens on "
	if !strings.Contains(b.String(), want) {
		t.Errorf("one priced provider must still get its line, want:\n%s\ngot:\n%s", want, b.String())
	}
}

func TestCostByProviderSorted(t *testing.T) {
	// Five providers, so an unsorted map walk would almost never print them in order.
	var recs []RequestRecord
	for _, p := range []string{"openrouter", "copilot", "ollama", "anthropic", "openai"} {
		recs = append(recs, RequestRecord{GenAIProviderName: p, PinballTier: "light", Cost: 1, Priced: true})
	}
	a := Analyze(recs, "1d")
	c, err := ComputeCost(recs, "copilot/claude-opus-5.5", nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Cost = c
	var b bytes.Buffer
	if err = PrintAssessment(&b, &a, ""); err != nil {
		t.Fatal(err)
	}
	want := "  By provider:\n" +
		"    anthropic:   $1.0000 (1 of 1 rows priced)\n" +
		"    copilot:     $1.0000 (1 of 1 rows priced)\n" +
		"    ollama:      $1.0000 (1 of 1 rows priced)\n" +
		"    openai:      $1.0000 (1 of 1 rows priced)\n" +
		"    openrouter:  $1.0000 (1 of 1 rows priced)\n"
	if !strings.Contains(b.String(), want) {
		t.Errorf("provider lines not sorted, want:\n%s\ngot:\n%s", want, b.String())
	}
}

func TestCostPrintSubscriptionWithoutLoggedCost(t *testing.T) {
	a := Assessment{Window: "1d", Tiers: map[string]int{}, Cost: &CostSummary{CostByTier: map[string]float64{}, TotalRows: 2, SubscriptionRows: 2}}
	var b bytes.Buffer
	if err := PrintAssessment(&b, &a, ""); err != nil {
		t.Fatal(err)
	}
	if want := "Subscription passthrough rows: 2 (no per-token price, not in the total)\n"; !strings.Contains(b.String(), want) {
		t.Errorf("text output missing %q:\n%s", want, b.String())
	}
}

func TestNewBudgetStatusThresholds(t *testing.T) {
	cases := []struct {
		spent   float64
		crossed int
	}{{10, 0}, {50, 50}, {80, 75}, {95, 90}, {120, 100}}
	for _, c := range cases {
		b := NewBudgetStatus(c.spent, 100)
		if b.Crossed != c.crossed {
			t.Errorf("spent %v: crossed %d, want %d", c.spent, b.Crossed, c.crossed)
		}
	}
	if NewBudgetStatus(5, 0) != nil {
		t.Error("a zero budget must give no status")
	}
}
