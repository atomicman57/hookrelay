package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/atomicman57/hookrelay/internal/engine"
	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/store/db"
)

func TestAPIReplayPreservesFenceHistoryAndFreshBudget(t *testing.T) {
	f := newFixture(t, Deps{})
	_, body := do(t, f.h, "POST", "/v1/endpoints", f.key, map[string]any{"url": "https://example.com"}, nil)
	var ep endpointOut
	if err := json.Unmarshal(body, &ep); err != nil {
		t.Fatal(err)
	}
	_, body = do(t, f.h, "POST", "/v1/messages", f.key, map[string]any{"event_type": "replay", "payload": map[string]any{}}, map[string]string{IdempotencyKeyHeader: "replay"})
	var m messageOut
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Deliveries) != 1 {
		t.Fatal("expected one delivery")
	}
	id := m.Deliveries[0].ID
	entered := make(chan struct{})
	allow := make(chan struct{})
	var unblock sync.Once
	// Unblock even if an assertion fails, before waiting for engine cleanup.
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	e := engine.New(engine.Config{WorkerID: "api-replay", Concurrency: 1, PollInterval: 20 * time.Millisecond, Schedule: []time.Duration{0, 10 * time.Millisecond}}, f.s,
		engine.HandlerFunc(func(ctx context.Context, d engine.Delivery) engine.Result {
			if d.Attempt == 3 {
				close(entered)
				select {
				case <-allow:
				case <-ctx.Done():
				}
			}
			if d.Attempt < 4 {
				return engine.Result{Outcome: engine.Retry, StatusCode: http.StatusServiceUnavailable}
			}
			return engine.Result{Outcome: engine.Succeeded, StatusCode: http.StatusOK}
		}), f.sealer.Open, nil, nil)
	go func() { done <- e.Run(ctx) }()
	t.Cleanup(func() {
		unblock.Do(func() { close(allow) })
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("engine failed to stop")
		}
	})
	wait := func(state db.DeliveryState) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			d, err := f.s.Q.GetDelivery(t.Context(), id)
			if err == nil && d.State == state {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("delivery did not reach %s", state)
	}
	wait(db.DeliveryStateDead)
	res, body := do(t, f.h, "POST", "/v1/deliveries/"+id.String()+"/retry", f.key, nil, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("retry=%d", res.StatusCode)
	}
	var replay deliveryOut
	if err := json.Unmarshal(body, &replay); err != nil || replay.Attempt != 2 {
		t.Fatal("API reset attempt history")
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("replay did not start")
	}
	if ok, err := f.s.Finish(t.Context(), store.Finish{ID: id, Attempt: 2, State: db.DeliveryStateSucceeded, RunAt: time.Now()}); err != nil || ok {
		t.Fatalf("stale finish accepted: %v %v", ok, err)
	}
	unblock.Do(func() { close(allow) })
	wait(db.DeliveryStateSucceeded)
	var attempts, distinct int
	if err := f.s.Pool.QueryRow(t.Context(), `SELECT count(*),count(DISTINCT attempt) FROM delivery_attempts WHERE delivery_id=$1`, id).Scan(&attempts, &distinct); err != nil || attempts != 4 || distinct != 4 {
		t.Fatalf("history attempts=%d distinct=%d err=%v", attempts, distinct, err)
	}
	row, err := f.s.Q.GetDelivery(t.Context(), id)
	if err != nil || row.Attempt != 4 || row.BudgetBase != 2 {
		t.Fatalf("fresh budget failed: attempt=%d base=%d err=%v", row.Attempt, row.BudgetBase, err)
	}
}
