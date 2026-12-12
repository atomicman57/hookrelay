package engine_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/atomicman57/hookrelay/internal/engine"
	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/store/db"
	"github.com/atomicman57/hookrelay/internal/testutil"
)

func TestMain(m *testing.M) { testutil.Main(m) }

// fastConfig keeps every timer short so the tests finish in seconds.
func fastConfig(workerID string) engine.Config {
	return engine.Config{
		WorkerID:       workerID,
		Concurrency:    8,
		PollInterval:   20 * time.Millisecond,
		NotifyDebounce: 5 * time.Millisecond,
		AttemptTimeout: time.Second,
		Lease:          2 * time.Second,
		SoftStop:       300 * time.Millisecond,
		ReleaseTimeout: 2 * time.Second,
		ReapEvery:      50 * time.Millisecond,
		CleanEvery:     time.Hour,
		Schedule:       []time.Duration{0, 10 * time.Millisecond, 20 * time.Millisecond},
		RetryAfterCap:  time.Second,
	}
}

func identity(b []byte) ([]byte, error) { return b, nil }

type running struct {
	cancel context.CancelFunc
	done   chan error
}

func start(t *testing.T, pool *pgxpool.Pool, cfg engine.Config, h engine.Handler) *running {
	t.Helper()
	return run(t, engine.New(cfg, store.New(pool), h, identity, nil, nil))
}

func run(t *testing.T, e *engine.Engine) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{cancel: cancel, done: make(chan error, 1)}
	go func() { r.done <- e.Run(ctx) }()
	t.Cleanup(func() { r.stop(t, 10*time.Second) })
	return r
}

// stop cancels the engine and waits for Run to return; it reports how long that took.
func (r *running) stop(t *testing.T, limit time.Duration) time.Duration {
	t.Helper()
	began := time.Now()
	r.cancel()
	select {
	case err := <-r.done:
		r.done <- err // keep stop idempotent for t.Cleanup
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("Run returned %v, want nil on clean shutdown", err)
		}
	case <-time.After(limit):
		t.Fatalf("Run did not return within %v of cancel", limit)
	}
	return time.Since(began)
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for %s", timeout, what)
}

// TDD test (1): concurrent engines never deliver the same claim twice.
// Step: fetchLoop + attempt + finish (Succeeded path).
func TestEngineClaimNeverDoubleDelivers(t *testing.T) {
	pool := testutil.NewPool(t)
	const n = 500
	testutil.Deliveries(t, pool, n)

	var calls sync.Map // delivery id -> *atomic.Int32
	h := engine.HandlerFunc(func(_ context.Context, d engine.Delivery) engine.Result {
		c, _ := calls.LoadOrStore(d.ID, new(atomic.Int32))
		c.(*atomic.Int32).Add(1)
		return engine.Result{Outcome: engine.Succeeded, StatusCode: 200}
	})
	for i := range 4 {
		start(t, pool, fastConfig(fmt.Sprintf("w%d", i)), h)
	}
	waitFor(t, 30*time.Second, "all deliveries succeeded", func() bool {
		return testutil.StateCounts(t, pool)["succeeded"] == n
	})
	seen := 0
	calls.Range(func(k, v any) bool {
		seen++
		if got := v.(*atomic.Int32).Load(); got != 1 {
			t.Errorf("delivery %v handled %d times", k, got)
		}
		return true
	})
	if seen != n {
		t.Fatalf("handled %d distinct deliveries, want %d", seen, n)
	}
}

// TDD test (2): a stale attempt cannot finish. Attempt 1 outlives its (deliberately
// too short) lease, gets reaped and re-claimed as attempt 2; attempt 1's late
// "success" must be discarded by the fenced UPDATE.
// Step: finish (fencing) + reap.
func TestEngineFenceDiscardsStaleResult(t *testing.T) {
	pool := testutil.NewPool(t)
	testutil.Deliveries(t, pool, 1)
	cfg := fastConfig("w1")
	cfg.Lease = time.Minute // expiry is forced after attempt 1 starts
	cfg.AttemptTimeout = 10 * time.Second

	firstStarted := make(chan struct{})
	secondStarted := make(chan struct{})
	allowFirst := make(chan struct{})
	var releaseFirst sync.Once
	t.Cleanup(func() { releaseFirst.Do(func() { close(allowFirst) }) })
	h := engine.HandlerFunc(func(ctx context.Context, d engine.Delivery) engine.Result {
		if d.Attempt == 1 {
			close(firstStarted)
			select {
			case <-allowFirst:
			case <-ctx.Done():
			}
			return engine.Result{Outcome: engine.Succeeded, StatusCode: 200}
		}
		close(secondStarted)
		return engine.Result{Outcome: engine.Permanent, StatusCode: 410}
	})
	r := start(t, pool, cfg, h)

	select {
	case <-firstStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("attempt 1 never started")
	}
	if _, err := pool.Exec(t.Context(), `UPDATE deliveries SET lease_expires_at=now()-interval '1 second' WHERE state='running'`); err != nil {
		t.Fatal(err)
	}
	select {
	case <-secondStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("attempt 2 never started")
	}
	waitFor(t, 5*time.Second, "delivery dead via attempt 2", func() bool {
		return testutil.StateCounts(t, pool)["dead"] == 1
	})
	releaseFirst.Do(func() { close(allowFirst) })
	r.stop(t, 5*time.Second) // Run must drain the stale finish before returning
	var state string
	var attempt int
	if err := pool.QueryRow(t.Context(), `SELECT state::text, attempt FROM deliveries`).Scan(&state, &attempt); err != nil {
		t.Fatal(err)
	}
	if state != "dead" || attempt != 2 {
		t.Fatalf("state=%s attempt=%d: the stale attempt-1 result overwrote attempt 2", state, attempt)
	}
}

// TDD test (3): the reaper recovers leases from a crashed worker and kills rows
// that already used their whole budget.
// Step: reap + every.
func TestEngineReaperRecoversCrashedWorker(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	testutil.Deliveries(t, pool, 10)
	ctx := t.Context()
	// A worker claims everything and dies (kill -9): leases are left behind.
	claimed, err := s.Claim(ctx, "crashed-worker", 10, time.Minute, 100, 0)
	if err != nil || len(claimed) != 10 {
		t.Fatalf("claim: %d %v", len(claimed), err)
	}
	exhausted := claimed[0].ID
	if _, err := pool.Exec(ctx, `UPDATE deliveries SET attempt = 3 WHERE id = $1`, exhausted); err != nil { // = len(Schedule)
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE deliveries SET lease_expires_at=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}

	start(t, pool, fastConfig("rescuer"), engine.HandlerFunc(func(context.Context, engine.Delivery) engine.Result {
		return engine.Result{Outcome: engine.Succeeded, StatusCode: 200}
	}))
	waitFor(t, 10*time.Second, "9 succeeded + 1 dead", func() bool {
		c := testutil.StateCounts(t, pool)
		return c["succeeded"] == 9 && c["dead"] == 1
	})
	var state string
	if err := pool.QueryRow(ctx, `SELECT state::text FROM deliveries WHERE id = $1`, exhausted).Scan(&state); err != nil || state != "dead" {
		t.Fatalf("exhausted delivery state = %s (%v), want dead", state, err)
	}
}

// TDD test (4): graceful shutdown releases running leases with attempt-1 and
// returns before the hard deadline.
// Step: Run shutdown ordering + release.
func TestEngineShutdownReleasesLeases(t *testing.T) {
	pool := testutil.NewPool(t)
	const n = 20
	testutil.Deliveries(t, pool, n)
	cfg := fastConfig("draining")
	cfg.Concurrency = n
	cfg.AttemptTimeout = 30 * time.Second // only the hard stop can end these attempts
	cfg.Lease = time.Minute

	var inFlight atomic.Int32
	h := engine.HandlerFunc(func(ctx context.Context, _ engine.Delivery) engine.Result {
		inFlight.Add(1)
		<-ctx.Done() // a well-behaved handler honours ctx
		return engine.Result{Outcome: engine.Retry, Err: ctx.Err()}
	})
	r := start(t, pool, cfg, h)
	waitFor(t, 10*time.Second, "all attempts in flight", func() bool { return inFlight.Load() == n })

	took := r.stop(t, 10*time.Second)
	if limit := cfg.SoftStop + cfg.ReleaseTimeout + time.Second; took > limit {
		t.Fatalf("shutdown took %v, want < SoftStop+ReleaseTimeout+1s (%v)", took, limit)
	}
	var queued0, other int
	if err := pool.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE state='queued' AND attempt=0 AND locked_by IS NULL AND lease_expires_at IS NULL),
		count(*) FILTER (WHERE NOT (state='queued' AND attempt=0)) FROM deliveries`).Scan(&queued0, &other); err != nil {
		t.Fatal(err)
	}
	var recorded int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM delivery_attempts`).Scan(&recorded); err != nil || recorded != 0 {
		t.Fatalf("hard stop recorded %d attempts: %v", recorded, err)
	}
	if queued0 != n || other != 0 {
		t.Fatalf("after shutdown: %d released with attempt-1, %d in another state (want %d, 0)", queued0, other, n)
	}
}

// TDD test (5): a panicking handler becomes a Retry, not a crash.
// Step: attempt (recover) + finish (Retry path).
func TestEngineHandlerPanicBecomesRetry(t *testing.T) {
	pool := testutil.NewPool(t)
	testutil.Deliveries(t, pool, 1)
	h := engine.HandlerFunc(func(_ context.Context, d engine.Delivery) engine.Result {
		if d.Attempt == 1 {
			panic("boom")
		}
		return engine.Result{Outcome: engine.Succeeded, StatusCode: 200}
	})
	r := start(t, pool, fastConfig("w"), h)
	waitFor(t, 10*time.Second, "retry after panic succeeded", func() bool {
		return testutil.StateCounts(t, pool)["succeeded"] == 1
	})
	select {
	case err := <-r.done:
		t.Fatalf("Run exited after a handler panic: %v", err)
	default:
	}
	var attempt int
	var firstOutcome string
	if err := pool.QueryRow(t.Context(), `SELECT d.attempt, a.outcome FROM deliveries d
		JOIN delivery_attempts a ON a.delivery_id = d.id AND a.attempt = 1`).Scan(&attempt, &firstOutcome); err != nil {
		t.Fatalf("attempt 1 should be recorded in delivery_attempts: %v", err)
	}
	if attempt != 2 || firstOutcome != engine.Retry.String() {
		t.Fatalf("attempt=%d first outcome=%q, want 2 and %q", attempt, firstOutcome, engine.Retry)
	}
}

// TDD test (6): invariant after random failures. Random outcomes, panics, timeouts,
// a crashed worker's orphaned leases and engines restarting mid-run. Throughout,
// no row may stay running long past its lease; at the end every delivery is
// terminal (succeeded|dead) and nothing is running.
// Step: everything above together.
func TestEngineInvariantAfterRandomFailures(t *testing.T) {
	pool := testutil.NewPool(t)
	s := store.New(pool)
	ctx := t.Context()

	// One delivery per endpoint so no endpoint reaches the circuit threshold (5)
	// within a 3-attempt budget; the circuit has its own tests.
	tenant := testutil.Tenant(t, pool, "chaos", "chaos-key")
	const n = 200
	for range n {
		testutil.Endpoint(t, pool, tenant, "https://example.com/"+uuid.NewString(), nil)
	}
	if _, err := s.Publish(ctx, store.PublishInput{TenantID: tenant, EventType: "chaos", Payload: []byte(`{}`),
		IdempotencyKey: "chaos", RequestHash: []byte("h")}); err != nil {
		t.Fatal(err)
	}
	// A crashed worker holds 20 leases that nobody will ever finish.
	if _, err := s.Claim(ctx, "crashed", 20, 200*time.Millisecond, 100, 0); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // deterministic failure schedule, not security randomness
	h := engine.HandlerFunc(func(ctx context.Context, _ engine.Delivery) engine.Result {
		mu.Lock()
		p := rng.IntN(100)
		mu.Unlock()
		switch {
		case p < 50:
			return engine.Result{Outcome: engine.Succeeded, StatusCode: 200}
		case p < 75:
			return engine.Result{Outcome: engine.Retry, StatusCode: 503}
		case p < 85:
			return engine.Result{Outcome: engine.Permanent, StatusCode: 410}
		case p < 90:
			panic("chaos")
		default: // hangs until the attempt deadline
			<-ctx.Done()
			return engine.Result{Outcome: engine.Retry, Err: ctx.Err()}
		}
	})
	cfg := func(id string) engine.Config {
		c := fastConfig(id)
		c.AttemptTimeout = 100 * time.Millisecond
		c.Lease = 200 * time.Millisecond
		return c
	}
	engines := []*running{start(t, pool, cfg("a"), h), start(t, pool, cfg("b"), h)}

	stopSampling := make(chan struct{})
	samplerDone := make(chan struct{})
	var stopSampler sync.Once
	defer func() { stopSampler.Do(func() { close(stopSampling) }); <-samplerDone }()
	var violations atomic.Int32
	go func() {
		defer close(samplerDone)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stopSampling:
				return
			case <-tick.C:
				var stuck int
				// grace = one reap interval + slack for scheduling
				err := pool.QueryRow(ctx, `SELECT count(*) FROM deliveries
					WHERE state='running' AND lease_expires_at < now() - interval '1 second'`).Scan(&stuck)
				if err != nil || stuck > 0 {
					violations.Add(1)
				}
			}
		}
	}()

	// Restart one engine mid-run (graceful) to exercise release + re-claim.
	waitFor(t, 10*time.Second, "work started before restart", func() bool { c := testutil.StateCounts(t, pool); return c["succeeded"]+c["dead"] > 0 })
	engines[0].stop(t, 5*time.Second)
	engines = append(engines, start(t, pool, cfg("c"), h))

	waitFor(t, 60*time.Second, "every delivery terminal", func() bool {
		c := testutil.StateCounts(t, pool)
		return c["succeeded"]+c["dead"] == n
	})
	stopSampler.Do(func() { close(stopSampling) })
	<-samplerDone
	for _, e := range engines {
		e.stop(t, 5*time.Second)
	}
	if v := violations.Load(); v > 0 {
		t.Fatalf("%d samples saw rows running more than 1s past their lease", v)
	}
	var bad int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM deliveries
		WHERE NOT (state IN ('succeeded','dead','cancelled') OR (state='queued' AND run_at > now()))`).Scan(&bad); err != nil {
		t.Fatal(err)
	}
	if bad != 0 {
		t.Fatalf("%d deliveries are neither terminal nor queued in the future: %v", bad, testutil.StateCounts(t, pool))
	}
}

func TestRunAlreadyCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	e := engine.New(engine.Config{}, nil, nil, identity, nil, nil)
	if err := e.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestEngineConcurrencyAndSoftDrain(t *testing.T) {
	pool := testutil.NewPool(t)
	testutil.Deliveries(t, pool, 20)
	cfg := fastConfig("bounded")
	cfg.Concurrency = 3
	cfg.SoftStop = 2 * time.Second
	var active, peak atomic.Int32
	entered := make(chan struct{}, 20)
	allow := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(allow) })
	r := start(t, pool, cfg, engine.HandlerFunc(func(ctx context.Context, _ engine.Delivery) engine.Result {
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); n > old; old = peak.Load() {
			if peak.CompareAndSwap(old, n) {
				break
			}
		}
		entered <- struct{}{}
		select {
		case <-ctx.Done():
			return engine.Result{Outcome: engine.Retry}
		case <-allow:
		}
		return engine.Result{Outcome: engine.Succeeded}
	}))
	for range 3 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("no work")
		}
	}
	r.cancel()
	once.Do(func() { close(allow) })
	r.stop(t, 5*time.Second)
	if peak.Load() > 3 {
		t.Fatalf("peak=%d", peak.Load())
	}
	counts := testutil.StateCounts(t, pool)
	if counts["succeeded"] != 3 || counts["running"] != 0 {
		t.Fatalf("drain %v", counts)
	}
}

func TestEngineFreshReplayBudgetAndHistory(t *testing.T) {
	pool := testutil.NewPool(t)
	ep := testutil.Deliveries(t, pool, 1)
	cfg := fastConfig("budget")
	cfg.Schedule = []time.Duration{0, 10 * time.Millisecond}
	r := start(t, pool, cfg, engine.HandlerFunc(func(context.Context, engine.Delivery) engine.Result {
		return engine.Result{Outcome: engine.Retry, StatusCode: 503}
	}))
	waitFor(t, 5*time.Second, "first budget exhausted", func() bool { return testutil.StateCounts(t, pool)["dead"] == 1 })
	r.stop(t, 5*time.Second)
	s := store.New(pool)
	ctx := t.Context()
	var id, tenant uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT d.id,e.tenant_id FROM deliveries d JOIN endpoints e ON e.id=d.endpoint_id`).Scan(&id, &tenant); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Q.RetryDeadDelivery(ctx, db.RetryDeadDeliveryParams{ID: id, TenantID: tenant}); err != nil || n != 1 {
		t.Fatalf("retry %d %v", n, err)
	}
	// One retry remains after the first new claim, independent of lifetime history.
	var observed atomic.Int32
	r = start(t, pool, cfg, engine.HandlerFunc(func(_ context.Context, d engine.Delivery) engine.Result {
		observed.Add(1)
		if d.Attempt == 3 {
			return engine.Result{Outcome: engine.Retry}
		}
		return engine.Result{Outcome: engine.Succeeded}
	}))
	waitFor(t, 5*time.Second, "replayed delivery succeeded", func() bool { return testutil.StateCounts(t, pool)["succeeded"] == 1 })
	r.stop(t, 5*time.Second)
	var attempts, audits int
	if err := pool.QueryRow(ctx, `SELECT count(*),count(DISTINCT attempt) FROM delivery_attempts`).Scan(&attempts, &audits); err != nil {
		t.Fatal(err)
	}
	if attempts != 4 || audits != 4 || observed.Load() != 2 {
		t.Fatalf("history %d distinct %d replay calls %d", attempts, audits, observed.Load())
	}
	endpoint, err := s.Q.GetEndpointByID(ctx, ep)
	if err != nil || endpoint.ConsecutiveFailures != 0 {
		t.Fatalf("health %v %v", endpoint, err)
	}
}

func TestEngineRetryAfterCircuitAndGone(t *testing.T) {
	pool := testutil.NewPool(t)
	ep := testutil.Deliveries(t, pool, 1)
	cfg := fastConfig("circuit")
	cfg.RetryAfterCap = time.Second
	var calls atomic.Int32
	r := start(t, pool, cfg, engine.HandlerFunc(func(context.Context, engine.Delivery) engine.Result {
		if calls.Add(1) == 1 {
			return engine.Result{Outcome: engine.Retry, StatusCode: 429, RetryAfter: 10 * time.Second}
		}
		return engine.Result{Outcome: engine.Permanent, StatusCode: 410}
	}))
	waitFor(t, 5*time.Second, "retry scheduled", func() bool {
		var n int
		err := pool.QueryRow(t.Context(), `SELECT count(*) FROM deliveries WHERE state='queued' AND attempt=1 AND run_at > now()+interval '500 milliseconds'`).Scan(&n)
		return err == nil && n == 1
	})
	if _, err := pool.Exec(t.Context(), `UPDATE endpoints SET consecutive_failures=4,first_failure_at=now()-interval '1 hour' WHERE id=$1`, ep); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "410 dead", func() bool { return testutil.StateCounts(t, pool)["dead"] == 1 })
	r.stop(t, 5*time.Second)
	endpoint, err := store.New(pool).Q.GetEndpointByID(t.Context(), ep)
	if err != nil || endpoint.DisabledAt == nil || endpoint.CircuitOpenUntil == nil || endpoint.ConsecutiveFailures != 5 {
		t.Fatalf("endpoint %#v %v", endpoint, err)
	}
}

func TestEngineCircuitBlocksThenRecovers(t *testing.T) {
	pool := testutil.NewPool(t)
	ep := testutil.Deliveries(t, pool, 1)
	if _, err := pool.Exec(t.Context(), `UPDATE endpoints SET consecutive_failures=5,circuit_open_until=now()+interval '1 hour',first_failure_at=now()-interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	s := store.New(pool)
	if rows, err := s.Claim(t.Context(), "blocked", 1, time.Second, 100, 0); err != nil || len(rows) != 0 {
		t.Fatalf("open circuit claimed %v %v", rows, err)
	}
	r := start(t, pool, fastConfig("probe"), engine.HandlerFunc(func(context.Context, engine.Delivery) engine.Result { return engine.Result{Outcome: engine.Succeeded} }))
	if _, err := pool.Exec(t.Context(), `UPDATE endpoints SET circuit_open_until=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "probe closed circuit", func() bool {
		e, err := s.Q.GetEndpointByID(t.Context(), ep)
		return err == nil && e.ConsecutiveFailures == 0 && e.CircuitOpenUntil == nil && e.FirstFailureAt == nil
	})
	r.stop(t, 5*time.Second)
}

func TestEngineCleanerAndListenerReconnect(t *testing.T) {
	pool := testutil.NewPool(t)
	testutil.Deliveries(t, pool, 2)
	if _, err := pool.Exec(t.Context(), `UPDATE deliveries SET state='succeeded',finished_at=now()-interval '30 days'; UPDATE messages SET created_at=now()-interval '30 days'`); err != nil {
		t.Fatal(err)
	}
	cfg := fastConfig("maintenance")
	cfg.Notify = true
	cfg.CleanEvery = 20 * time.Millisecond
	r := start(t, pool, cfg, engine.HandlerFunc(func(context.Context, engine.Delivery) engine.Result { return engine.Result{Outcome: engine.Succeeded} }))
	waitFor(t, 5*time.Second, "retention removed messages", func() bool {
		var n int
		err := pool.QueryRow(t.Context(), `SELECT count(*) FROM messages`).Scan(&n)
		return err == nil && n == 0
	})
	var pid int
	waitFor(t, 5*time.Second, "dedicated listener", func() bool {
		return pool.QueryRow(t.Context(), `SELECT pid FROM pg_stat_activity WHERE datname=current_database() AND query='LISTEN relay' AND state='idle' LIMIT 1`).Scan(&pid) == nil
	})
	if _, err := pool.Exec(t.Context(), `SELECT pg_terminate_backend($1)`, pid); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "listener reconnected", func() bool {
		var n int
		err := pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND query='LISTEN relay' AND state='idle' AND pid<>$1`, pid).Scan(&n)
		return err == nil && n > 0
	})
	r.stop(t, 5*time.Second)
}

func TestEngineCompletionProtectsClaimWhileHealthIsContended(t *testing.T) {
	pool := testutil.NewPool(t)
	ep := testutil.Deliveries(t, pool, 1)
	ctx := t.Context()
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(ctx) }()
	// A failing endpoint: the success must reset its health, so it waits on the row.
	if _, err := pool.Exec(ctx, `UPDATE endpoints SET consecutive_failures=1, first_failure_at=now() WHERE id=$1`, ep); err != nil {
		t.Fatal(err)
	}
	if _, err := blocker.Exec(ctx, `SELECT id FROM endpoints WHERE id=$1 FOR UPDATE`, ep); err != nil {
		t.Fatal(err)
	}
	cfg := fastConfig("contended")
	cfg.Lease = 200 * time.Millisecond
	cfg.ReapEvery = time.Hour
	var calls atomic.Int32
	r := start(t, pool, cfg, engine.HandlerFunc(func(context.Context, engine.Delivery) engine.Result {
		calls.Add(1)
		return engine.Result{Outcome: engine.Succeeded}
	}))
	waitFor(t, 5*time.Second, "completion waiting on endpoint health", func() bool {
		var n int
		err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%name: ClearEndpointFailures :execrows%'`).Scan(&n)
		return err == nil && n > 0
	})
	waitFor(t, 5*time.Second, "lease expired during completion", func() bool {
		var expired bool
		err := pool.QueryRow(ctx, `SELECT lease_expires_at<now() FROM deliveries`).Scan(&expired)
		return err == nil && expired
	})
	rows, err := store.New(pool).Reap(ctx, 3)
	if err != nil || len(rows) != 0 {
		t.Fatalf("reaper stole completing claim: %v %v", rows, err)
	}
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "completion committed", func() bool { return testutil.StateCounts(t, pool)["succeeded"] == 1 })
	r.stop(t, 5*time.Second)
	if calls.Load() != 1 {
		t.Fatalf("handler calls=%d", calls.Load())
	}
	if e, err := store.New(pool).Q.GetEndpointByID(ctx, ep); err != nil || e.ConsecutiveFailures != 0 || e.FirstFailureAt != nil {
		t.Fatalf("success did not reset endpoint health: %+v %v", e, err)
	}
}

// Successes on a healthy endpoint never touch (or wait for) the endpoints row, so a
// hot endpoint's completions do not serialize on it.
func TestEngineHealthySuccessTakesNoEndpointLock(t *testing.T) {
	pool := testutil.NewPool(t)
	const n = 50
	ep := testutil.Deliveries(t, pool, n)
	ctx := t.Context()
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(ctx) }()
	if _, err := blocker.Exec(ctx, `SELECT id FROM endpoints WHERE id=$1 FOR UPDATE`, ep); err != nil {
		t.Fatal(err)
	}
	start(t, pool, fastConfig("healthy"), engine.HandlerFunc(func(context.Context, engine.Delivery) engine.Result {
		return engine.Result{Outcome: engine.Succeeded, StatusCode: 200}
	}))
	waitFor(t, 10*time.Second, "all succeeded while the endpoint row is locked", func() bool {
		return testutil.StateCounts(t, pool)["succeeded"] == n
	})
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if e, err := store.New(pool).Q.GetEndpointByID(ctx, ep); err != nil || e.ConsecutiveFailures != 0 || e.CircuitOpenUntil != nil || e.FirstFailureAt != nil {
		t.Fatalf("endpoint health = %+v %v", e, err)
	}
}

// A failure's health update (FOR NO KEY UPDATE) does not conflict with the
// FOR KEY SHARE lock that a concurrent delivery insert takes through the FK.
func TestEngineFailureDoesNotBlockOnDeliveryInsertLocks(t *testing.T) {
	pool := testutil.NewPool(t)
	ep := testutil.Deliveries(t, pool, 1)
	ctx := t.Context()
	inserter, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inserter.Rollback(ctx) }()
	if _, err := inserter.Exec(ctx, `SELECT id FROM endpoints WHERE id=$1 FOR KEY SHARE`, ep); err != nil {
		t.Fatal(err)
	}
	cfg := fastConfig("keyshare")
	cfg.Schedule = []time.Duration{0, time.Hour}
	start(t, pool, cfg, engine.HandlerFunc(func(context.Context, engine.Delivery) engine.Result {
		return engine.Result{Outcome: engine.Retry, StatusCode: 500}
	}))
	waitFor(t, 5*time.Second, "failure recorded while a delivery insert holds KEY SHARE", func() bool {
		e, err := store.New(pool).Q.GetEndpointByID(ctx, ep)
		return err == nil && e.ConsecutiveFailures == 1
	})
}

// The result write has its own budget: an attempt that succeeds right at the
// attempt deadline, followed by a slow (> 2s) health write, is still recorded
// once instead of being dropped and redelivered after lease expiry.
func TestEngineResultWriteOutlivesAttemptTimeout(t *testing.T) {
	pool := testutil.NewPool(t)
	ep := testutil.Deliveries(t, pool, 1)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `UPDATE endpoints SET consecutive_failures=1, first_failure_at=now() WHERE id=$1`, ep); err != nil {
		t.Fatal(err)
	}
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(ctx) }()
	if _, err := blocker.Exec(ctx, `SELECT id FROM endpoints WHERE id=$1 FOR UPDATE`, ep); err != nil {
		t.Fatal(err)
	}
	cfg := fastConfig("edge")
	cfg.AttemptTimeout = 200 * time.Millisecond
	cfg.Lease = 20 * time.Second
	var calls atomic.Int32
	start(t, pool, cfg, engine.HandlerFunc(func(ctx context.Context, _ engine.Delivery) engine.Result {
		calls.Add(1)
		<-ctx.Done() // the receiver answers 2xx exactly as the attempt deadline fires
		return engine.Result{Outcome: engine.Succeeded, StatusCode: 200}
	}))
	time.Sleep(3 * time.Second) // longer than v0.1.0's 2s result-write budget
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "edge success recorded", func() bool { return testutil.StateCounts(t, pool)["succeeded"] == 1 })
	var attempts int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM delivery_attempts WHERE outcome='succeeded'`).Scan(&attempts); err != nil || attempts != 1 || calls.Load() != 1 {
		t.Fatalf("attempts=%d calls=%d err=%v", attempts, calls.Load(), err)
	}
}

// Many attempts in flight when a receiver stalls all fail together: the breaker
// trips once to the base cooldown instead of counting every late failure.
func TestEngineInflightFailureBurstTripsCircuitOnce(t *testing.T) {
	pool := testutil.NewPool(t)
	const n = 32
	ep := testutil.Deliveries(t, pool, n)
	cfg := fastConfig("burst")
	cfg.Concurrency = n
	cfg.AttemptTimeout = 5 * time.Second
	cfg.Lease = 10 * time.Second
	cfg.Schedule = []time.Duration{0, time.Hour, time.Hour} // no re-attempt inside the test window
	var inflight atomic.Int32
	release := make(chan struct{})
	var once sync.Once
	start(t, pool, cfg, engine.HandlerFunc(func(ctx context.Context, _ engine.Delivery) engine.Result {
		if inflight.Add(1) == n {
			once.Do(func() { close(release) })
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return engine.Result{Outcome: engine.Retry, StatusCode: 504}
	}))
	waitFor(t, 10*time.Second, "all attempts recorded", func() bool {
		var c int
		err := pool.QueryRow(t.Context(), `SELECT count(*) FROM delivery_attempts`).Scan(&c)
		return err == nil && c == n
	})
	if inflight.Load() != n {
		t.Fatalf("in flight together = %d, want %d", inflight.Load(), n)
	}
	var failures int
	var cooldown time.Duration
	if err := pool.QueryRow(t.Context(), `SELECT consecutive_failures, (EXTRACT(EPOCH FROM circuit_open_until - now()) * 1e6)::bigint FROM endpoints WHERE id=$1`, ep).Scan(&failures, &cooldown); err != nil {
		t.Fatal(err)
	}
	cooldown *= time.Microsecond
	if failures != engine.CircuitThreshold || cooldown <= 30*time.Second || cooldown > engine.CircuitBase {
		t.Fatalf("consecutive_failures=%d cooldown=%v, want %d and ~%v", failures, cooldown, engine.CircuitThreshold, engine.CircuitBase)
	}
	if c := testutil.StateCounts(t, pool); c["queued"] != n {
		t.Fatalf("states = %v, want all %d requeued behind the open circuit", c, n)
	}
}

// With a per-endpoint cap, a stalled endpoint holds at most cap worker slots and
// a healthy endpoint keeps being delivered meanwhile.
func TestEngineCapsInflightPerEndpoint(t *testing.T) {
	pool := testutil.NewPool(t)
	const capN, healthyN = 3, 40
	slow := testutil.Deliveries(t, pool, 20)
	healthy := testutil.Deliveries(t, pool, healthyN)
	if _, err := pool.Exec(t.Context(), `UPDATE deliveries SET run_at = now() - interval '1 hour' WHERE endpoint_id=$1`, slow); err != nil {
		t.Fatal(err)
	}
	cfg := fastConfig("capped")
	cfg.Concurrency = 16
	cfg.MaxInflightPerEndpoint = capN
	cfg.AttemptTimeout = 10 * time.Second
	cfg.Lease = 20 * time.Second
	var slowNow, slowMax atomic.Int32
	unblock := make(chan struct{})
	r := start(t, pool, cfg, engine.HandlerFunc(func(ctx context.Context, d engine.Delivery) engine.Result {
		if d.EndpointID != slow {
			return engine.Result{Outcome: engine.Succeeded, StatusCode: 200}
		}
		cur := slowNow.Add(1)
		defer slowNow.Add(-1)
		for prev := slowMax.Load(); cur > prev && !slowMax.CompareAndSwap(prev, cur); prev = slowMax.Load() {
		}
		select {
		case <-unblock:
		case <-ctx.Done():
		}
		return engine.Result{Outcome: engine.Succeeded, StatusCode: 200}
	}))
	waitFor(t, 10*time.Second, "healthy delivered while slow is stalled", func() bool {
		var n int
		err := pool.QueryRow(t.Context(), `SELECT count(*) FROM deliveries WHERE endpoint_id=$1 AND state='succeeded'`, healthy).Scan(&n)
		return err == nil && n == healthyN
	})
	if got := slowNow.Load(); got != capN {
		t.Fatalf("slow endpoint in flight = %d, want exactly the cap %d", got, capN)
	}
	close(unblock)
	waitFor(t, 10*time.Second, "slow drained after recovery", func() bool { return testutil.StateCounts(t, pool)["succeeded"] == 60 })
	r.stop(t, 5*time.Second)
	if slowMax.Load() > capN {
		t.Fatalf("slow endpoint peaked at %d in flight, cap %d", slowMax.Load(), capN)
	}
}

type snippetError string

func (snippetError) Error() string             { return "receiver failure" }
func (s snippetError) ResponseSnippet() string { return string(s) }

func TestEngineAuditsBoundedReceiverSnippet(t *testing.T) {
	pool := testutil.NewPool(t)
	testutil.Deliveries(t, pool, 1)
	cfg := fastConfig("snippet")
	cfg.Schedule = []time.Duration{0}
	r := start(t, pool, cfg, engine.HandlerFunc(func(context.Context, engine.Delivery) engine.Result {
		return engine.Result{Outcome: engine.Retry, StatusCode: 503, Err: snippetError(strings.Repeat("\x00\xff", 2000))}
	}))
	waitFor(t, 5*time.Second, "snippet committed", func() bool { return testutil.StateCounts(t, pool)["dead"] == 1 })
	r.stop(t, 5*time.Second)
	var snippet string
	if err := pool.QueryRow(t.Context(), `SELECT response_snippet FROM delivery_attempts`).Scan(&snippet); err != nil {
		t.Fatal(err)
	}
	if len(snippet) == 0 || len(snippet) > 1024 || !utf8.ValidString(snippet) || strings.ContainsRune(snippet, 0) {
		t.Fatal("invalid audit snippet")
	}
}

// A delivery that succeeds as the worker hard-stops was delivered: its result is
// written (the write ignores the stop) instead of being released and sent again.
func TestEngineHardStopRecordsCompletedSuccess(t *testing.T) {
	pool := testutil.NewPool(t)
	testutil.Deliveries(t, pool, 1)
	cfg := fastConfig("stopping")
	cfg.AttemptTimeout = 30 * time.Second // only the hard stop ends the attempt
	cfg.Lease = time.Minute
	inflight := make(chan struct{})
	var once sync.Once
	r := start(t, pool, cfg, engine.HandlerFunc(func(ctx context.Context, _ engine.Delivery) engine.Result {
		once.Do(func() { close(inflight) })
		<-ctx.Done() // the receiver's 2xx arrives exactly as the hard stop fires
		return engine.Result{Outcome: engine.Succeeded, StatusCode: 200}
	}))
	select {
	case <-inflight:
	case <-time.After(10 * time.Second):
		t.Fatal("attempt never started")
	}
	r.stop(t, 10*time.Second)
	var state string
	var attempt, recorded int
	if err := pool.QueryRow(t.Context(), `SELECT d.state::text, d.attempt, (SELECT count(*) FROM delivery_attempts a WHERE a.delivery_id = d.id AND a.outcome = 'succeeded')
		FROM deliveries d`).Scan(&state, &attempt, &recorded); err != nil {
		t.Fatal(err)
	}
	if state != "succeeded" || attempt != 1 || recorded != 1 {
		t.Fatalf("after hard stop: state=%s attempt=%d succeeded attempts=%d, want succeeded/1/1", state, attempt, recorded)
	}
}

// The breaker runs on the database clock that gates claims. A worker whose clock is
// behind still counts a failed probe claimed after the cooldown, and re-opens the
// circuit with the doubled cooldown instead of ignoring it as an in-flight failure.
func TestEngineFailedProbeReopensCircuitDespiteWorkerClockSkew(t *testing.T) {
	pool := testutil.NewPool(t)
	ep := testutil.Deliveries(t, pool, 1)
	if _, err := pool.Exec(t.Context(), `UPDATE endpoints SET consecutive_failures = $2,
		first_failure_at = now() - interval '10 minutes', circuit_open_until = now() - interval '1 second' WHERE id = $1`,
		ep, engine.CircuitThreshold); err != nil {
		t.Fatal(err)
	}
	cfg := fastConfig("skewed")
	cfg.Schedule = []time.Duration{0, time.Hour, time.Hour}
	var probes atomic.Int32
	e := engine.New(cfg, store.New(pool), engine.HandlerFunc(func(context.Context, engine.Delivery) engine.Result {
		probes.Add(1)
		return engine.Result{Outcome: engine.Retry, StatusCode: 503}
	}), identity, nil, nil)
	engine.SetClock(e, func() time.Time { return time.Now().Add(-time.Hour) }) // worker clock 1h behind Postgres
	r := run(t, e)
	waitFor(t, 10*time.Second, "probe recorded", func() bool {
		var c int
		err := pool.QueryRow(t.Context(), `SELECT count(*) FROM delivery_attempts`).Scan(&c)
		return err == nil && c >= 1
	})
	r.stop(t, 10*time.Second)
	var failures int
	var cooldown time.Duration
	if err := pool.QueryRow(t.Context(), `SELECT consecutive_failures, COALESCE((EXTRACT(EPOCH FROM circuit_open_until - now()) * 1e6)::bigint, 0)
		FROM endpoints WHERE id = $1`, ep).Scan(&failures, &cooldown); err != nil {
		t.Fatal(err)
	}
	cooldown *= time.Microsecond
	if failures != engine.CircuitThreshold+1 || cooldown <= engine.CircuitBase || cooldown > 2*engine.CircuitBase || probes.Load() != 1 {
		t.Fatalf("after failed probe: consecutive_failures=%d cooldown=%v probes=%d, want %d, ~%v, 1",
			failures, cooldown, probes.Load(), engine.CircuitThreshold+1, 2*engine.CircuitBase)
	}
}
