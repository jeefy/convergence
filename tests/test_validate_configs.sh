#!/usr/bin/env bash
# tests/test_validate_configs.sh - render every config variant and run the pinned
# agentgateway image's --validate-only against it (local compose and Kubernetes).
# Needs docker or podman; does not start the stack.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
BIN="${ROOT_DIR}/bin/convergence"
AGW_IMAGE="${AGW_IMAGE:-cr.agentgateway.dev/agentgateway:v1.8.1}"
ENGINE="${ENGINE:-$(command -v docker >/dev/null 2>&1 && echo docker || echo podman)}"

[ -x "$BIN" ] || (cd "$ROOT_DIR" && make build)

ORIG_HOME="$HOME"
export XDG_DATA_HOME="${XDG_DATA_HOME:-$ORIG_HOME/.local/share}"
export XDG_CONFIG_HOME="${XDG_CONFIG_HOME:-$ORIG_HOME/.config}"
WORK="$(mktemp -d -t convergence-validate-XXXXXX)"
trap 'rm -rf "$WORK"' EXIT
# cluster install --dry-run reads existing Secrets (the Stand-In salt) with kubectl: give it no cluster
export KUBECONFIG="$WORK/kubeconfig"
: >"$KUBECONFIG"
# inside a pod kubectl would fall back to the in-cluster config
unset KUBERNETES_SERVICE_HOST KUBERNETES_SERVICE_PORT

FAKE_GH_TOKEN="ghp_$(printf 'a%.0s' $(seq 36))"

fail() { echo "ERROR: $*" >&2; exit 1; }
python3 -c 'import yaml' 2>/dev/null || fail "python3 needs PyYAML (pip install pyyaml)"

validate() { # validate <name> <config.yaml>  (unset $VARs get dummy values: agentgateway refuses unset ones)
  local name="$1" cfg="$2" envf="$WORK/${1//\//-}.env"
  : >"$envf"
  { grep -o '\${\?[A-Z][A-Z0-9_]*' "$cfg" || true; } | sort -u | tr -d '${' | while read -r v; do echo "$v=dummy" >>"$envf"; done
  chmod 644 "$cfg"
  echo "==> validate: $name"
  "$ENGINE" run --rm --env-file "$envf" -v "$cfg":/c/config.yaml:ro,Z "$AGW_IMAGE" -f /c/config.yaml --validate-only \
    || fail "agentgateway rejected the $name config"
}

local_variant() { # local_variant <name> <init args...>
  local name="$1"; shift
  export HOME="$WORK/home-$name"
  mkdir -p "$HOME"
  "$BIN" init --yes --engine "$ENGINE" "$@" >/dev/null
  validate "local/$name" "$HOME/.convergence/agentgateway.yaml"
  export HOME="$ORIG_HOME"
}

# check_failover <render> <render of the same models.yaml without its failover: block>: the spec 4.1
# chains (failover-models.yaml) render as designed and nothing else changes
check_failover() {
  python3 - "$1" "$2" <<'P' || fail "failover render of $1 is wrong"
import re, sys, yaml
got, base = (yaml.safe_load(open(p)) for p in sys.argv[1:3])
bad = []
def check(ok, what):  # collect every mismatch as one short line
    if not ok:
        bad.append(what)
def by_name(items, what):
    d = {i["name"]: i for i in items}
    check(len(d) == len(items), what + ": duplicate names")
    return d
codes = [401, 402, 403, 408, 429, 500, 502, 503, 504, 529]
health = {"unhealthyExpression": f"default(response.code, 0) == 0 || response.code in {codes}", "eviction": {"duration": "30s"}}
# key: (OpenRouter model, index of the local step, index of the OpenRouter step)
chains = {"claude-haiku-5.5": ("anthropic/claude-haiku-5.5", 1, 2),
          "claude-sonnet-5.5": ("anthropic/claude-sonnet-5.5", 2, 1),
          "claude-opus-5.5": ("anthropic/claude-opus-5.5", 2, 1),
          "gemini-4-neon": ("google/gemini-4-neon", 2, 1)}
publics = {p for k in chains for p in (k, "pinball-" + k)}
light_route = "pinball-claude-haiku-5.5"  # the light tier's model; passthrough routes have no tier (spec 5.3)
local = {"provider": {"custom": {"providerOverride": "ollama", "formats": [{"type": "completions", "path": "/v1/chat/completions"}]}},
         "params": {"baseUrl": "http://llm-host:8081"}}  # spec 5.4: completions only, no API key
step_keys = {"name", "visibility", "provider", "params", "health", "transformation"}

def want_ft(family, model, light):  # a fallback step's finalTransformation keys (spec 5.3, normalize_reasoning_effort off)
    keys = {"reasoning_effort", "max_completion_tokens", "max_tokens"} if light else set()
    if family == "openrouter":
        keys |= ({"thinking"} if light else set()) | ({"cache_control"} if model.startswith("anthropic/") else set())
    return keys

def group(vms, name):  # a failover group's (target, priority) pairs; equal priorities would load-balance
    r = vms[name]
    check(list(r) == ["failover"] and list(r["failover"]) == ["targets"], name + ": not a bare failover group")
    return sorted((t["model"], t["priority"]) for t in r["failover"]["targets"])

try:
    llm, bllm = got["llm"], base["llm"]
    # outside the models, only the retry policy and the step rates are new
    for k in sorted((set(got) | set(base)) - {"llm", "config"}):
        check(got.get(k) == base.get(k), k + ": differs from the render without failover")
    cfg, bcfg = dict(got["config"]), dict(base["config"])
    cat, bcat = cfg.pop("modelCatalog")[0]["inline"]["providers"], bcfg.pop("modelCatalog")[0]["inline"]["providers"]
    check(cfg == bcfg, "config: differs from the render without failover (modelCatalog aside)")
    check({k: v for k, v in cat.items() if k in bcat} == bcat, "modelCatalog: a primary's rates changed")
    check(set(cat) - set(bcat) == {"ollama", "openrouter"}, f"modelCatalog: new providers {sorted(set(cat) - set(bcat))}")
    check(cat.get("ollama") == {"models": {"qwen4-35b-a3b": {"rates": {"input": "0", "output": "0"}}}}, f"modelCatalog: ollama {cat.get('ollama')}")
    or_rated = sorted((cat.get("openrouter") or {}).get("models") or {})
    check(or_rated == sorted(m for m, _, _ in chains.values()), f"modelCatalog: openrouter models {or_rated}")
    pol = dict(llm["policies"])
    retry = pol.pop("retry", {})
    check(pol == bllm["policies"], "llm.policies: differ from the render without failover (retry aside)")
    check((retry.get("attempts"), retry.get("backoff"), retry.get("codes")) == (2, "200ms", codes),
          f"retry: attempts {retry.get('attempts')}, backoff {retry.get('backoff')}, codes {retry.get('codes')}")
    check(set(retry) == {"attempts", "backoff", "codes", "precondition"}, f"retry: keys {sorted(retry)}")
    # spec 6.2: a chained public name, or auto/pinball with a chained pick, or with no usable pick and a chained fallback
    pre = retry.get("precondition", "")
    shape = re.sub(r"\[[^\]]*\]", "[]", pre)
    check(shape == '(json(request.body).model in []) || '
                   '(json(request.body).model in [] && default(extauthz.model, "") in []) || '
                   '(json(request.body).model in [] && !(default(extauthz.model, "") in []))', "retry precondition: " + shape)
    lists = [set(re.findall(r'"([^"]+)"', l)) for l in re.findall(r"\[([^\]]*)\]", pre)]
    routes, picks = {"auto", "pinball"}, set(chains)  # every Pinball model and the fallback target are chained here
    for i, (what, names) in enumerate([("chained names", publics | {"light", "standard", "heavy"}), ("routes", routes),
                                       ("chained picks", picks), ("routes", routes), ("usable picks", picks)]):
        check(i < len(lists) and lists[i] == names,
              f"retry precondition {what}: " + (f"off by {sorted(lists[i] ^ names)}" if i < len(lists) else "missing"))
    prov, bprov = by_name(llm["providers"], "providers"), by_name(bllm["providers"], "base providers")
    check(all(prov.get(n) == p for n, p in bprov.items()), "providers: one from the render without failover changed")
    check(prov.get("openrouter-direct") == {"name": "openrouter-direct", "provider": "openrouter", "params": {"apiKey": "$OPENROUTER_API_KEY"}},
          f"openrouter-direct: {prov.get('openrouter-direct')}")
    models, bmodels = by_name(llm["models"], "models"), by_name(bllm["models"], "base models")
    vms = {n: v["routing"] for n, v in by_name(llm["virtualModels"], "virtualModels").items()}
    bvms = {n: v["routing"] for n, v in by_name(bllm["virtualModels"], "base virtualModels").items()}
    check(not set(models) & set(vms), f"both a model and a virtual model: {sorted(set(models) & set(vms))}")
    check(bvms.get("light") == {"conditional": {"targets": [{"model": light_route}]}}, "the light tier does not route to " + light_route)
    steps = {f"failover/{p}/{n}" for p in publics for n in range(3)}
    groups = {f"failover/{p}/{g}" for p in publics for g in ("over-48000", "all")}
    check(set(models) == (set(bmodels) - publics) | steps, f"models: off by {sorted(set(models) ^ ((set(bmodels) - publics) | steps))}")
    check(set(vms) == set(bvms) | publics | groups, f"virtualModels: off by {sorted(set(vms) ^ (set(bvms) | publics | groups))}")
    for n in sorted(set(bmodels) - publics):
        check(models.get(n) == bmodels[n], n + ": an unchained model changed")
    for n in sorted(bvms):
        check(vms.get(n) == bvms[n], n + ": differs from the render without failover")
    local_refs = set()
    for key, (or_model, local_idx, or_idx) in chains.items():
        for pub in (key, "pinball-" + key):
            f = "failover/" + pub + "/"
            try:
                check(vms[pub] == {"conditional": {"targets": [{"when": "size(request.body) * 2 / 7 > 48000", "model": f + "over-48000"},
                                                               {"model": f + "all"}]}}, f"{pub}: size guard {vms[pub]}")
                g = group(vms, f + "over-48000")
                check(g == [(f + "0", 0), (f + str(or_idx), or_idx)], f"{f}over-48000: {g}")
                g = group(vms, f + "all")
                check(g == [(f + str(n), n) for n in range(3)], f"{f}all: {g}")
                s0 = models[f + "0"]  # the primary as rendered without failover, made internal with a health rule
                check(s0 == {**bmodels[pub], "name": f + "0", "visibility": "internal", "health": health},
                      f"{f}0: is not {pub} from the render without failover plus visibility and health")
                ft0 = s0.get("finalTransformation") or {}
                for n, family, model in ((local_idx, "ollama", "qwen4-35b-a3b"), (or_idx, "openrouter", or_model)):
                    s = models[f + str(n)]
                    ft, want = s.get("finalTransformation") or {}, want_ft(family, model, pub == light_route)
                    check(set(s) == step_keys | ({"finalTransformation"} if want else set()), f"{f}{n}: keys {sorted(s)}")
                    check(s.get("visibility") == "internal" and s.get("health") == health, f"{f}{n}: visibility or health")
                    check(s.get("params") == {"model": model}, f"{f}{n}: params {s.get('params')}")
                    check(s.get("transformation") == s0.get("transformation"), f"{f}{n}: transformation (system prompt) is not /0's")
                    check(set(ft) == want, f"{f}{n}: finalTransformation keys {sorted(ft)}, want {sorted(want)}")
                    check(all(ft[k] == ft0[k] for k in set(ft) & set(ft0)), f"{f}{n}: a light clamp differs from /0's")
                    ref = s["provider"]["reference"]
                    if family == "openrouter":
                        check(ref == "openrouter-direct", f"{f}{n}: provider {ref}")
                    else:
                        local_refs.add(ref)
            except (LookupError, TypeError, AttributeError) as e:
                bad.append(f"{pub}: missing or malformed ({type(e).__name__}: {e})")
    for ref in sorted(local_refs):
        check({k: v for k, v in prov.get(ref, {}).items() if k != "name"} == local, f"{ref}: {prov.get(ref)}")
    check(len(local_refs) == 1 and set(prov) - set(bprov) == {"openrouter-direct"} | local_refs,
          f"providers: new {sorted(set(prov) - set(bprov))}, local steps on {sorted(local_refs)}")
except (LookupError, TypeError, AttributeError) as e:
    bad.append(f"missing or malformed ({type(e).__name__}: {e})")
if bad:
    sys.exit("\n  ".join([sys.argv[1] + ":"] + bad))
print("failover render ok:", sys.argv[1])
P
}

local_variant ollama --provider ollama --ollama-url http://host.docker.internal:11434
local_variant direct --provider direct --openai-key sk-test --anthropic-key sk-ant-test
local_variant copilot --provider copilot --copilot-token "$FAKE_GH_TOKEN"
# Price catalog (internal/models/catalog.go), keyed by provider and model: the default pools
# carry a model priced by prompt length, and Anthropic publishes a 1h cache-write rate. Both
# keys must be in the files the image accepted above.
grep -q 'tiers: \[{contextOver: ' "$WORK/home-copilot/.convergence/agentgateway.yaml" || fail "copilot price catalog has no prompt-length tier"
grep -q 'tiers: \[{contextOver: ' "$WORK/home-direct/.convergence/agentgateway.yaml" || fail "direct price catalog has no prompt-length tier"
grep -q 'cacheWriteDetails: {"1h": ' "$WORK/home-direct/.convergence/agentgateway.yaml" || fail "direct price catalog has no 1h cache-write rate"
local_variant fail-open --provider ollama --ollama-url http://host.docker.internal:11434 --fail-open
local_variant otel --provider ollama --ollama-url http://host.docker.internal:11434 --otel-endpoint collector:4317 --otel-sample 0.5
local_variant otel-http --provider ollama --ollama-url http://host.docker.internal:11434 --otel-endpoint collector:4318 --otel-protocol http
printf 'Prefer small commits.\nkey: value # looks like yaml\n' >"$WORK/extra-prompt.txt"
local_variant system-prompt --provider ollama --ollama-url http://host.docker.internal:11434 \
  --system-prompt --system-prompt-file "$WORK/extra-prompt.txt"
# --system-prompt=false on a re-run turns the saved setting off again
export HOME="$WORK/home-system-prompt"
"$BIN" init --yes --engine "$ENGINE" --provider ollama --ollama-url http://host.docker.internal:11434 >/dev/null
grep -q 'transformation:' "$HOME/.convergence/agentgateway.yaml" || fail "re-init without flags dropped the system prompt"
"$BIN" init --yes --engine "$ENGINE" --provider ollama --ollama-url http://host.docker.internal:11434 --system-prompt=false >/dev/null
if grep -q 'transformation:' "$HOME/.convergence/agentgateway.yaml"; then fail "--system-prompt=false did not turn the system prompt off"; fi
export HOME="$ORIG_HOME"
local_variant request-log-db --provider ollama --ollama-url http://host.docker.internal:11434 \
  --request-log-db 'postgres://u:pw@db:5432/ag'

# passthrough models (models.yaml) on top of a copilot render
export HOME="$WORK/home-passthrough"; mkdir -p "$HOME/.convergence"
cat >"$HOME/.convergence/models.yaml" <<'Y'
pinball:
  models:
    gemini-4-neon: {tier: heavy, provider: copilot, model: gemini-4-neon}
passthrough:
  fable: {provider: copilot, model: claude-fable-5}
  glm: {provider: ollama, model: glm-5.2}
Y
cat >"$WORK/pinball-models.yaml" <<'Y'
pinball:
  models:
    gemini-4-neon: {tier: heavy, provider: copilot, model: gemini-4-neon}
passthrough:
  gemini-4-neon: {provider: copilot, model: gemini-4-neon}
Y
"$BIN" init --yes --engine "$ENGINE" --provider copilot --copilot-token "$FAKE_GH_TOKEN" \
  --ollama-url http://host.docker.internal:11434 >/dev/null
grep -q 'name: fable' "$HOME/.convergence/agentgateway.yaml" || fail "passthrough model not rendered"
grep -q 'name: pinball-gemini-4-neon' "$HOME/.convergence/agentgateway.yaml" || fail "pinball.models entry not rendered"
validate local/passthrough "$HOME/.convergence/agentgateway.yaml"
# the same passthrough models with the system prompt transformation on them
"$BIN" init --yes --engine "$ENGINE" --provider copilot --copilot-token "$FAKE_GH_TOKEN" \
  --ollama-url http://host.docker.internal:11434 --system-prompt >/dev/null
grep -A6 'name: fable' "$HOME/.convergence/agentgateway.yaml" | grep -q 'transformation:' || fail "system prompt not rendered on passthrough model"
validate local/passthrough-system-prompt "$HOME/.convergence/agentgateway.yaml"
# two Claude subscription accounts, one per model name
cat >"$HOME/.convergence/models.yaml" <<'Y'
passthrough:
  claude-lf-sonnet: {provider: anthropic, model: claude-sonnet-4-5, api_key_env: CLAUDE_LF_TOKEN, auth: oauth}
  claude-jeefy-sonnet: {provider: anthropic, model: claude-sonnet-4-5, api_key_env: CLAUDE_JEEFY_TOKEN, auth: oauth}
Y
CLAUDE_LF_TOKEN=lf CLAUDE_JEEFY_TOKEN=jeefy "$BIN" init --yes --engine "$ENGINE" --provider copilot --copilot-token "$FAKE_GH_TOKEN" >/dev/null
grep -q 'anthropic-beta' "$HOME/.convergence/agentgateway.yaml" || fail "oauth passthrough not rendered"
# a subscription token is billed by its plan: no per-token price is rendered for it
if grep -q '"claude-sonnet-4-5": {rates' "$HOME/.convergence/agentgateway.yaml"; then fail "subscription passthrough got a per-token rate"; fi
validate local/claude-oauth "$HOME/.convergence/agentgateway.yaml"
cp "$HOME/.convergence/models.yaml" "$WORK/claude-models.yaml"
# image models through the native Copilot provider
printf 'images: [gpt-image-2.5-flare]\n' >"$HOME/.convergence/models.yaml"
"$BIN" init --yes --engine "$ENGINE" --provider copilot --copilot-token "$FAKE_GH_TOKEN" >/dev/null
grep -q 'copilot-native' "$HOME/.convergence/agentgateway.yaml" || fail "image model not rendered"
validate local/images "$HOME/.convergence/agentgateway.yaml"
cp "$HOME/.convergence/models.yaml" "$WORK/images-models.yaml"
export HOME="$ORIG_HOME"

# the spec 4.1 failover chains and one unchained passthrough: every key is a Pinball model and a
# passthrough, the local step is size-guarded and completions-only, and the OpenRouter key is not
# in the environment. The same models.yaml without its failover: block is the baseline.
cat >"$WORK/failover-models.yaml" <<'Y'
pinball:
  models:
    gemini-4-neon: {tier: heavy, provider: copilot, model: gemini-4-neon}
passthrough:
  claude-haiku-5.5: {provider: copilot, model: claude-haiku-5.5}
  claude-sonnet-5.5: {provider: copilot, model: claude-sonnet-5.5}
  claude-opus-5.5: {provider: copilot, model: claude-opus-5.5}
  gemini-4-neon: {provider: copilot, model: gemini-4-neon}
  fable: {provider: copilot, model: claude-fable-5}
failover:
  claude-haiku-5.5:
    - &local {provider: ollama, model: qwen4-35b-a3b, base_url: 'http://llm-host:8081', prompt_tokens: 48000}
    - {provider: openrouter, model: anthropic/claude-haiku-5.5}
  claude-sonnet-5.5: [{provider: openrouter, model: anthropic/claude-sonnet-5.5}, *local]
  claude-opus-5.5: [{provider: openrouter, model: anthropic/claude-opus-5.5}, *local]
  gemini-4-neon: [{provider: openrouter, model: google/gemini-4-neon}, *local]
Y
sed '/^failover:/,$d' "$WORK/failover-models.yaml" >"$WORK/failover-base-models.yaml"
mkdir -p "$WORK/home-failover-base/.convergence" "$WORK/home-failover/.convergence"
cp "$WORK/failover-base-models.yaml" "$WORK/home-failover-base/.convergence/models.yaml"
local_variant failover-base --provider copilot --copilot-token "$FAKE_GH_TOKEN" --system-prompt
export HOME="$WORK/home-failover"
cp "$WORK/failover-models.yaml" "$HOME/.convergence/models.yaml"
env -u OPENROUTER_API_KEY "$BIN" init --yes --engine "$ENGINE" --provider copilot --copilot-token "$FAKE_GH_TOKEN" --system-prompt >/dev/null
grep -qx "OPENROUTER_API_KEY=''" "$HOME/.convergence/.env" || fail "OPENROUTER_API_KEY not written to .env"
grep -qF 'OPENROUTER_API_KEY: ${OPENROUTER_API_KEY:-}' "$HOME/.convergence/docker-compose.yaml" || fail "OPENROUTER_API_KEY not passed to the gateway container"
check_failover "$HOME/.convergence/agentgateway.yaml" "$WORK/home-failover-base/.convergence/agentgateway.yaml"
validate local/failover "$HOME/.convergence/agentgateway.yaml"
export HOME="$ORIG_HOME"

# Kubernetes: extract the agentgateway config from the rendered Secret
k8s_variant() { # k8s_variant <name> <cluster install args...>
  local name="$1"; shift
  local out="$WORK/k8s-$name.yaml"
  "$BIN" cluster install --dry-run "$@" >"$out"
  python3 - "$out" "$WORK/k8s-$name-config.yaml" <<'P'
import sys, yaml
for d in yaml.safe_load_all(open(sys.argv[1])):
    if d and d.get("kind") == "Secret":
        for v in (d.get("stringData") or {}).values():
            if "gateways:" in v:
                open(sys.argv[2], "w").write(v); sys.exit(0)
sys.exit("no agentgateway config found in rendered Secret")
P
  validate "k8s/$name" "$WORK/k8s-$name-config.yaml"
}

k8s_variant copilot --provider copilot --copilot-token "$FAKE_GH_TOKEN"
grep -q 'tiers: \[{contextOver: ' "$WORK/k8s-copilot-config.yaml" || fail "k8s copilot price catalog has no prompt-length tier"
k8s_variant direct --provider direct --openai-key sk-test
k8s_variant fail-open --provider direct --openai-key sk-test --fail-open
k8s_variant otel --provider direct --openai-key sk-test --otel-endpoint collector:4317
k8s_variant system-prompt --provider direct --openai-key sk-test --system-prompt --system-prompt-file "$WORK/extra-prompt.txt"
k8s_variant claude-oauth --provider copilot --copilot-token "$FAKE_GH_TOKEN" --models-file "$WORK/claude-models.yaml"
if grep -q '"claude-sonnet-4-5": {rates' "$WORK/k8s-claude-oauth-config.yaml"; then fail "k8s subscription passthrough got a per-token rate"; fi
k8s_variant images --provider copilot --copilot-token "$FAKE_GH_TOKEN" --models-file "$WORK/images-models.yaml"
k8s_variant pinball-models --provider copilot --copilot-token "$FAKE_GH_TOKEN" --models-file "$WORK/pinball-models.yaml" --request-log-postgres
k8s_variant failover-base --provider copilot --copilot-token "$FAKE_GH_TOKEN" --models-file "$WORK/failover-base-models.yaml" --system-prompt
k8s_variant failover --provider copilot --copilot-token "$FAKE_GH_TOKEN" --models-file "$WORK/failover-models.yaml" --system-prompt
check_failover "$WORK/k8s-failover-config.yaml" "$WORK/k8s-failover-base-config.yaml"
python3 - "$WORK/k8s-failover.yaml" <<'P' || fail "agentgateway does not read OPENROUTER_API_KEY from the passthrough Secret"
import sys, yaml
envs = [e for d in yaml.safe_load_all(open(sys.argv[1]))
        if d and d.get("kind") == "Deployment" and d["metadata"]["name"] == "agentgateway"
        for c in d["spec"]["template"]["spec"]["containers"] for e in c.get("env") or []]
want = {"name": "OPENROUTER_API_KEY", "valueFrom": {"secretKeyRef": {"name": "convergence-passthrough", "key": "OPENROUTER_API_KEY"}}}
assert want in envs, [e["name"] for e in envs]
P
# the committed failover goldens (the Go tests pin them byte for byte); validate chmods, so copy them
cp "$ROOT_DIR/internal/templates/testdata/golden/failover.agentgateway.yaml" "$WORK/golden-failover.yaml"
cp "$ROOT_DIR/internal/k8s/testdata/golden/failover.config.yaml" "$WORK/golden-k8s-failover.yaml"
validate golden/failover "$WORK/golden-failover.yaml"
validate golden/k8s-failover "$WORK/golden-k8s-failover.yaml"

echo "==> all configs validated"
