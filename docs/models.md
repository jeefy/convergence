# Providers and model routing

## Providers

| Provider | Upstream | Credentials |
|---|---|---|
| `copilot` | GitHub Copilot through [copilot-api](https://github.com/ericc-ch/copilot-api) (`v0.7.0`) on `:4141` | A GitHub account with an active Copilot subscription. `convergence login copilot` (device flow) or `--copilot-token`. |
| `direct` | OpenAI and Anthropic APIs (Gemini isn't supported) | `--openai-key` from <https://platform.openai.com/api-keys>, `--anthropic-key` from <https://console.anthropic.com/settings/keys>. Either or both. |
| `ollama` | A local Ollama server | No key. `--ollama-url` defaults to `http://host.docker.internal:11434`. Local mode only. |

Cluster mode supports `copilot` and `direct`.

Copilot is reached through its chat completions API. For requests to Copilot models the gateway normalizes the leading `system` or `developer` message into one plain-text `system` message (Copilot ignored, for Claude models, system text sent as a list of content parts and the `developer` role) with `copilot_cache_control` preserved or defaulted to `{"type": "ephemeral"}` so OpenAI-format clients get prefix caching. Any subsequent mid-conversation `system` or `developer` messages are demoted to `user` role so upstream backends do not hoist them into the leading system prefix and invalidate the conversation prompt cache.

Light-tier Pinball models (`light` and `auto` requests scored into `light`) clamp output and reasoning tokens at the gateway: OpenAI/Copilot/Ollama routes cap `max_tokens` and `max_completion_tokens` at `4096` and cap any client-supplied `reasoning_effort` to `low` (when `normalize_reasoning_effort: true`, Pinball's word takes precedence); Anthropic direct routes cap `max_tokens` at `4096` and `thinking.budget_tokens` at `1024`. Standard and heavy tiers are left unclamped.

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

`normalize_reasoning_effort: true` makes the gateway send Pinball's per-model `reasoning_effort` upstream. Pinball (`0.9.0` and later) answers a normalized word for the chosen model in its `/check` reply (for example Copilot rejects `none` and `minimal`, and haiku-4.5 rejects any value); the gateway copies it into the ext_authz metadata and every `pinball-*` model sets `reasoning_effort` from it, next to the existing Copilot `messages` transformation. When Pinball sends none, the expression fails and agentgateway removes the field. Off by default; nothing is rendered then.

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

`provider` is `copilot`, `openai`, `anthropic` or `ollama`. Names must not be `auto`, `pinball`, `light`, `standard`, `heavy` or start with `pinball-`. On a cluster install, `ollama` entries need a `base_url` and `copilot` entries need `--provider copilot`.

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

Local: export `OLLAMA_CLOUD_KEY` when running `init`, `restart` or `upgrade`; it is written to the 0600 `.env` (an existing value is kept if the variable is unset) and the rendered config only contains `${OLLAMA_CLOUD_KEY}`. Cluster: create the Secret yourself, e.g. `kubectl -n convergence create secret generic convergence-passthrough --from-literal=OLLAMA_CLOUD_KEY=...` (name via `--passthrough-secret`); the gateway reads each key from its environment. Keys never appear in rendered config or manifests. `STANDIN_SALT`, `GH_TOKEN`, `OPENAI_API_KEY` and `ANTHROPIC_API_KEY` are not allowed as `api_key_env`.

**Two Claude Code accounts.** An `anthropic` entry with `auth: oauth` sends its key as `Authorization: Bearer` with `anthropic-beta: oauth-2025-04-20` (a Claude subscription token from `claude setup-token`) instead of `x-api-key`. The beta flag is appended to the client's own `anthropic-beta` value (Claude Code sends several), not substituted for it. The client's Convergence key is replaced by the account token and never reaches Anthropic. Give each account its own `api_key_env`; the client picks the account by model name.

```yaml
passthrough:
  claude-lf-sonnet:    {provider: anthropic, model: claude-sonnet-4-5, api_key_env: CLAUDE_LF_TOKEN,    auth: oauth}
  claude-jeefy-sonnet: {provider: anthropic, model: claude-sonnet-4-5, api_key_env: CLAUDE_JEEFY_TOKEN, auth: oauth}
```

`auth: oauth` requires `provider: anthropic` and `api_key_env`. If you set `base_url`, include `/v1` (agentgateway appends `/messages`). Passthrough names may contain only letters, digits and `. _ : / -`. Omit `auth` to use a plain Anthropic API key from `api_key_env` (`x-api-key`). Run Claude Code with `ANTHROPIC_MODEL=claude-lf-sonnet`. Whether Anthropic permits subscription tokens through a gateway is governed by their terms; check them first. No per-token price is rendered for an `auth: oauth` entry: `insights` reports its requests apart from priced spend (see [Prices](insights.md#prices)).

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

