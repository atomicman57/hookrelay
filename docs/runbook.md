# Runbook

These procedures target the local implementation. No production deployment or
capacity claim has been made. Use the intended tenant's bearer key for API calls.

## Queue stalled

Check `/readyz`, worker logs, `relay_queue_depth`, `relay_oldest_queued_age_seconds`
and `relay_circuit_open_endpoints`. Draining returns 503 readiness. Open circuits
and disabled endpoints intentionally leave deliveries queued. Inspect due rows:

```sql
SELECT id, endpoint_id, state, attempt, budget_base, run_at, locked_by, lease_expires_at
FROM deliveries WHERE state IN ('queued','running') ORDER BY run_at LIMIT 50;
SELECT id, disabled_at, consecutive_failures, circuit_open_until FROM endpoints
WHERE disabled_at IS NOT NULL OR circuit_open_until > now();
```

Polls continue when the notification connection fails. Use a direct/session database
connection for workers, rather than transaction-pooled LISTEN. Maintenance errors are
logged without request data; check database connectivity and lock contention.

## Dead deliveries and receiver recovery

List `GET /v1/deliveries?state=dead&limit=100`; optionally filter `endpoint_id`.
Use `next_cursor` for later pages. After fixing the receiver, POST
`/v1/endpoints/{id}/recover?since=2026-12-11T00:00:00Z`, URL-encoding the timestamp.
This re-enables the endpoint, clears circuit health and requeues dead deliveries
finished at or after `since`. The 202 response contains `requeued`; repetition
returns zero if there are no new dead rows.

For one dead row, POST `/v1/deliveries/{id}/retry`. It returns 202 with the queued
delivery, or 409 when not dead. It does not enable the endpoint or clear its circuit.
Both paths preserve attempt history, grant a fresh budget and audit replays.
Cross-tenant IDs return 404.

## Keys and endpoint controls

PATCH `/v1/endpoints/{id}` with `{"disabled":true}` or `{"disabled":false}`.
Disabling stops future claims; calls already in flight can finish. Queued deliveries
remain available when enabled. PATCH `{"rotate_secret":true}` returns the new
`secret` once. Install it in the receiver; old keys keep signing until their own
24-hour expiry. At 16 active keys further rotation returns 409 until a key
expires. GET never returns keys. Protect the returned value and never log it.

## Shutdown and crashed workers

Send SIGTERM and allow at least `RELAY_SOFT_STOP` plus 10 seconds before SIGKILL.
Claiming stops, existing attempts get the drain window, then cancellation abandons
unfinished claims and release returns them without consuming budget. A clean Run
returns nil. Custom handlers must respect their contexts.

Lease-recovery spikes indicate crashes, OOMs or attempts exceeding their lease.
Reaping runs on every worker. Crash recovery consumes budget; receiver duplicates
are expected. `make chaos` verifies kill-9 recovery on a fresh isolated local stack
and reports measured recovery time for that run.

## Storage and migrations

Run `relay migrate up` before starting workers; Compose does so automatically.
Migration 0002 adds replay budgets, replay audits and expiring rotation history.
Its down migration drops those records. Stop writers and take a backup before
schema rollback. `relay migrate down` rolls back all migrations and destroys data.

`RELAY_RETAIN_SUCCEEDED` defaults to 24h and `RELAY_RETAIN_DEAD` to 336h. The cleaner
uses batches of 1000, deletes dependent audit rows with deliveries, then removes
orphan messages older than the longer retention. Once an orphan message is deleted,
its idempotency key can create a new message. There is no indefinite deduplication
promise. Receiver response snippets in attempt audits are bounded and signing
material is redacted, but may still contain receiver data. Restrict database access and never
copy them into logs. Watch `pg_stat_user_tables` dead tuples, autovacuum times
and long-running transactions before changing vacuum settings. No load-based tuning is claimed.

## Local verification

`make check`, `make e2e`, and `make chaos` exercise the implementation. E2E and chaos
create separate projects/random ports and remove their containers and volumes on
exit. To inspect a normal demo use `make ps` and `make logs`; `make down` deletes
that demo project's volume. Never use it against someone else's stack.
