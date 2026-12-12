-- +goose NO TRANSACTION
-- Claims walk the queue per endpoint (ClaimDeliveries), so an endpoint that is skipped
-- (at its in-flight cap, circuit open, disabled) costs one index probe instead of a
-- walk over its whole queued backlog. This index replaces deliveries_claim_idx rather
-- than sitting next to it: with both present the planner prices the run_at index plus
-- an endpoint filter below this one (run_at follows insert order, endpoint_id does not)
-- and walks the skipped backlog again. CONCURRENTLY keeps enqueue and claims running
-- while the index builds, which needs the migration outside a transaction.

-- +goose Up
CREATE INDEX CONCURRENTLY IF NOT EXISTS deliveries_queued_idx ON deliveries (endpoint_id, run_at) WHERE state = 'queued';
CREATE INDEX CONCURRENTLY IF NOT EXISTS deliveries_running_endpoint_idx ON deliveries (endpoint_id, lease_expires_at) WHERE state = 'running';
DROP INDEX CONCURRENTLY IF EXISTS deliveries_claim_idx;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS deliveries_running_endpoint_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS deliveries_claim_idx ON deliveries (run_at) WHERE state = 'queued';
DROP INDEX CONCURRENTLY IF EXISTS deliveries_queued_idx;
