# ADR-0005: Benchmark results and the limits of Postgres-only dispatch

Status: accepted for the local implementation.

## Context

ADR-0003 chose Postgres as the only datastore and broker. It deferred two
questions until there was evidence: where the ceiling is, and when another
datastore or partitioning would be justified. `make bench` now produces that
evidence, from compiled binaries and a real Postgres. This ADR uses only the
committed results in `bench/results/`. Every figure below is copied from:

- the full run [`2026-12-12-22bc1ec`](../../bench/results/2026-12-12-22bc1ec/summary.md);
- the [drain-wide recheck](../../bench/results/2026-12-12-22bc1ec-drain-wide-recheck/README.md);
- the [lock check](../../bench/results/2026-12-12-a69a576-lock-check/README.md).

The environment and method are in
[`bench/results/README.md`](../../bench/results/README.md). Everything ran on one Apple M3 Max laptop:
Postgres 16.13 with default memory settings, `fsync` and `synchronous_commit`
on, and the relay, workers, receiver and load generator all on the same
machine. The numbers show how the design behaves on that machine. They do
not size production.

What was measured:

- **Ingest.** `POST /v1/messages` accepted 10284.2 messages/s from 32 clients,
  with p99 6.0 ms and no errors. Each message is committed with its delivery
  row in one transaction.
- **Delivery throughput, many endpoints.** Draining a backlog spread over 16
  endpoints ran at medians of 3329.1, 5199.0, 5593.2 and 4223.7 deliveries/s
  for 1, 2, 4 and 8 worker processes (16 slots each). Adding workers helped
  up to 2 to 4 processes and hurt at 8. All processes share one Postgres on
  the same CPUs.
- **Delivery throughput, one endpoint.** Draining one endpoint got slower as
  workers were added: medians of 4190.6, 4005.0, 2670.7 and 2001.8/s for 1,
  2, 4 and 8 workers. The lock check reproduced this (4062.6/s with 1 worker,
  1990.3/s with 8). With 8 workers, every `pg_stat_activity` sample showed
  sessions waiting on `tuple` and `transactionid` row locks, with a mean of
  126.5 active sessions. With 1 worker, no sample showed a lock wait. The
  finish transaction takes `SELECT ... FOR UPDATE` on the endpoint row to
  update circuit health (`LockEndpoint`, then `UpdateEndpointHealth` in
  `internal/engine/engine.go`). So every delivery to the same endpoint
  queues on one row.
- **Latency.** At 500 msg/s over 16 endpoints, end-to-end p99 was 82.8 to
  90.4 ms for every worker count. At 2000 msg/s, 2 and 4 workers kept p99
  at 76.5 and 69.7 ms. One worker fell behind (p50 6137.6 ms). Eight workers
  had a tail that has not been explained (p95 2676.5 ms).
- **NOTIFY.** With one worker, NOTIFY cut end-to-end p50 from about 480 ms to
  43.4 to 53.1 ms. Without it, p99 was about 940 to 950 ms, which is the 1 s
  poll interval. With it, p99 was 98.5 to 112.1 ms, close to the
  100 ms notification debounce (`NotifyDebounce`).
- **Crash recovery.** After SIGKILL of one of two workers, all 6 deliveries
  it held succeeded on the other worker after 30.1 s. That fits the 30 s lease
  (2 × the 15 s attempt timeout) plus up to one 10 s reaper interval. No message was
  lost and no row stayed running.
- **Table churn.** Every update of `deliveries` in the drains was a non-HOT
  update. For example, `drain-1-r1.json` shows `n_tup_upd` 303359 and
  `n_tup_hot_upd` 0. The claim and lease indexes include `run_at`,
  `lease_expires_at` and the `state` predicate, and every state change
  touches them. So the table's `fillfactor = 70` does not produce HOT
  updates. The endpoint row updates were almost all HOT (151035 of 151039).
- **Unexplained.** Two of 24 drain repeats ran at 357.3 and 378.8/s, against
  3329.1 to 5740.4/s for their siblings. 11 reruns did not reproduce them. They
  are kept in the results and stated here, not treated as capacity.

## Decision

Keep Postgres as the only datastore and broker. Neither Redis nor table
partitioning is justified by these measurements:

- On this laptop, one Postgres sustained about 4,000 to 5,700 deliveries/s
  across many endpoints and about 10,000 ingested messages/s, with all
  components sharing the machine. That is far above what a single-node
  webhook relay is designed for here. No measured bottleneck was something a
  separate queue would remove. The one contention point found is a row lock
  inside HookRelay's own finish transaction, and the queue would still need
  that transaction.
- Record the per-endpoint lock as the known ceiling for one hot endpoint:
  about 4,000 deliveries/s with 1 to 2 workers on this machine, falling as
  workers are added. Do not change the finish transaction in this release.
  The circuit-health update is what makes the breaker correct across
  workers, and the measured ceiling is far above what one receiver usually
  accepts.
- Recommend 2 to 4 worker processes per Postgres as the measured sweet spot
  on this hardware. Keep `RELAY_NOTIFY=on` as the default for latency. Treat
  polling as the fallback that keeps correctness, as ADR-0003 intended.

## Alternatives

- **Add Redis (or another broker) for claims.** It would replace
  `FOR UPDATE SKIP LOCKED` claims, which were not shown to be a bottleneck.
  It would also bring back the dual write that ADR-0003 avoided. The
  endpoint row lock would remain, because circuit health still has to be
  updated atomically with the delivery result.
- **Partition `deliveries`** by time or by state, to keep the hot set small
  and make retention a partition drop. The runs lasted under 2 minutes each
  and never reached steady-state bloat, so they give no evidence for or
  against it.
- **Batch or shard circuit-health updates.** Examples: update health only
  on outcome changes, or aggregate per worker and flush every few hundred
  milliseconds. Either would remove the single-endpoint lock queue. It
  would weaken the breaker's view across workers, and the lock check shows
  the cost only appears with several workers on one endpoint. It is
  deferred until such a workload is real.
- **Publish the numbers without the anomalies.** That was rejected. The two
  slow repeats and the 8-worker tail are reported as unexplained.

## Consequences

- The README and `bench/results/README.md` can state measured limits. They
  also state the conditions: one laptop, a co-located Postgres, short runs.
- A tenant with one very busy endpoint is limited by that endpoint's row
  lock. Adding workers will not raise that endpoint's throughput and can
  lower it. Operators should scale workers for endpoint count, not for one
  endpoint's volume.
- `fillfactor = 70` on `deliveries` was meant to make room for HOT updates,
  and the runs show it gives none. Removing it, or changing the indexes so
  state changes can be HOT, is a follow-up. It needs its own measurement,
  because it changes storage for every row.
- ADR-0003's open item, "No on/off throughput comparison has been measured",
  is now answered for latency: NOTIFY removes about 430 ms of median delay
  at one worker.
- There is still no long soak run. Autovacuum and bloat under hours of
  steady load are unmeasured.

## What would change my mind

- **Redis or another broker:** a steady-state profile where the claim query
  itself, not the finish transaction or the receiver, limits throughput.
  For example, `ClaimDeliveries` dominating Postgres CPU or showing lock
  waits at a delivery rate the product needs. A measured need for
  sub-millisecond fan-out that NOTIFY's debounce cannot meet would also
  count.
- **Partitioning:** a soak run where `deliveries` bloat or autovacuum lag
  grows without bound at the target rate. Retention deletes taking long
  enough to interfere with claims would also count.
- **Changing the finish transaction:** a real workload with one endpoint
  that needs more than the single-endpoint ceiling, or production lock
  waits on endpoint rows.
- **Different conclusions overall:** results from separate machines, with
  network latency and tuned Postgres memory, that differ materially from
  these. A reproduction of the slow drain repeats that points to a defect
  would also count.

## Update (v0.2.0)

A live stress test of v0.1.0 confirmed the endpoint-row lock as the single-endpoint
ceiling and found it worse under concurrent submission: delivery inserts take
`FOR KEY SHARE` on the endpoint row through the foreign key, which conflicts with
`FOR UPDATE`. One endpoint fell to 21 to 42 deliveries/s while messages were submitted to
it, and timed-out result writes caused about 1,300 to 1,500 duplicate redeliveries.
v0.2.0 changes the finish transaction, as this ADR said a real workload would justify:

- A success on a healthy endpoint no longer locks or writes the endpoint row. Failures
  still serialize on it, now with `FOR NO KEY UPDATE`, so the breaker stays exact across
  workers.
- Failures that land while the circuit is already open no longer advance it.
- `RELAY_MAX_INFLIGHT_PER_ENDPOINT` defaults to 8, with `0` for unlimited.
  Under READ COMMITTED, claimers see independent snapshots, giving a bound of
  `cap * concurrent claimers` live, unexpired deliveries per endpoint. Eight
  concurrent claimers at cap 8 can reach 64; the review run observed 37.
- Migration `0003` replaces the global queued `run_at` index with a partial
  `(endpoint_id, run_at)` index, and adds a partial
  `(endpoint_id, lease_expires_at)` index for running counts. Claims exclude capped
  endpoints before reading their queued backlog. The lease index remains for
  the reaper. Each claim still probes eligible endpoints, so a ready-endpoint
  set could help when many endpoints are idle.
- The [review stress results](../../bench/results/2026-12-12-c4f07a9-review/README.md)
  measured `c4f07a9` before the running endpoint index was added. With a 100k capped
  backlog, healthy delivery improved from 237/s at p99 123.6 s on `da59337` to
  1,000/s at p99 84.8 ms. Mean claim time fell from 15.762 to 0.058 ms.
  At 2,500/s, the first cap-8 run improved p95/p99 from 435.2/567.2 to
  55.7/289.7 ms; v0.1.0 was 17.6/46.4 ms. A later cap-8 repeat reached p99
  1,898.9 ms, and cap 0 reached 1,686.0 ms as host load rose. Stable tail latency
  is unproven. Wide drain was 5,451.6/s in the first run and 3,884.7/s on repeat.
- C2 concurrent hot-endpoint submission kept pace at about 2,015 deliveries/s
  with zero duplicates or loss. D2 healthy p99 was 57.0 ms, with one breaker
  trip and recovery 16.13 s after receiver restoration. These short runs do not
  settle steady-state bloat or production capacity.
