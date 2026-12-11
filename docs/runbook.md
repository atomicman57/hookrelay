# Runbook (stub)

> Stub. Fill in once the engine loop exists and the stack has been run under load
> (blueprint build step 9). Nothing below has been exercised in production.

## Alerts

### RelayQueueStalled (oldest due delivery waited > 60 s for 5 min)
- Are workers running? `relay_queue_depth{state="running"}` near zero with a growing
  `queued` count means nobody is claiming.
- Are circuits open? `relay_circuit_open_endpoints`: open circuits are skipped by design.
- TODO: commands to inspect the oldest rows, worker logs to check.

### RelayDeadRateHigh
- Which endpoints? `GET /v1/deliveries?state=dead` (501 today; query `deliveries` directly).
- After the receiver is fixed: `POST /v1/endpoints/{id}/recover?since=...` (501 today).

### RelayLeaseRecoveriesSpiking
- Workers are dying mid-attempt (OOM, crash loop, kill -9). Check restarts and memory.
- Receivers may see duplicates: that is expected (at-least-once); they dedupe on `webhook-id`.

## Operations

- Migrations: `relay migrate up` (compose one-shot, ECS one-off task).
- New tenant: `relay seed -tenant NAME` prints the API key once.
- Graceful shutdown: SIGTERM; allow at least `RELAY_SOFT_STOP` + 10 s before SIGKILL.
- TODO: secret rotation, endpoint disable/enable, retention tuning, vacuum checks.
