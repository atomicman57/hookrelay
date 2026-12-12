// Package store owns Postgres: the pool, migrations, sqlc-generated queries
// (package db) and thin wrappers around the hot-path SQL from blueprint 6.
//
// The engine owns claim scheduling, fencing decisions and shutdown ordering.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/atomicman57/hookrelay/internal/store/db"
)

// Store bundles the pool and the generated queries.
type Store struct {
	Pool *pgxpool.Pool
	Q    *db.Queries
}

// Open creates a pgx pool and verifies connectivity.
func Open(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("store: invalid database configuration")
	}
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	cfg.HealthCheckPeriod = 30 * time.Second
	if cfg.MaxConns > 32 {
		cfg.MaxConns = 32
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open pool: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

// New wraps an open pool.
func New(pool *pgxpool.Pool) *Store { return &Store{Pool: pool, Q: db.New(pool)} }

// Ping is used by /readyz.
func (s *Store) Ping(ctx context.Context) error { return s.Pool.Ping(ctx) }

// Tx runs fn in one transaction: commit on nil, rollback on error or panic.
// Keep these short: never call out over the network inside fn.
func (s *Store) Tx(ctx context.Context, fn func(q *db.Queries) error) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error { return fn(s.Q.WithTx(tx)) })
}

// claimOverfetch is how many candidate rows a capped claim locks per row it may
// claim, so the per-endpoint cap can drop a busy endpoint's excess and still fill
// the batch from other endpoints.
const claimOverfetch = 4

// claimRounds bounds the extra claims made when the cap trimmed a batch.
const claimRounds = 4

// Claim runs ClaimDeliveries: marks up to batch due deliveries running for workerID,
// increments attempt (the fencing token) and sets lease_expires_at = now() + lease.
// maxInflight > 0 caps running deliveries per endpoint across all workers (soft:
// concurrent claims can overshoot it briefly); 0 means unlimited. When the cap
// trimmed the batch (one endpoint filled the scan window), it claims again right
// away: that endpoint is now at its cap and skipped, so other endpoints' rows fill
// the remaining slots instead of waiting for the next poll.
func (s *Store) Claim(ctx context.Context, workerID string, batch int, lease time.Duration, maxAttempts, maxInflight int) ([]db.Delivery, error) {
	batch = max(0, min(batch, 1<<20))
	maxInflight = max(0, min(maxInflight, 1<<20))
	var out []db.Delivery
	for round := 0; round < claimRounds && len(out) < batch; round++ {
		want := batch - len(out)
		scan := want
		if maxInflight > 0 {
			scan = want * claimOverfetch
		}
		rows, err := s.Q.ClaimDeliveries(ctx, db.ClaimDeliveriesParams{
			WorkerID:    workerID,
			MaxAttempts: int32(max(1, min(maxAttempts, 1<<20))),
			Lease:       pgtype.Interval{Microseconds: lease.Microseconds(), Valid: true},
			MaxInflight: int32(maxInflight), //nolint:gosec // bounded above
			Scan:        int32(scan),        //nolint:gosec // bounded above
			Batch:       int32(want),        //nolint:gosec // bounded above
		})
		if err != nil {
			return out, err
		}
		for _, r := range rows {
			out = append(out, r.Delivery)
		}
		if len(rows) == 0 || int(rows[0].Scanned) <= len(rows) {
			break // nothing due, or nothing was trimmed by the cap
		}
	}
	return out, nil
}

// Finish is the fenced result write.
type Finish struct {
	ID         uuid.UUID
	Attempt    int32 // the attempt this worker claimed; the fencing token
	State      db.DeliveryState
	RunAt      time.Time  // next run for queued; informational for terminal states
	FinishedAt *time.Time // set for terminal states
}

// Finish runs FinishDelivery. ok=false means 0 rows matched: this worker lost
// the lease (it was reaped and possibly re-claimed) and must discard its result.
func (s *Store) Finish(ctx context.Context, f Finish) (ok bool, err error) {
	n, err := s.Q.FinishDelivery(ctx, db.FinishDeliveryParams{
		ID: f.ID, Attempt: f.Attempt, State: f.State, RunAt: f.RunAt, FinishedAt: f.FinishedAt,
	})
	return n == 1, err
}

// Reap runs ReapExpired: expired leases go back to queued, or to dead when
// attempt >= maxAttempts. Safe on every replica (SKIP LOCKED, batch of 100).
func (s *Store) Reap(ctx context.Context, maxAttempts int) ([]db.ReapExpiredRow, error) {
	return s.Q.ReapExpired(ctx, int32(max(1, min(maxAttempts, 1<<20)))) //nolint:gosec // bounded above
}

// ReleaseRunning hands back every lease held by workerID with attempt-1.
// Call it with a context that survives cancellation (context.WithoutCancel).
func (s *Store) ReleaseRunning(ctx context.Context, workerID string) (int64, error) {
	return s.Q.ReleaseRunning(ctx, workerID)
}

// IsNotFound reports whether err is pgx's no-rows error.
func IsNotFound(err error) bool { return errors.Is(err, pgx.ErrNoRows) }
