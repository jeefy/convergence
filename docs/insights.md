# Insights, request log and optimizer

## Usage dashboard

`convergence usage` reads installed client stores for the last seven days. No running stack is required.

```sh
convergence usage --source claude --since 24h
convergence usage --source claude --claude-max-requests 500 --claude-max-agents 20 --claude-max-input 100000
convergence usage --since month --json
convergence usage --since 7d --html > usage.html
```

The HTML is a standalone snapshot. Keep it private: it includes directory basenames, model names and caller labels, but not full paths, IDs, prompts, replies or task titles. Project labels are the working directory name, not a resolved repository. Worktrees can appear separately and equal basenames are grouped.

Claude budgets are **report only**. Each optional limit shows the peak and number of sessions strictly above it in the selected window (`fanout.budgets` in JSON). Requests and agents count distinct nonempty IDs per session, including subagents. Input is the largest single message's input including cache reads and writes, not the sum across turns. Records without a session ID still count toward source totals but not budgets. Zero disables a limit. The example thresholds are illustrative; no agent is stopped or reconfigured.

**Do not add sources together.** A Paseo launch can produce many client messages, which may also appear in gateway logs. Client records alone do not prove which network route was used. The report shows independent totals, not an invoice or a cross-source request count.

| `--source` | Records and time attribution |
|---|---|
| `claude` | `~/.claude/projects/**/*.jsonl` including subagents. Latest usage per assistant message ID in the window. Distinct session, agent and request ID counts exclude missing IDs. |
| `copilot` | `~/.copilot/session-store.db` usage events by creation time, deduplicated by event ID where available. |
| `opencode` | `~/.local/share/opencode/opencode.db` assistant messages by creation time. |
| `hermes` | `~/.hermes/state.db` API call totals for sessions **started** in the window, grouped by channel. These are whole-session counters. |
| `paseo` | `~/.paseo/agents` launch records by creation time, including archived agents. No token accounting. |
| `gateway` | Set `CONVERGENCE_USAGE_DSN` or pass `--db-dsn` to include agentgateway 1.8 Postgres chat and embedding requests by completion time, including failed attempts. Only aggregate metadata is queried. Use a read-only role. |

The SQLite stores require `sqlite3` with JSON output and JSON functions on `PATH`. Paths respect `CLAUDE_CONFIG_DIR`, `COPILOT_HOME`, `XDG_DATA_HOME`, `HERMES_HOME` and `PASEO_HOME`. Missing stores are listed as skipped; explicitly requested missing sources and unreadable stores are errors. Windows uses the Hermes client config home.

**Optional Linux refresh:** the [user service](examples/usage/convergence-usage.service) and [daily timer](examples/usage/convergence-usage.timer) refresh a private seven-day `~/.local/state/convergence-usage/usage.html` snapshot (under `XDG_STATE_HOME` if set). The service ignores the gateway DSN and replaces the previous report only on success. Check `~/.local/bin/convergence usage --help` first and ensure `sqlite3` is on the user manager's `PATH`. From the repository root:

```sh
install -Dm644 -t ~/.config/systemd/user docs/examples/usage/convergence-usage.{service,timer}
systemctl --user daemon-reload
systemctl --user start convergence-usage.service
systemctl --user enable --now convergence-usage.timer
```

Stop automatic refresh with `systemctl --user disable --now convergence-usage.timer`.

`--since` accepts `1d`, `7d`, `30d`, `month` or a positive Go duration. Each window includes its start and excludes its end. Input includes cache reads and writes where reported. Subagent events are a subset of events, not distinct workers. Missing token or parent metadata contributes zero, not an estimate. Gateway rows use the caller header or listener group; model discovery is excluded.

## Insights

`convergence insights` reads agentgateway's Postgres request log over a window (`--since 1d|7d|30d`, default `7d`) and reports:

- request counts, input and output tokens, average latency, per-model breakdown and tier distribution;
- estimated cost in total and per tier, and the estimated saving versus pricing the same tokens on one reference model (`--reference-model provider/model`, default Copilot's heavy-tier model; a bare model name works when only one provider prices it). Prices are published rates, not invoices (see [Prices](#prices)); rows without a price are excluded and counted ("N of M rows priced");
- with `--budget-usd N`, the spend in the window as a share of `N` and the highest of the 50/75/90/100% marks reached (informational: nothing is blocked or rerouted). `--since month` covers the current calendar month, so a daily job can alert on the exit text or the `cost.budget` JSON field;
- patterns worth a look: large prompts with tiny completions, heavy-tier picks for simple requests, rapid duplicate retries, high error rates;
- with `--coach`, recommendations generated from those patterns through the gateway itself (`POST /v1/chat/completions`, model `auto`).

It needs the request log enabled (`init --request-log-db`, or `cluster install --request-log-postgres` / `--request-log-db`), or a DSN via `--db-dsn`. `--json` prints the data.

### Prices

Rates are looked up by provider and model, never by model alone: the same model can have a different price on another provider. The table is `CatalogRates` in `internal/models/catalog.go`, in USD per million tokens, taken from:

- GitHub Copilot (provider `copilot`): <https://docs.github.com/en/copilot/reference/copilot-billing/models-and-pricing>, read 2026-12-16;
- Anthropic API (provider `anthropic`): <https://platform.claude.com/docs/en/about-claude/pricing>, read 2026-12-16.

The rendered agentgateway config carries the entries of the configured models as an inline `modelCatalog` (input, output, cache read, cache write and, for Anthropic, the 1h cache write). The gateway writes a `cost` per request to the request log, `insights` sums that column, and the reference model is priced from the same table.

- Claude Haiku 5.5 is priced by prompt length on both providers: one price up to 100,000 prompt tokens (input including cache reads and writes) and a higher one above. Both are rendered and applied per request.
- A pair without an entry (a model the provider's page does not list, another provider's model id, an `openai` model, a non-Ollama `base_url` endpoint) gets no rendered rate and never another provider's. agentgateway then uses its built-in catalog entry for that provider and model if it has one; otherwise the request has no cost and counts as unpriced.
- Ollama models are rendered at 0.
- A subscription passthrough (`auth: oauth` in `models.yaml`) is billed by its plan, not by the API price list, so no per-token price is rendered. `insights` lists its requests on their own line (`subscription_rows` in `--json`), with the list-price equivalent the gateway logged for them if there is one (`subscription_list_cost`), and keeps them out of the priced rows, the total, the per-tier figures, the budget and the savings line. It finds them through the `passthrough:` entries of `~/.convergence/models.yaml`; without that file they count like any other request.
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
