# Operations

## Status and doctor

`convergence status` probes each service: container state plus a health check (agentgateway is probed over its port because its image has no shell). It exits non-zero if any required service is down; `--json` gives machine-readable output. If Stand-In is down or the stack is fail-open, it prints a loud warning that secret scrubbing is not active.

`convergence doctor` runs these checks and exits 1 if any fails (`--timeout` sets the overall limit, default 1m; `--gateway-url` overrides the gateway URL):

| Check | Meaning |
|---|---|
| config | `~/.convergence/config.yaml` parses and `.env` is mode `0600` |
| container engine | docker/podman answers and the configured compose provider is available |
| service `<name>` | each service is running and healthy |
| bind address | warns if `bind_address` exposes the gateway beyond loopback |
| port `<n>` (`<name>`) | each published port accepts connections |
| stand-in metrics | Stand-In `/metrics` is scrapeable and in `enforce` mode |
| pinball /check (`<probe>`) | each probe prompt gets a tier and model back from Pinball |
| provider reachability | the upstream (copilot-api, Ollama, ...) answers |
| provider keys | warns when a key the gateway reads from `.env` is missing or empty: each `api_key_env` name, `OPENROUTER_API_KEY` when an `openrouter` model or step reads it and, under provider `direct`, `ANTHROPIC_API_KEY` or `OPENAI_API_KEY` when a model or step uses that family; also warns when the model mapping does not load or `.env` cannot be read |
| ollama models | warns when a model mapped to Ollama isn't installed |
| stand-in fail mode | warns if fail-open is configured or rendered |
| skills | result of the last `skills scan` of installed skills: warns when never scanned, changed since, or unsafe; fails on unsafe with `skill_scan: block`; informational while `skill_scan` is `off` |
| e2e round trip | only with `--e2e` |

`--e2e` additionally sends one real request (model `auto`, `max_tokens: 16`) containing a fake GitHub token through the gateway. With a real provider this costs a few tokens, so it's off by default.

## Stats

`convergence stats` scrapes the Prometheus endpoints of agentgateway (`:15020`), Stand-In (`:9102`) and Pinball (`:9201`) and summarizes request counts, retries, tokens (also by provider), latency quantiles (p50/p90/p99), tier decisions and redactions. Counters reset when containers restart. It shows tokens and tiers, not money. `--json` prints machine-readable output; `--watch` refreshes.

In cluster mode, `cluster install --service-monitor` renders prometheus-operator `ServiceMonitor`s for the three metrics ports plus a NetworkPolicy `allow-monitoring-to-metrics` that lets pods in `--monitoring-namespace` (default `monitoring`) scrape them through the default-deny policy. The monitors carry `release=prometheus-operator` unless you pass `--service-monitor-label key=value` (repeatable) to match your Prometheus `serviceMonitorSelector`. The flag fails before applying anything when the `servicemonitors.monitoring.coreos.com` CRD is absent.

## Config changes on a cluster

Re-running `convergence cluster install` with changed flags or files applies the new manifests. What takes effect when:

- **agentgateway** reloads its mounted config file itself, within about a minute of the install (log line `loaded config from File`). Its pods are not restarted.
- **Pinball** reads its config (ConfigMap `pinball-config`: models, tiers and the `pinball:` settings of `models.yaml`) only at startup. The pod template carries a checksum of the rendered config (`checksum/pinball-config`), so the install rolls the Deployment when that config changed and leaves the pods alone when it did not. Stand-In with `--standin-patterns-file` (`checksum/stand-in-patterns`) and the copilot-api shim (`checksum/copilot-api-idle-timeout`) work the same way.
- A value that a pod reads from a Secret as an environment variable (Copilot token, request-log DSN, passthrough keys) is read when the container starts. After changing one, restart the workload, for example `kubectl -n convergence rollout restart deployment/copilot-api`.

## Observability

Optional OTLP trace export, off by default. Convergence only configures the export; you run the collector or backend (OpenTelemetry Collector, Jaeger, Langfuse, Phoenix, Grafana Tempo, ...).

```bash
convergence init --otel-endpoint localhost:4317               # local (gRPC)
convergence init --otel-endpoint collector:4318 --otel-protocol http --otel-sample 0.25
convergence cluster install --provider copilot --otel-endpoint otel-collector.monitoring:4317
```

Or in `~/.convergence/config.yaml`:

```yaml
otel:
  endpoint: localhost:4317   # host:port; unset = no tracing
  protocol: grpc             # grpc (default) or http
  sample: 1                  # 0..1, default 1
```

Spans use `service.name=convergence` and carry agentgateway's `gen_ai.*` attributes (operation, provider, request and response model, input and output tokens), `caller` (from the `x-agw-caller` request header) and, for `model: auto` requests, `pinball.tier`, `pinball.model`, `pinball.reason`, `pinball.score` and `pinball.est_tokens`. Traces carry metadata only, never prompts or completions. agentgateway's exporter honors `HTTP_PROXY`/`HTTPS_PROXY`, which can break OTLP delivery. From a container, reach a collector on the host as `host.docker.internal:4317`.

## Failover

`failover:` chains in `models.yaml` are described in [Failover chains](models.md#failover-chains-failover). `convergence models` lists them as the local stack renders them, from `~/.convergence/config.yaml` and `~/.convergence/models.yaml`. `cluster install` renders from its `--models-file` and flags, with the cluster step rules (for example, an `ollama` step needs a `base_url`). On a cluster, `kubectl -n convergence get secret agentgateway-config -o jsonpath='{.data.config\.yaml}' | base64 -d | grep -A3 -E 'name: failover/.+/[0-9]$'` prints every chain member in the live gateway config, with its provider and model.

**Keys and Secrets.** `openrouter` models and failover steps read their key from the gateway's environment. That is `OPENROUTER_API_KEY`, or the variable an entry names in `api_key_env`. A key that only a step uses is still required.

- Local:
  - Export the variable when you run `init`, `start`, `restart`, `login` or `upgrade`. It is written to the 0600 `~/.convergence/.env`, and an existing value is kept when the variable is unset.
  - The key reaches the gateway through compose. The rendered config holds only the variable name.
  - `doctor` (check `provider keys`) warns when a key is missing or empty in `.env`. Under provider `direct` it also checks `ANTHROPIC_API_KEY` and `OPENAI_API_KEY` when a model or step uses that family; `init --anthropic-key` and `--openai-key` set those. An empty key gets a 401 upstream, which a chain treats as a failure, so without the warning the step would fail quietly.
- Cluster:
  - Put the keys in the passthrough Secret yourself, for example `kubectl -n convergence create secret generic convergence-passthrough --from-literal=OPENROUTER_API_KEY=...` (name via `--passthrough-secret`). On a first install, create the namespace before the Secret (`kubectl create namespace convergence`): the check below runs before `cluster install` creates anything.
  - Pods cannot read Secrets in other namespaces. Copy a key kept elsewhere into this Secret, either as `OPENROUTER_API_KEY` or under its own name with `api_key_env` set to that name.
  - Before applying anything, `cluster install` checks that the Secret exists and has a non-empty value for every key the models read. Only the key names reach convergence. Unlike local `doctor`, which only warns, an empty key stops the install.
  - The check runs at install time only, so a key removed or emptied later is not caught. `--dry-run` skips it.
  - Gateway pods read the keys when they start. After you change a value in the Secret, restart them with `kubectl -n convergence rollout restart deployment/agentgateway`; `cluster install` does not do that for you.

**Eviction.**
- A provider that fails is skipped by that chain for 30 s, then tried again.
- Each consecutive failure lengthens the window by 30 s (60 s, 90 s, ...), with no cap. One success resets it. A `Retry-After` header does not change it.
- State is kept in memory, per gateway replica and per failover virtual model. A size-guard branch and the full chain share members but not state, so a request that takes the other branch may try an evicted primary again. A restart clears it, and so does a config reload, which agentgateway does when its config file changes.
- When every member is evicted, the gateway tries the primary anyway.
- During a long outage, a chain with steady traffic still probes the failed primary, about 15 times in the first hour and 75 times a day per replica. Each probe costs one fast error plus the 200 ms backoff.

**Spend limits.**
- An OpenRouter key can have a credit limit, set on the key in OpenRouter's settings.
- Once the limit is spent, OpenRouter answers 403 and names the limit in the error's `limit_source`. An account out of credits gets 402. Both fall through to the next step. Where OpenRouter is the last step, the client gets the error.
- A long run of these errors grows the eviction window, to about 37 minutes after a full day. So after the limit resets, each replica can take that long to use OpenRouter again. Restarting the gateway (`convergence restart`, or `kubectl -n convergence rollout restart deployment/agentgateway`) clears it sooner.
- When chains share one key, the chain that reaches OpenRouter first can spend what the others need. To avoid that, give a chain's OpenRouter steps their own key with `api_key_env`, or put a local step before OpenRouter.

**Watching it.**
- `convergence stats` shows `Retries` (`agentgateway_retries_total`, created at the first retry; it counts retry attempts, so a request that falls through twice counts 2) and tokens by provider (`gen_ai_system`; OpenRouter shows as `openrouter`).
- On a cluster, `kubectl -n convergence port-forward deployment/agentgateway 25020:15020` and `convergence stats --gateway-metrics-port 25020` show one replica's gateway figures. The Stand-In and Pinball rows still read local ports 9102 and 9201 unless `--standin-metrics-port` and `--pinball-metrics-port` point at forwarded ones. With `cluster install --service-monitor`, Prometheus scrapes `agentgateway_retries_total` from every replica.
- `insights` reports estimated cost by provider, with priced-row counts.
- A response served by a step names the step's model in its body.

## Troubleshooting

**Port already in use.** Another process has `3000` (or `4141`, `9102`, `9201`, `15020`). Find it with `ss -ltnp | grep 3000` (Linux) or `lsof -i :3000` (macOS). `convergence init --port 3100` moves the gateway; the other ports are fixed.

**Podman rootless errors.** Check that `podman info` works. Docker Compose and OpenShell need Podman's user API socket (`systemctl --user enable --now podman.socket`); `podman-compose` does not. SELinux denials on mounted config files are handled with the `z` volume label; if you edited the compose file by hand, re-run `convergence init`.

**`podman ps failed: ... cannot index slice/array with type string`.** Older Convergence builds hit this on Podman 6 during `start` (stack already running) and `upgrade`. Upgrade Convergence; the check now reads `podman ps --format json`.

**Podman reports `nft` JSON support is not compiled in.** Netavark needs an `nft` binary with JSON support. On Linux, a Homebrew `nftables` can shadow the system binary without providing it. Check `command -v nft`; if it points to Homebrew and a suitable system `nft` exists, `brew unlink nftables` and retry `convergence start` (`brew link nftables` undoes it; other programs using Homebrew's `nft` are affected too).

**OpenShell cannot connect to the Podman API socket.** Check `podman info --format '{{.Host.RemoteSocket.Path}}'` and enable the local socket. A remote socket path must also be reachable by the local compose engine.

**Health check failing.** Run `convergence status`, then `convergence logs <service>`. Common causes: an image pull failed, `STANDIN_SALT missing` (re-run `convergence init`), or a bad provider key (gateway logs show 401s from upstream).

**Copilot auth.** `401`/`403` from `copilot-api` means the token is missing, expired, or the account has no Copilot subscription. Run `convergence login copilot` again, then `convergence restart`. `convergence logs copilot-api` shows the auth result.

**Requests do not fall through.** Check that `convergence models` (on a cluster, the live config; see [Failover](#failover)) lists a chain for the model the client sends. `auto` and `pinball` fall through only when Pinball's pick, or the fallback target, is chained. Other statuses, such as 400, 404, 413 and 422, go back to the client by design, and errors after a stream has started are not retried. `convergence stats` shows whether any retry happened.

**A chained request is slow.** A step that accepts the connection but sends no response headers is waited on, because there is no per-model timeout (`responseIdleTimeout: 120s` only bounds gaps after the headers). A powered-off step host costs up to the 11 s connect timeout once per eviction window. A local server with a single slot queues fall-through requests behind its other users.

**401, 402 or 403 from OpenRouter.** A 401 means the key is missing or wrong. Locally, `convergence doctor` reports a missing or empty key; export the right one and run `convergence restart`. On a cluster, fix the passthrough Secret, then restart the gateway pods (see **Keys and Secrets** under [Failover](#failover)). A 402 means the account is out of credits. A 403 whose error has a `limit_source` means a key or budget limit is spent (see [Failover](#failover)); other 403s are permission, guardrail or moderation blocks.
