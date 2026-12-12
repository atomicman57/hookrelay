# Lock check: one endpoint, 1 worker vs 8 workers

In `../2026-12-12-22bc1ec/`, draining a single endpoint got slower as workers
were added: medians of 4190.6/s with 1 worker and 2001.8/s with 8. This run
checks the suspected cause. When a delivery finishes, the transaction locks
the endpoint row (`LockEndpoint`, `SELECT ... FOR UPDATE`) and updates its
circuit health (`internal/engine/engine.go`). With one endpoint, every finish
waits for the same row lock.

Command, at a69a576. The code is the same as 22bc1ec; the commits in between
only add results:

    BENCH_SCENARIOS=drain BENCH_WORKER_COUNTS="1 8" BENCH_REPEATS=1 \
      BENCH_PG_DATA=... BENCH_PG_BIN=/opt/homebrew/opt/postgresql@16/bin \
      BENCH_OUT=... BENCH_LOGS=... make bench

While it ran, `pg-sampler.sh` queried `pg_stat_activity` every 2 s and wrote
`pg-samples.txt`. `waits.sh` summarised the samples inside each measured
window and wrote `waits.txt`. The windows come from `started` + 5 s warm-up to
`finished` in each JSON file.

Results:

| workers | succeeded/s | mean active sessions | samples with a `tuple` lock wait | samples with a `transactionid` lock wait |
|---|---|---|---|---|
| 1 | 4062.6 | 2.7 | 0 of 14 | 0 of 14 |
| 8 | 1990.3 | 126.5 | 14 of 14 | 14 of 14 |

With 8 workers, about 126 sessions were active at once and every sample had
sessions waiting on row locks. With 1 worker, none did. This fits a single hot
endpoint row. It does not prove that the endpoint lock is the only cost. A
profile of the finish transaction would show that.
