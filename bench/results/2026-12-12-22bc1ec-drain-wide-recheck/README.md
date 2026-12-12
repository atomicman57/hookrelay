# Drain-wide recheck at 22bc1ec

The full run in `../2026-12-12-22bc1ec/` had two slow drain-wide repeats:
357.3/s (1 worker, repeat 2) and 378.8/s (4 workers, repeat 3). The other
repeats of those configurations ran at 3329.1 to 5740.4/s. The relay and
Postgres logs from those repeats have no errors. The relay ran at
`RELAY_LOG_LEVEL=warn` and the worker logs are empty.

These two reruns try to reproduce the slow repeats. They use the same binaries
and the same settings. Only the scenario list, worker counts and repeat count
were changed.

| run | command (plus `BENCH_PG_DATA`, `BENCH_PG_BIN`, `BENCH_OUT`, `BENCH_LOGS`) | result |
|---|---|---|
| run-a | `BENCH_SCENARIOS=drain-wide BENCH_WORKER_COUNTS="1" BENCH_REPEATS=5 make bench` | 1 worker: 3998.3 to 4120.1/s, see `run-a/summary.md` |
| run-b | `BENCH_SCENARIOS=drain-wide BENCH_WORKER_COUNTS="1 4" BENCH_REPEATS=3 make bench` | 1 worker: 4028.6 to 4082.2/s; 4 workers: 5392.8 to 7197.9/s, see `run-b/summary.md` |

None of the 11 rerun repeats was slow, so the cause of the two slow repeats is
still unknown. They stay in the main results and their medians.

`environment.txt` in both reruns says `worktree_clean: no`. The only change in
the worktree was the then-uncommitted `../2026-12-12-22bc1ec/` results
directory. The code was commit 22bc1ec.

For run-b, `pg-sampler.sh` sampled every 2 s into `pg-samples.txt`:

- `deliveries` last autoanalyze, live rows and rows modified since analyze.
- The number of active sessions and their wait events.

No sampler ran during the slow repeats, so there is nothing to compare with.
