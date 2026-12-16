# Insights, request log and optimizer

## Insights

`convergence insights` reads agentgateway's Postgres request log over a window (`--since 1d|7d|30d`, default `7d`) and reports:

- request counts, input and output tokens, average latency, per-model breakdown and tier distribution;
- estimated cost in total, per tier and per provider, and the estimated saving versus pricing the same tokens on one reference model (`--reference-model provider/model`, default Copilot's heavy-tier model; a bare model name works when only one provider prices it). Prices are published rates, not invoices (see [Prices](#prices)); rows without a price are excluded and counted ("N of M rows priced"). The per-provider lines use the request log's provider name, or `default` when it is empty, and show how many of that provider's rows were priced; in `--json` they are `cost.cost_by_provider` and `cost.priced_rows_by_provider`;
- with `--budget-usd N`, the spend in the window as a share of `N` and the highest of the 50/75/90/100% marks reached (informational: nothing is blocked or rerouted). `--since month` covers the current calendar month, so a daily job can alert on the exit text or the `cost.budget` JSON field;
- patterns worth a look: large prompts with tiny completions, heavy-tier picks for simple requests, rapid duplicate retries, high error rates;
- with `--coach`, recommendations generated from those patterns through the gateway itself (`POST /v1/chat/completions`, model `auto`).

It needs the request log enabled (`init --request-log-db`, or `cluster install --request-log-postgres` / `--request-log-db`), or a DSN via `--db-dsn`. `--json` prints the data.

### Prices

Rates are looked up by provider and model, never by model alone: the same model can have a different price on another provider. The table is `CatalogRates` in `internal/models/catalog.go`, in USD per million tokens, taken from:

- GitHub Copilot (provider `copilot`): <https://docs.github.com/en/copilot/reference/copilot-billing/models-and-pricing>, read 2026-12-16;
- Anthropic API (provider `anthropic`): <https://platform.claude.com/docs/en/about-claude/pricing>, read 2026-12-16;
- OpenRouter (provider `openrouter`): <https://openrouter.ai/api/v1/models>, read 2026-12-16, for `anthropic/claude-haiku-5.5`, `anthropic/claude-sonnet-5.5`, `anthropic/claude-opus-5.5` and `google/gemini-4-neon` only.

The rendered agentgateway config carries the entries of the configured models as an inline `modelCatalog` (input, output, cache read, cache write and, where the source lists one, the 1h cache write). The gateway writes a `cost` per request to the request log, `insights` sums that column, and the reference model is priced from the same table.

- Claude Haiku 5.5 is priced by prompt length on all three providers: one price up to 100,000 prompt tokens (input including cache reads and writes) and a higher one above. Both are rendered and applied per request.
- A pair without an entry (a model the provider's page does not list, another provider's model id, an `openai` model, a non-Ollama `base_url` endpoint) gets no rendered rate and never another provider's. agentgateway then uses its built-in catalog entry for that provider and model if it has one; otherwise the request has no cost and counts as unpriced. agentgateway v1.8.1 has no built-in OpenRouter rates, so an OpenRouter model outside the four above is unpriced.
- A failover step is priced like a passthrough entry, by its own provider and model and with the same exceptions, so a request the step served is logged at the step's rate.
- An OpenRouter model id has a slash of its own, so an OpenRouter reference model is written `openrouter/<vendor>/<model>`, for example `--reference-model openrouter/anthropic/claude-opus-5.5`.
- `google/gemini-4-neon` on OpenRouter is rendered without a cache-write rate: the figure in OpenRouter's list is below the input rate and is not the price of a written token (see the comment on `CatalogRates`). The gateway then prices that model's cache writes at its input rate.
- Ollama models are rendered at 0.
- A subscription passthrough (`auth: oauth` in `models.yaml`) is billed by its plan, not by the API price list, so no per-token price is rendered. `insights` lists its requests on their own line (`subscription_rows` in `--json`), with the list-price equivalent the gateway logged for them if there is one (`subscription_list_cost`), and keeps them out of the priced rows, the total, the per-tier and per-provider figures, the budget and the savings line. It finds them through the `passthrough:` entries of `~/.convergence/models.yaml`; without that file they count like any other request.
- Copilot figures are metered usage at the published per-token rates. The AI credits included in a plan are not subtracted.
- The reference comparison uses input and output rates only. It applies no cache discount to the reference, so the savings line is too high for traffic that reads much of its prompt from cache.

## Request log and Pinball optimizer

The request log and the optimizer are off by default and experimental.

**Callers.** With the request log enabled, the `x-agw-caller` request header is stored as the request's user (`request_logs.agentgateway_user`). The optimizer reports per caller and skips its own replays (`eval-*`) by that value; requests without the header are stored with no user.

**Privacy.** Enabling the request log sets agentgateway's LLM logging to `full`: the database stores prompts and completions, after Stand-In scrubbing, which is pattern-based and not a guarantee. Protect and expire that database accordingly. The optimizer replays sampled requests against candidate models, so it makes real model calls.

**Local.** The compose stack ships no Postgres. Point agentgateway at one you run, reachable from the containers: `convergence init --request-log-db postgres://user:pass@host.docker.internal:5432/agentgateway && convergence restart`. The DSN goes to the 0600 `.env` and `config.yaml`, never into the rendered gateway config. `convergence optimize` then uses it without `--db-dsn`.

**Cluster.** `cluster install --request-log-postgres` renders a small Postgres (StatefulSet, 5Gi PVC, Service, NetworkPolicy allowing only agentgateway and the optimizer) with a generated password; `--request-log-db <dsn>` uses your own database instead. Either one also renders the optimizer CronJob `pinball-optimize`, weekly by default (`0 3 * * 0`; change with `--opt-schedule`), using the install's pinball image. `--optimizer-dsn <dsn>` renders only the CronJob against an existing request-log database, without turning logging on. The DSN lives only in Secret `pinball-optimizer-db`; agentgateway and the CronJob read it from the environment. Re-running `cluster install` reuses the Postgres password, Stand-In salt and Copilot token from the previous install's Secrets when the flags are omitted (pass them to rotate), so the existing PVC keeps working.

**Retention.** The log grows without bound by default. `cluster install --request-log-retention 720h` renders a daily CronJob `request-log-retention` (02:17) that deletes rows older than that duration in batches of 5000 (payloads follow via `ON DELETE CASCADE`). Minimum `24h`, the optimizer's sampling window; shorter values fail at install. Dropping the flag on a re-install leaves an existing CronJob in place until you `kubectl delete cronjob request-log-retention`. Deleted rows are gone: back up first.

**Upgrades.** agentgateway migrates the request-log schema when it starts, before it accepts requests. The first v1.8 start adds token and latency columns and backfills them for every existing row, which can take minutes on a large log. In Kubernetes the gateway's `startupProbe` allows 10 minutes. Locally, `upgrade`, `start` and `restart` stop waiting after 90 s while the gateway keeps migrating; `convergence logs agentgateway` shows `request log database schema is ready` when it is done. An older agentgateway refuses to start against a database a newer one has migrated (`migration 2 was previously applied but is missing`), so upgrade every gateway that writes to the same database together. `cluster install` backs up `request-log-postgres` first; back up an external database yourself.

### Backup and restore

`convergence cluster backup --out ./bk` writes `request_logs-<ts>.dump` (`pg_dump -Fc`) and `pinball-overlay-<ts>.tar` (a missing overlay only warns). `convergence cluster restore --from ./bk/request_logs-<ts>.dump` runs `pg_restore --clean --if-exists` into the running Postgres after confirmation (`--yes` skips it). `cluster install` backs up an existing `request-log-postgres` into `~/.convergence/backups/` first (keeps the last 5; `--no-backup` skips). Dumps contain prompts: protect them like the database.

`cluster uninstall` deletes the namespace and, with most storage classes (reclaim policy `Delete`), the PVs. Back up first, or retain the volumes: `kubectl get pv`, then `kubectl patch pv <name> -p '{"spec":{"persistentVolumeReclaimPolicy":"Retain"}}'` for the `request-log-postgres` and `pinball-overlay` claims. Scheduled or off-cluster backups are not included.
