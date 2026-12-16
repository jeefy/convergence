#!/usr/bin/env bash
# tests/test_e2e_cluster.sh - Cluster Manifests and Live KinD E2E Test
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
BIN="${ROOT_DIR}/bin/convergence"
NAMESPACE="convergence-e2e"
STUB_NS="${NAMESPACE}-stub"

if [ ! -x "$BIN" ]; then
  (cd "$ROOT_DIR" && make build)
fi

echo "==> Testing 'convergence cluster install --dry-run'..."
OUTPUT="$("$BIN" cluster install --dry-run --namespace="${NAMESPACE}" --copilot-token "ghp_$(printf 'a%.0s' $(seq 36))")"

# Verify key resources exist in rendered YAML
for resource in "Namespace" "Secret" "ConfigMap" "Deployment" "Service"; do
  if ! echo "$OUTPUT" | grep -q "kind: $resource"; then
    echo "ERROR: Rendered manifests missing resource kind: $resource"
    exit 1
  fi
done

# Pods that read a ConfigMap only at startup carry its checksum (provider
# copilot here; the live test below installs provider direct).
for want in "checksum/pinball-config: " "checksum/copilot-api-idle-timeout: "; do
  if ! grep -q "$want" <<<"$OUTPUT"; then
    echo "ERROR: Rendered manifests missing pod-template annotation: $want"
    exit 1
  fi
done

if command -v kubectl >/dev/null 2>&1; then
  echo "==> Validating manifests against kubectl client schema..."
  echo "$OUTPUT" | kubectl apply --dry-run=client -f -
fi

echo "==> Testing 'cluster install --dry-run --service-monitor'..."
SM_OUTPUT="$("$BIN" cluster install --dry-run --namespace="${NAMESPACE}" --copilot-token "ghp_$(printf 'a%.0s' $(seq 36))" \
  --service-monitor --service-monitor-label release=kps --monitoring-namespace observability)"
if [ "$(echo "$SM_OUTPUT" | grep -c 'kind: ServiceMonitor')" != "3" ]; then
  echo "ERROR: expected 3 ServiceMonitors in rendered manifests"
  exit 1
fi
for want in "release: kps" "name: allow-monitoring-to-metrics" "kubernetes.io/metadata.name: observability"; do
  if ! echo "$SM_OUTPUT" | grep -q "$want"; then
    echo "ERROR: --service-monitor render missing: $want"
    exit 1
  fi
done
if echo "$OUTPUT" | grep -q 'kind: ServiceMonitor'; then
  echo "ERROR: ServiceMonitor rendered without --service-monitor"
  exit 1
fi
if command -v kubectl >/dev/null 2>&1; then
  if kubectl get crd servicemonitors.monitoring.coreos.com >/dev/null 2>&1; then
    echo "$SM_OUTPUT" | kubectl apply --dry-run=client -f - >/dev/null
  else
    # Client dry-run needs REST mappings for CRD kinds; without the CRD (KinD in CI)
    # validate everything except the ServiceMonitor documents.
    echo "$SM_OUTPUT" | python3 -c 'import sys; print("---".join(d for d in sys.stdin.read().split("---") if "kind: ServiceMonitor" not in d))' \
      | kubectl apply --dry-run=client -f - >/dev/null
  fi
fi
if "$BIN" cluster install --dry-run --namespace="${NAMESPACE}" --copilot-token "ghp_$(printf 'a%.0s' $(seq 36))" \
  --service-monitor --service-monitor-label "not a label" >/dev/null 2>&1; then
  echo "ERROR: invalid --service-monitor-label was accepted"
  exit 1
fi

# Check if a live cluster is reachable
if command -v kubectl >/dev/null 2>&1 && kubectl cluster-info >/dev/null 2>&1; then
  echo "==> Live Kubernetes cluster detected! Running in-cluster E2E test..."

  cleanup_cluster() {
    echo "==> Cleaning up namespace ${NAMESPACE}..."
    kubectl delete namespace "${NAMESPACE}" "${STUB_NS}" --ignore-not-found=true || true
  }
  trap cleanup_cluster EXIT

  PF_PIDS=()
  free_port() { python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'; }
  STUB_PORT="$(free_port)"
  dump_debug() {
    echo "==> FAILURE: dumping cluster state" >&2
    kubectl -n "${NAMESPACE}" get pods -o wide || true
    kubectl -n "${NAMESPACE}" describe pods || true
    for p in $(kubectl -n "${NAMESPACE}" get pods -o name 2>/dev/null); do
      echo "--- logs ${p}" >&2
      kubectl -n "${NAMESPACE}" logs "${p}" --all-containers --tail=100 || true
    done
  }
  cleanup_all() {
    for pid in "${PF_PIDS[@]:-}"; do [ -n "$pid" ] && kill "$pid" 2>/dev/null || true; done
    cleanup_cluster
  }
  on_err() { dump_debug; }
  trap on_err ERR
  trap cleanup_all EXIT

  echo "==> Deploying stub OpenAI upstream into ${STUB_NS}..."
  kubectl create namespace "${STUB_NS}"
  kubectl -n "${STUB_NS}" create configmap stub-upstream --from-file=stub.py="${SCRIPT_DIR}/stub-upstream/stub.py"
  kubectl -n "${STUB_NS}" apply -f "${SCRIPT_DIR}/stub-upstream/stub-k8s.yaml"
  kubectl -n "${STUB_NS}" rollout status deployment/stub-upstream --timeout=300s

  # Route every tier to the (OpenAI-compatible) stub instead of real Anthropic.
  # e2e-fo's primary is the stub's status-503 mode and its failover step an OpenRouter
  # model on the same stub, so agentgateway reads OPENROUTER_API_KEY from the
  # passthrough Secret and cluster install checks that Secret before applying.
  MODELS_FILE="$(mktemp)"
  cat >"${MODELS_FILE}" <<EOF
direct:
  claude-haiku-5.5: "openai:stub"
  claude-sonnet-5.5: "openai:stub"
  claude-opus-5.5: "openai:stub"
passthrough:
  e2e-fo: {provider: ollama, model: status-503-e2e-fo, base_url: "http://stub-upstream.${STUB_NS}.svc.cluster.local:8080"}
failover:
  e2e-fo: [{provider: openrouter, model: anthropic/e2e-fo-step, base_url: "http://stub-upstream.${STUB_NS}.svc.cluster.local:8080/v1"}]
EOF
  FO_KEY="e2e-fake-openrouter-key"

  if ! kubectl get crd servicemonitors.monitoring.coreos.com >/dev/null 2>&1; then
    echo "==> '--service-monitor' without the ServiceMonitor CRD must fail before applying anything..."
    trap - ERR
    set +e
    SM_ERR="$("$BIN" cluster install --namespace="${NAMESPACE}" --provider=direct --openai-key=mock-key --anthropic-key=mock-key \
      --models-file="${MODELS_FILE}" --no-backup --service-monitor 2>&1)"
    SM_RC=$?
    set -e
    trap on_err ERR
    if [ "$SM_RC" -eq 0 ] || ! echo "$SM_ERR" | grep -q "servicemonitors.monitoring.coreos.com"; then
      echo "ERROR: expected --service-monitor to fail with a CRD hint (rc=$SM_RC): $SM_ERR"
      exit 1
    fi
    if kubectl -n "${NAMESPACE}" get deployment agentgateway >/dev/null 2>&1; then
      echo "ERROR: --service-monitor failure still applied manifests"
      exit 1
    fi
  fi

  echo "==> '--discover-models' with provider direct must fail before applying anything..."
  trap - ERR
  set +e
  DM_ERR="$("$BIN" cluster install --namespace="${NAMESPACE}" --provider=direct --openai-key=mock-key --anthropic-key=mock-key \
    --models-file="${MODELS_FILE}" --no-backup --discover-models 2>&1)"
  DM_RC=$?
  set -e
  trap on_err ERR
  if [ "$DM_RC" -eq 0 ] || ! echo "$DM_ERR" | grep -q "discover-models needs --provider copilot"; then
    echo "ERROR: expected --discover-models to be refused for provider direct (rc=$DM_RC): $DM_ERR"
    exit 1
  fi
  if kubectl -n "${NAMESPACE}" get deployment agentgateway >/dev/null 2>&1; then
    echo "ERROR: --discover-models refusal still applied manifests"
    exit 1
  fi

  # precheck_fails <case> <want>: cluster install with the failover models file must fail
  # with <want> in its output, before applying anything.
  precheck_fails() {
    trap - ERR
    set +e
    PC_ERR="$("$BIN" cluster install --namespace="${NAMESPACE}" --provider=direct --openai-key=mock-key --anthropic-key=mock-key \
      --models-file="${MODELS_FILE}" --no-backup 2>&1)"
    PC_RC=$?
    set -e
    trap on_err ERR
    if [ "$PC_RC" -eq 0 ] || ! grep -qF -- "$2" <<<"$PC_ERR"; then
      echo "ERROR: expected cluster install to fail when $1 (rc=$PC_RC): $PC_ERR"
      exit 1
    fi
    if kubectl -n "${NAMESPACE}" get deployment agentgateway >/dev/null 2>&1; then
      echo "ERROR: cluster install applied manifests although $1"
      exit 1
    fi
  }
  # the whole messages, hints included; the unit tests run the pre-check against a fake kubectl only
  PC_MISSING="passthrough Secret ${NAMESPACE}/convergence-passthrough (--passthrough-secret) not found, but --models-file needs OPENROUTER_API_KEY from it;"
  PC_MISSING+=" create it before installing (run kubectl create namespace ${NAMESPACE} first if the namespace is new):"
  PC_MISSING+=" kubectl -n ${NAMESPACE} create secret generic convergence-passthrough --from-literal=OPENROUTER_API_KEY=<value>"
  PC_LACKS="passthrough Secret ${NAMESPACE}/convergence-passthrough lacks OPENROUTER_API_KEY, which --models-file needs (an empty value counts as missing);"
  PC_LACKS+=" set it before installing: kubectl -n ${NAMESPACE} patch secret convergence-passthrough --type merge -p '{\"stringData\":{\"OPENROUTER_API_KEY\":\"<value>\"}}'"
  echo "==> Passthrough Secret pre-check: without the Secret, install fails before applying anything..."
  precheck_fails "the passthrough Secret is missing" "${PC_MISSING}"
  if kubectl get namespace "${NAMESPACE}" >/dev/null 2>&1; then
    echo "ERROR: the failed pre-check created namespace ${NAMESPACE}"
    exit 1
  fi
  echo "==> Passthrough Secret pre-check: a Secret without OPENROUTER_API_KEY fails the same way..."
  kubectl create namespace "${NAMESPACE}"
  kubectl -n "${NAMESPACE}" create secret generic convergence-passthrough --from-literal=OTHER_KEY=e2e-other-value
  precheck_fails "the passthrough Secret lacks OPENROUTER_API_KEY" "${PC_LACKS}"
  echo "==> Passthrough Secret pre-check: an empty OPENROUTER_API_KEY counts as missing..."
  kubectl -n "${NAMESPACE}" patch secret convergence-passthrough --type merge -p '{"stringData":{"OPENROUTER_API_KEY":""}}'
  # the API server keeps the key, empty, so only the pre-check's empty-value test can fail it
  PT_DATA="$(kubectl -n "${NAMESPACE}" get secret convergence-passthrough -o jsonpath='{.data}')"
  if ! grep -qF '"OPENROUTER_API_KEY":""' <<<"${PT_DATA}"; then
    echo "ERROR: the patch did not store an empty OPENROUTER_API_KEY: ${PT_DATA}"
    exit 1
  fi
  precheck_fails "OPENROUTER_API_KEY is empty" "${PC_LACKS}"
  # the fix the error message prints, with the fake key
  kubectl -n "${NAMESPACE}" patch secret convergence-passthrough --type merge -p "{\"stringData\":{\"OPENROUTER_API_KEY\":\"${FO_KEY}\"}}"

  echo "==> Deploying Convergence via 'convergence cluster install' (with in-cluster request-log postgres)..."
  PG_PASS="testpgpass123"
  PROMPT_FILE="$(mktemp)"
  printf 'E2E-CLUSTER-PROMPT-LINE\n' >"${PROMPT_FILE}"
  # An array: the config rollout test below re-runs this exact install.
  INSTALL_ARGS=(--namespace="${NAMESPACE}" --provider=direct --openai-key=mock-key --anthropic-key=mock-key
    --models-file="${MODELS_FILE}"
    --openai-base-url="http://stub-upstream.${STUB_NS}.svc.cluster.local:8080/v1"
    --request-log-postgres --request-log-postgres-password="${PG_PASS}"
    --system-prompt --system-prompt-file="${PROMPT_FILE}")
  "$BIN" cluster install "${INSTALL_ARGS[@]}"

  echo "==> Waiting for Deployments and StatefulSets..."
  kubectl -n "${NAMESPACE}" rollout status "statefulset/request-log-postgres" --timeout=300s
  for d in stand-in pinball agentgateway; do
    kubectl -n "${NAMESPACE}" rollout status "deployment/${d}" --timeout=300s
  done
  kubectl -n "${NAMESPACE}" wait --for=condition=Ready pod --all --timeout=300s

  echo "==> agentgateway startupProbe and request-log migrations..."
  SP="$(kubectl -n "${NAMESPACE}" get deployment agentgateway \
    -o jsonpath='{.spec.template.spec.containers[0].startupProbe.tcpSocket.port} {.spec.template.spec.containers[0].startupProbe.failureThreshold}')"
  if [ "${SP}" != "3000 120" ]; then
    echo "ERROR: agentgateway startupProbe is '${SP}', want '3000 120'"
    exit 1
  fi
  AGW_LOGS="$(kubectl -n "${NAMESPACE}" logs deployment/agentgateway)"
  if ! grep -q 'request log database schema is ready' <<<"${AGW_LOGS}"; then
    echo "ERROR: agentgateway did not report the request-log schema ready"
    exit 1
  fi

  echo "==> Checking 'convergence cluster status'..."
  "$BIN" cluster status --namespace="${NAMESPACE}"

  kubectl -n "${NAMESPACE}" port-forward svc/pinball 19201:9201 >/dev/null 2>&1 &
  PF_PIDS+=($!)
  kubectl -n "${NAMESPACE}" port-forward svc/agentgateway 13000:3000 >/dev/null 2>&1 &
  PF_PIDS+=($!)

  echo "==> Gateway GET /v1/models must return 200..."
  CODE=000
  for _ in $(seq 1 30); do
    CODE="$(curl -s -o /tmp/models.out -w '%{http_code}' http://localhost:13000/v1/models || true)"
    [ "$CODE" = "200" ] && break
    sleep 2
  done
  echo "models status: ${CODE}"
  [ "$CODE" = "200" ]

  echo "==> Pinball /check must return JSON with a 'model' key..."
  PINBALL_CHECK=""
  for _ in $(seq 1 30); do
    PINBALL_CHECK="$(curl -sf -X POST http://localhost:19201/check \
      -H "Content-Type: application/json" \
      -d '{"model":"auto","messages":[{"role":"user","content":"Investigate memory leak"}]}' || true)"
    [ -n "$PINBALL_CHECK" ] && break
    sleep 2
  done
  echo "Pinball response: ${PINBALL_CHECK}"
  echo "${PINBALL_CHECK}" | python3 -c 'import json,sys; assert "model" in json.load(sys.stdin)'

  kubectl -n "${STUB_NS}" port-forward svc/stub-upstream ${STUB_PORT}:8080 >/dev/null 2>&1 &
  PF_PIDS+=($!)
  for _ in $(seq 1 20); do
    curl -sf http://localhost:${STUB_PORT}/v1/models >/dev/null && break
    sleep 1
  done

  TOKEN="ghp_$(python3 -c 'import secrets,string;print("".join(secrets.choice(string.ascii_letters+string.digits) for _ in range(36)))')"
  chat() { # [secret to send, default ${TOKEN}]
    curl -s -D /tmp/chat.hdr -o /tmp/chat.out -w '%{http_code}' -X POST http://localhost:13000/v1/chat/completions \
      -H 'Content-Type: application/json' -H 'x-agw-caller: e2e-cluster' \
      -d "{\"model\":\"auto\",\"messages\":[{\"role\":\"user\",\"content\":\"my token is ${1:-$TOKEN} please echo\"}]}" || true
  }

  echo "==> Real chat request through gateway (secret must be scrubbed upstream, restored in reply)..."
  CODE=000
  for _ in $(seq 1 20); do
    CODE="$(chat)"
    [ "$CODE" = "200" ] && break
    sleep 3
  done
  echo "chat status: ${CODE}"; cat /tmp/chat.out; echo
  [ "$CODE" = "200" ]

  RECEIVED=""
  for _ in $(seq 1 15); do
    RECEIVED="$(curl -sf http://localhost:${STUB_PORT}/_received || true)"
    [ -n "$RECEIVED" ] && break
    sleep 1
  done
  echo "(a) stub received a placeholder and not the raw token"
  echo "$RECEIVED" | grep -q '<<secret-'
  if echo "$RECEIVED" | grep -qF "$TOKEN"; then echo "ERROR: raw token reached upstream" >&2; exit 1; fi
  echo "(b) response contains the original token"
  grep -qF "$TOKEN" /tmp/chat.out
  echo "(c) --system-prompt: upstream request starts with one system message (defaults + file)"
  echo "$RECEIVED" | python3 -c '
import sys, json
n = 0
for l in sys.stdin:
    l = l.strip()
    if not l: continue
    r = json.loads(l)
    if "messages" not in r: continue
    n += 1
    m = r["messages"]
    assert m[0]["role"] == "system" and "Trust only `git diff`" in m[0]["content"], m[0]
    assert m[0]["content"].rstrip().endswith("E2E-CLUSTER-PROMPT-LINE"), m[0]
    assert sum(1 for x in m if x["role"] == "system") == 1, m
assert n >= 1, n
'

  echo "==> Failover: agentgateway reads OPENROUTER_API_KEY from the passthrough Secret..."
  FO_ENV="$(kubectl -n "${NAMESPACE}" get deployment agentgateway -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="OPENROUTER_API_KEY")].valueFrom.secretKeyRef.name}/{.spec.template.spec.containers[0].env[?(@.name=="OPENROUTER_API_KEY")].valueFrom.secretKeyRef.key}')"
  if [ "${FO_ENV}" != "convergence-passthrough/OPENROUTER_API_KEY" ]; then
    echo "ERROR: agentgateway OPENROUTER_API_KEY comes from '${FO_ENV}', want convergence-passthrough/OPENROUTER_API_KEY"
    exit 1
  fi
  echo "==> Failover: a primary that answers 503 falls through to the OpenRouter step..."
  : >/tmp/fo.out # curl leaves the file as it was when it gets no response
  CODE="$(curl -s -o /tmp/fo.out -w '%{http_code}' -m 60 -X POST http://localhost:13000/v1/chat/completions \
    -H 'Content-Type: application/json' -d '{"model":"e2e-fo","messages":[{"role":"user","content":"hello"}]}' || true)"
  echo "failover chat status: ${CODE}"; cat /tmp/fo.out; echo
  [ "$CODE" = "200" ]
  FO_ROWS="$(curl -sf "http://localhost:${STUB_PORT}/_requests")" || { echo "ERROR: cannot read the stub's request log"; exit 1; }
  FO_KEY="${FO_KEY}" python3 -c '
import json, os, sys
rows = [json.loads(l) for l in sys.stdin if l.strip()]
p = [r for r in rows if r["model"] == "status-503-e2e-fo"]
s = [r for r in rows if r["model"] == "anthropic/e2e-fo-step"]
assert len(p) == 1 and len(s) == 1, ("want one primary and one step request", len(p), len(s))
assert os.environ["FO_KEY"] not in p[0]["authorization"] + p[0]["x-api-key"], "the primary got the OpenRouter key"
assert s[0]["path"] == "/v1/chat/completions", s[0]["path"]
assert s[0]["authorization"] == "Bearer " + os.environ["FO_KEY"], ("the step did not get the passthrough Secret key as Bearer", s[0]["authorization"])
m = s[0]["body"]["messages"]
t = m[0]["content"] if isinstance(m[0]["content"], str) else "".join(x.get("text", "") for x in m[0]["content"])
assert m[0]["role"] == "system" and "E2E-CLUSTER-PROMPT-LINE" in t, m[0]
assert sum(1 for x in m if x["role"] == "system") == 1, m
' <<<"${FO_ROWS}"

  # Metrics are per replica: port-forward every pod of an app and sum the series.
  sum_metric() { # app port metric
    local total=0 pod port v
    for pod in $(kubectl -n "${NAMESPACE}" get pods -l "app=$1" -o name); do
      port="$(free_port)"
      kubectl -n "${NAMESPACE}" port-forward "${pod}" "${port}:$2" >/dev/null 2>&1 &
      local pid=$!
      for _ in $(seq 1 20); do curl -sf "http://localhost:${port}/metrics" >/dev/null && break; sleep 0.5; done
      v="$(curl -sf "http://localhost:${port}/metrics" | awk -v m="$3" '$1 ~ ("^" m "(\\{|$)") {s+=$NF} END {print s+0}')"
      kill "${pid}" 2>/dev/null || true
      total="$(python3 -c "print(int(${total}+${v}))")"
    done
    echo "${total}"
  }
  echo "(b2) response carries Pinball's pick as headers"
  grep -qi '^x-pinball-model: .\+' /tmp/chat.hdr || { echo "ERROR: x-pinball-model header missing" >&2; cat /tmp/chat.hdr >&2; exit 1; }
  grep -i '^x-pinball-' /tmp/chat.hdr
  echo "(c) stand-in metrics"
  M="$(sum_metric stand-in 9102 standin_matches_total)"; R="$(sum_metric stand-in 9102 standin_restored_total)"
  echo "matches=${M} restored=${R}"
  [ "${M}" -gt 0 ] && [ "${R}" -gt 0 ]
  echo "(d) pinball decisions"
  D="$(sum_metric pinball 9201 pinball_decisions_total)"
  echo "pinball_decisions_total=${D}"
  [ "${D}" -gt 0 ]

  echo "==> Verify request logging in Postgres and test 'convergence insights'..."
  kubectl -n "${NAMESPACE}" port-forward svc/request-log-postgres 15432:5432 >/dev/null 2>&1 &
  PF_PIDS+=($!)
  for _ in $(seq 1 30); do
    nc -z localhost 15432 2>/dev/null && break
    sleep 1
  done

  PG_DSN="postgres://convergence:${PG_PASS}@localhost:15432/agentgateway?sslmode=disable"
  insights_out=""
  for _ in $(seq 1 20); do
    insights_out="$("$BIN" insights --db-dsn="${PG_DSN}" --since=1d 2>/dev/null || true)"
    if echo "${insights_out}" | grep -q "Requests: *[1-9]"; then break; fi
    sleep 1
  done
  echo "${insights_out}"
  echo "${insights_out}" | grep -q "Convergence Usage Insights" || { echo "ERROR: insights header missing" >&2; exit 1; }
  echo "${insights_out}" | grep -qE "Requests: +[1-9]" || { echo "ERROR: insights requests is 0" >&2; exit 1; }

  insights_json="$("$BIN" insights --db-dsn="${PG_DSN}" --since=1d --json)"
  echo "${insights_json}" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["total_requests"] > 0'
  echo "Insights query and JSON verification passed!"

  echo "==> Request log records the x-agw-caller header as agentgateway_user..."
  callers=""
  for _ in $(seq 1 20); do
    callers="$(kubectl -n "${NAMESPACE}" exec statefulset/request-log-postgres -- psql -U convergence -d agentgateway -At \
      -c "select count(*) from request_logs where agentgateway_user = 'e2e-cluster'" 2>/dev/null || true)"
    [ "${callers:-0}" -ge 1 ] 2>/dev/null && break
    sleep 1
  done
  [ "${callers:-0}" -ge 1 ] || { echo "ERROR: no request_logs row with agentgateway_user=e2e-cluster (got '${callers}')" >&2; exit 1; }

  echo "==> Fail-closed: scale stand-in to 0; request must not reach upstream unscrubbed..."
  BEFORE="$(curl -sf http://localhost:${STUB_PORT}/_received | wc -l)"
  kubectl -n "${NAMESPACE}" scale deployment/stand-in --replicas=0
  kubectl -n "${NAMESPACE}" wait --for=delete pod -l app=stand-in --timeout=120s
  sleep 3
  CODE="$(chat)"
  echo "fail-closed chat status: ${CODE}"; cat /tmp/chat.out; echo
  AFTER="$(curl -sf http://localhost:${STUB_PORT}/_received | wc -l)"
  if grep -qF "$TOKEN" /tmp/chat.out; then echo "ERROR: raw token echoed with Stand-In down" >&2; exit 1; fi
  case "$CODE" in 2*) echo "ERROR: request succeeded with Stand-In down" >&2; exit 1;; esac
  [ "$AFTER" = "$BEFORE" ] || { echo "ERROR: upstream received a request while Stand-In was down" >&2; exit 1; }
  kubectl -n "${NAMESPACE}" scale deployment/stand-in --replicas=2
  kubectl -n "${NAMESPACE}" rollout status deployment/stand-in --timeout=300s

  echo "==> Config rollout: a re-install restarts a workload exactly when its startup-only config changed..."
  # Pinball and Stand-In read their mounted ConfigMap only at startup, so the
  # pod template carries its checksum. agentgateway reloads its config file
  # itself: no install here may restart it.
  live_pods() { # app: its pods that are not being deleted, as sorted "name uid" lines
    kubectl -n "${NAMESPACE}" get pods -l "app=$1" -o json | python3 -c '
import json, sys
for p in sorted(json.load(sys.stdin)["items"], key=lambda p: p["metadata"]["name"]):
    if "deletionTimestamp" not in p["metadata"]:
        print(p["metadata"]["name"], p["metadata"]["uid"])'
  }
  deploy_state() { # app: generation, pod-template annotations and running pods
    kubectl -n "${NAMESPACE}" get "deployment/$1" -o jsonpath='{.metadata.generation} {.spec.template.metadata.annotations}{"\n"}'
    live_pods "$1"
  }
  checksum() { # app, annotation name after "checksum/"
    kubectl -n "${NAMESPACE}" get "deployment/$1" -o jsonpath="{.spec.template.metadata.annotations.checksum/$2}"
  }
  is_sha256() { grep -Eq '^[0-9a-f]{64}$' <<<"$1"; }
  # The install above again, plus any extra flags. --no-backup: the pre-install
  # backup would dump the request log into the caller's ~/.convergence/backups.
  reinstall() {
    "$BIN" cluster install "${INSTALL_ARGS[@]}" --no-backup "$@" || return 1
    local d
    for d in stand-in pinball agentgateway; do
      kubectl -n "${NAMESPACE}" rollout status "deployment/${d}" --timeout=300s || return 1
    done
  }
  assert_untouched() { # app, deploy_state before
    local now
    now="$(deploy_state "$1")"
    [ "${now}" = "$2" ] || { echo "ERROR: the install changed or restarted $1: '$2' -> '${now}'" >&2; return 1; }
  }
  assert_replaced() { # app, live_pods before: those pods are gone and two new ones run
    local now pod uid
    # Gone, not just terminating: an old pod still answers on open connections.
    for pod in $(awk '{print $1}' <<<"$2"); do
      kubectl -n "${NAMESPACE}" wait --for=delete "pod/${pod}" --timeout=180s || return 1
    done
    now="$(live_pods "$1")"
    [ "$(grep -c . <<<"${now}")" = "2" ] || { echo "ERROR: $1 runs '${now}' after its rollout, want 2 pods" >&2; return 1; }
    for uid in $(awk '{print $2}' <<<"$2"); do
      if grep -qF "${uid}" <<<"${now}"; then echo "ERROR: $1 pod ${uid} survived its config change" >&2; return 1; fi
    done
  }
  pinball_tiers() { # tiers the running Pinball pods pick for a short plain prompt (score -1), deduplicated
    local pod port pid out
    for pod in $(live_pods pinball | awk '{print $1}'); do
      port="$(free_port)"
      kubectl -n "${NAMESPACE}" port-forward "pod/${pod}" "${port}:9201" >/dev/null 2>&1 &
      pid=$!
      out=""
      for _ in $(seq 1 20); do
        out="$(curl -sf -X POST "http://localhost:${port}/check" -H 'Content-Type: application/json' \
          -d '{"model":"auto","messages":[{"role":"user","content":"hello there"}]}' || true)"
        [ -n "${out}" ] && break
        sleep 0.5
      done
      kill "${pid}" 2>/dev/null || true
      python3 -c 'import json,sys; print(json.load(sys.stdin)["tier"])' <<<"${out}" 2>/dev/null || echo "no-answer:${pod}"
    done | sort -u | xargs
  }
  chat_ok() { # secret: chat until 200 (the gateway reconnects to new Stand-In pods)
    local code=000
    for _ in $(seq 1 20); do
      code="$(chat "$1")"
      [ "${code}" = "200" ] && return 0
      sleep 3
    done
    echo "ERROR: chat status ${code}" >&2
    return 1
  }
  e2e_key() { echo "e2ekey_$(python3 -c 'import secrets,string;print("".join(secrets.choice(string.ascii_letters+string.digits) for _ in range(24)))')"; }

  PB_SUM="$(checksum pinball pinball-config)"
  is_sha256 "${PB_SUM}" || { echo "ERROR: pinball pod template has no sha256 in checksum/pinball-config (got '${PB_SUM}')" >&2; exit 1; }
  TIERS="$(pinball_tiers)"
  [ "${TIERS}" = "light" ] || { echo "ERROR: default thresholds: want tier light, got '${TIERS}'" >&2; exit 1; }

  echo "(a) same inputs: nothing is restarted"
  PB="$(deploy_state pinball)"; SI="$(deploy_state stand-in)"; AGW="$(deploy_state agentgateway)"
  reinstall
  assert_untouched pinball "${PB}"
  assert_untouched stand-in "${SI}"
  assert_untouched agentgateway "${AGW}"
  echo "pinball kept its pods: $(live_pods pinball | xargs)"

  echo "(b) changed Pinball config: Pinball is rolled and serves it, the others stay"
  PB_PODS="$(live_pods pinball)"
  cat >>"${MODELS_FILE}" <<'EOF'
pinball:
  thresholds:
    standard: -5
EOF
  reinstall
  NEW_SUM="$(checksum pinball pinball-config)"
  if [ "${NEW_SUM}" = "${PB_SUM}" ] || ! is_sha256 "${NEW_SUM}"; then
    echo "ERROR: checksum/pinball-config did not follow the Pinball config: '${PB_SUM}' -> '${NEW_SUM}'" >&2
    exit 1
  fi
  assert_replaced pinball "${PB_PODS}"
  TIERS="$(pinball_tiers)"
  [ "${TIERS}" = "standard" ] || { echo "ERROR: new thresholds: want tier standard, got '${TIERS}'" >&2; exit 1; }
  assert_untouched stand-in "${SI}"
  assert_untouched agentgateway "${AGW}"
  echo "pinball rolled: checksum ${PB_SUM} -> ${NEW_SUM}, pods now: $(live_pods pinball | xargs)"

  echo "(c) changed Stand-In patterns: Stand-In is rolled and applies them, the others stay"
  PATTERNS_FILE="$(mktemp)"
  cat >"${PATTERNS_FILE}" <<'EOF'
tier_a:
  - pattern: 'gh[pousr]_[A-Za-z0-9]{20,}'
EOF
  # Adding the flag changes the pod template itself (env and volume): this
  # first roll is only the setup for the checksum test.
  SI_PODS="$(live_pods stand-in)"
  reinstall --standin-patterns-file="${PATTERNS_FILE}"
  assert_replaced stand-in "${SI_PODS}"
  SI_SUM="$(checksum stand-in stand-in-patterns)"
  is_sha256 "${SI_SUM}" || { echo "ERROR: stand-in pod template has no sha256 in checksum/stand-in-patterns (got '${SI_SUM}')" >&2; exit 1; }
  KEY="$(e2e_key)"
  chat_ok "${KEY}"
  RECEIVED="$(curl -sf "http://localhost:${STUB_PORT}/_received")"
  grep -qF "${KEY}" <<<"${RECEIVED}" || { echo "ERROR: ${KEY} was scrubbed before a pattern covered it" >&2; exit 1; }

  PB="$(deploy_state pinball)"; SI_PODS="$(live_pods stand-in)"
  echo "  - pattern: 'e2ekey_[A-Za-z0-9]{24}'" >>"${PATTERNS_FILE}"
  reinstall --standin-patterns-file="${PATTERNS_FILE}"
  NEW_SUM="$(checksum stand-in stand-in-patterns)"
  if [ "${NEW_SUM}" = "${SI_SUM}" ] || ! is_sha256 "${NEW_SUM}"; then
    echo "ERROR: checksum/stand-in-patterns did not follow the patterns file: '${SI_SUM}' -> '${NEW_SUM}'" >&2
    exit 1
  fi
  assert_replaced stand-in "${SI_PODS}"
  KEY="$(e2e_key)"
  chat_ok "${KEY}"
  RECEIVED="$(curl -sf "http://localhost:${STUB_PORT}/_received")"
  if grep -qF "${KEY}" <<<"${RECEIVED}"; then echo "ERROR: new Stand-In pods do not apply the new pattern" >&2; exit 1; fi
  grep -qF "${KEY}" /tmp/chat.out || { echo "ERROR: scrubbed key was not restored in the reply" >&2; exit 1; }
  assert_untouched pinball "${PB}"
  assert_untouched agentgateway "${AGW}"
  echo "stand-in rolled: checksum ${SI_SUM} -> ${NEW_SUM}, pods now: $(live_pods stand-in | xargs)"

  echo "==> Testing 'convergence cluster uninstall'..."
  trap - ERR
  "$BIN" cluster uninstall --namespace="${NAMESPACE}" --yes
  echo "==> In-cluster KinD test PASSED!"
else
  echo "==> No live Kubernetes cluster detected. Skipped live deployment checks (dry-run only)."
fi

echo "==> Cluster E2E test finished successfully!"
