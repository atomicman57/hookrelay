### API submit (POST /v1/messages, measured window only)

| scenario | settings | target rate | concurrency | window s | accepted | errors | accepted/s | p50 ms | p95 ms | p99 ms |
|---|---|---|---|---|---|---|---|---|---|---|
| chaos | attempt_timeout=15s lease=30s rate=200 reap_every=10s receiver_delay=100ms worker_concurrency=16 workers=2 | 200/s | 64 | 60 | 12000 | 0 | 200.0 | 1.3 | 4.1 | 7.8 |
| notify | notify=off rate=20 worker_concurrency=16 workers=1 | 20/s | 64 | 30 | 600 | 0 | 20.0 | 3.1 | 11.6 | 15.5 |
| notify | notify=off rate=200 worker_concurrency=16 workers=1 | 200/s | 64 | 30 | 6000 | 0 | 200.0 | 1.4 | 4.6 | 9.9 |
| notify | notify=on rate=20 worker_concurrency=16 workers=1 | 20/s | 64 | 30 | 600 | 0 | 20.0 | 3.0 | 7.6 | 11.8 |
| notify | notify=on rate=200 worker_concurrency=16 workers=1 | 200/s | 64 | 30 | 6000 | 0 | 200.0 | 1.2 | 3.8 | 7.1 |
| submit | clients=32 workers=0 | closed loop | 32 | 30 | 348706 | 0 | 11623.5 | 2.5 | 3.8 | 5.4 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=1 | 2000/s | 64 | 30 | 59997 | 0 | 1999.9 | 0.4 | 0.8 | 1.4 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=2 | 2000/s | 64 | 30 | 60000 | 0 | 2000.0 | 0.4 | 1.5 | 2.8 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=4 | 2000/s | 64 | 30 | 59999 | 0 | 2000.0 | 0.4 | 1.0 | 2.6 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=8 | 2000/s | 64 | 30 | 60000 | 0 | 2000.0 | 0.5 | 2.6 | 9.1 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=1 | 500/s | 64 | 30 | 14999 | 0 | 500.0 | 0.8 | 1.9 | 3.2 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=2 | 500/s | 64 | 30 | 15000 | 0 | 500.0 | 0.7 | 3.5 | 6.8 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=4 | 500/s | 64 | 30 | 15000 | 0 | 500.0 | 0.8 | 2.6 | 4.4 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=8 | 500/s | 64 | 30 | 15000 | 0 | 500.0 | 0.7 | 1.6 | 3.1 |

### End-to-end delivery (message created_at to successful finished_at)

| scenario | settings | succeeded | unfinished | dead | p50 ms | p95 ms | p99 ms | max ms | succeeded/s in window |
|---|---|---|---|---|---|---|---|---|---|
| chaos | attempt_timeout=15s lease=30s rate=200 reap_every=10s receiver_delay=100ms worker_concurrency=16 workers=2 | 12000 | 0 | 0 | 4949.4 | 14162.0 | 15109.5 | 53405.0 | 163.3 |
| notify | notify=off rate=20 worker_concurrency=16 workers=1 | 600 | 0 | 0 | 490.7 | 942.4 | 952.7 | 995.0 | 20.2 |
| notify | notify=off rate=200 worker_concurrency=16 workers=1 | 6000 | 0 | 0 | 475.9 | 892.9 | 932.9 | 958.8 | 200.1 |
| notify | notify=on rate=20 worker_concurrency=16 workers=1 | 600 | 0 | 0 | 53.1 | 105.8 | 109.5 | 116.3 | 20.0 |
| notify | notify=on rate=200 worker_concurrency=16 workers=1 | 6000 | 0 | 0 | 43.4 | 91.6 | 99.1 | 999.5 | 200.0 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=1 | 60000 | 0 | 0 | 6305.0 | 13332.4 | 13974.7 | 14136.9 | 2038.8 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=2 | 60000 | 0 | 0 | 17.0 | 62.0 | 74.5 | 89.9 | 2000.6 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=4 | 60000 | 0 | 0 | 0.9 | 31.6 | 253.1 | 349.8 | 2000.2 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=8 | 60000 | 0 | 0 | 1.0 | 31.0 | 53.2 | 75.2 | 2000.0 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=1 | 15000 | 0 | 0 | 42.5 | 84.3 | 90.3 | 102.5 | 499.7 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=2 | 15000 | 0 | 0 | 40.4 | 84.4 | 90.4 | 997.9 | 500.2 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=4 | 15000 | 0 | 0 | 40.4 | 82.7 | 88.4 | 93.1 | 500.3 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=8 | 15000 | 0 | 0 | 17.8 | 60.6 | 79.2 | 987.4 | 499.6 |

### Backlog drain (deliveries/s against the fakereceiver)

| scenario | settings | window s | backlog at start | backlog at end | succeeded | succeeded/s | backlog ran out |
|---|---|---|---|---|---|---|---|
| drain | endpoints=1 repeat=1 worker_concurrency=16 workers=1 | 30.0 | 183603 | 58485 | 125118 | 4167.2 | false |
| drain | endpoints=1 repeat=2 worker_concurrency=16 workers=1 | 30.0 | 182309 | 56475 | 125834 | 4190.5 | false |
| drain | endpoints=1 repeat=3 worker_concurrency=16 workers=1 | 30.0 | 170933 | 46904 | 124029 | 4128.5 | false |
| drain | endpoints=1 repeat=1 worker_concurrency=16 workers=2 | 30.1 | 176659 | 48324 | 128335 | 4268.7 | false |
| drain | endpoints=1 repeat=2 worker_concurrency=16 workers=2 | 30.1 | 185674 | 54183 | 131491 | 4370.7 | false |
| drain | endpoints=1 repeat=3 worker_concurrency=16 workers=2 | 30.1 | 183352 | 68189 | 115163 | 3827.2 | false |
| drain | endpoints=1 repeat=1 worker_concurrency=16 workers=4 | 30.1 | 168916 | 90258 | 78658 | 2613.5 | false |
| drain | endpoints=1 repeat=2 worker_concurrency=16 workers=4 | 30.1 | 169116 | 92043 | 77073 | 2556.9 | false |
| drain | endpoints=1 repeat=3 worker_concurrency=16 workers=4 | 30.0 | 160511 | 83184 | 77327 | 2574.1 | false |
| drain | endpoints=1 repeat=1 worker_concurrency=16 workers=8 | 30.1 | 164984 | 108464 | 56520 | 1880.7 | false |
| drain | endpoints=1 repeat=2 worker_concurrency=16 workers=8 | 30.0 | 159934 | 103073 | 56861 | 1892.8 | false |
| drain | endpoints=1 repeat=3 worker_concurrency=16 workers=8 | 30.0 | 159950 | 103150 | 56800 | 1891.2 | false |
| drain-wide | endpoints=16 repeat=1 worker_concurrency=16 workers=1 | 30.0 | 157646 | 35150 | 122496 | 4080.2 | false |
| drain-wide | endpoints=16 repeat=2 worker_concurrency=16 workers=1 | 30.0 | 164228 | 42883 | 121345 | 4041.8 | false |
| drain-wide | endpoints=16 repeat=3 worker_concurrency=16 workers=1 | 30.0 | 167178 | 47577 | 119601 | 3983.6 | false |
| drain-wide | endpoints=16 repeat=1 worker_concurrency=16 workers=2 | 30.0 | 156626 | 8064 | 148562 | 4949.4 | false |
| drain-wide | endpoints=16 repeat=2 worker_concurrency=16 workers=2 | 30.0 | 159080 | 12745 | 146335 | 4874.2 | false |
| drain-wide | endpoints=16 repeat=3 worker_concurrency=16 workers=2 | 30.0 | 160520 | 13732 | 146788 | 4888.2 | false |
| drain-wide | endpoints=16 repeat=1 worker_concurrency=16 workers=4 | 30.0 | 158232 | 0 | 158232 | 5267.4 | true |
| drain-wide | endpoints=16 repeat=2 worker_concurrency=16 workers=4 | 30.0 | 162250 | 0 | 162250 | 5403.2 | true |
| drain-wide | endpoints=16 repeat=3 worker_concurrency=16 workers=4 | 30.0 | 159604 | 0 | 159604 | 5312.4 | true |
| drain-wide | endpoints=16 repeat=1 worker_concurrency=16 workers=8 | 30.1 | 159373 | 20213 | 139160 | 4621.7 | false |
| drain-wide | endpoints=16 repeat=2 worker_concurrency=16 workers=8 | 30.3 | 171151 | 41038 | 130113 | 4299.2 | false |
| drain-wide | endpoints=16 repeat=3 worker_concurrency=16 workers=8 | 30.2 | 165658 | 31732 | 133926 | 4441.8 | false |

### Backlog drain across repeats (succeeded/s)

| scenario | settings | runs | min | median | max |
|---|---|---|---|---|---|
| drain | endpoints=1 worker_concurrency=16 workers=1 | 3 | 4128.5 | 4167.2 | 4190.5 |
| drain | endpoints=1 worker_concurrency=16 workers=2 | 3 | 3827.2 | 4268.7 | 4370.7 |
| drain | endpoints=1 worker_concurrency=16 workers=4 | 3 | 2556.9 | 2574.1 | 2613.5 |
| drain | endpoints=1 worker_concurrency=16 workers=8 | 3 | 1880.7 | 1891.2 | 1892.8 |
| drain-wide | endpoints=16 worker_concurrency=16 workers=1 | 3 | 3983.6 | 4041.8 | 4080.2 |
| drain-wide | endpoints=16 worker_concurrency=16 workers=2 | 3 | 4874.2 | 4888.2 | 4949.4 |
| drain-wide | endpoints=16 worker_concurrency=16 workers=4 | 3 | 5267.4 | 5312.4 | 5403.2 |
| drain-wide | endpoints=16 worker_concurrency=16 workers=8 | 3 | 4299.2 | 4441.8 | 4621.7 |

### Chaos: kill -9 of one worker during load

| scenario | settings | worker | killed after s | rows held | held rows succeeded | recovery s | still running | messages without success |
|---|---|---|---|---|---|---|---|---|
| chaos | attempt_timeout=15s lease=30s rate=200 reap_every=10s receiver_delay=100ms worker_concurrency=16 workers=2 | bench-worker-1 | 20.0 | 5 | 5 | 53.4 | 0 | 0 |

- **Warning** (drain-wide endpoints=16 repeat=1 worker_concurrency=16 workers=4): backlog ran out inside the window: the rate is a lower bound
- **Warning** (drain-wide endpoints=16 repeat=2 worker_concurrency=16 workers=4): backlog ran out inside the window: the rate is a lower bound
- **Warning** (drain-wide endpoints=16 repeat=3 worker_concurrency=16 workers=4): backlog ran out inside the window: the rate is a lower bound
