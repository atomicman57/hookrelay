# Benchmark results

Every number here comes from `make bench` (or a narrower run of the same
script, listed below). It ran compiled `relay`, `fakereceiver` and `loadgen`
binaries against a real Postgres. The JSON files are the raw output of
`loadgen`. Each directory's `summary.md` was generated from that JSON by
`loadgen report`, and every number in it was computed by `loadgen`. Nothing
was typed in by hand. ADR-0005 explains what the results mean for the design
([docs/adr/0005-benchmark-results-and-limits.md](../../docs/adr/0005-benchmark-results-and-limits.md)).

These are results from one laptop. Read them as relative behaviour and as a
lower bound on what one Postgres can do. They are not a production capacity
claim.

## Directories

| directory | what it is |
|---|---|
| [`2026-12-12-22bc1ec/`](2026-12-12-22bc1ec/) | **The current results.** A full `make bench` at 22bc1ec with a clean worktree. |
| [`2026-12-12-22bc1ec-drain-wide-recheck/`](2026-12-12-22bc1ec-drain-wide-recheck/) | 11 drain-wide reruns that tried to reproduce two slow repeats. None was slow. |
| [`2026-12-12-a69a576-lock-check/`](2026-12-12-a69a576-lock-check/) | Single-endpoint drain at 1 and 8 workers, with `pg_stat_activity` sampled every 2 s. |
| [`2026-12-12-604c079/`](2026-12-12-604c079/) | Superseded first full run (see below). Kept because it was run and published in history. |

The exploratory runs made while the scenarios were being tuned are not
committed. They used 10 s windows and different load settings, so none of
their numbers appear here.

## Environment (current results)

Recorded by the script in [`environment.txt`](2026-12-12-22bc1ec/environment.txt):

- 2026-12-12, 10:18 to 10:53 UTC, commit 22bc1ec, `worktree_clean: yes`.
- Apple M3 Max with 16 logical CPUs and 48 GiB of memory (51539607552 bytes), macOS 15.6.1.
- go1.27.5 darwin/arm64. Binaries built with `CGO_ENABLED=0 -trimpath`.
- PostgreSQL 16.13 (Homebrew). A dedicated `pg_ctl` instance on 127.0.0.1:55432,
  created with `initdb --locale=C`. Its settings are the defaults except
  `max_connections=300`: `shared_buffers=128MB`, `fsync=on`,
  `synchronous_commit=on`, `work_mem=4MB`, autovacuum on.
- Postgres, the API, the workers, the receiver and the load generator all
  ran on the same machine. They competed for the same CPUs, and nothing
  crossed a real network.

Why Postgres ran from Homebrew: the job's first choice was a dedicated
container on port 55432. The local agent hook refuses container commands, so
the second choice was used, a Homebrew Postgres with its own data directory
started and stopped by `scripts/bench.sh`. No other Postgres server was used
or touched.

## Exact command

```sh
BENCH_PG_DATA=~/tmp-claude-jobs/hookrelay-release-bench-pg \
BENCH_PG_BIN=/opt/homebrew/opt/postgresql@16/bin \
BENCH_LOGS=~/tmp-claude-jobs/hookrelay-release-bench-work/bench-final2-logs \
make bench
```

The settings were the script defaults: 5 s warm-up, a 30 s measured window,
up to 3 min to wait for deliveries, 16 delivery slots per worker process
(`RELAY_CONCURRENCY`), worker counts 1, 2, 4 and 8, 3 repeats of each drain,
and 16 tenants for the wide scenarios. The relay ran with
`RELAY_LOG_LEVEL=warn` and the rate limit raised to 1,000,000/s, so
throughput was never capped by the limiter. Every other relay setting was its
default.

To run it yourself, `make bench` needs `initdb`, `pg_ctl` and `psql` on
`PATH` (or `BENCH_PG_BIN`). It can use an existing server instead with
`BENCH_ADMIN_DSN`. See the header of [`scripts/bench.sh`](../../scripts/bench.sh)
for every `BENCH_*` setting.

## Method

- **Fresh state per scenario.** Each scenario, and each drain repeat, starts
  from a dropped, re-created and migrated database, and new relay, worker
  and fakereceiver processes.
- **Warm-up excluded.** Warm-up traffic carries the Idempotency-Key prefix
  `<run>-w-` and measured traffic carries `<run>-m-`. Only measured messages
  are counted.
- **Submit**: closed loop. 32 clients `POST /v1/messages` back to back with
  no workers running. Latency is the client-side HTTP round trip.
- **Workers** and **notify**: open loop at a fixed rate, spread over the
  tenants. End-to-end time is `messages.created_at` to the successful
  `deliveries.finished_at`, both read from Postgres.
- **Drain**: 30 s of closed-loop submits with no workers fill a backlog of
  roughly 250k to 300k deliveries. Then the workers start, and after 5 s of
  warm-up the script counts deliveries that succeed in 30 s. "backlog ran
  out = false" means there was still work at the end of the window, so the
  rate was not capped by running out of work. `drain` uses 1 endpoint;
  `drain-wide` uses 16 tenants with 1 endpoint each.
- **Chaos**: 2 workers at 100 msg/s. The receiver delays every response by
  100 ms, so deliveries are in flight. `bench-worker-1` gets SIGKILL after
  20 s. `loadgen` records the rows that worker held. Recovery time is the
  last held row's `finished_at` minus the kill time.
- Percentiles are nearest rank. Across repeats, `loadgen report` gives
  min, median and max.

## Summary of the current results

All values below are copied from [`2026-12-12-22bc1ec/summary.md`](2026-12-12-22bc1ec/summary.md).

**Submit (API only)**: 10284.2 accepted/s with 32 clients. Latency p50
2.9 ms, p95 4.5 ms, p99 6.0 ms. There were no errors.

**End-to-end latency at a fixed rate, 16 tenants** (ms):

| rate | workers | p50 | p95 | p99 | max |
|---|---|---|---|---|---|
| 500/s | 1 | 42.4 | 84.4 | 90.4 | 104.8 |
| 500/s | 2 | 41.1 | 84.5 | 90.4 | 1006.0 |
| 500/s | 4 | 22.1 | 68.9 | 82.8 | 1012.5 |
| 500/s | 8 | 40.9 | 84.3 | 89.4 | 1013.2 |
| 2000/s | 1 | 6137.6 | 13126.5 | 13774.1 | 13931.5 |
| 2000/s | 2 | 15.6 | 63.6 | 76.5 | 97.3 |
| 2000/s | 4 | 13.2 | 57.9 | 69.7 | 1011.1 |
| 2000/s | 8 | 1.1 | 2676.5 | 3298.1 | 3451.7 |

At 2000/s, one worker fell behind. It still delivered every message within
the wait. The 8-worker run at 2000/s has a multi-second tail that 2 and 4
workers did not have, and it has not been investigated.

**NOTIFY on and off, 1 worker, 1 endpoint** (end-to-end ms):

| NOTIFY | rate | p50 | p95 | p99 |
|---|---|---|---|---|
| off | 20/s | 482.2 | 935.0 | 952.5 |
| off | 200/s | 476.9 | 898.9 | 939.1 |
| on | 20/s | 53.1 | 106.0 | 112.1 |
| on | 200/s | 43.4 | 91.4 | 98.5 |

**Backlog drain, succeeded deliveries/s (min / median / max of 3)**:

| workers | 1 endpoint | 16 endpoints |
|---|---|---|
| 1 | 4144.0 / 4190.6 / 4337.4 | 357.3 / 3329.1 / 4130.9 |
| 2 | 3935.7 / 4005.0 / 4043.5 | 4985.9 / 5199.0 / 5284.0 |
| 4 | 2647.9 / 2670.7 / 2695.8 | 378.8 / 5593.2 / 5740.4 |
| 8 | 1980.9 / 2001.8 / 2009.8 | 4137.4 / 4223.7 / 4310.7 |

**Chaos**: the killed worker held 6 deliveries, and all 6 later succeeded.
Recovery took 30.1 s, which matches the 30 s lease plus reaper timing. At
the end, 0 rows were still running and 0 messages lacked a successful
delivery. The maximum end-to-end time was 30296.7 ms.

## Anomalies

- **Two slow drain-wide repeats.** These were 357.3/s (1 worker, repeat 2)
  and 378.8/s (4 workers, repeat 3), about a tenth of their siblings. The
  relay and Postgres logs show no errors for those windows. 11 reruns on the
  same commit and settings were all normal, from 3998.3 to 7197.9/s (see
  [the recheck](2026-12-12-22bc1ec-drain-wide-recheck/)). The cause is
  unknown. The slow repeats stay in the results and pull down the 1- and
  4-worker minimums, and the 1-worker median.
- **Variance of the 4-worker drain-wide run.** It ran at 5392.8 to 7197.9/s
  in the recheck, against 5593.2 to 5740.4/s for its normal repeats in the
  main run. Treat differences under about 30% between configurations as
  noise on this machine.

## What was not run

- A long soak run, for example 30 minutes of steady load, to watch table
  bloat and autovacuum. Each scenario's JSON records `n_dead_tup`,
  `autovacuum_count` and table sizes at the end of its window. No scenario
  ran long enough to show steady-state vacuum behaviour.
- Anything on separate machines or with network latency between the relay
  and Postgres.
- Receivers that fail, beyond the chaos run's slow receiver. Retry storms
  and circuit-breaker behaviour under load were not measured.
- `fakereceiver` stdout was discarded during the runs. Only stderr was kept,
  and it was empty.

## Superseded run: 2026-12-12-604c079

The first full run found three flaws in the script. All three were fixed
in ab79d24 before the current results were taken:

1. `worktree_clean` was computed after the results directory was created,
   so it always said `no`.
2. The 20 s backlog fill was too small for 4 workers on 16 endpoints. All three 4-worker
   repeats show `backlog ran out = true`, so their rates are capped by the
   backlog and are not capacity.
3. The chaos load (200 msg/s with a 100 ms receiver delay) was more than two
   workers could carry once one was killed. The run measured overload
   (p50 4949.4 ms), not recovery. The current run uses 100 msg/s, which is
   below one worker's 160/s capacity at that delay.

Its numbers are kept for the record. Do not cite them.
