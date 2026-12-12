# PR #16 review stress results

Measured on 2026-12-12 on one M3 Max laptop, PostgreSQL 16.13, 128 MB shared
buffers, fsync and synchronous_commit on. Eight workers with 16 slots each,
cap 8 unless stated. The harness analyzed deliveries after filling the queue.
Source was `c4f07a9`; these measurements predate the follow-up running endpoint
index. Run subdirectories contain JSON, verification counts, statement statistics,
and environment files. They are short local runs, not production capacity.

| Scenario | v0.1.0 | Old PR head da59337 | Review fixes c4f07a9 |
|---|---:|---:|---:|
| B1 wide drain, deliveries/s | 3,827.5 | 4,408.0 | 5,451.6 |
| B2 sustained 2,500/s, p50/p95/p99 ms | 5.3 / 17.6 / 46.4 | 8.0 / 435.2 / 567.2 | 3.0 / 55.7 / 289.7 |
| B2 mean claim time, ms | 0.241 | 0.680 | 0.441 |
| K 100k capped backlog, healthy deliveries/s at offered 1,000/s | not run | 237 | 1,000 |
| K healthy p99, ms | not run | 123,551.3 | 84.8 |
| K mean/max claim time, ms | not run | 15.762 / 29.5 | 0.058 / 5.0 |
| K healthy deliveries unfinished at verification | not run | 4,421 | 0 |

C1 single-endpoint drain was 4,146.7/s. C2 concurrent submission and delivery
kept pace at 2,014/s submitted and 2,015/s delivered, p50/p99 16/142 ms.
D2 healthy traffic at 400/s had p99 57.0 ms while another receiver stalled,
versus 93.7 ms baseline. The breaker tripped once at five failures, opened for
at most 60 s, and recovered 16.13 s after receiver restoration. B, C and D2
recorded zero lost deliveries and zero duplicate successes. C had zero canceled
statements and zero failed result writes. K delivered 44,999 unique healthy
webhooks with zero duplicate successes; the slow endpoint deliberately retained
its backlog. The old K run left 4,421 healthy deliveries unfinished at verification.

The cap is soft under READ COMMITTED: live, unexpired in-flight deliveries are
bounded by `cap * concurrent claimers`. Eight claimers at cap 8 can reach 64.
C1 observed 37; the wide drain observed 13 on one endpoint.

## Noisy repeats

Host load rose from about 7 to 39 across sequential runs. The cap-8 B2 repeat
(`new2-B`) sustained 2,500/s but had p95/p99 1,675.0/1,898.9 ms and wide drain
3,884.7/s. The cap-0 run had B2 p95/p99 1,342.2/1,686.0 ms and wide drain
4,040.9/s; C1 was 4,208.5/s and C2 2,734/s, p99 27 ms. All B repeats had zero
duplicate successes and zero missing successes after drain. The first review-fix
B2 run also logged 117 audit inserts taking over 200 ms. The 100k backlog
improvement is clear; stable near-capacity tail latency needs an isolated-host
repeat and a long soak.

## Follow-up index verification

On the final source with `deliveries_running_endpoint_idx`, `make check` passed
against a fresh local PostgreSQL 16 instance. The 100k backlog regression test
read 112 index entries with cap 8 and 40 with cap 0 behind an open circuit.
The benchmark measured 440,161 ns/op, including transaction begin and rollback.
`final-explain.txt` records a 0.315 ms claim over 100,000 queued capped rows,
eight live capped leases, and eight healthy endpoints. Only the eight eligible
endpoints were probed; two supplied the 16 claimed rows. This small running set
used the existing lease index. The added endpoint/lease index is not claimed as
the cause of the measured stress improvement. Timing varies with host load.

The final regression fixture seeds 100,008 rows before holding eight live leases,
so exactly 100,000 rows remain queued on the capped endpoint.
