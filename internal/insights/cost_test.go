package insights

import (
	"bytes"
	"context"
	"database/sql"
	"math"
	"strings"
	"testing"
	"time"
)

func f64(v float64) *float64 { return &v }

func init() {
	now := time.Now().Add(-time.Minute)
	row := func(id, tier, provider string, in, out int64, cost *float64) mockRow {
		return mockRow{
			id: id, startedAt: now, completedAt: now, httpStatus: 200, providerName: provider,
			inTokens: in, outTokens: out, totTokens: in + out, cost: cost,
			attributesJSON: []byte(`{"pinball.tier":"` + tier + `"}`),
		}
	}
	sql.Register("mock_pg_cost", &mockDriver{rows: []mockRow{
		row("a", "light", "openai", 1_000_000, 0, f64(1)),
		row("b", "heavy", "", 0, 1_000_000, f64(60)),  // no provider name: "default"
		row("c", "heavy", "openai", 500, 500, nil),    // unpriced: NULL cost
		row("d", "heavy", "anthropic", 500, 500, nil), // unpriced, and no anthropic row is priced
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
	c, err := ComputeCost(costRecords(t), "claude-opus-5.5")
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
	if c.TotalCost != 61 || c.CostByTier["light"] != 1 || c.CostByTier["heavy"] != 60 {
		t.Fatalf("unexpected costs: %+v", c)
	}
	// Only priced rows count: the unpriced rows "c" (openai) and "d" (anthropic) add nothing.
	if len(c.CostByProvider) != 2 || c.CostByProvider["openai"] != 1 || c.CostByProvider["default"] != 60 {
		t.Fatalf("unexpected cost by provider: %+v", c.CostByProvider)
	}
	if len(c.PricedRowsByProvider) != 2 || c.PricedRowsByProvider["openai"] != 1 || c.PricedRowsByProvider["default"] != 1 {
		t.Fatalf("unexpected priced rows by provider: %+v", c.PricedRowsByProvider)
	}
	// opus-5.5 is $15 in / $75 out per 1M: 15 + 75 = 90 for the two priced rows.
	if math.Abs(c.ReferenceCost-90) > 1e-9 || math.Abs(c.Savings-29) > 1e-9 {
		t.Fatalf("reference=%v savings=%v, want 90 and 29", c.ReferenceCost, c.Savings)
	}
}

func TestComputeCostUnknownReference(t *testing.T) {
	if _, err := ComputeCost(nil, "nope"); err == nil {
		t.Fatal("expected error for unknown reference model")
	}
	for _, model := range []string{
		"gemini-4-neon",
		"claude-fable-5.2",
		"claude-fable-5-2",
		"claude-haiku-5-5",
		"claude-sonnet-5-5",
		"claude-opus-5-5",
	} {
		if _, err := ComputeCost(nil, model); err != nil {
			t.Fatalf("%s missing from DefaultPrices: %v", model, err)
		}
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
	section := "Cost (estimate, USD; 2 of 4 rows priced):\n" +
		"  Total:       $61.0000\n" +
		"  heavy:     $60.0000\n" +
		"  light:     $1.0000\n" +
		"  By provider:\n" +
		"    default:     $60.0000 (1 of 1 rows priced)\n" +
		"    openai:      $1.0000 (1 of 2 rows priced)\n" +
		"  Same tokens on claude-opus-5.5: $90.0000, savings: $29.0000\n\n"
	if !strings.Contains(b.String(), section) {
		t.Errorf("text cost section differs, want:\n%s\ngot:\n%s", section, b.String())
	}
	b.Reset()
	if err := PrintJSON(&b, &a, ""); err != nil {
		t.Fatal(err)
	}
	golden := `  "cost": {
    "total_cost": 61,
    "cost_by_tier": {
      "heavy": 60,
      "light": 1
    },
    "cost_by_provider": {
      "default": 60,
      "openai": 1
    },
    "priced_rows_by_provider": {
      "default": 1,
      "openai": 1
    },
    "priced_rows": 2,
    "total_rows": 4,
    "reference_model": "claude-opus-5.5",
    "reference_cost": 90,
    "savings": 29
  },`
	if !strings.Contains(b.String(), golden) {
		t.Errorf("json cost block differs:\n%s", b.String())
	}
}

func TestCostNoPricedRows(t *testing.T) {
	recs := []RequestRecord{{GenAIProviderName: "openrouter", PinballTier: "heavy"}} // unpriced
	a := Analyze(recs, "1d")
	c, err := ComputeCost(recs, "claude-opus-5.5")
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
	c, err := ComputeCost(recs, "claude-opus-5.5")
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
	c, err := ComputeCost(recs, "claude-opus-5.5")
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
