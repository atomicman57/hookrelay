BEGIN;
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
-- name: ClaimDeliveries :many
-- Blueprint 6. One short statement; no work happens inside it and no tx spans the HTTP call.
-- The claim walks endpoints, not the whole queue: an endpoint that is disabled, has an open
-- circuit or is at its in-flight cap is filtered out before any of its queued rows are read,
-- so a large backlog behind it costs nothing. Each remaining endpoint is probed once for its
-- oldest due row (index-only on deliveries_queued_idx); endpoints are served oldest-first and
-- each gets at most its headroom, locked with SKIP LOCKED. The outer LIMIT stops the nested
-- loop as soon as the batch is full, so only the rows returned are locked.
-- max_inflight > 0 caps running deliveries per endpoint (0 = unlimited). Leases that have
-- expired but are not reaped yet do not count. Under READ COMMITTED every claimer counts
-- running rows from its own snapshot, so W claims running at the same moment can each fill
-- the same headroom: an endpoint can reach at most max_inflight * W running deliveries.
WITH running AS (
  SELECT r.endpoint_id, count(*)::int AS n FROM deliveries r
  WHERE 8::int > 0 AND r.state = 'running' AND r.lease_expires_at > now()
  GROUP BY r.endpoint_id
), ready AS (
  SELECT e.id,
         CASE WHEN 8::int > 0
              THEN LEAST(8::int - COALESCE(r.n, 0), 16::int)
              ELSE 16::int END AS headroom,
         f.oldest
  FROM endpoints e
  LEFT JOIN running r ON r.endpoint_id = e.id
  CROSS JOIN LATERAL (
    SELECT min(q.run_at) AS oldest FROM deliveries q
    WHERE q.endpoint_id = e.id AND q.state = 'queued' AND q.run_at <= now()
  ) f
  WHERE e.disabled_at IS NULL
    AND (e.circuit_open_until IS NULL OR e.circuit_open_until <= now())
    AND (8::int <= 0 OR COALESCE(r.n, 0) < 8::int)
    AND f.oldest IS NOT NULL
  ORDER BY f.oldest, e.id
), due AS (
  SELECT c.id FROM ready o
  CROSS JOIN LATERAL (
    SELECT d.id FROM deliveries d
    WHERE d.endpoint_id = o.id AND d.state = 'queued' AND d.run_at <= now()
      AND d.attempt - d.budget_base < 100::int
    ORDER BY d.run_at
    LIMIT o.headroom
    FOR UPDATE OF d SKIP LOCKED
  ) c
  LIMIT 16
)
UPDATE deliveries d
SET state = 'running', attempt = d.attempt + 1,
    locked_by = 'explain'::text, lease_expires_at = now() + interval '1 minute'::interval
FROM due WHERE d.id = due.id
RETURNING d.*;


ROLLBACK;