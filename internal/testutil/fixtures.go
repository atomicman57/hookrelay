package testutil

import (
	"context"
	"crypto/sha256"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Tenant inserts a tenant whose API key is apiKey and returns its id.
func Tenant(t testing.TB, pool *pgxpool.Pool, name, apiKey string) uuid.UUID {
	t.Helper()
	h := sha256.Sum256([]byte(apiKey))
	var id uuid.UUID
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO tenants (name, api_key_hash) VALUES ($1, $2) RETURNING id`, name, h[:]).Scan(&id); err != nil {
		t.Fatalf("insert tenant: %v", err)
	}
	return id
}

// Endpoint inserts an endpoint with one (unsealed, test-only) secret.
func Endpoint(t testing.TB, pool *pgxpool.Pool, tenantID uuid.UUID, url string, eventTypes []string) uuid.UUID {
	t.Helper()
	if eventTypes == nil {
		eventTypes = []string{}
	}
	var id uuid.UUID
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO endpoints (tenant_id, url, event_types, secrets) VALUES ($1, $2, $3, $4) RETURNING id`,
		tenantID, url, eventTypes, [][]byte{[]byte("test-secret")}).Scan(&id); err != nil {
		t.Fatalf("insert endpoint: %v", err)
	}
	return id
}

// Deliveries creates one tenant, one endpoint and n messages with one queued,
// due delivery each (set-based, fast even for n = 5000). Returns the endpoint id.
func Deliveries(t testing.TB, pool *pgxpool.Pool, n int) uuid.UUID {
	t.Helper()
	tenant := Tenant(t, pool, "tenant-"+randHex(4), "key-"+randHex(8))
	ep := Endpoint(t, pool, tenant, "https://example.com/hook", nil)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		WITH m AS (
			INSERT INTO messages (tenant_id, event_type, payload, idempotency_key, request_hash)
			SELECT $1, 'test.event', '{}'::jsonb, 'k-' || g, '\x00'::bytea FROM generate_series(1, $3::int) g
			RETURNING id
		)
		INSERT INTO deliveries (message_id, endpoint_id, run_at)
		SELECT m.id, $2, now() - interval '1 second' FROM m`, tenant, ep, n); err != nil {
		t.Fatalf("seed deliveries: %v", err)
	}
	return ep
}

// StateCounts returns count(*) per delivery state.
func StateCounts(t testing.TB, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT state::text, count(*) FROM deliveries GROUP BY state`)
	if err != nil {
		t.Fatalf("state counts: %v", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			t.Fatal(err)
		}
		out[s] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
