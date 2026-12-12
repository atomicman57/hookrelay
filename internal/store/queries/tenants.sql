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

-- name: ClearEndpointFailures :execrows
-- Success path. A healthy endpoint (the common case) matches no row, so no row lock is
-- taken and concurrent completions for a hot endpoint never serialize. A failure that
-- commits concurrently is ordered after this success, the same result as a serial run.
UPDATE endpoints
SET consecutive_failures = 0, circuit_open_until = NULL, first_failure_at = NULL
WHERE id = $1 AND (consecutive_failures <> 0 OR circuit_open_until IS NOT NULL OR first_failure_at IS NOT NULL);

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

-- name: LockEndpoint :one
-- FOR NO KEY UPDATE (not FOR UPDATE): health writes never change the key, so they must not
-- conflict with the FOR KEY SHARE locks that delivery inserts take through the endpoint_id FK.
-- db_now is the database clock the claim query compares circuit_open_until against, so the
-- breaker transition uses the same clock and worker clock skew cannot misplace a probe.
SELECT sqlc.embed(endpoints), now()::timestamptz AS db_now FROM endpoints WHERE id = $1 FOR NO KEY UPDATE;

-- name: LockTenantEndpoint :one
SELECT * FROM endpoints WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) FOR UPDATE;

-- name: SetEndpointDisabled :one
UPDATE endpoints SET disabled_at = CASE WHEN sqlc.arg(disabled)::boolean THEN now() ELSE NULL END
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) RETURNING *;

-- name: ArchiveEndpointSecret :exec
INSERT INTO endpoint_secret_history (endpoint_id, secret, expires_at)
SELECT id, unnest(secrets), now() + interval '24 hours' FROM endpoints WHERE id = $1;

-- name: RotateEndpointSecret :one
UPDATE endpoints SET secrets = sqlc.arg(secrets) WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) RETURNING *;

-- name: ActiveEndpointSecrets :many
SELECT secret FROM endpoint_secret_history WHERE endpoint_id = $1 AND expires_at > now() ORDER BY expires_at DESC;

-- name: DeleteExpiredSecrets :execrows
DELETE FROM endpoint_secret_history WHERE ctid IN
 (SELECT ctid FROM endpoint_secret_history WHERE expires_at <= now() LIMIT 1000);

-- name: ResetEndpointHealth :exec
UPDATE endpoints SET disabled_at = NULL, consecutive_failures = 0, circuit_open_until = NULL, first_failure_at = NULL
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id);
