package store_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/store/db"
	"github.com/atomicman57/hookrelay/internal/testutil"
)

func TestMain(m *testing.M) { testutil.Main(m) }

func TestMigrationsUpDown(t *testing.T) {
	pool := testutil.NewEmptyPool(t)
	ctx := t.Context()
	up, err := store.MigrateUp(ctx, pool)
	if err != nil || len(up) != 2 || up[0] != 1 || up[1] != 2 {
		t.Fatalf("up = %v, %v", up, err)
	}
	var fillfactor string
	if err := pool.QueryRow(ctx, `SELECT array_to_string(reloptions, ',') FROM pg_class WHERE relname = 'deliveries'`).Scan(&fillfactor); err != nil {
		t.Fatal(err)
	}
	if fillfactor != "fillfactor=70,autovacuum_vacuum_scale_factor=0.02" {
		t.Fatalf("deliveries reloptions = %q", fillfactor)
	}
	for _, idx := range []string{"deliveries_claim_idx", "deliveries_lease_idx"} {
		var pred string
		if err := pool.QueryRow(ctx, `SELECT pg_get_expr(indpred, indrelid) FROM pg_index WHERE indexrelid = $1::regclass`, idx).Scan(&pred); err != nil || pred == "" {
			t.Fatalf("%s should be partial, pred=%q err=%v", idx, pred, err)
		}
	}
	again, err := store.MigrateUp(ctx, pool)
	if err != nil || len(again) != 0 {
		t.Fatalf("second up should be a no-op: %v, %v", again, err)
	}
	down, err := store.MigrateDown(ctx, pool)
	if err != nil || len(down) != 2 || down[0] != 2 || down[1] != 1 {
		t.Fatalf("down = %v, %v", down, err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname='public' AND tablename IN ('tenants','endpoints','messages','deliveries','delivery_attempts')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("tables left after down: %d (%v)", n, err)
	}
	var enumExists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_type WHERE typname='delivery_state')`).Scan(&enumExists); err != nil || enumExists {
		t.Fatalf("enum remains: %v %v", enumExists, err)
	}
	if up, err := store.MigrateUp(ctx, pool); err != nil || len(up) != 2 {
		t.Fatalf("up after down: %v %v", up, err)
	}
}

// TDD test (1), store level: concurrent claims never double-assign. Run with -race.
func TestClaimConcurrentNeverDoubleAssigns(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	const rows, workers, batch = 5000, 50, 10
	testutil.Deliveries(t, pool, rows)

	var mu sync.Mutex
	seen := make(map[uuid.UUID]string, rows)
	var dup []uuid.UUID
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := range workers {
		wg.Go(func() {
			id := "worker-" + string(rune('A'+w%26)) + uuid.NewString()[:4]
			for {
				got, err := s.Claim(context.Background(), id, batch, 30*time.Second, 100, 0)
				if err != nil {
					errs <- err
					return
				}
				if len(got) == 0 {
					return
				}
				mu.Lock()
				for _, d := range got {
					if _, ok := seen[d.ID]; ok {
						dup = append(dup, d.ID)
					}
					seen[d.ID] = id
					if d.Attempt != 1 || d.State != db.DeliveryStateRunning || d.LockedBy == nil || *d.LockedBy != id {
						t.Errorf("claimed row not stamped correctly: %+v", d)
					}
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("claim: %v", err)
	}
	if len(dup) > 0 {
		t.Fatalf("%d deliveries claimed twice, e.g. %v", len(dup), dup[0])
	}
	if len(seen) != rows {
		t.Fatalf("claimed %d distinct rows, want %d", len(seen), rows)
	}
	if c := testutil.StateCounts(t, pool); c["running"] != rows {
		t.Fatalf("state counts = %v", c)
	}
}

// TDD test (2), store level: a stale attempt cannot finish.
func TestFinishIsFencedByAttempt(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	testutil.Deliveries(t, pool, 1)

	first := claimOne(t, s, "w1")
	expireLeases(t, pool)
	if _, err := s.Reap(ctx, 10); err != nil {
		t.Fatal(err)
	}
	second := claimOne(t, s, "w2")
	if second.ID != first.ID || second.Attempt != 2 {
		t.Fatalf("re-claim got attempt %d on %v", second.Attempt, second.ID)
	}

	now := time.Now()
	ok, err := s.Finish(ctx, store.Finish{ID: first.ID, Attempt: first.Attempt, State: db.DeliveryStateSucceeded, RunAt: now, FinishedAt: &now})
	if err != nil || ok {
		t.Fatalf("stale worker (attempt 1) finished: ok=%v err=%v", ok, err)
	}
	ok, err = s.Finish(ctx, store.Finish{ID: second.ID, Attempt: second.Attempt, State: db.DeliveryStateSucceeded, RunAt: now, FinishedAt: &now})
	if err != nil || !ok {
		t.Fatalf("current worker could not finish: ok=%v err=%v", ok, err)
	}
	ok, err = s.Finish(ctx, store.Finish{ID: second.ID, Attempt: second.Attempt, State: db.DeliveryStateQueued, RunAt: now})
	if err != nil || ok {
		t.Fatalf("finishing a non-running row must be fenced too: ok=%v err=%v", ok, err)
	}
	d, err := s.Q.GetDelivery(ctx, first.ID)
	if err != nil || d.State != db.DeliveryStateSucceeded || d.LockedBy != nil || d.LeaseExpiresAt != nil {
		t.Fatalf("final row = %+v, %v", d, err)
	}
}

// TDD test (3), store level: the reaper requeues expired leases and kills at max attempts.
func TestReapRequeuesAndKillsAtMaxAttempts(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	testutil.Deliveries(t, pool, 3)
	const maxAttempts = 3

	claimed, err := s.Claim(ctx, "w", 3, 30*time.Second, 100, 0)
	if err != nil || len(claimed) != 3 {
		t.Fatalf("claim: %d %v", len(claimed), err)
	}
	expired, atMax, live := claimed[0].ID, claimed[1].ID, claimed[2].ID
	if _, err := pool.Exec(ctx, `UPDATE deliveries SET lease_expires_at = now() - interval '1 second' WHERE id = ANY($1)`, []uuid.UUID{expired, atMax}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE deliveries SET attempt = $2 WHERE id = $1`, atMax, maxAttempts); err != nil {
		t.Fatal(err)
	}

	reaped, err := s.Reap(ctx, maxAttempts)
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]db.DeliveryState{}
	for _, r := range reaped {
		got[r.ID] = r.State
	}
	if len(got) != 2 || got[expired] != db.DeliveryStateQueued || got[atMax] != db.DeliveryStateDead {
		t.Fatalf("reaped = %+v", reaped)
	}
	if d, _ := s.Q.GetDelivery(ctx, live); d.State != db.DeliveryStateRunning {
		t.Fatalf("live lease was reaped: %+v", d)
	}
	if d, _ := s.Q.GetDelivery(ctx, atMax); d.FinishedAt == nil || d.LockedBy != nil {
		t.Fatalf("dead row should have finished_at and no lock: %+v", d)
	}
	if again, _ := s.Reap(ctx, maxAttempts); len(again) != 0 {
		t.Fatalf("second reap should be empty, got %d", len(again))
	}
}

func TestReleaseRunningGivesAttemptBack(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	testutil.Deliveries(t, pool, 4)
	if _, err := s.Claim(ctx, "mine", 3, 30*time.Second, 100, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx, "other", 1, 30*time.Second, 100, 0); err != nil {
		t.Fatal(err)
	}
	n, err := s.ReleaseRunning(context.WithoutCancel(ctx), "mine")
	if err != nil || n != 3 {
		t.Fatalf("released %d, %v", n, err)
	}
	var queuedAttempt0, otherRunning int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state='queued' AND attempt=0 AND locked_by IS NULL),
		count(*) FILTER (WHERE state='running' AND locked_by='other') FROM deliveries`).Scan(&queuedAttempt0, &otherRunning); err != nil {
		t.Fatal(err)
	}
	if queuedAttempt0 != 3 || otherRunning != 1 {
		t.Fatalf("queued@0=%d other running=%d", queuedAttempt0, otherRunning)
	}
}

func TestClaimSkipsDisabledAndOpenCircuit(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	ep := testutil.Deliveries(t, pool, 2)
	if _, err := pool.Exec(ctx, `UPDATE endpoints SET circuit_open_until = now() + interval '1 minute' WHERE id = $1`, ep); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Claim(ctx, "w", 10, time.Minute, 100, 0); len(got) != 0 {
		t.Fatalf("claimed %d deliveries for an open circuit", len(got))
	}
	if _, err := pool.Exec(ctx, `UPDATE endpoints SET circuit_open_until = now() - interval '1 second', disabled_at = now() WHERE id = $1`, ep); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Claim(ctx, "w", 10, time.Minute, 100, 0); len(got) != 0 {
		t.Fatalf("claimed %d deliveries for a disabled endpoint", len(got))
	}
	if _, err := pool.Exec(ctx, `UPDATE endpoints SET disabled_at = NULL WHERE id = $1`, ep); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Claim(ctx, "w", 10, time.Minute, 100, 0); len(got) != 2 {
		t.Fatalf("probe after cooldown should claim both, got %d", len(got))
	}
}

func TestPublishFanOutAndIdempotency(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	tenant := testutil.Tenant(t, pool, "acme", "k1")
	all := testutil.Endpoint(t, pool, tenant, "https://a.example/hook", nil)
	orders := testutil.Endpoint(t, pool, tenant, "https://b.example/hook", []string{"order.created"})
	testutil.Endpoint(t, pool, tenant, "https://c.example/hook", []string{"invoice.paid"})
	other := testutil.Tenant(t, pool, "other", "k2")
	testutil.Endpoint(t, pool, other, "https://d.example/hook", nil)

	in := store.PublishInput{TenantID: tenant, EventType: "order.created", Payload: []byte(`{"id":1}`),
		IdempotencyKey: "idem-1", RequestHash: []byte("h1"), Notify: true}
	first, err := s.Publish(ctx, in)
	if err != nil || !first.Created || first.Deliveries != 2 {
		t.Fatalf("first publish = %+v, %v", first, err)
	}
	ds, err := s.Q.ListDeliveriesForMessage(ctx, db.ListDeliveriesForMessageParams{MessageID: first.Message.ID, TenantID: tenant})
	if err != nil {
		t.Fatal(err)
	}
	eps := map[uuid.UUID]bool{}
	for _, d := range ds {
		eps[d.EndpointID] = true
	}
	if len(eps) != 2 || !eps[all] || !eps[orders] {
		t.Fatalf("fan-out went to %v", eps)
	}

	replay, err := s.Publish(ctx, in)
	if err != nil || replay.Created || replay.Message.ID != first.Message.ID {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	in.RequestHash = []byte("h2")
	if _, err := s.Publish(ctx, in); !errors.Is(err, store.ErrIdempotencyConflict) {
		t.Fatalf("different body with same key: err = %v, want ErrIdempotencyConflict", err)
	}
	if c := testutil.StateCounts(t, pool); c["queued"] != 2 {
		t.Fatalf("replays must not fan out again: %v", c)
	}
}

func TestPublishConcurrentSameKey(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	tenant := testutil.Tenant(t, pool, "acme", "k1")
	testutil.Endpoint(t, pool, tenant, "https://a.example/hook", nil)
	in := store.PublishInput{TenantID: tenant, EventType: "x", Payload: []byte(`{}`), IdempotencyKey: "same", RequestHash: []byte("h")}
	var wg sync.WaitGroup
	ids := make([]uuid.UUID, 10)
	for i := range ids {
		wg.Go(func() {
			r, err := s.Publish(context.Background(), in)
			if err != nil {
				t.Errorf("publish: %v", err)
				return
			}
			ids[i] = r.Message.ID
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("concurrent same-key publishes returned different messages: %v", ids)
		}
	}
	if c := testutil.StateCounts(t, pool); c["queued"] != 1 {
		t.Fatalf("want exactly one delivery, got %v", c)
	}
}

func TestRetryDeadAndRecoverSince(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	ep := testutil.Deliveries(t, pool, 3)
	if _, err := pool.Exec(ctx, `UPDATE deliveries SET state='dead', attempt=10, finished_at = now() - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	var recent uuid.UUID
	if err := pool.QueryRow(ctx, `UPDATE deliveries SET finished_at = now() WHERE id = (SELECT id FROM deliveries LIMIT 1) RETURNING id`).Scan(&recent); err != nil {
		t.Fatal(err)
	}
	n, err := s.Q.RecoverSince(ctx, db.RecoverSinceParams{TenantID: endpointTenant(t, pool, ep), EndpointID: ep, Since: time.Now().Add(-time.Hour)})
	if err != nil || n != 1 {
		t.Fatalf("recover since 1h requeued %d, %v", n, err)
	}
	if d, _ := s.Q.GetDelivery(ctx, recent); d.State != db.DeliveryStateQueued || d.Attempt != 10 || d.BudgetBase != 10 {
		t.Fatalf("recovered row = %+v", d)
	}
	var old uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM deliveries WHERE state='dead' LIMIT 1`).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Q.RetryDeadDelivery(ctx, db.RetryDeadDeliveryParams{ID: old, TenantID: endpointTenant(t, pool, ep)}); err != nil || n != 1 {
		t.Fatalf("retry dead = %d, %v", n, err)
	}
	if n, _ := s.Q.RetryDeadDelivery(ctx, db.RetryDeadDeliveryParams{ID: old, TenantID: endpointTenant(t, pool, ep)}); n != 0 {
		t.Fatal("retrying a non-dead delivery must be a no-op")
	}
}

func TestCleanerDeletesOldFinished(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	testutil.Deliveries(t, pool, 5)
	if _, err := pool.Exec(ctx, `UPDATE deliveries SET state='succeeded', finished_at = now() - interval '2 days'`); err != nil {
		t.Fatal(err)
	}
	n, err := s.Q.DeleteFinishedBefore(ctx, db.DeleteFinishedBeforeParams{State: db.DeliveryStateSucceeded, Before: time.Now().Add(-24 * time.Hour), Batch: 3})
	if err != nil || n != 3 {
		t.Fatalf("first batch deleted %d, %v", n, err)
	}
	if n, _ = s.Q.DeleteFinishedBefore(ctx, db.DeleteFinishedBeforeParams{State: db.DeliveryStateSucceeded, Before: time.Now().Add(-24 * time.Hour), Batch: 3}); n != 2 {
		t.Fatalf("second batch deleted %d", n)
	}
	if n, _ = s.Q.DeleteOrphanMessages(ctx, db.DeleteOrphanMessagesParams{Before: time.Now().Add(time.Minute), Batch: 100}); n != 5 {
		t.Fatalf("orphan messages deleted %d", n)
	}
}

func TestQueueStats(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	testutil.Deliveries(t, pool, 4)
	if _, err := s.Claim(ctx, "w", 1, time.Minute, 100, 0); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Q.QueueDepth(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[db.DeliveryState]int64{}
	for _, r := range rows {
		got[r.State] = r.N
	}
	if got[db.DeliveryStateQueued] != 3 || got[db.DeliveryStateRunning] != 1 {
		t.Fatalf("depth = %v", got)
	}
	age, err := s.Q.OldestQueuedAgeSeconds(ctx)
	if err != nil || age < 0.5 {
		t.Fatalf("oldest age = %v, %v (seeded 1s in the past)", age, err)
	}
}

func TestSealerRoundTrip(t *testing.T) {
	s, err := store.NewSealer(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.Seal([]byte("whsec_abc"))
	b, _ := s.Seal([]byte("whsec_abc"))
	if bytes.Equal(a, b) {
		t.Fatal("nonce reuse: two seals are identical")
	}
	got, err := s.Open(a)
	if err != nil || string(got) != "whsec_abc" {
		t.Fatalf("open = %q, %v", got, err)
	}
	a[len(a)-1] ^= 1
	if _, err := s.Open(a); err == nil {
		t.Fatal("tampered ciphertext opened")
	}
	if _, err := store.NewSealer([]byte("short")); err == nil {
		t.Fatal("short key accepted")
	}
}

func claimOne(t *testing.T, s *store.Store, worker string) db.Delivery {
	t.Helper()
	got, err := s.Claim(t.Context(), worker, 1, 30*time.Second, 100, 0)
	if err != nil || len(got) != 1 {
		t.Fatalf("claim: %d rows, %v", len(got), err)
	}
	return got[0]
}

func expireLeases(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `UPDATE deliveries SET lease_expires_at = now() - interval '1 second' WHERE state = 'running'`); err != nil {
		t.Fatal(err)
	}
}

func endpointTenant(t *testing.T, pool *pgxpool.Pool, ep uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := pool.QueryRow(t.Context(), `SELECT tenant_id FROM endpoints WHERE id=$1`, ep).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// claimCounts returns how many of got belong to each endpoint.
func claimCounts(got []db.Delivery) map[uuid.UUID]int {
	out := map[uuid.UUID]int{}
	for _, d := range got {
		out[d.EndpointID]++
	}
	return out
}

func runningFor(t *testing.T, pool *pgxpool.Pool, ep uuid.UUID) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM deliveries WHERE endpoint_id=$1 AND state='running'`, ep).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// One endpoint with an old backlog (slow) and one with newer rows (healthy).
func twoEndpoints(t *testing.T, pool *pgxpool.Pool, slowRows, healthyRows int) (slow, healthy uuid.UUID) {
	t.Helper()
	slow = testutil.Deliveries(t, pool, slowRows)
	healthy = testutil.Deliveries(t, pool, healthyRows)
	if _, err := pool.Exec(t.Context(), `UPDATE deliveries SET run_at = now() - interval '1 hour' WHERE endpoint_id = $1`, slow); err != nil {
		t.Fatal(err)
	}
	return slow, healthy
}

func TestClaimPerEndpointCap(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	slow, healthy := twoEndpoints(t, pool, 50, 50)

	// The slow endpoint's rows are oldest, but it only gets cap slots; the rest of
	// the batch is filled from the healthy endpoint (also up to the cap).
	got, err := s.Claim(ctx, "w1", 16, time.Minute, 100, 6)
	if err != nil {
		t.Fatal(err)
	}
	if c := claimCounts(got); c[slow] != 6 || c[healthy] != 6 {
		t.Fatalf("first claim per endpoint = %v, want slow=6 healthy=6", c)
	}
	// Already-running rows count against the cap: the saturated slow endpoint gets
	// nothing more, healthy keeps being claimed up to its own cap.
	if _, err := pool.Exec(ctx, `UPDATE deliveries SET state='succeeded', finished_at=now() WHERE endpoint_id=$1 AND state='running'`, healthy); err != nil {
		t.Fatal(err)
	}
	got, err = s.Claim(ctx, "w2", 16, time.Minute, 100, 6)
	if err != nil {
		t.Fatal(err)
	}
	if c := claimCounts(got); c[slow] != 0 || c[healthy] != 6 {
		t.Fatalf("second claim per endpoint = %v, want slow=0 healthy=6", c)
	}
	if runningFor(t, pool, slow) != 6 || runningFor(t, pool, healthy) != 6 {
		t.Fatal("running per endpoint exceeds the cap")
	}
	// A partially busy endpoint only gets the remaining headroom.
	if _, err := pool.Exec(ctx, `UPDATE deliveries SET state='succeeded', finished_at=now() WHERE id IN (SELECT id FROM deliveries WHERE endpoint_id=$1 AND state='running' LIMIT 3)`, slow); err != nil {
		t.Fatal(err)
	}
	got, err = s.Claim(ctx, "w3", 16, time.Minute, 100, 6)
	if err != nil {
		t.Fatal(err)
	}
	if c := claimCounts(got); c[slow] != 3 || c[healthy] != 0 {
		t.Fatalf("third claim per endpoint = %v, want slow=3 healthy=0", c)
	}
	// Rows locked by the over-fetch but not claimed are left untouched.
	var queuedTouched int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM deliveries WHERE state='queued' AND (attempt<>0 OR locked_by IS NOT NULL)`).Scan(&queuedTouched); err != nil || queuedTouched != 0 {
		t.Fatalf("over-fetched rows modified: %d %v", queuedTouched, err)
	}
}

func TestClaimCapZeroIsUnlimited(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	slow, healthy := twoEndpoints(t, pool, 50, 50)
	got, err := s.Claim(t.Context(), "w", 16, time.Minute, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if c := claimCounts(got); c[slow] != 16 || c[healthy] != 0 {
		t.Fatalf("uncapped claim per endpoint = %v, want oldest-first slow=16", c)
	}
	got, err = s.Claim(t.Context(), "w", 100, time.Minute, 100, 0)
	if err != nil || len(got) != 84 {
		t.Fatalf("uncapped claim got %d rows, want the remaining 84: %v", len(got), err)
	}
}

// A saturated endpoint with a large, older backlog must not shadow other
// endpoints' rows: the scan skips it instead of filling its window with them.
func TestClaimCapSaturatedBacklogDoesNotStarveOthers(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	slow, healthy := twoEndpoints(t, pool, 2000, 10)
	if got, err := s.Claim(ctx, "slow-holder", 8, time.Minute, 100, 8); err != nil || claimCounts(got)[slow] != 8 {
		t.Fatalf("saturate slow: %v %v", claimCounts(got), err)
	}
	got, err := s.Claim(ctx, "w", 4, time.Minute, 100, 8)
	if err != nil {
		t.Fatal(err)
	}
	if c := claimCounts(got); c[healthy] != 4 || c[slow] != 0 {
		t.Fatalf("claim behind a saturated backlog = %v, want healthy=4", c)
	}
}

// Concurrent capped claims (with completions in between) never hand the same row
// to two workers, and every row is eventually claimed.
func TestClaimCapConcurrentNeverDoubleAssigns(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	const endpoints, perEndpoint, workers, capN = 6, 150, 12, 4
	for range endpoints {
		testutil.Deliveries(t, pool, perEndpoint)
	}
	var mu sync.Mutex
	seen := map[uuid.UUID]bool{}
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	deadline := time.Now().Add(30 * time.Second)
	for w := range workers {
		wg.Go(func() {
			id := fmt.Sprintf("cap-worker-%d-%s", w, uuid.NewString()[:8])
			for time.Now().Before(deadline) {
				got, err := s.Claim(context.Background(), id, 5, 30*time.Second, 100, capN)
				if err != nil {
					errs <- err
					return
				}
				mu.Lock()
				for _, d := range got {
					if seen[d.ID] {
						errs <- errors.New("double claim " + d.ID.String())
					}
					seen[d.ID] = true
				}
				done := len(seen) == endpoints*perEndpoint
				mu.Unlock()
				for _, d := range got {
					if _, err := pool.Exec(context.Background(), `UPDATE deliveries SET state='succeeded', finished_at=now(), locked_by=NULL, lease_expires_at=NULL WHERE id=$1`, d.ID); err != nil {
						errs <- err
						return
					}
				}
				if done {
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if len(seen) != endpoints*perEndpoint {
		t.Fatalf("claimed %d distinct rows, want %d", len(seen), endpoints*perEndpoint)
	}
}

// When one endpoint's backlog fills the whole scan window, the cap trims the batch
// and Claim immediately claims again so other endpoints fill the remaining slots.
func TestClaimCapRefillsTrimmedBatchFromOtherEndpoints(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	slow, h1 := twoEndpoints(t, pool, 200, 50)
	h2 := testutil.Deliveries(t, pool, 50)
	if _, err := pool.Exec(ctx, `UPDATE deliveries SET run_at = now() - CASE WHEN endpoint_id=$1 THEN interval '30 minutes' ELSE interval '10 minutes' END WHERE endpoint_id IN ($1, $2)`, h1, h2); err != nil {
		t.Fatal(err)
	}
	got, err := s.Claim(ctx, "w", 16, time.Minute, 100, 6)
	if err != nil {
		t.Fatal(err)
	}
	if c := claimCounts(got); len(got) != 16 || c[slow] != 6 || c[h1] != 6 || c[h2] != 4 {
		t.Fatalf("claimed %d: slow=%d h1=%d h2=%d, want 16 = 6+6+4", len(got), c[slow], c[h1], c[h2])
	}
}
