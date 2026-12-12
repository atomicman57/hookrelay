### Backlog drain (deliveries/s against the fakereceiver)

| scenario | settings | window s | backlog at start | backlog at end | succeeded | succeeded/s | backlog ran out |
|---|---|---|---|---|---|---|---|
| drain | endpoints=1 repeat=1 worker_concurrency=16 workers=1 | 30.1 | 247075 | 124803 | 122272 | 4062.6 | false |
| drain | endpoints=1 repeat=1 worker_concurrency=16 workers=8 | 30.1 | 268874 | 208926 | 59948 | 1990.3 | false |

### Backlog drain across repeats (succeeded/s)

| scenario | settings | runs | min | median | max |
|---|---|---|---|---|---|
| drain | endpoints=1 worker_concurrency=16 workers=1 | 1 | 4062.6 | 4062.6 | 4062.6 |
| drain | endpoints=1 worker_concurrency=16 workers=8 | 1 | 1990.3 | 1990.3 | 1990.3 |

