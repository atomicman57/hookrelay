package store_test

import (
	"bytes"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/store/db"
	"github.com/atomicman57/hookrelay/internal/testutil"
	"github.com/google/uuid"
)

func TestTenantScopedDeliveryQueries(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	ep := testutil.Deliveries(t, pool, 1)
	other := testutil.Tenant(t, pool, "other", "other-key")
	var id, msg uuid.UUID
	if err := pool.QueryRow(ctx, `UPDATE deliveries SET state='dead', finished_at=now() RETURNING id,message_id`).Scan(&id, &msg); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.Q.ListDeliveriesForMessage(ctx, db.ListDeliveriesForMessageParams{MessageID: msg, TenantID: other}); err != nil || len(rows) != 0 {
		t.Fatalf("foreign read: %d %v", len(rows), err)
	}
	if n, err := s.Q.RetryDeadDelivery(ctx, db.RetryDeadDeliveryParams{ID: id, TenantID: other}); err != nil || n != 0 {
		t.Fatalf("foreign retry: %d %v", n, err)
	}
	if n, err := s.Q.RecoverSince(ctx, db.RecoverSinceParams{EndpointID: ep, TenantID: other, Since: time.Now().Add(-time.Hour)}); err != nil || n != 0 {
		t.Fatalf("foreign recover: %d %v", n, err)
	}
	testutil.Endpoint(t, pool, other, "https://other.example", nil)
	if n, err := s.Q.FanOutDeliveries(ctx, db.FanOutDeliveriesParams{MessageID: msg, TenantID: other, EventType: "test.event"}); err != nil || n != 0 {
		t.Fatalf("foreign fanout: %d %v", n, err)
	}
}

func TestPublishConcurrentCountsAndDisabled(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	tenant := testutil.Tenant(t, pool, "publisher", "key")
	for range 4 {
		testutil.Endpoint(t, pool, tenant, "https://example.com", nil)
	}
	disabled := testutil.Endpoint(t, pool, tenant, "https://disabled.example", nil)
	if err := s.Q.DisableEndpoint(ctx, disabled); err != nil {
		t.Fatal(err)
	}
	const requests = 40
	start := make(chan struct{})
	ids := make(chan uuid.UUID, requests)
	errs := make(chan error, requests)
	var wg sync.WaitGroup
	for range requests {
		wg.Go(func() {
			<-start
			res, err := s.Publish(ctx, store.PublishInput{TenantID: tenant, EventType: "x", Payload: []byte(`{}`), IdempotencyKey: "same", RequestHash: bytes.Repeat([]byte{1}, 32), Notify: true})
			if err != nil {
				errs <- err
				return
			}
			ids <- res.Message.ID
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	close(ids)
	for err := range errs {
		t.Fatal(err)
	}
	var original uuid.UUID
	for id := range ids {
		if original == uuid.Nil {
			original = id
		}
		if id != original {
			t.Fatal("different messages returned")
		}
	}
	var messages, deliveries int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM messages),(SELECT count(*) FROM deliveries)`).Scan(&messages, &deliveries); err != nil || messages != 1 || deliveries != 4 {
		t.Fatalf("messages=%d deliveries=%d err=%v", messages, deliveries, err)
	}
}

func TestTransactionRollsBackErrorAndPanic(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()
	boom := errors.New("abort")
	insert := func(q *db.Queries) error {
		_, err := q.CreateTenant(ctx, db.CreateTenantParams{Name: "rollback", ApiKeyHash: []byte("hash")})
		return err
	}
	if err := s.Tx(ctx, func(q *db.Queries) error {
		if err := insert(q); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("transaction: %v", err)
	}
	func() {
		defer func() {
			value := recover()
			err, ok := value.(error)
			if !ok || !errors.Is(err, boom) {
				t.Error("panic not preserved")
			}
		}()
		_ = s.Tx(ctx, func(q *db.Queries) error {
			if err := insert(q); err != nil {
				t.Fatal(err)
			}
			panic(boom)
		})
	}()
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM tenants`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rolled back rows=%d err=%v", count, err)
	}
}

func TestSealerRejectsTruncation(t *testing.T) {
	sealer, err := store.NewSealer(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	for n := range 28 {
		if _, err := sealer.Open(make([]byte, n)); err == nil {
			t.Fatalf("accepted length %d", n)
		}
	}
	for _, n := range []int{0, 16, 24, 31, 33} {
		if _, err := store.NewSealer(make([]byte, n)); err == nil {
			t.Fatalf("accepted key length %d", n)
		}
	}
}

func TestInvalidDatabaseConfigDoesNotLeak(t *testing.T) {
	_, err := store.Open(t.Context(), "postgres://user:secret-password@host:invalid/db")
	if err == nil || bytes.Contains([]byte(err.Error()), []byte("secret-password")) {
		t.Fatalf("invalid config error: %v", err)
	}
}

func TestReplayBudgetFencingAndReap(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ep := testutil.Deliveries(t, pool, 1)
	ctx := t.Context()
	first, err := s.Claim(ctx, "original", 1, time.Minute, 100, 0)
	if err != nil || len(first) != 1 {
		t.Fatalf("claim %v %v", first, err)
	}
	d := first[0]
	now := time.Now()
	if err := s.Q.InsertAttempt(ctx, db.InsertAttemptParams{DeliveryID: d.ID, Attempt: d.Attempt, StartedAt: now, Outcome: "permanent"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Finish(ctx, store.Finish{ID: d.ID, Attempt: 1, State: db.DeliveryStateDead, RunAt: now, FinishedAt: &now}); err != nil || !ok {
		t.Fatalf("finish %v %v", ok, err)
	}
	var tenant uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT tenant_id FROM endpoints WHERE id=$1`, ep).Scan(&tenant); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Q.RetryDeadDelivery(ctx, db.RetryDeadDeliveryParams{ID: d.ID, TenantID: tenant}); err != nil || n != 1 {
		t.Fatalf("retry %d %v", n, err)
	}
	second, err := s.Claim(ctx, "replayed", 1, time.Minute, 100, 0)
	if err != nil || len(second) != 1 || second[0].Attempt != 2 || second[0].BudgetBase != 1 {
		t.Fatalf("replay %v %v", second, err)
	}
	if ok, err := s.Finish(ctx, store.Finish{ID: d.ID, Attempt: 1, State: db.DeliveryStateSucceeded, RunAt: now}); err != nil || ok {
		t.Fatalf("stale finish %v %v", ok, err)
	}
	if err := s.Q.InsertAttempt(ctx, db.InsertAttemptParams{DeliveryID: d.ID, Attempt: 2, StartedAt: now, Outcome: "retry"}); err != nil {
		t.Fatal(err)
	}
	// A release must never reuse an attempt that has an audit record.
	if n, err := s.ReleaseRunning(ctx, "replayed"); err != nil || n != 0 {
		t.Fatalf("release recorded attempt %d %v", n, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE deliveries SET lease_expires_at=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Reap(ctx, 2)
	if err != nil || len(rows) != 1 || rows[0].State != db.DeliveryStateQueued {
		t.Fatalf("fresh budget reaper %v %v", rows, err)
	}
	third, err := s.Claim(ctx, "again", 1, time.Minute, 100, 0)
	if err != nil || len(third) != 1 || third[0].Attempt != 3 {
		t.Fatalf("third %v %v", third, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE deliveries SET lease_expires_at=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	rows, err = s.Reap(ctx, 2)
	if err != nil || len(rows) != 1 || rows[0].State != db.DeliveryStateDead {
		t.Fatalf("budget exhausted %v %v", rows, err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM delivery_attempts WHERE delivery_id=$1`, d.ID).Scan(&n); err != nil || n != 2 {
		t.Fatalf("history %d %v", n, err)
	}
}
