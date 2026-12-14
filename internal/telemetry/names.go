package telemetry

// AgentGateway metric names (verified empirically against v1.8.1).
const (
	GWRequests       = "agentgateway_requests_total"
	GWTokens         = "agentgateway_gen_ai_client_token_usage_sum" //nolint:gosec // G101 false positive: Prometheus metric name
	GWTokenTypeLabel = "gen_ai_token_type"                          //nolint:gosec // G101 false positive: Prometheus label name
	GWLatency        = "agentgateway_request_duration_seconds"
	// GWRetries counts request retries. agentgateway creates the series on
	// the first retry, so it is absent until a failover chain falls through.
	GWRetries = "agentgateway_retries_total"
	// GWSystemLabel names the upstream provider on GWTokens (for example
	// anthropic, ollama or openai).
	GWSystemLabel = "gen_ai_system"
)
