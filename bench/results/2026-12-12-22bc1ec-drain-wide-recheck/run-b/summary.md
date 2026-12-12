### Backlog drain (deliveries/s against the fakereceiver)

| scenario | settings | window s | backlog at start | backlog at end | succeeded | succeeded/s | backlog ran out |
|---|---|---|---|---|---|---|---|
| drain-wide | endpoints=16 repeat=1 worker_concurrency=16 workers=1 | 30.1 | 304554 | 181778 | 122776 | 4082.2 | false |
| drain-wide | endpoints=16 repeat=2 worker_concurrency=16 workers=1 | 30.1 | 305357 | 182736 | 122621 | 4078.6 | false |
| drain-wide | endpoints=16 repeat=3 worker_concurrency=16 workers=1 | 30.1 | 291966 | 170898 | 121068 | 4028.6 | false |
| drain-wide | endpoints=16 repeat=1 worker_concurrency=16 workers=4 | 30.0 | 290017 | 73907 | 216110 | 7197.9 | false |
| drain-wide | endpoints=16 repeat=2 worker_concurrency=16 workers=4 | 30.1 | 289103 | 96731 | 192372 | 6398.1 | false |
| drain-wide | endpoints=16 repeat=3 worker_concurrency=16 workers=4 | 30.1 | 264115 | 101657 | 162458 | 5392.8 | false |

### Backlog drain across repeats (succeeded/s)

| scenario | settings | runs | min | median | max |
|---|---|---|---|---|---|
| drain-wide | endpoints=16 worker_concurrency=16 workers=1 | 3 | 4028.6 | 4078.6 | 4082.2 |
| drain-wide | endpoints=16 worker_concurrency=16 workers=4 | 3 | 5392.8 | 6398.1 | 7197.9 |

