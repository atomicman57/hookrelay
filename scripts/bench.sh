#!/usr/bin/env bash
# make bench: run the benchmark scenarios against compiled binaries and a
# dedicated local Postgres, and write raw results to bench/results/<date>-<commit>/.
#
# Postgres: by default this script creates (initdb, first run only) and starts
# its own server with pg_ctl on BENCH_PG_PORT, data in BENCH_PG_DATA, and stops
# it on exit. It needs initdb, pg_ctl and psql on PATH or in BENCH_PG_BIN.
# To use an existing server instead, set BENCH_ADMIN_DSN to a superuser DSN
# for its `postgres` database; the script creates and drops hookrelay_bench.
#
# Every scenario starts from a freshly created, migrated database and fresh
# relay, worker and fakereceiver processes. See bench/results/README.md.
set -euo pipefail
cd "$(dirname "$0")/.."

# --- settings -----------------------------------------------------------------
WARMUP=${BENCH_WARMUP:-5s}                     # excluded from every statistic
DURATION=${BENCH_DURATION:-30s}                # measured window per scenario
WAIT=${BENCH_WAIT:-3m}                         # max wait for deliveries after the load
WORKER_CONCURRENCY=${BENCH_WORKER_CONCURRENCY:-16} # RELAY_CONCURRENCY per worker process
WORKER_COUNTS=${BENCH_WORKER_COUNTS:-"1 2 4 8"}
SUBMIT_CONCURRENCY=${BENCH_SUBMIT_CONCURRENCY:-32} # closed-loop HTTP clients
RATE_CONCURRENCY=${BENCH_RATE_CONCURRENCY:-64} # HTTP clients available to fixed-rate runs
E2E_RATES=${BENCH_E2E_RATES:-"500 2000"}       # msg/s for the worker sweep
NOTIFY_RATES=${BENCH_NOTIFY_RATES:-"20 200"}   # msg/s, 1 worker, NOTIFY on and off
FILL=${BENCH_FILL:-30s}                        # closed-loop backlog fill before a drain
REPEATS=${BENCH_REPEATS:-3}                    # runs of each drain configuration
WIDE_TENANTS=${BENCH_WIDE_TENANTS:-16}         # tenants (1 endpoint each): worker sweep and drain-wide
CHAOS_RATE=${BENCH_CHAOS_RATE:-100}            # below one worker's capacity at CHAOS_DELAY (16 slots / 100ms = 160/s)
CHAOS_DELAY=${BENCH_CHAOS_DELAY:-100ms}        # receiver delay, so deliveries are in flight at the kill
CHAOS_DURATION=${BENCH_CHAOS_DURATION:-60s}
CHAOS_KILL_AFTER=${BENCH_CHAOS_KILL_AFTER:-20s}
SCENARIOS=${BENCH_SCENARIOS:-"submit workers drain drain-wide notify chaos"}

PG_PORT=${BENCH_PG_PORT:-55432}
PG_DATA=${BENCH_PG_DATA:-${TMPDIR:-/tmp}/hookrelay-bench-pg}
PG_BIN=${BENCH_PG_BIN:-}
API_PORT=${BENCH_API_PORT:-18080}
RECEIVER_PORT=${BENCH_RECEIVER_PORT:-19090}
WORKER_PORT_BASE=${BENCH_WORKER_PORT_BASE:-18100}
OUT=${BENCH_OUT:-bench/results/$(date -u +%Y-%m-%d)-$(git rev-parse --short HEAD)}
LOGS=${BENCH_LOGS:-${TMPDIR:-/tmp}/hookrelay-bench-logs}

API="http://127.0.0.1:$API_PORT"
RECEIVER="http://127.0.0.1:$RECEIVER_PORT"
DB=hookrelay_bench

pg() { if [[ -n "$PG_BIN" ]]; then "$PG_BIN/$1" "${@:2}"; else "$@"; fi; }
log() { printf '%s %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
die() { log "error: $*"; exit 1; }
port_free() { ! (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }

# --- processes ----------------------------------------------------------------
pids=()
started_pg=0
stop_processes() {
  local pid
  for pid in "${pids[@]+"${pids[@]}"}"; do kill -TERM "$pid" 2>/dev/null || true; done
  for pid in "${pids[@]+"${pids[@]}"}"; do wait "$pid" 2>/dev/null || true; done
  pids=()
}
cleanup() {
  local status=$?
  stop_processes
  if [[ $started_pg == 1 ]]; then pg pg_ctl -D "$PG_DATA" -m fast -w stop >/dev/null || true; fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

wait_ready() { # url
  local i
  for i in $(seq 1 100); do
    if curl -fsS -o /dev/null "$1" 2>/dev/null; then return 0; fi
    sleep 0.1
  done
  die "$1 not ready after 10s (logs in $LOGS)"
}

relay_env=()
start_receiver() {
  bin/fakereceiver -addr "127.0.0.1:$RECEIVER_PORT" >/dev/null 2>>"$LOGS/receiver.err" &
  pids+=($!)
  wait_ready "$RECEIVER/healthz"
}
start_api() { # notify
  env "${relay_env[@]}" RELAY_NOTIFY="$1" RELAY_HTTP_ADDR="127.0.0.1:$API_PORT" \
    bin/relay serve -roles api >>"$LOGS/api.log" 2>&1 &
  pids+=($!)
  wait_ready "$API/readyz"
}
worker_pids=()
start_workers() { # count notify
  local i
  worker_pids=()
  for i in $(seq 1 "$1"); do
    env "${relay_env[@]}" RELAY_NOTIFY="$2" RELAY_WORKER_ID="bench-worker-$i" RELAY_CONCURRENCY="$WORKER_CONCURRENCY" \
      RELAY_HTTP_ADDR="127.0.0.1:$((WORKER_PORT_BASE + i))" bin/relay serve -roles worker >>"$LOGS/worker-$i.log" 2>&1 &
    pids+=($!)
    worker_pids+=($!)
  done
  for i in $(seq 1 "$1"); do wait_ready "http://127.0.0.1:$((WORKER_PORT_BASE + i))/readyz"; done
}

# --- database -----------------------------------------------------------------
start_postgres() {
  if [[ -n "${BENCH_ADMIN_DSN:-}" ]]; then
    ADMIN_DSN=$BENCH_ADMIN_DSN
  else
    if [[ ! -f "$PG_DATA/PG_VERSION" ]]; then
      log "initdb $PG_DATA"
      pg initdb -D "$PG_DATA" -U bench --auth=trust -E UTF8 --locale=C >/dev/null
    fi
    port_free "$PG_PORT" || die "port $PG_PORT is in use; set BENCH_PG_PORT"
    # LC_ALL: on macOS the postmaster refuses to start without a valid locale.
    LC_ALL=C pg pg_ctl -D "$PG_DATA" -l "$PG_DATA/server.log" -w start \
      -o "-p $PG_PORT -k $PG_DATA -c listen_addresses=127.0.0.1 -c max_connections=300" >/dev/null
    started_pg=1
    ADMIN_DSN="postgres://bench@127.0.0.1:$PG_PORT/postgres?sslmode=disable"
  fi
  DSN=$(sed -E "s#/postgres(\?|$)#/$DB\1#" <<<"$ADMIN_DSN")
  [[ "$DSN" != "$ADMIN_DSN" ]] || die "BENCH_ADMIN_DSN must name the postgres database"
}
psql_admin() { pg psql "$ADMIN_DSN" -v ON_ERROR_STOP=1 -qAt "$@"; }

tenant_keys=""
fresh_stack() { # workers notify tenants endpoints_per_tenant
  stop_processes
  psql_admin -c "DROP DATABASE IF EXISTS $DB WITH (FORCE)" -c "CREATE DATABASE $DB" >/dev/null
  RELAY_DATABASE_URL=$DSN bin/relay migrate up >/dev/null
  local keys=() i
  for i in $(seq 1 "$3"); do
    keys+=("$(RELAY_DATABASE_URL=$DSN bin/relay seed -tenant "bench-$i" | sed -n 's/^API key (shown once): //p')")
  done
  tenant_keys=$(IFS=,; echo "${keys[*]}")
  start_receiver
  start_api "$2"
  bin/loadgen setup -api "$API" -receiver "$RECEIVER" -keys "$tenant_keys" -endpoints "$4"
  if [[ $1 -gt 0 ]]; then start_workers "$1" "$2"; fi
}

loadgen_run() { # out-file args...
  local out=$1; shift
  bin/loadgen run -api "$API" -keys "$tenant_keys" -dsn "$DSN" -out "$OUT/$out" "$@"
  log "wrote $OUT/$out"
}

# --- scenarios ----------------------------------------------------------------
scenario_submit() {
  log "submit: API only (no workers), closed loop, $SUBMIT_CONCURRENCY clients"
  fresh_stack 0 on 1 1
  loadgen_run submit.json -scenario submit -run submit -concurrency "$SUBMIT_CONCURRENCY" \
    -warmup "$WARMUP" -duration "$DURATION" -wait 0 -meta workers=0 -meta clients="$SUBMIT_CONCURRENCY"
}

scenario_workers() {
  local rate n
  for rate in $E2E_RATES; do
    for n in $WORKER_COUNTS; do
      log "workers: $n worker(s) x $WORKER_CONCURRENCY, $rate msg/s over $WIDE_TENANTS tenants"
      fresh_stack "$n" on "$WIDE_TENANTS" 1
      loadgen_run "workers-$rate-$n.json" -scenario workers -run "workers_${rate}_$n" -rate "$rate" \
        -concurrency "$RATE_CONCURRENCY" -warmup "$WARMUP" -duration "$DURATION" -wait "$WAIT" \
        -meta rate="$rate" -meta workers="$n" -meta worker_concurrency="$WORKER_CONCURRENCY" -meta endpoints="$WIDE_TENANTS"
    done
  done
}

drain_once() { # out-file workers tenants scenario repeat
  fresh_stack 0 on "$3" 1
  log "  fill backlog for $FILL (API only)"
  bin/loadgen run -api "$API" -keys "$tenant_keys" -run fill -concurrency "$SUBMIT_CONCURRENCY" \
    -warmup 0 -duration "$FILL" -wait 0 -out "$LOGS/fill-$1"
  start_workers "$2" on
  bin/loadgen drain -dsn "$DSN" -scenario "$4" -warmup "$WARMUP" -duration "$DURATION" -out "$OUT/$1" \
    -meta workers="$2" -meta worker_concurrency="$WORKER_CONCURRENCY" -meta endpoints="$3" -meta repeat="$5"
  log "wrote $OUT/$1"
}

scenario_drain() {
  local n r
  for n in $WORKER_COUNTS; do
    for r in $(seq 1 "$REPEATS"); do
      log "drain: $n worker(s) x $WORKER_CONCURRENCY, 1 endpoint, run $r/$REPEATS"
      drain_once "drain-$n-r$r.json" "$n" 1 drain "$r"
    done
  done
}

scenario_drain_wide() {
  local n r
  for n in $WORKER_COUNTS; do
    for r in $(seq 1 "$REPEATS"); do
      log "drain-wide: $n worker(s) x $WORKER_CONCURRENCY, $WIDE_TENANTS tenants with 1 endpoint each, run $r/$REPEATS"
      drain_once "drain-wide-$n-r$r.json" "$n" "$WIDE_TENANTS" drain-wide "$r"
    done
  done
}

scenario_notify() {
  local rate mode
  for rate in $NOTIFY_RATES; do
    for mode in on off; do
      log "notify: NOTIFY $mode, 1 worker, $rate msg/s"
      fresh_stack 1 "$mode" 1 1
      loadgen_run "notify-$mode-$rate.json" -scenario notify -run "notify_${mode}_$rate" -rate "$rate" \
        -concurrency "$RATE_CONCURRENCY" -warmup "$WARMUP" -duration "$DURATION" -wait "$WAIT" \
        -meta notify="$mode" -meta rate="$rate" -meta workers=1 -meta worker_concurrency="$WORKER_CONCURRENCY"
    done
  done
}

scenario_chaos() {
  log "chaos: 2 workers, $CHAOS_RATE msg/s, receiver delay $CHAOS_DELAY, kill -9 bench-worker-1 after $CHAOS_KILL_AFTER"
  fresh_stack 2 on 1 1
  curl -fsS -X POST "$RECEIVER/admin/mode" -d "{\"mode\":\"slow\",\"delay\":\"$CHAOS_DELAY\"}"
  loadgen_run chaos.json -scenario chaos -run chaos -rate "$CHAOS_RATE" -concurrency "$RATE_CONCURRENCY" \
    -warmup "$WARMUP" -duration "$CHAOS_DURATION" -wait "$WAIT" \
    -kill-pid "${worker_pids[0]}" -kill-worker-id bench-worker-1 -kill-after "$CHAOS_KILL_AFTER" \
    -meta workers=2 -meta worker_concurrency="$WORKER_CONCURRENCY" -meta rate="$CHAOS_RATE" -meta receiver_delay="$CHAOS_DELAY" \
    -meta attempt_timeout=15s -meta lease=30s -meta reap_every=10s
}

# --- main ---------------------------------------------------------------------
for p in "$API_PORT" "$RECEIVER_PORT"; do port_free "$p" || die "port $p is in use"; done
worktree_clean=$([[ -z "$(git status --porcelain)" ]] && echo yes || echo no) # before $OUT exists
mkdir -p "$OUT" "$LOGS"
ulimit -n 4096 2>/dev/null || true

log "building bin/relay, bin/fakereceiver, bin/loadgen"
version=$(git describe --tags --always --dirty 2>/dev/null || echo dev)
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$version" -o bin/relay ./cmd/relay
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/fakereceiver ./cmd/fakereceiver
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/loadgen ./bench/loadgen

start_postgres
relay_env=(
  RELAY_DATABASE_URL="$DSN"
  RELAY_SECRETS_KEY="$(head -c 32 /dev/urandom | base64)"
  RELAY_ALLOW_INSECURE_TARGETS=true   # the receiver is on 127.0.0.1
  RELAY_LOG_LEVEL=warn                # no per-delivery info logs
  RELAY_RATE_LIMIT_RPS=1000000 RELAY_RATE_LIMIT_BURST=1000000
)

{
  echo "date_utc: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "commit: $(git rev-parse HEAD)"
  echo "relay_version: $version"
  echo "worktree_clean: $worktree_clean"
  echo "os: $(uname -srm)"
  if command -v sw_vers >/dev/null; then echo "macos: $(sw_vers -productVersion)"; fi
  if command -v sysctl >/dev/null; then
    echo "cpu: $(sysctl -n machdep.cpu.brand_string 2>/dev/null || true) ($(sysctl -n hw.ncpu 2>/dev/null || true) logical CPUs)"
    echo "memory_bytes: $(sysctl -n hw.memsize 2>/dev/null || true)"
  fi
  echo "go: $(go version)"
  echo "postgres: $(psql_admin -c 'SELECT version()')"
  echo "postgres_mode: $([[ -n "${BENCH_ADMIN_DSN:-}" ]] && echo "existing server (BENCH_ADMIN_DSN)" || echo "dedicated pg_ctl instance on 127.0.0.1:$PG_PORT")"
  for s in shared_buffers max_connections synchronous_commit fsync wal_level work_mem autovacuum autovacuum_naptime; do
    echo "postgres_$s: $(psql_admin -c "SHOW $s")"
  done
  echo "settings: warmup=$WARMUP duration=$DURATION wait=$WAIT worker_concurrency=$WORKER_CONCURRENCY worker_counts=[$WORKER_COUNTS]" \
    "submit_clients=$SUBMIT_CONCURRENCY rate_clients=$RATE_CONCURRENCY e2e_rates=[$E2E_RATES] notify_rates=[$NOTIFY_RATES] fill=$FILL repeats=$REPEATS" \
    "wide_tenants=$WIDE_TENANTS chaos_rate=$CHAOS_RATE chaos_delay=$CHAOS_DELAY chaos_duration=$CHAOS_DURATION chaos_kill_after=$CHAOS_KILL_AFTER"
  echo "relay_env: RELAY_ALLOW_INSECURE_TARGETS=true RELAY_LOG_LEVEL=warn RELAY_RATE_LIMIT_RPS=1000000 (other settings default)"
  echo "scenarios: $SCENARIOS"
} >"$OUT/environment.txt"

for s in $SCENARIOS; do
  fn="scenario_${s//-/_}"
  declare -F "$fn" >/dev/null || die "unknown scenario $s"
  "$fn"
done
stop_processes
bin/loadgen report "$OUT"/*.json >"$OUT/summary.md"
log "done: $OUT/summary.md"
