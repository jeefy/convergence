package telemetry

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

const fixture = `# HELP standin_matches_total m
# TYPE standin_matches_total counter
standin_matches_total{pattern_index="0",tier="a"} 3.0
standin_matches_total{pattern_index="1",tier="b"} 2.0
standin_restored_total 3.0
standin_held_bytes_bucket{le="+Inf"} 3.0
weird{a="say \"hi\" \\ x",b="v"} 1e2
nan_metric NaN
inf_metric +Inf
agentgateway_requests_total{status="200",method="POST"} 5
agentgateway_requests_total{status="500",method="POST"} 1
pinball_decisions_total{model="m1",tier="light"} 4
pinball_decisions_total{model="m2",tier="deep"} 1
`

func TestParseProm_when_labels_and_special_values(t *testing.T) {
	// Given a fixture with labels, escapes, NaN, +Inf and histogram buckets
	s, err := ParseProm(strings.NewReader(fixture))
	if err != nil {
		t.Fatal(err)
	}
	// Then series are parsed and NaN/buckets dropped
	if got := Sum(s, "standin_matches_total", nil); got != 5 {
		t.Errorf("matches = %v, want 5", got)
	}
	if got := Sum(s, "standin_matches_total", map[string]string{"tier": "b"}); got != 2 {
		t.Errorf("tier b = %v, want 2", got)
	}
	if Has(s, "nan_metric") || Has(s, "standin_held_bytes_bucket") {
		t.Error("NaN and bucket series must be skipped")
	}
	if !Has(s, "inf_metric") || Sum(s, "inf_metric", nil) != 0 {
		t.Error("+Inf parsed but excluded from sums")
	}
	for _, x := range s {
		if x.Name == "weird" {
			if x.Labels["a"] != `say "hi" \ x` || x.Value != 100 {
				t.Errorf("weird = %#v", x)
			}
		}
	}
}

func TestSumBy_when_multiple_series(t *testing.T) {
	s, _ := ParseProm(strings.NewReader(fixture))
	m := SumBy(s, "pinball_decisions_total", "tier")
	if m["light"] != 4 || m["deep"] != 1 {
		t.Errorf("got %v", m)
	}
}

func TestParseProm_when_garbage(t *testing.T) {
	s, err := ParseProm(strings.NewReader("<html>nope</html>\nfoo{bar\nfoo{a=\"x} 1\nfoo abc\n{} 1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 0 {
		t.Errorf("garbage yielded %v", s)
	}
}

func TestFill_when_metrics_missing(t *testing.T) {
	st := &Stats{}
	fillGateway(st, nil)
	fillStandIn(st, nil)
	fillPinball(st, nil)
	if st.Gateway.TokensIn != nil || st.Gateway.Requests != 0 || st.StandIn.Tokenized != 0 || st.Pinball.Decisions != 0 {
		t.Errorf("expected zero values: %+v", st)
	}
}

func TestFillGateway_when_success_and_error(t *testing.T) {
	s, _ := ParseProm(strings.NewReader(fixture +
		`agentgateway_gen_ai_client_token_usage_sum{gen_ai_token_type="input"} 21
agentgateway_gen_ai_client_token_usage_sum{gen_ai_token_type="output"} 15
agentgateway_request_duration_seconds{quantile="0.5"} 0.045
agentgateway_request_duration_seconds{quantile="0.9"} 0.120
agentgateway_request_duration_seconds{quantile="0.99"} 0.350
`))
	st := &Stats{}
	fillGateway(st, s)
	if st.Gateway.Requests != 6 || st.Gateway.Success != 5 || st.Gateway.Errors != 1 {
		t.Errorf("gateway = %+v", st.Gateway)
	}
	if st.Gateway.TokensIn == nil || *st.Gateway.TokensIn != 21 || *st.Gateway.TokensOut != 15 {
		t.Errorf("tokens = %+v", st.Gateway)
	}
	if st.Gateway.Latency == nil || st.Gateway.Latency.P50 != 45 || st.Gateway.Latency.P90 != 120 || st.Gateway.Latency.P99 != 350 {
		t.Errorf("latency = %+v", st.Gateway.Latency)
	}
	if math.IsNaN(st.Gateway.Requests) {
		t.Error("nan")
	}
}

func TestFillGateway_retriesAndTokensByProvider(t *testing.T) {
	// Given agentgateway v1.8.1 series: retries carry HTTP labels and only
	// exist after the first retry; token sums carry gen_ai_system and
	// gen_ai_token_type, including cache series that must not be counted.
	s, _ := ParseProm(strings.NewReader(`agentgateway_retries_total{backend="/llm:virtual-model:fo:0",protocol="llm",method="POST",status="200",reason="Upstream",bind="bind/3000",gateway="default/default",listener="default",route="internal/llm:request",route_rule="unknown"} 1
agentgateway_retries_total{backend="/llm:virtual-model:failover/guard/all:5",protocol="llm",method="POST",status="200",reason="Upstream",bind="bind/3000",gateway="default/default",listener="default",route="internal/llm:request",route_rule="unknown"} 2
agentgateway_gen_ai_client_token_usage_sum{gen_ai_operation_name="chat",gen_ai_system="anthropic",gen_ai_token_type="input"} 100
agentgateway_gen_ai_client_token_usage_sum{gen_ai_operation_name="chat",gen_ai_system="anthropic",gen_ai_token_type="output"} 20
agentgateway_gen_ai_client_token_usage_sum{gen_ai_operation_name="chat",gen_ai_system="anthropic",gen_ai_token_type="input_cache_read"} 900
agentgateway_gen_ai_client_token_usage_sum{gen_ai_operation_name="chat",gen_ai_system="ollama",gen_ai_token_type="input"} 7
agentgateway_gen_ai_client_token_usage_sum{gen_ai_operation_name="chat",gen_ai_system="ollama",gen_ai_token_type="output"} 3
agentgateway_gen_ai_client_token_usage_sum{gen_ai_operation_name="chat",gen_ai_token_type="output"} 5
`))
	st := &Stats{}
	fillGateway(st, s)
	if st.Gateway.Retries != 3 {
		t.Errorf("retries = %v, want 3", st.Gateway.Retries)
	}
	want := map[string]float64{"anthropic": 120, "ollama": 10, "": 5}
	if len(st.Gateway.TokensByProvider) != len(want) {
		t.Fatalf("tokens by provider = %v, want %v", st.Gateway.TokensByProvider, want)
	}
	for k, v := range want {
		if st.Gateway.TokensByProvider[k] != v {
			t.Errorf("tokens by provider[%q] = %v, want %v", k, st.Gateway.TokensByProvider[k], v)
		}
	}
	// The breakdown adds up to the existing in/out totals.
	if *st.Gateway.TokensIn+*st.Gateway.TokensOut != 135 {
		t.Errorf("in+out = %v, want 135", *st.Gateway.TokensIn+*st.Gateway.TokensOut)
	}

	// Without retry or token series both stay empty.
	none := &Stats{}
	fillGateway(none, nil)
	if none.Gateway.Retries != 0 || none.Gateway.TokensByProvider != nil {
		t.Errorf("want zero retries and nil breakdown, got %v and %v", none.Gateway.Retries, none.Gateway.TokensByProvider)
	}
}

func TestFillGateway_retriesWithoutTokensAndJSON(t *testing.T) {
	// Retries are summed over every label set and do not depend on token series.
	s, err := ParseProm(strings.NewReader(`agentgateway_retries_total{backend="/llm:virtual-model:fo:0",status="200",reason="Upstream"} 1
agentgateway_retries_total{backend="/llm:virtual-model:fo:0",status="503",reason="Upstream"} 2
`))
	if err != nil {
		t.Fatal(err)
	}
	st := &Stats{}
	fillGateway(st, s)
	if st.Gateway.Retries != 3 || st.Gateway.TokensIn != nil || st.Gateway.TokensByProvider != nil {
		t.Errorf("retries without token series: retries=%v in=%v by=%v", st.Gateway.Retries, st.Gateway.TokensIn, st.Gateway.TokensByProvider)
	}
	// stats --json: retries always present, tokens_by_provider omitted when empty.
	js, err := json.Marshal(st.Gateway)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), `"retries":3`) || strings.Contains(string(js), "tokens_by_provider") {
		t.Errorf("json = %s", js)
	}

	// Cache write and Inf values are left out of the breakdown, as in Sum.
	s, err = ParseProm(strings.NewReader(`agentgateway_gen_ai_client_token_usage_sum{gen_ai_system="openrouter",gen_ai_token_type="input"} 7
agentgateway_gen_ai_client_token_usage_sum{gen_ai_system="openrouter",gen_ai_token_type="output"} 5
agentgateway_gen_ai_client_token_usage_sum{gen_ai_system="openrouter",gen_ai_token_type="input_cache_write"} 50
agentgateway_gen_ai_client_token_usage_sum{gen_ai_system="copilot",gen_ai_token_type="input"} +Inf
`))
	if err != nil {
		t.Fatal(err)
	}
	st = &Stats{}
	fillGateway(st, s)
	if got := st.Gateway.TokensByProvider; len(got) != 1 || got["openrouter"] != 12 {
		t.Errorf("tokens by provider = %v, want map[openrouter:12]", got)
	}
	js, err = json.Marshal(st.Gateway)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), `"retries":0`) || !strings.Contains(string(js), `"tokens_by_provider":{"openrouter":12}`) {
		t.Errorf("json = %s", js)
	}
}

func TestCollect_when_all_down(t *testing.T) {
	ep := NewEndpoints("127.0.0.1", 1, 1, 1)
	st := Collect(t.Context(), ep)
	if !st.AllDown() || st.Gateway.Error != "connection refused" {
		t.Errorf("got %+v", st.Gateway)
	}
}
