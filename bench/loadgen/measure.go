package main

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Every query below filters on the run's Idempotency-Key prefix, so a results
// database can hold several runs. LIKE prefixes come from idemPrefix and contain
// no wildcard characters (run ids are validated in main).

// progress counts the run's deliveries by state.
type progress struct {
	total, succeeded, dead, unfinished int
}

func runProgress(ctx context.Context, pool *pgxpool.Pool, run string) (progress, error) {
	var p progress
	err := pool.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE d.state = 'succeeded'),
		       count(*) FILTER (WHERE d.state = 'dead'),
		       count(*) FILTER (WHERE d.state IN ('queued', 'running'))
		FROM deliveries d JOIN messages m ON m.id = d.message_id
		WHERE m.idempotency_key LIKE $1 || '%'`, run+"-").Scan(&p.total, &p.succeeded, &p.dead, &p.unfinished)
	return p, err
}

// awaitDeliveries polls until every delivery of the run is succeeded or dead,
// or until timeout. It returns how long it waited.
func awaitDeliveries(ctx context.Context, pool *pgxpool.Pool, run string, timeout time.Duration) (time.Duration, error) {
	start := time.Now()
	for {
		p, err := runProgress(ctx, pool, run)
		if err != nil {
			return time.Since(start), err
		}
		if p.unfinished == 0 || time.Since(start) >= timeout {
			return time.Since(start), nil
		}
		select {
		case <-ctx.Done():
			return time.Since(start), ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// deliveryStats reads back the deliveries of messages submitted in the
// measured window. End-to-end time is messages.created_at (the publish
// transaction's timestamp) to deliveries.finished_at of the successful attempt.
func deliveryStats(ctx context.Context, pool *pgxpool.Pool, run string, windowStart, windowEnd time.Time) (DeliveryStats, error) {
	var out DeliveryStats
	measured := idemPrefix(run, phaseMeasured)
	err := pool.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE d.state = 'succeeded'),
		       count(*) FILTER (WHERE d.state = 'dead'),
		       count(*) FILTER (WHERE d.state IN ('queued', 'running'))
		FROM deliveries d JOIN messages m ON m.id = d.message_id
		WHERE m.idempotency_key LIKE $1 || '%'`, measured).Scan(&out.Deliveries, &out.Succeeded, &out.Dead, &out.Unfinished)
	if err != nil {
		return out, fmt.Errorf("count deliveries: %w", err)
	}
	rows, err := pool.Query(ctx, `
		SELECT (EXTRACT(EPOCH FROM d.finished_at - m.created_at) * 1000)::float8
		FROM deliveries d JOIN messages m ON m.id = d.message_id
		WHERE m.idempotency_key LIKE $1 || '%' AND d.state = 'succeeded'`, measured)
	if err != nil {
		return out, fmt.Errorf("end-to-end query: %w", err)
	}
	waits := make([]float64, 0, out.Succeeded)
	for rows.Next() {
		var v float64
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return out, err
		}
		waits = append(waits, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	out.EndToEnd = summarize(waits)

	var inWindow int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM deliveries d JOIN messages m ON m.id = d.message_id
		WHERE m.idempotency_key LIKE $1 || '%' AND d.state = 'succeeded'
		  AND d.finished_at >= $2 AND d.finished_at < $3`, run+"-", windowStart, windowEnd).Scan(&inWindow); err != nil {
		return out, fmt.Errorf("in-window count: %w", err)
	}
	out.InWindowRate = float64(inWindow) / windowEnd.Sub(windowStart).Seconds()
	return out, nil
}

// stateCounts counts all deliveries by state (drain runs use a dedicated database).
func stateCounts(ctx context.Context, pool *pgxpool.Pool) (succeeded, backlog int, err error) {
	err = pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE state = 'succeeded'),
		       count(*) FILTER (WHERE state IN ('queued', 'running'))
		FROM deliveries`).Scan(&succeeded, &backlog)
	return succeeded, backlog, err
}

// measureDrain counts deliveries finished during the window after warmup.
func measureDrain(ctx context.Context, pool *pgxpool.Pool, warmup, window time.Duration) (DrainStats, error) {
	out := DrainStats{WarmupSeconds: warmup.Seconds(), WindowSeconds: window.Seconds()}
	if err := sleep(ctx, warmup); err != nil {
		return out, err
	}
	before, backlogStart, err := stateCounts(ctx, pool)
	if err != nil {
		return out, err
	}
	start := time.Now()
	if err := sleep(ctx, window); err != nil {
		return out, err
	}
	after, backlogEnd, err := stateCounts(ctx, pool)
	if err != nil {
		return out, err
	}
	elapsed := time.Since(start)
	out.WindowSeconds = elapsed.Seconds()
	out.BacklogStart, out.BacklogEnd = backlogStart, backlogEnd
	out.Succeeded = after - before
	out.PerSecond = float64(out.Succeeded) / elapsed.Seconds()
	out.BacklogDrained = backlogEnd == 0
	return out, nil
}

// heldRows lists the deliveries a worker held when it died.
func heldRows(ctx context.Context, pool *pgxpool.Pool, workerID string) ([]string, error) {
	rows, err := pool.Query(ctx, `SELECT id::text FROM deliveries WHERE locked_by = $1 AND state = 'running'`, workerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// killWorker sends SIGKILL to pid after delay and records the rows it held.
func killWorker(ctx context.Context, pool *pgxpool.Pool, pid int, workerID string, delay time.Duration) (killedAt time.Time, held []string, err error) {
	if err := sleep(ctx, delay); err != nil {
		return time.Time{}, nil, err
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		return time.Time{}, nil, fmt.Errorf("kill -9 %d: %w", pid, err)
	}
	killedAt = time.Now()
	// The process is gone once SIGKILL is delivered; give an in-flight commit on
	// the server side a moment to land before snapshotting.
	if err := sleep(ctx, 200*time.Millisecond); err != nil {
		return killedAt, nil, err
	}
	held, err = heldRows(ctx, pool, workerID)
	return killedAt, held, err
}

// chaosStats checks recovery of the held rows and the run-wide invariants.
func chaosStats(ctx context.Context, pool *pgxpool.Pool, run, workerID string, killedAt time.Time, killedAfter time.Duration, held []string) (ChaosStats, error) {
	out := ChaosStats{WorkerID: workerID, KilledAfter: killedAfter.Seconds(), HeldAtKill: len(held)}
	if len(held) > 0 {
		var last *time.Time
		if err := pool.QueryRow(ctx, `
			SELECT count(*) FILTER (WHERE state = 'succeeded'), max(finished_at) FILTER (WHERE state = 'succeeded')
			FROM deliveries WHERE id = ANY($1::uuid[])`, held).Scan(&out.Recovered, &last); err != nil {
			return out, fmt.Errorf("held rows: %w", err)
		}
		if last != nil {
			out.RecoverySeconds = last.Sub(killedAt).Seconds()
		}
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM deliveries d JOIN messages m ON m.id = d.message_id
		WHERE m.idempotency_key LIKE $1 || '%' AND d.state = 'running'`, run+"-").Scan(&out.StuckRunning); err != nil {
		return out, err
	}
	err := pool.QueryRow(ctx, `
		SELECT count(*) FROM messages m
		WHERE m.idempotency_key LIKE $1 || '%'
		  AND NOT EXISTS (SELECT 1 FROM deliveries d WHERE d.message_id = m.id AND d.state = 'succeeded')`, run+"-").Scan(&out.WithoutSuccess)
	return out, err
}

// tableStats snapshots the queue tables' tuple and vacuum counters.
func tableStats(ctx context.Context, pool *pgxpool.Pool) ([]TableStats, error) {
	rows, err := pool.Query(ctx, `
		SELECT relname, n_live_tup, n_dead_tup, autovacuum_count, n_tup_hot_upd, n_tup_upd,
		       pg_total_relation_size(relid)
		FROM pg_stat_user_tables
		WHERE relname IN ('deliveries', 'endpoints', 'messages', 'delivery_attempts')
		ORDER BY relname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TableStats
	for rows.Next() {
		var t TableStats
		if err := rows.Scan(&t.Table, &t.LiveTuples, &t.DeadTuples, &t.Autovacuums, &t.HOTUpdates, &t.Updates, &t.TotalSizeBytes); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return errors.Join(ctx.Err(), context.Cause(ctx))
	case <-t.C:
		return nil
	}
}
