-- name: CreateTenant :one
INSERT INTO tenants (name, api_key_hash) VALUES ($1, $2) RETURNING *;

-- name: GetTenantByAPIKeyHash :one
SELECT * FROM tenants WHERE api_key_hash = $1;

-- name: CreateEndpoint :one
INSERT INTO endpoints (tenant_id, url, event_types, secrets)
VALUES (sqlc.arg(tenant_id), sqlc.arg(url), sqlc.arg(event_types), sqlc.arg(secrets))
RETURNING *;

-- name: GetEndpoint :one
SELECT * FROM endpoints WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id);

-- name: GetEndpointByID :one
SELECT * FROM endpoints WHERE id = $1;

-- name: UpdateEndpointHealth :exec
UPDATE endpoints
SET consecutive_failures = sqlc.arg(consecutive_failures),
    circuit_open_until = sqlc.narg(circuit_open_until),
    first_failure_at = sqlc.narg(first_failure_at)
WHERE id = sqlc.arg(id);

-- name: DisableEndpoint :exec
UPDATE endpoints SET disabled_at = now() WHERE id = $1 AND disabled_at IS NULL;

-- name: CountOpenCircuits :one
SELECT count(*)::bigint FROM endpoints WHERE circuit_open_until > now() AND disabled_at IS NULL;

-- name: InsertMessage :one
-- ON CONFLICT DO NOTHING returns no row on an idempotency-key collision; the caller
-- then loads the existing message and compares request_hash.
INSERT INTO messages (tenant_id, event_type, payload, idempotency_key, request_hash)
VALUES (sqlc.arg(tenant_id), sqlc.arg(event_type), sqlc.arg(payload), sqlc.arg(idempotency_key), sqlc.arg(request_hash))
ON CONFLICT (tenant_id, idempotency_key) DO NOTHING
RETURNING *;

-- name: GetMessageByIdempotencyKey :one
SELECT * FROM messages WHERE tenant_id = $1 AND idempotency_key = $2;

-- name: GetMessage :one
SELECT * FROM messages WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id);
