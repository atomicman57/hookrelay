### Backlog drain (deliveries/s against the fakereceiver)

| scenario | settings | window s | backlog at start | backlog at end | succeeded | succeeded/s | backlog ran out |
|---|---|---|---|---|---|---|---|
| drain-wide | endpoints=16 repeat=1 worker_concurrency=16 workers=1 | 30.1 | 300164 | 177616 | 122548 | 4076.0 | false |
| drain-wide | endpoints=16 repeat=2 worker_concurrency=16 workers=1 | 30.0 | 301860 | 181745 | 120115 | 3998.3 | false |
| drain-wide | endpoints=16 repeat=3 worker_concurrency=16 workers=1 | 30.1 | 302692 | 179095 | 123597 | 4112.4 | false |
| drain-wide | endpoints=16 repeat=4 worker_concurrency=16 workers=1 | 30.0 | 304007 | 180308 | 123699 | 4120.1 | false |
| drain-wide | endpoints=16 repeat=5 worker_concurrency=16 workers=1 | 30.1 | 296886 | 176452 | 120434 | 4007.0 | false |

### Backlog drain across repeats (succeeded/s)

| scenario | settings | runs | min | median | max |
|---|---|---|---|---|---|
| drain-wide | endpoints=16 worker_concurrency=16 workers=1 | 5 | 3998.3 | 4076.0 | 4120.1 |

