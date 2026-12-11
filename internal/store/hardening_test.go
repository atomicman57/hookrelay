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
