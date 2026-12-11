package engine

import (
	"context"
	"log/slog"
	"time"

	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/store/db"
)

// Config for one worker process. cmd/relay fills it from config.Config.
type Config struct {
	WorkerID       string          // stamped into deliveries.locked_by; ReleaseRunning keys on it
	Concurrency    int             // max in-flight attempts (bounded pool size)
	PollInterval   time.Duration   // claim poll floor, <= 1s (correctness never depends on NOTIFY)
	NotifyDebounce time.Duration   // coalesce NOTIFY wake-ups (default 100ms)
	Notify         bool            // LISTEN on channel "relay" as an accelerator
	AttemptTimeout time.Duration   // hard deadline per Handle call (15s)
	Lease          time.Duration   // visibility timeout, = 2 x AttemptTimeout
	SoftStop       time.Duration   // drain window after ctx is cancelled (20s)
	ReleaseTimeout time.Duration   // budget for ReleaseRunning after hard stop (5s)
	ReapEvery      time.Duration   // reaper tick
	CleanEvery     time.Duration   // cleaner tick
	RetainSucceed  time.Duration   // cleaner: delete succeeded after (24h)
	RetainDead     time.Duration   // cleaner: delete dead after (14d)
	Schedule       []time.Duration // retry schedule; len = attempt budget
	RetryAfterCap  time.Duration   // cap on receiver-supplied Retry-After
	DisableAfter   time.Duration   // auto-disable endpoints failing this long (5d)
}

func (c Config) withDefaults() Config {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	if c.Concurrency <= 0 {
		c.Concurrency = 16
	}
	def(&c.PollInterval, time.Second)
	def(&c.NotifyDebounce, 100*time.Millisecond)
	def(&c.AttemptTimeout, 15*time.Second)
	def(&c.Lease, 2*c.AttemptTimeout)
	def(&c.SoftStop, 20*time.Second)
	def(&c.ReleaseTimeout, 5*time.Second)
	def(&c.ReapEvery, 10*time.Second)
	def(&c.CleanEvery, time.Minute)
	def(&c.RetainSucceed, 24*time.Hour)
	def(&c.RetainDead, 14*24*time.Hour)
	def(&c.RetryAfterCap, time.Hour)
	def(&c.DisableAfter, 5*24*time.Hour)
	if len(c.Schedule) == 0 {
		c.Schedule = DefaultSchedule
	}
	return c
}

// Engine is one worker process's delivery loop.
type Engine struct {
	cfg     Config
	store   *store.Store
	handler Handler
	open    func(sealed []byte) ([]byte, error) // opens endpoint secrets (store.Sealer.Open)
	log     *slog.Logger
	obs     Observer
}

// New wires an Engine. open decrypts endpoint secrets; obs may be nil.
func New(cfg Config, s *store.Store, h Handler, open func([]byte) ([]byte, error), log *slog.Logger, obs Observer) *Engine {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if obs == nil {
		obs = nopObserver{}
	}
	return &Engine{cfg: cfg.withDefaults(), store: s, handler: h, open: open, log: log, obs: obs}
}

// Config returns the effective (defaulted) configuration.
func (e *Engine) Config() Config { return e.cfg }

// Run starts the worker and blocks until ctx is cancelled and shutdown completes.
//
// TODO(blessing): implement (blueprint 7.3b, build step 4). Shape:
//
//	g, gctx := errgroup.WithContext(...)   // every goroutine has an owner (g) and an exit (ctx)
//	wake := e.listen(gctx)                  // nil-safe if Notify is off
//	g.Go(fetchLoop) ; g.Go(every(ReapEvery, reap)) ; g.Go(every(CleanEvery, clean))
//	return g.Wait()
//
// Invariants:
//   - Claiming stops the moment ctx is cancelled (SIGTERM); /readyz flips to 503 elsewhere.
//   - Attempts run on a separate "work" context that is NOT ctx: in-flight attempts get
//     SoftStop to finish after ctx is cancelled, then their contexts are cancelled (hard stop).
//   - After the hard stop, call e.release with context.WithoutCancel so the UPDATE still runs.
//   - An attempt cut off by the hard stop is NOT finished as Retry: skip finish and leave
//     the row running so release returns it with attempt-1 (TDD test 4 asserts attempt=0).
//   - Run must return before SoftStop + ReleaseTimeout + a small margin. Never block forever.
//     It returns nil on a clean shutdown (ctx cancelled), an error only for real failures.
//   - A handler panic must not crash the process (see e.attempt).
func (e *Engine) Run(ctx context.Context) error {
	_ = ctx
	return ErrNotImplemented
}

// fetchLoop is the claim loop (blueprint 7.3b).
//
// TODO(blessing): implement. Invariants:
//   - Wait for (wake | ticker(PollInterval <= 1s) | a slot freeing up). Polling is the
//     correctness floor; NOTIFY (wake) is only an accelerator and may be nil or silent.
//   - Debounce wake-ups by NotifyDebounce (100ms) so a burst of NOTIFYs = one claim.
//   - Claim at most free-slot-count rows: e.store.Claim(ctx, WorkerID, free, Lease).
//     Claim is ONE short statement; no transaction may be open while Handle runs.
//   - Run each claimed delivery in its own goroutine under
//     context.WithTimeout(workCtx, AttemptTimeout); bound concurrency (errgroup.SetLimit
//     or a semaphore) to Concurrency.
//   - Record queue wait (now - run_at) via e.obs.QueueWait.
//   - On ctx.Done(): stop claiming and return; draining is Run's job.
//
//nolint:unused // TODO(blessing): called from Run once implemented.
func (e *Engine) fetchLoop(ctx context.Context, wake <-chan struct{}) error {
	_, _ = ctx, wake
	return ErrNotImplemented
}

// attempt executes one claimed delivery: load message/endpoint, open secrets, call
// the handler, then e.finish.
//
// TODO(blessing): implement. Invariants:
//   - recover() a handler panic and turn it into Result{Outcome: Retry, Err: ...}; a
//     panicking handler must never crash the worker (TDD test 5).
//   - ctx carries the hard deadline (AttemptTimeout); Lease = 2 x AttemptTimeout so a
//     well-behaved attempt always finishes before its lease can be reaped.
//   - Record the attempt in delivery_attempts (InsertAttempt) and e.obs.AttemptFinished.
//
//nolint:unused // TODO(blessing): called from fetchLoop once implemented.
func (e *Engine) attempt(ctx context.Context, d db.Delivery) error {
	_, _ = ctx, d
	return ErrNotImplemented
}

// finish writes the fenced result of one attempt.
//
// TODO(blessing): implement (blueprint 6 FinishDelivery, ADR-0002). Invariants:
//   - The write is e.store.Finish: UPDATE ... WHERE id=$1 AND attempt=$2 AND state='running'.
//     ok=false (0 rows) => this worker lost the lease (reaped, maybe re-claimed by
//     someone else): log at info, DISCARD the result, do not touch endpoint health.
//   - Succeeded -> state succeeded, finished_at now.
//   - Retry -> NextRunAt(now, attempt, Schedule, res.RetryAfter, RetryAfterCap, nil);
//     ok=false => dead (finished_at now, e.obs.Dead) else queued at next.
//   - Permanent -> dead. StatusCode 410 also disables the endpoint (DisableEndpoint).
//   - Update endpoint health with NextCircuit(prev, outcome, now) (UpdateEndpointHealth);
//     disable if FailingFor(now) >= DisableAfter.
//   - Use a short context derived with context.WithoutCancel so a result computed just
//     before shutdown still gets written.
//
//nolint:unused // TODO(blessing): called from attempt once implemented.
func (e *Engine) finish(ctx context.Context, d db.Delivery, res Result) error {
	_, _, _ = ctx, d, res
	return ErrNotImplemented
}

// reap requeues deliveries whose lease expired (a worker died mid-attempt).
//
// TODO(blessing): implement. Invariants:
//   - e.store.Reap(ctx, MaxAttempts(Schedule)): expired -> queued, or dead when
//     attempt >= max. Safe on every replica (SKIP LOCKED), no leader election.
//   - Loop while a full batch (100) comes back; report e.obs.LeaseRecovered / Dead.
//
//nolint:unused // TODO(blessing): called from Run once implemented.
func (e *Engine) reap(ctx context.Context) error {
	_ = ctx
	return ErrNotImplemented
}

// clean deletes finished rows past retention (River-style cleaner).
//
// TODO(blessing): implement. Invariants:
//   - DeleteFinishedBefore in small batches (e.g. 1000) for succeeded (RetainSucceed)
//     and dead (RetainDead), then DeleteOrphanMessages. Short statements only: long
//     deletes are exactly the vacuum trap from blueprint 6.
//
//nolint:unused // TODO(blessing): called from Run once implemented.
func (e *Engine) clean(ctx context.Context) error {
	_ = ctx
	return ErrNotImplemented
}

// every runs fn on a ticker until ctx is done. Errors are logged, not fatal.
//
// TODO(blessing): implement. The goroutine's owner is Run's errgroup; its exit is ctx.
//
//nolint:unused // TODO(blessing): called from Run once implemented.
func (e *Engine) every(ctx context.Context, interval time.Duration, fn func(context.Context) error) error {
	_, _, _ = ctx, interval, fn
	return ErrNotImplemented
}

// listen subscribes to NOTIFY "relay" and returns a wake channel.
//
// TODO(blessing): implement (ADR-0003). Invariants:
//   - Returns nil when Notify is off; a nil channel blocks forever in select, which is
//     exactly "no accelerator". Polling still guarantees progress.
//   - Use a DEDICATED connection (pool.Acquire + Hijack, or pgx.Connect), never a
//     transaction-pooled one; LISTEN does not work through PgBouncer transaction mode.
//   - Non-blocking send into a buffered(1) channel so many NOTIFYs coalesce.
//   - Reconnect with backoff on error; the goroutine exits when ctx is done.
//
//nolint:unused // TODO(blessing): called from Run once implemented.
func (e *Engine) listen(ctx context.Context) <-chan struct{} {
	_ = ctx
	return nil
}

// release hands back this worker's unfinished leases at shutdown.
//
// TODO(blessing): implement (blueprint 7.3c). Invariants:
//   - Order: stop claiming -> wait SoftStop for in-flight attempts -> cancel their
//     contexts (hard stop) -> release.
//   - ctx := context.WithTimeout(context.WithoutCancel(parent), ReleaseTimeout)
//   - e.store.ReleaseRunning(ctx, WorkerID): state=queued, run_at=now(), attempt=attempt-1,
//     so an interrupted attempt does not burn retry budget. The receiver may still have
//     seen it: that is why receivers dedupe on webhook-id.
//
//nolint:unused // TODO(blessing): called from Run once implemented.
func (e *Engine) release(ctx context.Context) error {
	_ = ctx
	return ErrNotImplemented
}
