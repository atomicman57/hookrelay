-- name: ClaimDeliveries :many
-- Blueprint 6. One short statement; no work happens inside it and no tx spans the HTTP call. Skips endpoints that are
-- disabled or whose circuit is open, so healthy endpoints are never blocked.
-- max_inflight > 0 caps running deliveries per endpoint (0 = unlimited) so one slow endpoint cannot hold every worker
-- slot: endpoints already at the cap are skipped by the scan (their queued rows never shadow other endpoints), and
-- the scan over-fetches (scan >= batch) so the per-endpoint ranking can drop the excess of a partially busy endpoint
-- and still fill the batch from others. Rows locked but not claimed are released when the statement ends. The cap
-- is soft: concurrent claims from different workers read the running count from their own snapshot.
-- scanned > rows returned means the cap trimmed the batch; Store.Claim then claims again (busy endpoints excluded).
WITH running AS (
  SELECT r.endpoint_id, count(*)::int AS n FROM deliveries r
  WHERE r.state = 'running' AND sqlc.arg(max_inflight)::int > 0
  GROUP BY r.endpoint_id
), cand AS (
  SELECT d.id, d.endpoint_id, d.run_at FROM deliveries d
  JOIN endpoints e ON e.id = d.endpoint_id
  WHERE d.state = 'queued' AND d.run_at <= now()
    AND d.attempt - d.budget_base < sqlc.arg(max_attempts)::int
    AND e.disabled_at IS NULL
    AND (e.circuit_open_until IS NULL OR e.circuit_open_until <= now())
    AND d.endpoint_id NOT IN (SELECT b.endpoint_id FROM running b WHERE b.n >= sqlc.arg(max_inflight)::int)
  ORDER BY d.run_at
  LIMIT sqlc.arg(scan)
  FOR UPDATE OF d SKIP LOCKED
), due AS (
  SELECT ranked.id FROM (
    SELECT c.id, c.run_at,
           row_number() OVER (PARTITION BY c.endpoint_id ORDER BY c.run_at, c.id) + COALESCE(r.n, 0) AS slot
    FROM cand c LEFT JOIN running r ON r.endpoint_id = c.endpoint_id
  ) ranked
  WHERE sqlc.arg(max_inflight)::int <= 0 OR ranked.slot <= sqlc.arg(max_inflight)::int
  ORDER BY ranked.run_at
  LIMIT sqlc.arg(batch)
)
UPDATE deliveries d
SET state = 'running', attempt = d.attempt + 1,
    locked_by = sqlc.arg(worker_id)::text, lease_expires_at = now() + sqlc.arg(lease)::interval
FROM due WHERE d.id = due.id
RETURNING sqlc.embed(d), (SELECT count(*) FROM cand)::int AS scanned;

-- name: FinishDelivery :execrows
-- Fenced: 0 rows => this worker lost the lease (reaped and re-claimed); discard the result.
UPDATE deliveries
SET state = sqlc.arg(state), run_at = sqlc.arg(run_at), finished_at = sqlc.narg(finished_at),
    lease_expires_at = NULL, locked_by = NULL
WHERE id = sqlc.arg(id) AND attempt = sqlc.arg(attempt) AND state = 'running';

-- name: ReapExpired :many
-- Run on every replica; batch of 100. SKIP LOCKED makes it safe without leader election.
UPDATE deliveries
SET state = CASE WHEN attempt - budget_base >= sqlc.arg(max_attempts)::int THEN 'dead'::delivery_state ELSE 'queued'::delivery_state END,
    run_at = now(), lease_expires_at = NULL, locked_by = NULL,
    finished_at = CASE WHEN attempt - budget_base >= sqlc.arg(max_attempts)::int THEN now() ELSE NULL END
WHERE id IN (SELECT id FROM deliveries
             WHERE state = 'running' AND lease_expires_at < now()
             ORDER BY lease_expires_at LIMIT 100
             FOR UPDATE SKIP LOCKED)
RETURNING id, attempt, state;

-- name: ReleaseRunning :execrows
-- Graceful shutdown: hand back this worker's unfinished leases. attempt - 1 keeps the
-- interrupted attempt from counting against the retry budget (blueprint 7.3c).
UPDATE deliveries
SET state = 'queued', run_at = now(), attempt = attempt - 1, lease_expires_at = NULL, locked_by = NULL
WHERE locked_by = sqlc.arg(worker_id)::text AND state = 'running'
 AND NOT EXISTS (SELECT 1 FROM delivery_attempts a WHERE a.delivery_id = deliveries.id AND a.attempt = deliveries.attempt);

-- name: InsertAttempt :exec
INSERT INTO delivery_attempts (delivery_id, attempt, started_at, duration_ms, status_code, error, response_snippet, outcome, trace_id)
VALUES (sqlc.arg(delivery_id), sqlc.arg(attempt), sqlc.arg(started_at), sqlc.arg(duration_ms),
        sqlc.narg(status_code), sqlc.narg(error), sqlc.narg(response_snippet), sqlc.arg(outcome), sqlc.narg(trace_id));

-- name: FanOutDeliveries :execrows
-- One delivery per enabled endpoint of the tenant whose filter matches (empty filter = all).
INSERT INTO deliveries (message_id, endpoint_id, trace_context)
SELECT sqlc.arg(message_id), e.id, sqlc.narg(trace_context)
FROM endpoints e
WHERE e.tenant_id = sqlc.arg(tenant_id) AND e.disabled_at IS NULL
  AND EXISTS (SELECT 1 FROM messages m WHERE m.id = sqlc.arg(message_id) AND m.tenant_id = e.tenant_id)
  AND (cardinality(e.event_types) = 0 OR sqlc.arg(event_type)::text = ANY(e.event_types))
ON CONFLICT (message_id, endpoint_id) DO NOTHING;

-- Worker-only queries below (claims/results/maintenance) intentionally span tenants.
-- API reads and mutations must use the tenant-scoped queries.
-- name: GetDelivery :one
SELECT * FROM deliveries WHERE id = $1;

-- name: ListDeliveriesForMessage :many
SELECT d.* FROM deliveries d JOIN messages m ON m.id = d.message_id
WHERE d.message_id = sqlc.arg(message_id) AND m.tenant_id = sqlc.arg(tenant_id) ORDER BY d.created_at, d.id;

-- name: ListDeadDeliveries :many
SELECT d.* FROM deliveries d
JOIN endpoints e ON e.id = d.endpoint_id
WHERE e.tenant_id = sqlc.arg(tenant_id) AND d.state = 'dead'
  AND (sqlc.narg(endpoint_id)::uuid IS NULL OR d.endpoint_id = sqlc.narg(endpoint_id))
ORDER BY d.finished_at DESC NULLS LAST, d.id
LIMIT sqlc.arg(max_rows);

-- name: RetryDeadDelivery :execrows
-- Preserve the fencing token and atomically audit the new retry budget.
WITH replayed AS (
 UPDATE deliveries SET state = 'queued', run_at = now(), budget_base = attempt, finished_at = NULL
 WHERE deliveries.id = sqlc.arg(id) AND deliveries.state = 'dead'
 AND EXISTS (SELECT 1 FROM endpoints e WHERE e.id = deliveries.endpoint_id AND e.tenant_id = sqlc.arg(tenant_id))
 RETURNING id, budget_base
)
INSERT INTO delivery_replays (delivery_id, budget_base) SELECT id, budget_base FROM replayed;

-- name: RecoverSince :execrows
WITH replayed AS (
 UPDATE deliveries SET state = 'queued', run_at = now(), budget_base = attempt, finished_at = NULL
 WHERE deliveries.endpoint_id = sqlc.arg(endpoint_id) AND deliveries.state = 'dead' AND finished_at >= sqlc.arg(since)::timestamptz
 AND EXISTS (SELECT 1 FROM endpoints e WHERE e.id = deliveries.endpoint_id AND e.tenant_id = sqlc.arg(tenant_id))
 RETURNING id, budget_base
)
INSERT INTO delivery_replays (delivery_id, budget_base) SELECT id, budget_base FROM replayed;

-- name: DeleteFinishedBefore :execrows
-- Cleaner (retention). Batched and SKIP LOCKED so it is safe on every replica.
DELETE FROM deliveries
WHERE id IN (SELECT d.id FROM deliveries d
             WHERE d.state = sqlc.arg(state)::delivery_state AND d.finished_at < sqlc.arg(before)::timestamptz
             ORDER BY d.finished_at LIMIT sqlc.arg(batch)
             FOR UPDATE SKIP LOCKED);

-- name: DeleteOrphanMessages :execrows
DELETE FROM messages m
WHERE m.id IN (SELECT m2.id FROM messages m2
               WHERE m2.created_at < sqlc.arg(before)::timestamptz
                 AND NOT EXISTS (SELECT 1 FROM deliveries d WHERE d.message_id = m2.id)
               LIMIT sqlc.arg(batch)
               FOR UPDATE SKIP LOCKED);

-- name: QueueDepth :many
SELECT state, count(*)::bigint AS n FROM deliveries GROUP BY state;

-- name: OldestQueuedAgeSeconds :one
-- Cheap: uses the partial claim index.
SELECT COALESCE(EXTRACT(EPOCH FROM (now() - min(run_at))), 0)::float8 AS age
FROM deliveries WHERE state = 'queued' AND run_at <= now();

-- name: Notify :exec
SELECT pg_notify('relay', '');

-- name: GetTenantDelivery :one
-- API ownership check, separate from GetDelivery used by trusted workers.
SELECT d.* FROM deliveries d
JOIN messages m ON m.id = d.message_id
JOIN endpoints e ON e.id = d.endpoint_id
WHERE d.id = sqlc.arg(id) AND m.tenant_id = sqlc.arg(tenant_id) AND e.tenant_id = sqlc.arg(tenant_id);

-- name: ListTenantDeliveries :many
SELECT d.* FROM deliveries d JOIN endpoints e ON e.id = d.endpoint_id
JOIN messages m ON m.id = d.message_id
WHERE e.tenant_id = sqlc.arg(tenant_id) AND m.tenant_id = sqlc.arg(tenant_id)
 AND (sqlc.narg(filter_state)::text IS NULL OR d.state::text = sqlc.narg(filter_state))
 AND (sqlc.narg(endpoint_id)::uuid IS NULL OR d.endpoint_id = sqlc.narg(endpoint_id))
 AND (sqlc.narg(cursor_id)::uuid IS NULL OR d.id > sqlc.narg(cursor_id))
ORDER BY d.id LIMIT sqlc.arg(max_rows);
