#!/usr/bin/env bash
# Smoke test for deploy/k8s/overlays/kind on a running cluster (kind locally or
# in CI). Expects the overlay to be applied already. It:
#   1. waits for Postgres, the migrate Job, api, worker and fakereceiver;
#   2. checks /healthz and /readyz through a port-forward;
#   3. seeds a fresh tenant with a one-off `relay seed` Job and reads the key;
#   4. creates an endpoint for the in-cluster fakereceiver and trusts its secret;
#   5. publishes one message and checks a signature-verified delivery;
#   6. pod-kill: publishes a batch while fakereceiver is slow, kills a worker pod
#      mid-attempt (1s grace, so its leases are not released), and checks every
#      message is delivered after the reaper recovers the expired leases.
# Safe to re-run: every run uses a new tenant and endpoint. On failure it dumps
# pod status, events, descriptions and logs; `kind-smoke.sh diagnose` prints the
# same dump without running the test.
#
# Env: KUBE_CONTEXT (default: current context; must be a kind-* context, the
#      test deletes pods), NAMESPACE (default hookrelay), WAIT_TIMEOUT (default 180s).
set -euo pipefail

NAMESPACE=${NAMESPACE:-hookrelay}
WAIT_TIMEOUT=${WAIT_TIMEOUT:-180s}
BATCH=40

log() { printf '==> %s\n' "$*" >&2; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

context=${KUBE_CONTEXT:-$(kubectl config current-context)}
[[ $context == kind-* ]] || fail "refusing to run against context '$context': not a kind cluster"
kubectl_cmd=(kubectl --context "$context")
k() { "${kubectl_cmd[@]}" -n "$NAMESPACE" "$@"; }

forward_pids=()

dump() {
  log "diagnostics"
  "${kubectl_cmd[@]}" get pods -A -o wide || true
  k get all,networkpolicies,pdb || true
  k get events --sort-by=.lastTimestamp || true
  k describe pods || true
  for pod in $(k get pods -o name 2>/dev/null); do
    echo "--- logs $pod"
    k logs "$pod" --all-containers --tail=100 || true
    k logs "$pod" --all-containers --tail=50 --previous 2>/dev/null || true
  done
}

cleanup() {
  local status=$?
  for pid in ${forward_pids[@]+"${forward_pids[@]}"}; do kill "$pid" 2>/dev/null || true; done
  if [[ $status != 0 ]]; then dump >&2; fi
  rm -rf "$tmp"
  exit "$status"
}

if [[ ${1:-} == diagnose ]]; then
  dump
  exit 0
fi

tmp=$(mktemp -d)
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# forward TARGET PORT: port-forward TARGET:PORT to a free local port and store
# that port in $forwarded_port.
forward() {
  local out="$tmp/forward-$RANDOM" port=""
  k port-forward "$1" ":$2" >"$out" 2>&1 &
  forward_pids+=($!)
  for _ in $(seq 100); do
    port=$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*/\1/p' "$out" | head -1)
    [[ -n $port ]] && break
    sleep 0.1
  done
  [[ -n $port ]] || { cat "$out" >&2; fail "port-forward $1"; }
  forwarded_port=$port
}

# until_true SECONDS DESCRIPTION CMD...: poll CMD every second, bounded.
until_true() {
  local deadline=$((SECONDS + $1)) what=$2
  shift 2
  until "$@"; do
    ((SECONDS < deadline)) || fail "timed out after waiting for: $what"
    sleep 1
  done
}

# --fail-with-body: on an HTTP error the API's JSON error ends up in the log.
api() { curl -sS --fail-with-body --max-time 10 -H "Authorization: Bearer $api_key" -H 'Content-Type: application/json' "$@"; }

# publish N: one message; the Idempotency-Key is unique per tenant and N.
publish() {
  api -H "Idempotency-Key: $tenant-$1" -d "{\"event_type\":\"smoke.test\",\"payload\":{\"n\":$1}}" \
    "$api_url/v1/messages" | jq -er .id
}

receiver_mode() { curl -fsS --max-time 5 -X POST -d "$1" "$receiver_url/admin/mode"; }
receiver_stats() { curl -fsS --max-time 5 "$receiver_url/admin/stats"; }

# Count this endpoint's deliveries in one state (fresh endpoint, so at most
# BATCH+1 rows: a single page of 100 is enough).
count_deliveries() {
  api "$api_url/v1/deliveries?endpoint_id=$endpoint_id&state=$1&limit=100" | jq -er '.data | length'
}

all_succeeded() { [[ $(count_deliveries succeeded) == "$1" ]]; }

received_at_least() { (($(receiver_stats | jq -er .received) >= $1)); }

log "waiting for workloads in namespace $NAMESPACE (timeout $WAIT_TIMEOUT each)"
k rollout status deployment/postgres --timeout="$WAIT_TIMEOUT"
k wait --for=condition=complete job/relay-migrate --timeout="$WAIT_TIMEOUT"
for d in relay-api relay-worker fakereceiver; do
  k rollout status "deployment/$d" --timeout="$WAIT_TIMEOUT"
done

forward svc/relay-api 8080
api_url="http://127.0.0.1:$forwarded_port"
forward svc/fakereceiver 9090
receiver_url="http://127.0.0.1:$forwarded_port"

log "probes"
curl -fsS --max-time 5 "$api_url/healthz"
curl -fsS --max-time 5 "$api_url/readyz"

log "seeding a tenant with a one-off Job built from the relay-api pod template"
tenant="smoke-$(date +%s)-$RANDOM"
job="relay-seed-${tenant#smoke-}"
k get deployment relay-api -o json | jq --arg job "$job" --arg tenant "$tenant" '
  (.spec.template.metadata.labels + {"app.kubernetes.io/component": "seed"}) as $labels
  | {apiVersion: "batch/v1", kind: "Job",
     metadata: {name: $job, labels: $labels},
     spec: {backoffLimit: 0, ttlSecondsAfterFinished: 600,
            template: {metadata: {labels: $labels},
                       spec: (.spec.template.spec
                              | .restartPolicy = "Never"
                              | del(.topologySpreadConstraints)
                              | .containers |= map(.args = ["seed", "-tenant", $tenant]
                                                   | del(.ports, .livenessProbe, .readinessProbe, .lifecycle)))}}}' |
  k apply -f -
k wait --for=condition=complete "job/$job" --timeout=120s
api_key=$(k logs "job/$job" | sed -n 's/^API key (shown once): //p')
[[ -n $api_key ]] || fail "no API key in seed output"
k delete job "$job" --wait=false >/dev/null

log "creating an endpoint for the in-cluster fakereceiver"
endpoint=$(api -d "{\"url\":\"http://fakereceiver.$NAMESPACE.svc.cluster.local:9090/\"}" "$api_url/v1/endpoints")
endpoint_id=$(jq -er .id <<<"$endpoint")
curl -fsS --max-time 5 -X POST --data "$(jq -er .secret <<<"$endpoint")" "$receiver_url/admin/secret"
receiver_mode '{"mode":"ok"}'
rejected_before=$(receiver_stats | jq -er .rejected_signatures)

log "single delivery"
first=$(publish 0)
until_true 60 "message $first delivered" all_succeeded 1
receiver_stats | jq -e --arg id "$first" '.successful_deliveries[$id] >= 1' >/dev/null ||
  fail "fakereceiver has no verified delivery for $first"
echo "message $first delivered and signature-verified"

log "pod-kill: $BATCH messages, slow receiver, kill one worker mid-attempt"
receiver_mode '{"mode":"slow","delay":"6s"}'
received_before=$(receiver_stats | jq -er .received)
ids=()
for n in $(seq "$BATCH"); do ids+=("$(publish "$n")"); done
# RELAY_CONCURRENCY=4 per worker: 8 concurrent requests means both workers
# hold leases on in-flight attempts.
until_true 60 "both workers busy" received_at_least $((received_before + 8))
victim=$(k get pods -l app.kubernetes.io/component=worker -o jsonpath='{.items[0].metadata.name}')
log "deleting $victim with a 1s grace period (SIGKILL before it can release leases)"
k delete pod "$victim" --grace-period=1 --wait=false
receiver_mode '{"mode":"ok"}'
k wait --for=delete "pod/$victim" --timeout=60s
k rollout status deployment/relay-worker --timeout="$WAIT_TIMEOUT"
until_true 180 "all $((BATCH + 1)) deliveries succeeded" all_succeeded $((BATCH + 1))

[[ $(count_deliveries dead) == 0 ]] || fail "dead deliveries present"
stats=$(receiver_stats)
missing=$(jq -r --argjson ids "$(printf '%s\n' "${ids[@]}" | jq -R . | jq -s .)" \
  '[$ids[] as $id | select((.successful_deliveries[$id] // 0) < 1) | $id] | join(" ")' <<<"$stats")
[[ -z $missing ]] || fail "fakereceiver missing verified deliveries: $missing"
rejected=$(($(jq -er .rejected_signatures <<<"$stats") - rejected_before))
((rejected == 0)) || fail "$rejected rejected signatures"

recovered=0
for pod in $(k get pods -l app.kubernetes.io/component=worker -o jsonpath='{.items[*].metadata.name}'); do
  forward "pod/$pod" 8080
  n=$(curl -fsS --max-time 5 "http://127.0.0.1:$forwarded_port/metrics" |
    awk '$1 == "relay_lease_recoveries_total" {print int($2)}')
  recovered=$((recovered + ${n:-0}))
done
((recovered > 0)) || fail "relay_lease_recoveries_total is 0: the kill did not exercise lease recovery"

echo "PASS: $((BATCH + 1)) messages delivered and signature-verified (0 rejected, 0 dead);" \
  "worker $victim killed mid-attempt; $recovered expired lease(s) recovered by the reaper"
