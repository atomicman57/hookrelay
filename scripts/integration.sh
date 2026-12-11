#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
export COMPOSE_PROJECT_NAME="hookrelay-test-$$-$(date +%s)"
export VERSION="$COMPOSE_PROJECT_NAME"
export RELAY_POSTGRES_PORT=0 RELAY_API_PORT=0 RELAY_RECEIVER_PORT=0
export RELAY_CONCURRENCY=2
export RELAY_ATTEMPT_TIMEOUT=3s RELAY_SOFT_STOP=1s RELAY_REAP_EVERY=200ms RELAY_POLL_INTERVAL=50ms
export RELAY_RETRY_SCHEDULE=0s,200ms,200ms,200ms,200ms,200ms,200ms,200ms
export RELAY_RATE_LIMIT_RPS=1000 RELAY_RATE_LIMIT_BURST=1000
compose=(docker compose -f deploy/compose.yaml)
cleanup() {
  status=$?
  if [[ $status != 0 ]]; then "${compose[@]}" logs --tail=80 relay worker fakereceiver >&2; fi
  "${compose[@]}" down -v --remove-orphans >/dev/null
  docker image rm "hookrelay:$VERSION" >/dev/null 2>&1 || true
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
"${compose[@]}" build migrate
"${compose[@]}" pull --quiet postgres
"${compose[@]}" up -d --pull never --wait --wait-timeout 120
port() { "${compose[@]}" port "$1" "$2" | head -1 | sed 's/.*://'; }
export HOOKRELAY_E2E_API="http://127.0.0.1:$(port relay 8080)"
export HOOKRELAY_E2E_RECEIVER="http://127.0.0.1:$(port fakereceiver 9090)"
export HOOKRELAY_E2E_DSN="postgres://relay:relay-local-dev@127.0.0.1:$(port postgres 5432)/relay?sslmode=disable"
case "${1:-e2e}" in
  e2e) go test -tags=e2e -count=1 -v ./integration -run '^TestE2E$' ;;
  chaos) go test -tags=e2e -count=1 -v ./integration -run '^TestChaos$' ;;
  *) echo 'usage: integration.sh e2e|chaos' >&2; exit 2 ;;
esac
