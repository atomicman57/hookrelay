-- +goose Up
ALTER TABLE deliveries ADD COLUMN budget_base integer NOT NULL DEFAULT 0;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_budget CHECK (budget_base >= 0 AND attempt >= budget_base);
CREATE TABLE endpoint_secret_history (
    endpoint_id uuid NOT NULL REFERENCES endpoints ON DELETE CASCADE,
    secret bytea NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX endpoint_secret_history_endpoint_idx ON endpoint_secret_history (endpoint_id, expires_at);
CREATE TABLE delivery_replays (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    delivery_id uuid NOT NULL REFERENCES deliveries ON DELETE CASCADE,
    budget_base integer NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE delivery_replays;
DROP TABLE endpoint_secret_history;
ALTER TABLE deliveries DROP CONSTRAINT deliveries_budget;
ALTER TABLE deliveries DROP COLUMN budget_base;
