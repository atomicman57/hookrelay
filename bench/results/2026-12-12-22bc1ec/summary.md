### API submit (POST /v1/messages, measured window only)

| scenario | settings | target rate | concurrency | window s | accepted | errors | accepted/s | p50 ms | p95 ms | p99 ms |
|---|---|---|---|---|---|---|---|---|---|---|
| chaos | attempt_timeout=15s lease=30s rate=100 reap_every=10s receiver_delay=100ms worker_concurrency=16 workers=2 | 100/s | 64 | 60 | 6000 | 0 | 100.0 | 2.0 | 6.0 | 12.5 |
| notify | notify=off rate=20 worker_concurrency=16 workers=1 | 20/s | 64 | 30 | 600 | 0 | 20.0 | 3.2 | 11.4 | 16.3 |
| notify | notify=off rate=200 worker_concurrency=16 workers=1 | 200/s | 64 | 30 | 5998 | 0 | 199.9 | 1.4 | 4.7 | 10.3 |
| notify | notify=on rate=20 worker_concurrency=16 workers=1 | 20/s | 64 | 30 | 600 | 0 | 20.0 | 2.8 | 7.8 | 12.4 |
| notify | notify=on rate=200 worker_concurrency=16 workers=1 | 200/s | 64 | 30 | 6000 | 0 | 200.0 | 1.2 | 3.9 | 6.8 |
| submit | clients=32 workers=0 | closed loop | 32 | 30 | 308526 | 0 | 10284.2 | 2.9 | 4.5 | 6.0 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=1 | 2000/s | 64 | 30 | 60000 | 0 | 2000.0 | 0.4 | 0.7 | 1.3 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=2 | 2000/s | 64 | 30 | 60000 | 0 | 2000.0 | 0.4 | 1.5 | 2.3 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=4 | 2000/s | 64 | 30 | 60000 | 0 | 2000.0 | 0.4 | 3.4 | 5.7 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=8 | 2000/s | 64 | 30 | 59999 | 0 | 2000.0 | 0.6 | 24.4 | 62.1 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=1 | 500/s | 64 | 30 | 15000 | 0 | 500.0 | 0.7 | 1.8 | 3.2 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=2 | 500/s | 64 | 30 | 15000 | 0 | 500.0 | 0.7 | 3.3 | 5.3 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=4 | 500/s | 64 | 30 | 15000 | 0 | 500.0 | 0.8 | 2.4 | 4.4 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=8 | 500/s | 64 | 30 | 15000 | 0 | 500.0 | 0.8 | 2.9 | 4.7 |

### End-to-end delivery (message created_at to successful finished_at)

| scenario | settings | succeeded | unfinished | dead | p50 ms | p95 ms | p99 ms | max ms | succeeded/s in window |
|---|---|---|---|---|---|---|---|---|---|
| chaos | attempt_timeout=15s lease=30s rate=100 reap_every=10s receiver_delay=100ms worker_concurrency=16 workers=2 | 6000 | 0 | 0 | 122.0 | 177.1 | 197.1 | 30296.7 | 100.0 |
| notify | notify=off rate=20 worker_concurrency=16 workers=1 | 600 | 0 | 0 | 482.2 | 935.0 | 952.5 | 997.2 | 19.9 |
| notify | notify=off rate=200 worker_concurrency=16 workers=1 | 5998 | 0 | 0 | 476.9 | 898.9 | 939.1 | 963.9 | 199.1 |
| notify | notify=on rate=20 worker_concurrency=16 workers=1 | 600 | 0 | 0 | 53.1 | 106.0 | 112.1 | 117.2 | 20.0 |
| notify | notify=on rate=200 worker_concurrency=16 workers=1 | 6000 | 0 | 0 | 43.4 | 91.4 | 98.5 | 111.4 | 200.0 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=1 | 60000 | 0 | 0 | 6137.6 | 13126.5 | 13774.1 | 13931.5 | 2237.6 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=2 | 60000 | 0 | 0 | 15.6 | 63.6 | 76.5 | 97.3 | 2000.7 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=4 | 60000 | 0 | 0 | 13.2 | 57.9 | 69.7 | 1011.1 | 1998.4 |
| workers | endpoints=16 rate=2000 worker_concurrency=16 workers=8 | 60000 | 0 | 0 | 1.1 | 2676.5 | 3298.1 | 3451.7 | 2023.2 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=1 | 15000 | 0 | 0 | 42.4 | 84.4 | 90.4 | 104.8 | 498.8 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=2 | 15000 | 0 | 0 | 41.1 | 84.5 | 90.4 | 1006.0 | 500.1 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=4 | 15000 | 0 | 0 | 22.1 | 68.9 | 82.8 | 1012.5 | 499.8 |
| workers | endpoints=16 rate=500 worker_concurrency=16 workers=8 | 15000 | 0 | 0 | 40.9 | 84.3 | 89.4 | 1013.2 | 499.3 |

### Backlog drain (deliveries/s against the fakereceiver)

| scenario | settings | window s | backlog at start | backlog at end | succeeded | succeeded/s | backlog ran out |
|---|---|---|---|---|---|---|---|
| drain | endpoints=1 repeat=1 worker_concurrency=16 workers=1 | 30.1 | 295195 | 164841 | 130354 | 4337.4 | false |
| drain | endpoints=1 repeat=2 worker_concurrency=16 workers=1 | 30.1 | 286659 | 162043 | 124616 | 4144.0 | false |
| drain | endpoints=1 repeat=3 worker_concurrency=16 workers=1 | 30.1 | 280289 | 154349 | 125940 | 4190.6 | false |
| drain | endpoints=1 repeat=1 worker_concurrency=16 workers=2 | 30.1 | 272944 | 151121 | 121823 | 4043.5 | false |
| drain | endpoints=1 repeat=2 worker_concurrency=16 workers=2 | 30.1 | 277552 | 157055 | 120497 | 4005.0 | false |
| drain | endpoints=1 repeat=3 worker_concurrency=16 workers=2 | 30.1 | 261924 | 143561 | 118363 | 3935.7 | false |
| drain | endpoints=1 repeat=1 worker_concurrency=16 workers=4 | 30.1 | 265976 | 186319 | 79657 | 2647.9 | false |
| drain | endpoints=1 repeat=2 worker_concurrency=16 workers=4 | 30.1 | 262596 | 181375 | 81221 | 2695.8 | false |
| drain | endpoints=1 repeat=3 worker_concurrency=16 workers=4 | 30.1 | 262898 | 182402 | 80496 | 2670.7 | false |
| drain | endpoints=1 repeat=1 worker_concurrency=16 workers=8 | 30.0 | 268646 | 208538 | 60108 | 2001.8 | false |
| drain | endpoints=1 repeat=2 worker_concurrency=16 workers=8 | 30.1 | 258216 | 198599 | 59617 | 1980.9 | false |
| drain | endpoints=1 repeat=3 worker_concurrency=16 workers=8 | 30.1 | 270121 | 209629 | 60492 | 2009.8 | false |
| drain-wide | endpoints=16 repeat=1 worker_concurrency=16 workers=1 | 30.1 | 263100 | 163051 | 100049 | 3329.1 | false |
| drain-wide | endpoints=16 repeat=2 worker_concurrency=16 workers=1 | 30.0 | 298468 | 287741 | 10727 | 357.3 | false |
| drain-wide | endpoints=16 repeat=3 worker_concurrency=16 workers=1 | 30.1 | 278764 | 154586 | 124178 | 4130.9 | false |
| drain-wide | endpoints=16 repeat=1 worker_concurrency=16 workers=2 | 30.1 | 274069 | 115281 | 158788 | 5284.0 | false |
| drain-wide | endpoints=16 repeat=2 worker_concurrency=16 workers=2 | 30.0 | 268301 | 112224 | 156077 | 5199.0 | false |
| drain-wide | endpoints=16 repeat=3 worker_concurrency=16 workers=2 | 30.1 | 262125 | 112237 | 149888 | 4985.9 | false |
| drain-wide | endpoints=16 repeat=1 worker_concurrency=16 workers=4 | 30.1 | 256053 | 83347 | 172706 | 5740.4 | false |
| drain-wide | endpoints=16 repeat=2 worker_concurrency=16 workers=4 | 30.1 | 259044 | 90752 | 168292 | 5593.2 | false |
| drain-wide | endpoints=16 repeat=3 worker_concurrency=16 workers=4 | 30.0 | 276067 | 264691 | 11376 | 378.8 | false |
| drain-wide | endpoints=16 repeat=1 worker_concurrency=16 workers=8 | 30.3 | 253551 | 128250 | 125301 | 4137.4 | false |
| drain-wide | endpoints=16 repeat=2 worker_concurrency=16 workers=8 | 30.2 | 246242 | 116005 | 130237 | 4310.7 | false |
| drain-wide | endpoints=16 repeat=3 worker_concurrency=16 workers=8 | 30.0 | 249698 | 122799 | 126899 | 4223.7 | false |

### Backlog drain across repeats (succeeded/s)

| scenario | settings | runs | min | median | max |
|---|---|---|---|---|---|
| drain | endpoints=1 worker_concurrency=16 workers=1 | 3 | 4144.0 | 4190.6 | 4337.4 |
| drain | endpoints=1 worker_concurrency=16 workers=2 | 3 | 3935.7 | 4005.0 | 4043.5 |
| drain | endpoints=1 worker_concurrency=16 workers=4 | 3 | 2647.9 | 2670.7 | 2695.8 |
| drain | endpoints=1 worker_concurrency=16 workers=8 | 3 | 1980.9 | 2001.8 | 2009.8 |
| drain-wide | endpoints=16 worker_concurrency=16 workers=1 | 3 | 357.3 | 3329.1 | 4130.9 |
| drain-wide | endpoints=16 worker_concurrency=16 workers=2 | 3 | 4985.9 | 5199.0 | 5284.0 |
| drain-wide | endpoints=16 worker_concurrency=16 workers=4 | 3 | 378.8 | 5593.2 | 5740.4 |
| drain-wide | endpoints=16 worker_concurrency=16 workers=8 | 3 | 4137.4 | 4223.7 | 4310.7 |

### Chaos: kill -9 of one worker during load

| scenario | settings | worker | killed after s | rows held | held rows succeeded | recovery s | still running | messages without success |
|---|---|---|---|---|---|---|---|---|
| chaos | attempt_timeout=15s lease=30s rate=100 reap_every=10s receiver_delay=100ms worker_concurrency=16 workers=2 | bench-worker-1 | 20.0 | 6 | 6 | 30.1 | 0 | 0 |

