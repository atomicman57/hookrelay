// Package engine delivers queued work: claim loop, bounded worker pool, reaper,
// cleaner, retry schedule, circuit math and graceful shutdown.
//
// Status: the pure helpers (retry.go, circuit.go) are implemented and tested.
// The loop itself (engine.go) is stubbed: every function there returns
// ErrNotImplemented and carries a TODO(blessing) block with its invariants.
package engine

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrNotImplemented is returned by every engine-loop stub until Blessing writes it.
var ErrNotImplemented = errors.New("engine not implemented yet (TODO(blessing))")

// Handler is the engine's only abstraction (blueprint 7.3a). internal/webhook
// satisfies it; tests use 10-line fakes.
type Handler interface {
	// Handle performs one attempt. It must respect ctx (hard deadline = attempt timeout).
	Handle(ctx context.Context, d Delivery) Result
}

// HandlerFunc adapts a function to Handler.
type HandlerFunc func(ctx context.Context, d Delivery) Result

// Handle calls f.
func (f HandlerFunc) Handle(ctx context.Context, d Delivery) Result { return f(ctx, d) }

// Outcome of one attempt.
type Outcome int

// Outcomes. The zero value is deliberately invalid.
const (
	_         Outcome = iota
	Succeeded         // 2xx
	Retry             // anything retryable: 5xx, 429, other 4xx, network error, timeout, panic
	Permanent         // never retry (e.g. 410 Gone, invalid URL)
)

func (o Outcome) String() string {
	switch o {
	case Succeeded:
		return "succeeded"
	case Retry:
		return "retry"
	case Permanent:
		return "permanent"
	default:
		return "unknown"
	}
}

// Result of one attempt (blueprint 7.3a).
type Result struct {
	Outcome    Outcome       // Succeeded | Retry | Permanent
	RetryAfter time.Duration // from Retry-After; engine caps it
	StatusCode int
	Err        error
}

// Delivery is what a Handler needs for one attempt: the claimed row joined with
// its message and endpoint. Secrets are already opened (plaintext), newest first.
type Delivery struct {
	ID           uuid.UUID
	MessageID    uuid.UUID
	EndpointID   uuid.UUID
	Attempt      int32 // fencing token for this claim
	EventType    string
	Payload      []byte    // message JSON (the "data" field of the webhook body)
	MessageAt    time.Time // message created_at (the body "timestamp")
	URL          string
	Secrets      [][]byte
	TraceContext []byte
}

// Observer receives engine events for metrics (implemented by telemetry.Metrics).
// Defined here, at the consumer, so engine does not import telemetry.
type Observer interface {
	AttemptFinished(outcome string, took time.Duration)
	QueueWait(d time.Duration)
	LeaseRecovered(n int)
	Dead(n int)
}

type nopObserver struct{}

func (nopObserver) AttemptFinished(string, time.Duration) {}
func (nopObserver) QueueWait(time.Duration)               {}
func (nopObserver) LeaseRecovered(int)                    {}
func (nopObserver) Dead(int)                              {}
