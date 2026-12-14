package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/atomicman57/hookrelay/internal/store/db"
)

// ErrIdempotencyConflict means the key was already used with a different request.
var ErrIdempotencyConflict = errors.New("idempotency key reused with a different request")

// ErrInvalidPayload means Postgres cannot represent the submitted JSON data.
var ErrInvalidPayload = errors.New("store: payload is not representable in Postgres JSON")

// ErrMessageLimit means a capped tenant has no room for a new message.
var ErrMessageLimit = errors.New("store: message limit reached")

// PublishInput is one POST /v1/messages.
type PublishInput struct {
	TenantID       uuid.UUID
	EventType      string
	Payload        []byte // JSON
	IdempotencyKey string
	RequestHash    []byte // sha256 of the canonical request
	TraceContext   []byte // optional JSON carrier, stored on each delivery
	MaxMessages    int    // optional tenant cap; 0 is unlimited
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
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := s.Q.WithTx(tx)
		if in.MaxMessages > 0 {
			// Serialize capped publishers across processes before taking the count snapshot.
			if _, err := tx.Exec(ctx, `SELECT id FROM tenants WHERE id = $1 FOR UPDATE`, in.TenantID); err != nil {
				return err
			}
		}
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
		if in.MaxMessages > 0 {
			var count int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM messages WHERE tenant_id = $1`, in.TenantID).Scan(&count); err != nil {
				return err
			}
			if count > in.MaxMessages {
				return ErrMessageLimit
			}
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
