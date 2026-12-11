# ADR-0002: Leases, fencing by attempt, visibility timeout (no heartbeat)

- Status: proposed (stub; to be completed with build step 2/4)

## Decision (intended)

- A claim sets `state='running'`, `attempt=attempt+1`, `locked_by` and
  `lease_expires_at = now() + lease`, where **lease = 2 × attempt timeout** (30 s).
- **The attempt number is the fencing token.** Finishing is
  `UPDATE ... WHERE id=$1 AND attempt=$2 AND state='running'`; zero rows means the lease
  was lost and the result is discarded. No separate `lease_token` column.
- **No per-delivery heartbeat.** Every attempt has a hard HTTP timeout, so a lease twice
  as long is always enough. A reaper on every replica requeues expired leases (or kills
  them at max attempts) with `SKIP LOCKED`, so no leader election is needed.

To write: contrast with Asynq (batch lease extension by a heartbeater), Faktory
(`reserve_for` visibility timeout) and River (job timeout + rescuer); what is lost
(long-running generic handlers); what would change my mind (handlers that legitimately
run longer than a fixed timeout → batch lease extension).
