package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/atomicman57/hookrelay/internal/store/db"
)

// ErrIdempotencyConflict means the key was already used with a different request.
var ErrIdempotencyConflict = errors.New("idempotency key reused with a different request")

// ErrInvalidPayload means Postgres cannot represent the submitted JSON data.
var ErrInvalidPayload = errors.New("store: payload is not representable in Postgres JSON")

// PublishInput is one POST /v1/messages.
type PublishInput struct {
	TenantID       uuid.UUID
	EventType      string
	Payload        []byte // JSON
	IdempotencyKey string
	RequestHash    []byte // sha256 of the canonical request
	TraceContext   []byte // optional JSON carrier, stored on each delivery
	Notify         bool   // send pg_notify('relay','') inside the tx
}

// PublishResult reports whether a new message was created.
type PublishResult struct {
	Message    db.Message
	Created    bool  // false = idempotent replay of an earlier identical request
	Deliveries int64 // deliveries fanned out (0 on replay)
}

// Publish is the transactional enqueue (blueprint 6, "Fan-out transaction"):
// insert the message, fan out one delivery per matching endpoint and (optionally)
// NOTIFY, all in ONE transaction. NOTIFY is only delivered if the tx commits.
func (s *Store) Publish(ctx context.Context, in PublishInput) (PublishResult, error) {
	var res PublishResult
	err := s.Tx(ctx, func(q *db.Queries) error {
		msg, err := q.InsertMessage(ctx, db.InsertMessageParams{
			TenantID: in.TenantID, EventType: in.EventType, Payload: in.Payload,
			IdempotencyKey: in.IdempotencyKey, RequestHash: in.RequestHash,
		})
		if IsNotFound(err) { // ON CONFLICT DO NOTHING: key already used
			existing, gerr := q.GetMessageByIdempotencyKey(ctx, db.GetMessageByIdempotencyKeyParams{
				TenantID: in.TenantID, IdempotencyKey: in.IdempotencyKey,
			})
			if gerr != nil {
				return fmt.Errorf("load existing message: %w", gerr)
			}
			if !bytes.Equal(existing.RequestHash, in.RequestHash) {
				return ErrIdempotencyConflict
			}
			res = PublishResult{Message: existing}
			return nil
		}
		if err != nil {
			var dataErr *pgconn.PgError
			if errors.As(err, &dataErr) {
				switch dataErr.Code {
				case "22003", "22021", "22P02", "22P05":
					return ErrInvalidPayload
				}
			}
			return fmt.Errorf("insert message: %w", err)
		}
		n, err := q.FanOutDeliveries(ctx, db.FanOutDeliveriesParams{
			MessageID: msg.ID, TraceContext: in.TraceContext, TenantID: in.TenantID, EventType: in.EventType,
		})
		if err != nil {
			return fmt.Errorf("fan out: %w", err)
		}
		if in.Notify && n > 0 {
			if err := q.Notify(ctx); err != nil {
				return fmt.Errorf("notify: %w", err)
			}
		}
		res = PublishResult{Message: msg, Created: true, Deliveries: n}
		return nil
	})
	return res, err
}
