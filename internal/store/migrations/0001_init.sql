-- +goose Up
-- Schema from blueprint section 6. deliveries is the hot queue table: see the
-- storage parameters and partial indexes below.
CREATE TABLE tenants (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name         text NOT NULL UNIQUE,
    api_key_hash bytea NOT NULL UNIQUE,
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE endpoints (
    id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id            uuid NOT NULL REFERENCES tenants,
    url                  text NOT NULL,
    event_types          text[] NOT NULL DEFAULT '{}',
    secrets              bytea[] NOT NULL, -- AES-GCM sealed with RELAY_SECRETS_KEY, newest first
    disabled_at          timestamptz,
    consecutive_failures int NOT NULL DEFAULT 0,
    circuit_open_until   timestamptz,
    first_failure_at     timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE messages (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       uuid NOT NULL REFERENCES tenants,
    event_type      text NOT NULL,
    payload         jsonb NOT NULL,
    idempotency_key text NOT NULL,
    request_hash    bytea NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, idempotency_key)
);

CREATE TYPE delivery_state AS ENUM ('queued', 'running', 'succeeded', 'dead', 'cancelled');

CREATE TABLE deliveries (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    message_id       uuid NOT NULL REFERENCES messages,
    endpoint_id      uuid NOT NULL REFERENCES endpoints,
    state            delivery_state NOT NULL DEFAULT 'queued',
    attempt          int NOT NULL DEFAULT 0,
    run_at           timestamptz NOT NULL DEFAULT now(),
    locked_by        text,
    lease_expires_at timestamptz,
    trace_context    jsonb,
    created_at       timestamptz NOT NULL DEFAULT now(),
    finished_at      timestamptz,
    UNIQUE (message_id, endpoint_id)
) WITH (fillfactor = 70, autovacuum_vacuum_scale_factor = 0.02); -- hot-update room + aggressive vacuum; measure, then justify in an ADR

CREATE INDEX deliveries_claim_idx ON deliveries (run_at) WHERE state = 'queued';
CREATE INDEX deliveries_lease_idx ON deliveries (lease_expires_at) WHERE state = 'running';

CREATE TABLE delivery_attempts (
    id               bigserial PRIMARY KEY,
    delivery_id      uuid NOT NULL REFERENCES deliveries ON DELETE CASCADE,
    attempt          int NOT NULL,
    started_at       timestamptz NOT NULL,
    duration_ms      int NOT NULL,
    status_code      int,
    error            text,
    response_snippet text,
    outcome          text NOT NULL,
    trace_id         text,
    UNIQUE (delivery_id, attempt)
);

-- +goose Down
DROP TABLE delivery_attempts;
DROP TABLE deliveries;
DROP TYPE delivery_state;
DROP TABLE messages;
DROP TABLE endpoints;
DROP TABLE tenants;
