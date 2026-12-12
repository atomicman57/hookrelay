# ADR-0003: Postgres-only dispatch, optional notifications

Status: accepted for the local implementation.

## Context

Enqueueing and message persistence must commit together. A second broker would add
a dual-write recovery problem. Notifications can disappear on disconnect and must
not determine correctness.

## Decision

Postgres stores messages, deliveries, attempts, replay audits and circuit health.
Transactional fan-out creates deliveries and optionally sends `pg_notify` at commit.
Workers always poll at an interval no greater than one second, also waking when an
attempt frees a slot. A buffered single-element notification channel and debounce
limit notification-driven claims.

With `RELAY_NOTIFY=on`, each engine owns a dedicated `pgx.ConnectConfig` connection,
issues `LISTEN relay`, and reconnects with exponential backoff from 100 ms to 5 s.
With notifications off there is no listener or connection. Use a direct/session
connection for workers; a transaction-mode PgBouncer URL cannot support LISTEN.
Replay mutations also notify after their transaction commits.

## Alternatives

Redis or Kafka adds operational and consistency costs without measured need.
Polling alone is supported, but may add up to one polling interval of idle delay.
Transaction-pooled LISTEN cannot retain session state.

## Consequences

Claims and maintenance use short statements and bounded batches. Retention deletes
finished deliveries and then old orphan messages. Hot-table fillfactor and autovacuum
settings are configured, but no load/vacuum benchmark has established their ceiling.
NOTIFY is best effort; disconnects only remove an accelerator. A noisy tenant can
still delay others. No on/off throughput comparison has been measured.

Update: ADR-0005 records the first measurements, including NOTIFY on/off latency,
the drain ceiling and the per-endpoint lock contention.

## What would change my mind

Measured Postgres write amplification, lock contention or queue latency could justify
partitioning, fairer claims, or an additional datastore for a specific bottleneck.
Benchmark evidence must precede that change.
