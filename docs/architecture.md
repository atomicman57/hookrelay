# Architecture

HookRelay delivers signed webhooks on behalf of tenants. One binary, two roles
(`api`, `worker`), one datastore (Postgres).

```
 clients ──REST──▶ relay (api role) ──tx: INSERT message + N deliveries (+ pg_notify)──▶ PostgreSQL
                                                                                           ▲  │ NOTIFY (hint)
                 relay (worker role) ◀── LISTEN (best-effort) + poll every ≤1s ────────────┘  │
                    │ 1. claim batch (SKIP LOCKED, lease 30 s, attempt+1)   ── short tx ──────┘
                    │ 2. HTTP POST (15 s timeout, signed, SSRF-safe)         ── NO tx open
                    │ 3. record attempt + set next state + endpoint health   ── short tx, fenced by attempt
                    │ background loops (every replica, all SKIP LOCKED): reaper (expired leases), cleaner (retention)
                    └─ OTLP traces → Jaeger · /metrics → Prometheus → Grafana
```

## Domain

tenant → endpoint (URL, sealed signing secrets, event-type filter, circuit state) →
message (event type, JSON payload, idempotency key) → **delivery** (one message to one
endpoint; the unit of work) → attempts.

A delivery has five states: `queued`, `running`, `succeeded`, `dead`, `cancelled`.
"Scheduled" and "retrying" are just `queued` with a future `run_at`; the attempt counter
carries the rest.

## Write path (implemented)

`POST /v1/messages` runs one transaction (`store.Publish`): insert the message
(`ON CONFLICT (tenant_id, idempotency_key) DO NOTHING`), on conflict compare
`request_hash` (same → return the original with 200, different → 409), otherwise insert
one delivery per enabled endpoint whose filter matches and `pg_notify('relay','')`.
NOTIFY is only delivered if the transaction commits, which is the whole transactional
enqueue story: no outbox, no second store.

## Delivery path

- **Claim** is one statement (`ClaimDeliveries`) that walks endpoints, not the whole
  queue. It drops disabled endpoints, open circuits and endpoints at their in-flight cap
  first, so their queued rows are never read. Then it probes each remaining endpoint's
  oldest due row: one index-only probe on
  `deliveries_queued_idx (endpoint_id, run_at) WHERE state='queued'`. Endpoints are served
  oldest due row first. Each gets up to its headroom, locked with `FOR UPDATE OF d SKIP
  LOCKED`. The outer `LIMIT` stops as soon as the batch is full, so only returned rows are
  locked. The claimed rows are set to `state=running`, `attempt=attempt+1`, `locked_by` and
  `lease_expires_at = now() + lease`. A claim costs one probe per enabled endpoint, about
  1 µs per idle endpoint (2 ms with 2,000 endpoints). A large backlog on a skipped
  endpoint costs nothing (ADR-0005).
- **Per-endpoint in-flight cap** (`RELAY_MAX_INFLIGHT_PER_ENDPOINT`, default 8, 0 =
  unlimited): the claim counts `running` rows with a live lease per endpoint
  (`deliveries_lease_idx`). Expired leases waiting for the reaper do not count. An
  endpoint below the cap gets only its remaining headroom. The cap is soft. Under READ
  COMMITTED each claim counts running rows from its own snapshot, so `W` claims running
  at the same moment can each fill the same headroom. The bound is `cap × W` running
  deliveries for one endpoint, where `W` is the number of worker processes claiming at
  once (each worker runs one claim loop).
- **No transaction is open during the HTTP call.** Long transactions are the main way a
  Postgres queue table bloats.
- **Finish is fenced** by the attempt number: `WHERE id=$1 AND attempt=$2 AND state='running'`.
  Zero rows means the lease was lost; the result is discarded. The result write has its
  own 10 s budget derived from the worker context, not the attempt deadline, so a
  delivery that succeeded at the edge of the attempt timeout is still recorded.
- **Lease = 2 × attempt timeout** (30 s). No heartbeat: a visibility timeout plus a reaper,
  like Faktory's `reserve_for` or River's timeout + rescuer (ADR-0002).
- **Reaper** (every replica, `SKIP LOCKED`, batches of 100) requeues expired leases or
  kills them at max budget use (`attempt-budget_base`). No leader election: each loop is one idempotent statement.
- **Shutdown**: stop claiming, wait `SoftStop` (20 s), cancel in-flight attempts, then
  `ReleaseRunning` with `attempt-1` for unrecorded abandoned claims under a bounded
  `context.WithoutCancel` context. Handlers must honour cancellation.

## Sending (implemented)

`internal/webhook.Sender` builds `{"type","timestamp","data"}`, signs it
(`webhook-id` = message id, stable across retries; `webhook-timestamp`;
`webhook-signature: v1,<base64>` per active secret, space-separated), and posts it with a
client that resolves DNS normally but rejects forbidden IPs **at dial time** (defeats DNS
rebinding), refuses redirects and proxies, and retains at most 1 KB of the response, with a bounded extra 4 KB drain.

Status policy (ADR-0004): 2xx success; 410 permanent and disables the endpoint;
429/502/503/504 retry honouring `Retry-After` (capped); everything else, including 3xx
and other 4xx, retries.

## Circuit breaker

State lives on the endpoint row (`consecutive_failures`, `circuit_open_until`,
`first_failure_at`) so every worker sees it and the claim query can skip open circuits.
Five consecutive failures open it for 1 minute, doubling to a 1 hour cap; the first
claim batch after the cooldown probes the endpoint. Failures that land while the circuit
is already open come from attempts claimed before it opened and are ignored, so a burst
of in-flight timeouts trips it once instead of jumping to the cap. `engine.NextCircuit`
is the pure transition function.

A success on a healthy endpoint does not touch the endpoint row (a conditional
`UPDATE ... WHERE <not healthy>` matches nothing and takes no lock), so completions for
one hot endpoint do not queue on a row lock. Failures still serialize on the row with
`FOR NO KEY UPDATE`, which does not conflict with the `FOR KEY SHARE` locks that
delivery inserts take through the `endpoint_id` foreign key.

## Observability

Logs are JSON (`slog`) with `trace_id`/`span_id`. HTTP server and client spans come from
`otelhttp`; the submit trace context is stored on each delivery and each attempt span links
to that submit context. Eight Prometheus metrics (see `internal/telemetry`), three
alerts (`observability/alerts.yml`), one dashboard.

## Known limitations

- A noisy tenant can delay others (FIFO on `run_at`).
- The API rate limit is per replica, so the effective limit is N × the configured one.
- `LISTEN` needs a dedicated, non-transaction-pooled connection (no PgBouncer
  transaction mode for workers).

Manual replay preserves the fencing token, sets `budget_base=attempt` and inserts
an audit row atomically. Completion, attempt audit and health updates share a short
transaction, with endpoint health serialized under a row lock. Rotation archives
previous current keys for 24 hours; attempts load only unexpired archived keys.
