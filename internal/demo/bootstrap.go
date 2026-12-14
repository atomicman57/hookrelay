package demo

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/webhook"
)

const demoTenantName = "public-demo"

// maxDemoMessages bounds rows the public sandbox will keep. Older finished
// messages are deleted in batches once the cap is reached.
const maxDemoMessages = 2000

func seedSandbox(ctx context.Context, s *store.Store, sealer *store.Sealer, targetURL string, key []byte) (uuid.UUID, uuid.UUID, error) {
	if !webhook.LoopbackURL(targetURL) {
		return uuid.Nil, uuid.Nil, errors.New("demo: target must be an explicit loopback URL")
	}
	if s == nil || sealer == nil || len(key) == 0 {
		return uuid.Nil, uuid.Nil, errors.New("demo: missing store, sealer or signing key")
	}
	sealed, err := sealer.Seal(key)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("demo: seal signing key: %w", err)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	sum := sha256.Sum256(raw)
	for i := range raw {
		raw[i] = 0
	}
	var tenantID, endpointID uuid.UUID
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
INSERT INTO tenants (name, api_key_hash) VALUES ($1, $2)
ON CONFLICT (name) DO UPDATE SET api_key_hash = EXCLUDED.api_key_hash
RETURNING id`, demoTenantName, sum[:]).Scan(&tenantID); err != nil {
			return fmt.Errorf("demo tenant: %w", err)
		}
		err := tx.QueryRow(ctx, `
SELECT id FROM endpoints WHERE tenant_id = $1 ORDER BY created_at ASC LIMIT 1`, tenantID).Scan(&endpointID)
		if store.IsNotFound(err) {
			err = tx.QueryRow(ctx, `
INSERT INTO endpoints (tenant_id, url, event_types, secrets)
VALUES ($1, $2, '{}'::text[], $3)
RETURNING id`, tenantID, targetURL, [][]byte{sealed}).Scan(&endpointID)
		} else if err == nil {
			_, err = tx.Exec(ctx, `
UPDATE endpoints SET
    url = $2,
    secrets = $3,
    event_types = '{}'::text[],
    disabled_at = NULL,
    consecutive_failures = 0,
    circuit_open_until = NULL,
    first_failure_at = NULL
WHERE id = $1 AND tenant_id = $4`, endpointID, targetURL, [][]byte{sealed}, tenantID)
		}
		if err != nil {
			return fmt.Errorf("demo endpoint: %w", err)
		}
		// Every other endpoint is disabled, including ones created before this
		// process became a sandbox. The sender also refuses non-loopback dials.
		if _, err := tx.Exec(ctx, `
UPDATE endpoints SET disabled_at = now()
WHERE disabled_at IS NULL AND id <> $1`, endpointID); err != nil {
			return fmt.Errorf("demo disable other endpoints: %w", err)
		}
		return nil
	})
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	return tenantID, endpointID, nil
}

func (rt *Runtime) messageCount(ctx context.Context) (int64, error) {
	var n int64
	err := rt.store.Pool.QueryRow(ctx, `SELECT count(*) FROM messages WHERE tenant_id = $1`, rt.tenantID).Scan(&n)
	return n, err
}

// trimFinished drops the oldest finished messages so a busy sandbox cannot
// grow without bound. Queued and running deliveries are left alone.
func (rt *Runtime) trimFinished(ctx context.Context) error {
	const drop = `
WITH old AS (
    SELECT m.id FROM messages m
    WHERE m.tenant_id = $1
      AND NOT EXISTS (
          SELECT 1 FROM deliveries d
          WHERE d.message_id = m.id AND d.state IN ('queued', 'running')
      )
    ORDER BY m.created_at ASC
    LIMIT 100
)`
	return pgx.BeginFunc(ctx, rt.store.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, drop+`
DELETE FROM deliveries WHERE message_id IN (SELECT id FROM old)`, rt.tenantID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, drop+`
DELETE FROM messages WHERE id IN (SELECT id FROM old)`, rt.tenantID)
		return err
	})
}
