# ADR-0003: Postgres-only dispatch, NOTIFY optional

- Status: proposed (stub; to be completed with build step 4 and the benchmarks)

## Decision (intended)

- Postgres is the only datastore. The deliveries table is the queue (and the outbox):
  claim with `FOR UPDATE SKIP LOCKED`, enqueue in the same transaction as the message.
- Polling every ≤ 1 s is the correctness floor. `LISTEN/NOTIFY` is an optional
  accelerator (`RELAY_NOTIFY=on|off`): one NOTIFY per publish transaction, debounced by
  the listener, on a dedicated connection.

To write: the trade-offs (table bloat and vacuum on a hot table, mitigated by short
statements, fillfactor 70, aggressive autovacuum and a retention cleaner; NOTIFY's
commit-time lock under many concurrent writers, reported by Recall.ai); the measured
NOTIFY on/off result (none yet); what would change my mind (exact global per-endpoint
rate limiting across replicas, or a benchmark showing Postgres write amplification is the
bottleneck → consider Redis for that one job).
