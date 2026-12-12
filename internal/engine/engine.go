package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"

	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/store/db"
)

// Config for one worker process. cmd/relay fills it from config.Config.
type Config struct {
	WorkerID    string // stamped into deliveries.locked_by; ReleaseRunning keys on it
	Concurrency int    // max in-flight attempts (bounded pool size)
	// MaxInflightPerEndpoint caps running deliveries per endpoint across all workers,
	// enforced by the claim query. 0 = unlimited. Soft: W workers claiming at the same
	// moment can reach MaxInflightPerEndpoint * W (see store.Claim).
	MaxInflightPerEndpoint int
	PollInterval           time.Duration   // claim poll floor, <= 1s (correctness never depends on NOTIFY)
	NotifyDebounce         time.Duration   // coalesce NOTIFY wake-ups (default 100ms)
	Notify                 bool            // LISTEN on channel "relay" as an accelerator
	AttemptTimeout         time.Duration   // hard deadline per Handle call (15s)
	Lease                  time.Duration   // visibility timeout, = 2 x AttemptTimeout
	SoftStop               time.Duration   // drain window after ctx is cancelled (20s)
	ReleaseTimeout         time.Duration   // budget for ReleaseRunning after hard stop (5s)
	WriteTimeout           time.Duration   // budget for the post-attempt result write (10s), independent of AttemptTimeout
	ReapEvery              time.Duration   // reaper tick
	CleanEvery             time.Duration   // cleaner tick
	RetainSucceed          time.Duration   // cleaner: delete succeeded after (24h)
	RetainDead             time.Duration   // cleaner: delete dead after (14d)
	Schedule               []time.Duration // retry schedule; len = attempt budget
	RetryAfterCap          time.Duration   // cap on receiver-supplied Retry-After
	DisableAfter           time.Duration   // auto-disable endpoints failing this long (5d)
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
	def(&c.WriteTimeout, 10*time.Second)
	c.MaxInflightPerEndpoint = max(0, c.MaxInflightPerEndpoint)
	def(&c.ReapEvery, 10*time.Second)
	def(&c.CleanEvery, time.Minute)
	def(&c.RetainSucceed, 24*time.Hour)
	def(&c.RetainDead, 14*24*time.Hour)
	def(&c.RetryAfterCap, time.Hour)
	def(&c.DisableAfter, 5*24*time.Hour)
	if len(c.Schedule) == 0 {
		c.Schedule = DefaultSchedule
	}
	c.PollInterval = min(c.PollInterval, time.Second)
	if c.WorkerID == "" {
		c.WorkerID = uuid.NewString()
	}
	c.Schedule = append([]time.Duration(nil), c.Schedule...)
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
	now     func() time.Time // worker clock (run_at, finished_at); tests skew it
}

// New wires an Engine. open decrypts endpoint secrets; obs may be nil.
func New(cfg Config, s *store.Store, h Handler, open func([]byte) ([]byte, error), log *slog.Logger, obs Observer) *Engine {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if obs == nil {
		obs = nopObserver{}
	}
	cfg = cfg.withDefaults()
	return &Engine{cfg: cfg, store: s, handler: h, open: open, log: log.With("component", "engine", "worker_id", cfg.WorkerID), obs: obs, now: time.Now}
}

// Config returns the effective (defaulted) configuration.
func (e *Engine) Config() Config {
	cfg := e.cfg
	cfg.Schedule = append([]time.Duration(nil), cfg.Schedule...)
	return cfg
}

// Run owns the claim, maintenance, notification and shutdown goroutines.
// Handlers must honour context cancellation, as required by Handler's contract.
func (e *Engine) Run(ctx context.Context) error {
	if ctx.Err() != nil {
		return nil
	}
	g, claimCtx := errgroup.WithContext(ctx)
	workCtx, hardStop := context.WithCancelCause(context.WithoutCancel(ctx))
	defer hardStop(errHardStop)
	drained := make(chan struct{})
	wake := e.listen(claimCtx, g)
	g.Go(func() error { defer close(drained); return e.fetchLoop(claimCtx, workCtx, wake) })
	g.Go(func() error { return e.every(claimCtx, e.cfg.ReapEvery, e.reap) })
	g.Go(func() error { return e.every(claimCtx, e.cfg.CleanEvery, e.clean) })
	g.Go(func() error {
		select {
		case <-claimCtx.Done():
		case <-drained:
			return nil
		}
		timer := time.NewTimer(e.cfg.SoftStop)
		defer timer.Stop()
		select {
		case <-drained:
		case <-timer.C:
			hardStop(errHardStop)
		}
		return nil
	})
	err := g.Wait()
	releaseErr := e.release(ctx)
	if err != nil && !errors.Is(err, context.Canceled) {
		return errors.Join(err, releaseErr)
	}
	return releaseErr
}

var errHardStop = errors.New("worker hard stop")

// fetchLoop alone owns the slot counter. Each completion sends exactly one slot.
func (e *Engine) fetchLoop(ctx, workCtx context.Context, wake <-chan struct{}) error {
	var attempts errgroup.Group
	defer func() { _ = attempts.Wait() }()
	free := e.cfg.Concurrency
	slots := make(chan struct{}, free)
	ticker := time.NewTicker(e.cfg.PollInterval)
	defer ticker.Stop()
	var lastNotify time.Time
	for {
		if ctx.Err() != nil {
			return nil
		}
		if free > 0 {
			rows, err := e.store.Claim(ctx, e.cfg.WorkerID, free, e.cfg.Lease, MaxAttempts(e.cfg.Schedule), e.cfg.MaxInflightPerEndpoint)
			if err != nil && ctx.Err() == nil {
				e.log.ErrorContext(ctx, "claim failed")
			}
			for _, d := range rows {
				free--
				e.obs.QueueWait(max(0, time.Since(d.RunAt)))
				attempts.Go(func() error {
					defer func() { slots <- struct{}{} }()
					if err := e.attempt(workCtx, d); err != nil {
						e.log.ErrorContext(workCtx, "attempt write failed", "delivery_id", d.ID, "attempt", d.Attempt)
					}
					return nil
				})
			}
		}
	wait:
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				break wait
			case <-slots:
				free++
				break wait
			case <-wake:
				if time.Since(lastNotify) < e.cfg.NotifyDebounce {
					continue
				}
				lastNotify = time.Now()
				break wait
			}
		}
	}
}

func (e *Engine) attempt(workCtx context.Context, d db.Delivery) error {
	started := time.Now()
	ctx, cancel := context.WithTimeout(workCtx, e.cfg.AttemptTimeout)
	defer cancel()
	carrier := propagation.MapCarrier{}
	_ = json.Unmarshal(d.TraceContext, &carrier)
	parent := otel.GetTextMapPropagator().Extract(ctx, carrier)
	opts := []trace.SpanStartOption{trace.WithAttributes(attribute.String("delivery_id", d.ID.String()), attribute.Int("attempt", int(d.Attempt)))}
	if sc := trace.SpanContextFromContext(parent); sc.IsValid() {
		opts = append(opts, trace.WithLinks(trace.Link{SpanContext: sc}))
	}
	ctx, span := otel.Tracer("hookrelay/engine").Start(ctx, "delivery.attempt", opts...)
	defer span.End()
	res := e.handle(ctx, d)
	// Only the worker's hard stop abandons the claim (release then hands it back
	// without spending budget), and only when the attempt did not succeed: a hard stop
	// cancels the request, so a failure may be the stop itself, but a success was
	// delivered and must be recorded or it is sent again. An ordinary attempt deadline
	// consumes budget and is recorded as Retry.
	if res.Outcome != Succeeded && errors.Is(context.Cause(workCtx), errHardStop) {
		return nil
	}
	if res.Outcome != Succeeded && res.Outcome != Retry && res.Outcome != Permanent {
		res.Outcome = Retry
	}
	took := time.Since(started)
	// The result write gets its own WriteTimeout budget, not the attempt ctx: a
	// delivery that succeeded at the edge of AttemptTimeout (or as the worker stops)
	// must still be recorded, or its lease expires and the message is sent again.
	err := e.finish(trace.ContextWithSpan(workCtx, span), d, res, started, took, span.SpanContext().TraceID().String())
	if err == nil {
		e.obs.AttemptFinished(res.Outcome.String(), took)
	}
	return err
}

func (e *Engine) handle(ctx context.Context, d db.Delivery) (res Result) {
	res.Outcome = Retry
	defer func() {
		if recover() != nil {
			res = Result{Outcome: Retry, Err: errors.New("handler panicked")}
		}
	}()
	ep, err := e.store.Q.GetEndpointByID(ctx, d.EndpointID)
	if err != nil {
		res.Err = err
		return res
	}
	m, err := e.store.Q.GetMessage(ctx, db.GetMessageParams{ID: d.MessageID, TenantID: ep.TenantID})
	if err != nil {
		res.Err = err
		return res
	}
	old, err := e.store.Q.ActiveEndpointSecrets(ctx, ep.ID)
	if err != nil {
		res.Err = err
		return res
	}
	sealed := append([][]byte(nil), ep.Secrets...)
	sealed = append(sealed, old...)
	secrets := make([][]byte, 0, len(sealed))
	for _, b := range sealed {
		key, err := e.open(b)
		if err != nil {
			res.Err = errors.New("open endpoint secret")
			return res
		}
		secrets = append(secrets, key)
	}
	return e.handler.Handle(ctx, Delivery{ID: d.ID, MessageID: m.ID, EndpointID: ep.ID, Attempt: d.Attempt,
		EventType: m.EventType, Payload: m.Payload, MessageAt: m.CreatedAt, URL: ep.Url, Secrets: secrets, TraceContext: d.TraceContext})
}

// finish commits the fence, audit and endpoint transition together. The attempt has
// already happened, so the write ignores the worker's stop signals (soft or hard) and
// is bounded only by WriteTimeout: cancelling it would leave the lease to expire and
// send the message again. parent supplies values (the trace span) only.
// Failures serialize endpoint health under a row lock so concurrent failures never
// lose increments; a success on an already-healthy endpoint takes no endpoint lock.
func (e *Engine) finish(parent context.Context, d db.Delivery, res Result, started time.Time, took time.Duration, traceID string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), e.cfg.WriteTimeout)
	defer cancel()
	now := e.now()
	state := db.DeliveryStateSucceeded
	runAt := d.RunAt
	var finished *time.Time
	switch res.Outcome {
	case Retry:
		next, ok := NextRunAt(now, int(d.Attempt-d.BudgetBase), e.cfg.Schedule, res.RetryAfter, e.cfg.RetryAfterCap, nil)
		state = db.DeliveryStateDead
		if ok {
			state, runAt = db.DeliveryStateQueued, next
		}
	case Permanent:
		state = db.DeliveryStateDead
	}
	if state != db.DeliveryStateQueued {
		finished = &now
	}
	var accepted bool
	err := e.store.Tx(ctx, func(q *db.Queries) error {
		n, err := q.FinishDelivery(ctx, db.FinishDeliveryParams{ID: d.ID, Attempt: d.Attempt, State: state, RunAt: runAt, FinishedAt: finished})
		if err != nil || n == 0 {
			return err
		}
		accepted = true
		var status *int32
		if res.StatusCode > 0 {
			code := int32(min(res.StatusCode, 999))
			status = &code
		}
		var safeError *string
		if res.Err != nil {
			msg := "delivery attempt failed"
			safeError = &msg
		}
		if err := q.InsertAttempt(ctx, db.InsertAttemptParams{DeliveryID: d.ID, Attempt: d.Attempt, StartedAt: started,
			DurationMs: int32(max(0, min(took.Milliseconds(), 2147483647))), StatusCode: status, Error: safeError, ResponseSnippet: responseSnippet(res.Err), Outcome: res.Outcome.String(), TraceID: &traceID}); err != nil {
			return err
		}
		if res.Outcome == Succeeded {
			_, err := q.ClearEndpointFailures(ctx, d.EndpointID)
			return err
		}
		locked, err := q.LockEndpoint(ctx, d.EndpointID)
		if err != nil {
			return err
		}
		// The breaker runs on the database clock, the one ClaimDeliveries compares
		// circuit_open_until against: with a worker clock behind it, a failed probe
		// claimed after the cooldown would look like it landed while still open.
		ep, dbNow := locked.Endpoint, locked.DbNow
		prev := Circuit{ConsecutiveFailures: int(ep.ConsecutiveFailures)}
		if ep.CircuitOpenUntil != nil {
			prev.OpenUntil = *ep.CircuitOpenUntil
		}
		if ep.FirstFailureAt != nil {
			prev.FirstFailureAt = *ep.FirstFailureAt
		}
		health := NextCircuit(prev, res.Outcome, dbNow)
		if health != prev {
			var until, first *time.Time
			if !health.OpenUntil.IsZero() {
				until = &health.OpenUntil
			}
			if !health.FirstFailureAt.IsZero() {
				first = &health.FirstFailureAt
			}
			if err := q.UpdateEndpointHealth(ctx, db.UpdateEndpointHealthParams{ID: ep.ID, ConsecutiveFailures: int32(max(0, min(health.ConsecutiveFailures, 2147483647))), CircuitOpenUntil: until, FirstFailureAt: first}); err != nil {
				return err
			}
		}
		if res.StatusCode == http.StatusGone || health.FailingFor(dbNow) >= e.cfg.DisableAfter {
			return q.DisableEndpoint(ctx, ep.ID)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("finish delivery: %w", err)
	}
	if !accepted {
		e.log.InfoContext(ctx, "lease lost; discarded result", "delivery_id", d.ID, "attempt", d.Attempt, "outcome", res.Outcome.String())
		return nil
	}
	if state == db.DeliveryStateDead {
		e.obs.Dead(1)
	}
	e.log.InfoContext(ctx, "delivery finished", "delivery_id", d.ID, "attempt", d.Attempt, "outcome", res.Outcome.String())
	return nil
}

// responseSnippet accepts only an explicit audit contract, never err.Error().
// Normalize arbitrary receiver bytes for Postgres text and bound them again after
// normalization. Snippets are stored for inspection, never included in logs.
func responseSnippet(err error) *string {
	var source interface{ ResponseSnippet() string }
	if !errors.As(err, &source) {
		return nil
	}
	text := strings.ReplaceAll(strings.ToValidUTF8(source.ResponseSnippet(), "\uFFFD"), "\x00", "\uFFFD")
	text = strings.ToValidUTF8(text[:min(len(text), 1024)], "")
	return &text
}

func (e *Engine) reap(ctx context.Context) error {
	for ctx.Err() == nil {
		rows, err := e.store.Reap(ctx, MaxAttempts(e.cfg.Schedule))
		if err != nil {
			return err
		}
		e.obs.LeaseRecovered(len(rows))
		for _, d := range rows {
			if d.State == db.DeliveryStateDead {
				e.obs.Dead(1)
			}
		}
		if len(rows) < 100 {
			return nil
		}
	}
	return nil
}

func (e *Engine) clean(ctx context.Context) error {
	now := time.Now()
	for _, retention := range []struct {
		state db.DeliveryState
		age   time.Duration
	}{
		{db.DeliveryStateSucceeded, e.cfg.RetainSucceed}, {db.DeliveryStateDead, e.cfg.RetainDead},
	} {
		for ctx.Err() == nil {
			n, err := e.store.Q.DeleteFinishedBefore(ctx, db.DeleteFinishedBeforeParams{State: retention.state, Before: now.Add(-retention.age), Batch: 1000})
			if err != nil {
				return err
			}
			if n < 1000 {
				break
			}
		}
	}
	for ctx.Err() == nil {
		n, err := e.store.Q.DeleteOrphanMessages(ctx, db.DeleteOrphanMessagesParams{Before: now.Add(-max(e.cfg.RetainSucceed, e.cfg.RetainDead)), Batch: 1000})
		if err != nil {
			return err
		}
		if n < 1000 {
			break
		}
	}
	_, err := e.store.Q.DeleteExpiredSecrets(ctx)
	return err
}

func (e *Engine) every(ctx context.Context, interval time.Duration, fn func(context.Context) error) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := fn(ctx); err != nil && ctx.Err() == nil {
				e.log.ErrorContext(ctx, "maintenance failed")
			}
		}
	}
}

func (e *Engine) listen(ctx context.Context, g *errgroup.Group) <-chan struct{} {
	if !e.cfg.Notify {
		return nil
	}
	wake := make(chan struct{}, 1)
	g.Go(func() error {
		backoff := 100 * time.Millisecond
		for ctx.Err() == nil {
			err := e.listenOnce(ctx, wake)
			if errors.Is(ctx.Err(), context.Canceled) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil
			}
			if err != nil {
				e.log.WarnContext(ctx, "notification connection lost; polling continues")
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
			backoff = min(5*time.Second, backoff*2)
		}
		return nil
	})
	return wake
}

func (e *Engine) listenOnce(ctx context.Context, wake chan<- struct{}) error {
	cfg := e.store.Pool.Config().ConnConfig.Copy()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	if _, err := conn.Exec(ctx, "LISTEN relay"); err != nil {
		return err
	}
	for {
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return err
		}
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (e *Engine) release(parent context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), e.cfg.ReleaseTimeout)
	defer cancel()
	_, err := e.store.ReleaseRunning(ctx, e.cfg.WorkerID)
	return err
}
