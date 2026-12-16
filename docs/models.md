# Providers and model routing

## Providers

| Provider | Upstream | Credentials |
|---|---|---|
| `copilot` | GitHub Copilot through [copilot-api](https://github.com/ericc-ch/copilot-api) (`v0.7.0`) on `:4141` | A GitHub account with an active Copilot subscription. `convergence login copilot` (device flow) or `--copilot-token`. |
| `direct` | OpenAI and Anthropic APIs (Gemini isn't supported) | `--openai-key` from <https://platform.openai.com/api-keys>, `--anthropic-key` from <https://console.anthropic.com/settings/keys>. Either or both. |
| `ollama` | A local Ollama server | No key. `--ollama-url` defaults to `http://host.docker.internal:11434`. Local mode only. |

Cluster mode supports `copilot` and `direct`.

OpenRouter is not a stack provider: `models.yaml` adds OpenRouter models one at a time (see **OpenRouter models** below).

Copilot is reached through its chat completions API. For requests to Copilot models the gateway normalizes the leading `system` or `developer` message into one plain-text `system` message (Copilot ignored, for Claude models, system text sent as a list of content parts and the `developer` role) with `copilot_cache_control` preserved or defaulted to `{"type": "ephemeral"}` so OpenAI-format clients get prefix caching. Any subsequent mid-conversation `system` or `developer` messages are demoted to `user` role so upstream backends do not hoist them into the leading system prefix and invalidate the conversation prompt cache.

Light-tier Pinball models (`light` and `auto` requests scored into `light`) clamp output and reasoning tokens at the gateway: OpenAI/Copilot/Ollama routes cap `max_tokens` and `max_completion_tokens` at `4096` and cap any client-supplied `reasoning_effort` to `low` (when `normalize_reasoning_effort: true`, Pinball's word takes precedence); Anthropic direct routes cap `max_tokens` at `4096` and `thinking.budget_tokens` at `1024`; OpenRouter routes, which can receive either request shape, apply both sets of caps. Failover steps of a light-tier model get the clamp for their own family. Standard and heavy tiers are left unclamped.

### Copilot cache breakpoints

The leading default above covers the system message. For the conversation after it, Copilot's Claude models cache automatically only while a request carries no cache breakpoint; once one is present, they cache up to the last breakpoint. So when no message carries `copilot_cache_control`, the gateway also adds `{"type": "ephemeral"}` to the last message of a continuing or agentic request (one with an `assistant` or `tool` message, or a non-empty `tools` list) if that message is a `user`, `tool`, `system` or `developer` message with content. A one-shot request without tools gets no tail breakpoint.

Client breakpoints are passed through as sent, also on demoted messages, and switch the tail default off. Copilot keeps the first four breakpoints of a request, so the leading default is skipped when the client already sends four. Anthropic Messages and Responses requests to Copilot models are converted to chat completions before this step (client `cache_control` blocks do not survive the conversion) and get the same defaults.

## Model routing

Pinball scores each request into a tier (`light`, `standard`, `heavy`). Convergence maps each tier to one pinball model, and each pinball model to an upstream model for your provider. `convergence models` shows the active mapping:

```
Provider: direct
TIER      PINBALL MODEL      UPSTREAM
light     claude-haiku-5.5   anthropic/claude-haiku-5-5
standard  claude-sonnet-5.5  anthropic/claude-sonnet-5-5
heavy     claude-opus-5.5    anthropic/claude-opus-5-5
```

Defaults per provider:

| Tier | Pinball model | `copilot` | `direct` | `ollama` |
|---|---|---|---|---|
| light | `claude-haiku-5.5` | `claude-haiku-5.5` | `anthropic/claude-haiku-5-5` | `qwen2.5-coder:7b` |
| standard | `claude-sonnet-5.5` | `claude-sonnet-5.5` | `anthropic/claude-sonnet-5-5` | `qwen2.5-coder:14b` |
| heavy | `claude-opus-5.5` | `claude-opus-5.5` | `anthropic/claude-opus-5-5` | `qwen2.5-coder:32b` |

Providers rename and retire models, so these are defaults, not guarantees.

### How a prompt becomes a model

Clients opt in by sending `model: auto` (or `pinball`). Scoring is Pinball's job; the rules live in the [Pinball README](https://github.com/jeefy/pinball#choosing-a-tier). In short: the score is the best-scoring user message plus request signals (code fences, heavy keywords such as `refactor` or `root cause`, length, `tools` present, reasoning effort, small `max_tokens`). Convergence renders thresholds `standard: 1` and `heavy: 3`: below 1 is `light`, 3 or more is `heavy`, anything between is `standard`. If Pinball doesn't answer, the request goes to the standard-tier model.

The gateway forwards `x-pinball-tier` (force a tier) and `x-pinball-min-tier` (raise to at least that tier) request headers to Pinball. Responses carry the pick in `x-pinball-model`, `x-pinball-tier` and `x-pinball-reason`; the body's `model` is the real upstream model.

Worked examples with the point values from the Pinball README (they may change between Pinball versions; `convergence doctor` shows the real decision for its probe prompts):

| Prompt (sent with `model: auto`) | Signals | Score | Tier |
|---|---|---|---|
| "Generate a title", `max_tokens: 20` | light keyword -1, short -1, small output -1 | -3 | light |
| A 300 character coding question with `tools` set | tools +1 | 1 | standard |
| A pasted traceback and "find the root cause of this deadlock and refactor it" | code +1, two heavy keywords +2 | 3 | heavy |

### Model discovery (opt-in)

`init --discover-models` (provider `copilot` or `ollama`) and `cluster install --discover-models` (provider `copilot`) let Pinball build its pool from the upstream `/v1/models` instead of the rendered `pinball.yaml` pool: copilot-api for Copilot, `<ollama-url>/v1/models` for Ollama. Pinball infers each model's tier from its capabilities and refreshes every 6 hours (`PINBALL_DISCOVERY_INTERVAL_SECONDS`). If discovery fails it serves the last cached pool, else the rendered pool. Provider `direct` is refused: it has no single model list.

With discovery on, the gateway also:

- routes `auto` to the model Pinball picked, falling back to the standard-tier model;
- serves any other model id (`*`) to the upstream unchanged, so `/v1/models` lists the upstream's models once;
- serves `opt-*` with one wildcard route when the optimizer is on, instead of an `opt-<model>` entry per pool model (Ollama keeps those, because pool names differ from upstream ids).

`light`, `standard` and `heavy` still point at the rendered pool. `--discover-models=false` turns discovery off. The cache is `/tmp/pinball-discovery.json` in the local container (lost on recreate) and an emptyDir in Kubernetes.

### Overrides: `models.yaml`

`~/.convergence/models.yaml` overrides the defaults (`convergence models init` writes a commented starter and never overwrites an existing file). Run `convergence restart` after editing. In cluster mode pass the same file with `cluster install --models-file models.yaml`.

```yaml
# provider -> pinball model -> upstream model
direct:
  claude-haiku-5.5: openai:gpt-5-mini   # direct accepts anthropic: (default) or openai:
ollama:
  claude-opus-5.5: qwen2.5-coder:14b
```

Only `copilot`, `direct` and `ollama` are valid provider keys, and only the three pinball model names above are valid; anything else is an error. For Ollama you can instead set tiers at init with `--ollama-model-light`, `--ollama-model-standard` and `--ollama-model-heavy`; `models.yaml` wins over those flags.

**Extra tier candidates (`pinball.models`).** To add additional models to a Pinball tier (for within-tier fallback, `pinball-optimize` replay, or promoting a model ahead of the default), list them under `pinball.models` in preference order:

```yaml
pinball:
  models:
    gemini-4-neon: {tier: heavy, provider: copilot, model: gemini-4-neon, prompt_tokens: 200000, primary: true}
```

`tier` (`light`, `standard` or `heavy`) is required. `provider` defaults to the stack's provider (`copilot`, `ollama` or `anthropic` for `direct`), `model` defaults to the entry's key, and `prompt_tokens` defaults to `100000` (`light`), `200000` (`standard`/`heavy`) or `32000` (`ollama`). By default, extra entries are appended after the tier's default model; set `primary: true` (at most one per tier) to place the model first in its tier, make the `light`/`standard`/`heavy` virtual model point to it, and (for `standard`) update the fallback target when Pinball is unreachable. Each entry renders a `pinball-<name>` internal model, an `auto`/`pinball` conditional target and, when the request log is enabled, an `opt-<name>` twin.

**Pinball thresholds and scoring.** An optional top-level `pinball:` block overrides Pinball's score cutoffs and per-signal points (unset keys keep Pinball's defaults; unknown keys are an error). Example: Pinball adds `+1` for requests with tools, which with `thresholds.standard: 1` puts every tool-using agent request in `standard`. To let short agent turns reach `light`:

```yaml
pinball:
  thresholds: {standard: 2, heavy: 4}
  scoring: {tools: 0}   # keys: code, heavy_keyword, max_heavy_keywords, light_keyword, long_chars, long, very_long_chars, very_long, short_chars, short, tools, effort_high, effort_low, small_output_tokens, small_output, structured, large_context_tokens, large_context, very_large_context_tokens, very_large_context, heavy_min_output_tokens
```

`large_context_tokens` / `very_large_context_tokens` add `large_context` / `very_large_context` points once the estimated prompt reaches that size; unset, the signal is off. `very_large_context_tokens` needs a smaller `large_context_tokens`.

`heavy_min_output_tokens` (Pinball's default `4096`) is not a score: a request whose output cap (`max_completion_tokens`, `max_output_tokens` or `max_tokens`) is below it is served on `standard` even when it scores `heavy`, because a reasoning-heavy model can spend a small cap on thinking and return an empty answer. The decision's reason then ends in `output_cap:standard`. `x-pinball-tier: heavy` and `x-pinball-min-tier: heavy` still reach `heavy`. `0` turns the rule off.

`heavy_keywords` and `light_keywords` in the same block replace the keyword lists rendered into Pinball's config (by default Pinball's own lists, see `~/.convergence/pinball.yaml`). Keywords match whole words, case-insensitive, in user text. To add words, for example another language, copy the defaults and extend them; `[]` turns that signal off:

```yaml
pinball:
  heavy_keywords: [architecture, refactor, "root cause", debug, architektur, ursache]
  light_keywords: [title, summarize, translate, titel, zusammenfassung]
```

`wrapped_user_messages` lists user-role messages that are mostly client scaffolding (an injected skill file, say). Pinball scores only the text after the last `instruction_markers` hit, cut at `instruction_end`; with no marker the message is not scored, and it still counts toward prompt size. `prefix` is required. Unset, nothing is rendered.

`sticky: {sessions, ttl_seconds}` keeps a conversation on its tier (as a floor) and model while it still fits, so a config reload cannot move it mid-session and drop the prompt cache. `sessions` (conversations remembered, LRU) is required and greater than 0, `ttl_seconds` defaults to 3600. State is per Pinball process: lost on restart, not shared between replicas. Needs Pinball `0.9.0` or later. Unset, nothing is rendered.

```yaml
pinball:
  sticky: {sessions: 500, ttl_seconds: 3600}
  wrapped_user_messages:
    - {prefix: "<skill>", instruction_markers: ["Task:"], instruction_end: "</skill>"}
```

`normalize_reasoning_effort: true` makes the gateway send Pinball's per-model `reasoning_effort` upstream. Pinball (`0.9.0` and later) answers a normalized word for the chosen model in its `/check` reply (for example Copilot rejects `none` and `minimal`, and haiku-4.5 rejects any value); the gateway copies it into the ext_authz metadata and every `pinball-*` model except OpenRouter ones sets `reasoning_effort` from it, next to the existing Copilot `messages` transformation. When Pinball sends none, the expression fails and agentgateway removes the field. Off by default; nothing is rendered then.

```yaml
pinball:
  normalize_reasoning_effort: true
```

**Local light tier.** Short prompts (titles, one-line questions) land in `light`. You can keep the heavier tiers on your cloud provider and serve `light` from a local Ollama model with the `ollama:` prefix, accepted for `copilot` and `direct`:

```yaml
copilot:
  claude-haiku-5.5: ollama:gemma4:26b
```

Set `ollama_url` in `~/.convergence/config.yaml` if it isn't the default, `ollama pull gemma4:26b`, then `convergence restart`. A 26b-class model has been a good fit for titles and short answers; 7b-class models are faster but noticeably weaker. Local latency depends on your hardware (the first request after idle loads the model) and quality is below the hosted light model, so keep `standard` and `heavy` on the cloud. `convergence doctor` warns when a model mapped to Ollama is not installed. Check routing with a short `model: auto` request and look at the `x-pinball-tier` response header.

With the Ollama provider, `convergence start` warns (with the `ollama pull` commands) when a mapped model isn't installed or Ollama can't be reached; `start --strict` makes that an error.

**Passthrough models.** To call a fixed model by name with no Pinball routing, add a `passthrough:` block. The client uses the key as the model name; Stand-In still scrubs the request and the `x-pinball-*` response headers stay empty.

```yaml
passthrough:
  copilot-fable-5: {provider: copilot, model: claude-fable-5}
  glm-5.2:         {provider: ollama,  model: glm-5.2}
```

`provider` is `copilot`, `openai`, `anthropic`, `ollama` or `openrouter`. Names must not be `auto`, `pinball`, `light`, `standard`, `heavy` or start with `pinball-` or `failover/`. On a cluster install, `ollama` entries need a `base_url` and `copilot` entries need `--provider copilot`.

**Image models.** With provider `copilot`, an `images:` list serves image generation models through agentgateway's native Copilot provider (it exchanges the GitHub token for a Copilot session token itself; copilot-api is not involved). Off by default; nothing is rendered without it.

```yaml
images: [gpt-image-2.5-flare]
```

Call `POST /v1/images/generations` (or `/v1/images/edits`) on the gateway with that model name. The gateway reads the same token as copilot-api (`GH_TOKEN` in `.env` locally, Secret `convergence-copilot` on a cluster), and the pod needs egress to `api.github.com` and `api.githubcopilot.com`. Edits must be JSON (`{"model", "prompt", "images": [{"image_url": "data:image/png;base64,..."}]}`): agentgateway rejects multipart edits with 400. Stand-In scrubs JSON prompts as for chat; multipart bodies would pass it unscanned, which is one more reason they are not served. Responses are large (several MB of `b64_json`) and take about 30 s.

An entry may set `base_url` and `api_key_env` (the **name** of an env var, never the key) to use another endpoint such as Ollama Cloud. Entries with the same `(provider, base_url, api_key_env)` share one gateway provider; entries without them use the shared provider (local Ollama, `--ollama-url`).

```yaml
passthrough:
  glm-5.2: {provider: ollama, model: glm-5.2, base_url: 'https://ollama.com', api_key_env: OLLAMA_CLOUD_KEY}
  gemma4:  {provider: ollama, model: gemma4}   # local Ollama
```

Local: export `OLLAMA_CLOUD_KEY` when running `init`, `start`, `restart`, `login` or `upgrade`; it is written to the 0600 `.env` (an existing value is kept if the variable is unset) and the rendered config only contains `${OLLAMA_CLOUD_KEY}`. Cluster: create the Secret yourself, e.g. `kubectl -n convergence create secret generic convergence-passthrough --from-literal=OLLAMA_CLOUD_KEY=...` (name via `--passthrough-secret`); the gateway reads each key from its environment. Keys never appear in rendered config or manifests. `cluster install` checks the Secret before applying anything; see **Keys and Secrets** under [Failover](operations.md#failover). `STANDIN_SALT`, `GH_TOKEN`, `OPENAI_API_KEY` and `ANTHROPIC_API_KEY` are not allowed as `api_key_env`.

**Two Claude Code accounts.** An `anthropic` entry with `auth: oauth` sends its key as `Authorization: Bearer` with `anthropic-beta: oauth-2025-04-20` (a Claude subscription token from `claude setup-token`) instead of `x-api-key`. The beta flag is appended to the client's own `anthropic-beta` value (Claude Code sends several), not substituted for it. The client's Convergence key is replaced by the account token and never reaches Anthropic. Give each account its own `api_key_env`; the client picks the account by model name.

```yaml
passthrough:
  claude-lf-sonnet:    {provider: anthropic, model: claude-sonnet-4-5, api_key_env: CLAUDE_LF_TOKEN,    auth: oauth}
  claude-jeefy-sonnet: {provider: anthropic, model: claude-sonnet-4-5, api_key_env: CLAUDE_JEEFY_TOKEN, auth: oauth}
```

`auth: oauth` requires `provider: anthropic` and `api_key_env`. If you set `base_url`, include `/v1` (agentgateway appends `/messages`). Passthrough names may contain only letters, digits and `. _ : / -`. Omit `auth` to use a plain Anthropic API key from `api_key_env` (`x-api-key`). Run Claude Code with `ANTHROPIC_MODEL=claude-lf-sonnet`. Whether Anthropic permits subscription tokens through a gateway is governed by their terms; check them first. No per-token price is rendered for an `auth: oauth` entry: `insights` reports its requests apart from priced spend (see [Prices](insights.md#prices)).

**OpenRouter models.** The `openrouter` family serves a model through [OpenRouter](https://openrouter.ai) with any stack provider, locally and on clusters. Use `openrouter:<vendor>/<model>` in a tier mapping, or `provider: openrouter` in `pinball.models`, `passthrough` and failover steps. Only the first colon separates the family, so suffixes such as `:free` stay part of the model id. As with every family prefix, the model after it is trimmed, and an empty one (`openrouter:` alone) is an error.

```yaml
copilot:
  claude-haiku-5.5: openrouter:anthropic/claude-haiku-5.5
passthrough:
  qwen3-coder-free: {provider: openrouter, model: 'qwen/qwen3-coder:free'}
```

The key comes from `OPENROUTER_API_KEY`, or from the variable an entry names in `api_key_env`. Locally it lives in `.env`; on a cluster it lives in the passthrough Secret (see [Failover](operations.md#failover)). `base_url` selects another OpenRouter-compatible endpoint and must include the version path, as in `https://openrouter.ai/api/v1`. An entry with `base_url` and no `api_key_env` still reads `OPENROUTER_API_KEY`. An `auth: oauth` passthrough cannot use `api_key_env: OPENROUTER_API_KEY`: the shared OpenRouter provider reads that variable, so the subscription token would go to OpenRouter.

OpenRouter receives the client's own request format: Messages stays Messages, and chat completions stay chat completions. It gets no Copilot transforms and no `normalize_reasoning_effort`. For `anthropic/*` models the gateway adds a top-level `cache_control: {"type": "ephemeral"}` to Messages and chat completions requests (OpenRouter's automatic prompt caching), but only when the request carries no `cache_control` anywhere, so client breakpoints are kept as sent. Responses (`/v1/responses`) requests get no default. Other vendors get no default; Gemini needs explicit breakpoints in message content. For `insights`, the price table has OpenRouter's published rates for `anthropic/claude-haiku-5.5`, `anthropic/claude-sonnet-5.5`, `anthropic/claude-opus-5.5` and `google/gemini-4-neon`; any other OpenRouter model is unpriced (see [Prices](insights.md#prices)).

### Failover chains (`failover:`)

When the provider serving a model fails, a `failover:` chain sends the same request to that model's next step. Later requests skip the failed provider for a while. Clients keep using the same model names. Models without a chain are not retried and render as before. To turn a chain off, delete its entry (or the whole `failover:` block) and run `convergence restart`, or `cluster install` again on a cluster.

```yaml
failover:
  claude-haiku-5.5:
    - &local {provider: ollama, model: qwen4-35b-a3b, base_url: 'http://llm-host:8081', prompt_tokens: 48000}
    - {provider: openrouter, model: anthropic/claude-haiku-5.5}
  claude-sonnet-5.5: [{provider: openrouter, model: anthropic/claude-sonnet-5.5}, *local]
```

- **Chained models.** A key is either a Pinball model name (from the default pool or `pinball.models`) or a passthrough name.
  - A Pinball key chains `pinball-<key>`. That is what `auto`, `pinball`, `light`, `standard`, `heavy` and the Pinball-unreachable fallback route to.
  - A passthrough key chains that passthrough model. A name that is both chains both.
  - Unknown keys and empty lists are errors. A passthrough with `auth: oauth` cannot be chained.
- **Steps.** Each model gets 1 to 3 steps, tried in order.
  - A step takes the passthrough fields `provider`, `model`, `base_url` and `api_key_env`, with the same checks, plus an optional `prompt_tokens`. An empty item (`~`, or a `-` with nothing after it, as when a step is commented out after its dash) is an error.
  - A step's `base_url` must not contain credentials (`user:password@`). Put the key in the variable `api_key_env` names.
  - `auth` is rejected, and a step cannot use the `api_key_env` of an `auth: oauth` passthrough, so a Claude subscription token never serves fall-through traffic.
  - Outside provider `direct`, an `anthropic` or `openai` step without `base_url` needs `api_key_env`: the shared providers use the `direct` provider's keys. Under `cluster install --provider direct`, such a step without `api_key_env` needs the matching flag: `--anthropic-key` for `anthropic`, `--openai-key` for `openai`.
  - A `copilot` step needs provider `copilot`, because copilot-api runs only then. On a cluster install that means `--provider copilot`.
  - Locally, an `ollama` step without `base_url` uses `ollama_url`. On a cluster install, an `ollama` step needs `base_url`.
  - YAML anchors and aliases work inside the block, as above. An alias cannot refer to an anchor defined outside `failover:`.
- **`prompt_tokens`** skips a step when a request is too large for it.
  - The gateway estimates the prompt at 2 tokens per 7 bytes of request body (Pinball's 3.5 characters per token). It does this on every route, including `light`, `standard` and `heavy`.
  - JSON overhead and base64 images push the estimate up, so it errs toward skipping.
  - The primary is never skipped.
  - In `pinball.models`, `prompt_tokens` is what Pinball uses to choose a model. Here, the gateway enforces it.
- **What falls through.** A 401, 402, 403, 408, 429, 500, 502, 503, 504 or 529 response, or no response at all (refused connection, connect timeout, DNS failure).
  - The gateway evicts that provider from the chain for 30 s (longer after consecutive failures), then retries the request after 200 ms. The retry lands on the next step.
  - It retries at most as many times as the longest chain has steps.
  - Any other status, such as 400, 404, 413 or 422, goes back to the client, because the next provider would most likely reject the request too. A step with a wrong model id usually answers 400 or 404, so while the primary and any earlier steps are down, clients get that error and later steps are not tried.
  - Errors after a streamed response has started are neither retried nor counted toward eviction.
- **What is retried.** Only requests for chained models:
  - a chained name, including `light`, `standard` or `heavy` when that tier's model is chained;
  - `auto` or `pinball` when Pinball's pick is chained;
  - `auto` or `pinball` when Pinball gives no usable pick and the fallback target is chained.

  Unchained models, `opt-*` twins, `auth: oauth` passthroughs and discovery-mode routes (`pinball-live`, `*`) are never retried.
- **Per-step transforms.**
  - `system_prompt` applies on every step.
  - Steps of a light-tier Pinball model get the light clamp for their own family. Passthrough chains have no tier, so their steps are not clamped.
  - `copilot` steps get the Copilot system-message normalization.
  - OpenRouter `anthropic/*` steps get the `cache_control` default on Messages and chat completions requests.
- **`ollama` steps** speak chat completions only.
  - Anthropic Messages requests (Claude Code) are translated to chat completions and posted to `/v1/chat/completions` on an OpenAI-compatible server such as llama-server.
  - `base_url` works with or without `/v1`. Without a path the step posts to `/v1/chat/completions`; with a path, to `<path>/chat/completions`.
  - `ollama` in tiers and passthrough is unchanged.
- **API keys.** Steps read keys the same way other entries do (`OPENROUTER_API_KEY`, `api_key_env`). A key used only by a step is still required, and its provider is still rendered. Its price row follows the passthrough rules: a non-Ollama step with its own `base_url` gets none (see [Prices](insights.md#prices)). See [Failover](operations.md#failover) for `.env`, the cluster Secret and the install check.
- **Generated names.** A chained name (`pinball-<key>` or the passthrough name, `<chained>` below) becomes a virtual model over the internal models `failover/<chained>/0` (the primary) to `failover/<chained>/3`, for example `failover/pinball-claude-haiku-5.5/0`. With `prompt_tokens`, it is a size guard over `failover/<chained>/all` and one `failover/<chained>/over-<N>` group per limit `N`; requests over a limit that leaves only the primary go straight to `failover/<chained>/0`. Passthrough, `pinball.models` and `images` names may not start with `failover/`.

`convergence models` prints the chains after the tier table:

```
FAILOVER
pinball-claude-haiku-5.5: copilot/claude-haiku-5.5 -> ollama/qwen4-35b-a3b (prompt_tokens 48000) -> openrouter/anthropic/claude-haiku-5.5
pinball-claude-sonnet-5.5: copilot/claude-sonnet-5.5 -> openrouter/anthropic/claude-sonnet-5.5 -> ollama/qwen4-35b-a3b (prompt_tokens 48000)
```

Eviction, spend limits and troubleshooting are in [Failover](operations.md#failover).

Limits:

- A response served by a step reports the step's model (for example `qwen4-35b-a3b`), so clients can see the change.
- A step that accepts the connection but sends no response headers is waited on.
  - There is no per-model timeout. `responseIdleTimeout: 120s` only bounds gaps after the headers.
  - A powered-off step host costs up to the 11 s connect timeout, once per eviction window.
- A prompt that passes the size guard but does not fit the step gets the step's 400, which goes to the client.
- With `normalize_reasoning_effort: true`, the steps of a Pinball model, except OpenRouter ones, send the `reasoning_effort` Pinball normalized for the Pinball model, not one for the step's model. A step that rejects that value answers 400, which goes to the client.
- Standard and heavy steps have no output clamp, so a long reply on a small-context local model stops when its window fills.
- A one-off moderation 403 evicts that provider for 30 s.
- The light clamp and the `cache_control` default do not touch Responses (`/v1/responses`) bodies.
- Request bodies over the 32 MiB retry buffer are not retried.
- `/v1/models` lists the generated `failover/<chained>/all` and `failover/<chained>/over-<N>` virtual models. `visibility: internal` hides only the concrete ones. A chained Pinball key's `pinball-<key>` is a virtual model too, so it is listed and a client can request it by name, which bypasses Pinball's pick.
- When every member of a chain fails, the gateway sends up to one more upstream request than the longest chain has steps before the last error reaches the client. If the chain is shorter than the longest one, it repeats an evicted member. A request too large for every step goes to the primary alone, and its retries go to the primary too.

### Using a Claude Code subscription (passthrough)

A Claude Code subscription logs in with OAuth and cannot be used as an `anthropic` API key. To put one behind Convergence, run a small shim that exposes `claude -p` as an OpenAI-compatible endpoint ([`docs/examples/claude-shim/`](examples/claude-shim/)) and point a passthrough model at it with the `ollama` provider, which accepts any OpenAI-compatible `base_url`:

```yaml
passthrough:
  claude-sub-sonnet: {provider: ollama, model: claude-sub-sonnet, base_url: 'http://<host-reachable-from-cluster>:11500/v1'}
```

Requests go client -> gateway (Stand-In scrubs them) -> shim -> `claude -p`, so secrets are replaced before the prompt reaches the subscription. The shim also serves `claude-sub-opus` and `claude-sub-haiku`.

Limits:

- Text only: tool definitions are ignored and no tool calls come back.
- Pinball does not route to it; clients select it by name.
- The endpoint has no authentication. Bind it only to an address the gateway can reach (for example the cluster bridge), never a public interface.
- Subscription limits and Anthropic's terms of use are your responsibility.

