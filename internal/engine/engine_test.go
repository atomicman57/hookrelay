package engine_test

// Blessing's TDD loop for the engine (blueprint 7.4, build step 4).
//
// Every test below has a complete body against the real store (Testcontainers
// Postgres). Each starts with t.Skip: delete that line when you implement the
// step it names, run it red, make it green:
//
//	go test ./internal/engine -run TestEngineClaimNeverDoubleDelivers -race -count=1 -v
//
// The store-level versions of tests 1-3 (the SQL itself) already run for real in
// internal/store/store_test.go.

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/atomicman57/hookrelay/internal/engine"
	"github.com/atomicman57/hookrelay/internal/store"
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
	e := engine.New(cfg, store.New(pool), h, identity, nil, nil)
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
	t.Skip("TODO(blessing): unskip after implementing Run/fetchLoop/attempt/finish (blueprint 7.3b)")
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
	t.Skip("TODO(blessing): unskip after implementing finish fencing + reap (blueprint 6, ADR-0002)")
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
	t.Skip("TODO(blessing): unskip after implementing reap/every (blueprint 6 ReapExpired)")
	pool := testutil.NewPool(t)
	s := store.New(pool)
	testutil.Deliveries(t, pool, 10)
	ctx := t.Context()
	// A worker claims everything and dies (kill -9): leases are left behind.
	claimed, err := s.Claim(ctx, "crashed-worker", 10, time.Minute)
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
	t.Skip("TODO(blessing): unskip after implementing shutdown + release (blueprint 7.3c)")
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
	if queued0 != n || other != 0 {
		t.Fatalf("after shutdown: %d released with attempt-1, %d in another state (want %d, 0)", queued0, other, n)
	}
}

// TDD test (5): a panicking handler becomes a Retry, not a crash.
// Step: attempt (recover) + finish (Retry path).
func TestEngineHandlerPanicBecomesRetry(t *testing.T) {
	t.Skip("TODO(blessing): unskip after implementing panic recovery in attempt (blueprint 7.3)")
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
	t.Skip("TODO(blessing): unskip after steps 1-5 pass (blueprint 7.4 invariant test)")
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
	if _, err := s.Claim(ctx, "crashed", 20, 200*time.Millisecond); err != nil {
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

// TestRunIsStubbed documents today's state and fails loudly once Run is
// implemented, as a reminder to unskip the tests above. Delete it then.
func TestRunIsStubbed(t *testing.T) {
	e := engine.New(engine.Config{}, nil, nil, identity, nil, nil)
	if err := e.Run(t.Context()); !errors.Is(err, engine.ErrNotImplemented) {
		t.Fatalf("Run = %v; engine looks implemented: unskip the TDD tests in this file and delete TestRunIsStubbed", err)
	}
}
