package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/store/db"
)

const maxBody = 256 << 10 // 256 KiB

type apiError struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // headers are sent; a client disconnect cannot be reported in another response
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	var e apiError
	e.Error.Code, e.Error.Message = code, msg
	writeJSON(w, status, e)
}

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return errContentType
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		if err != nil {
			return fmt.Errorf("trailing JSON: %w", err)
		}
		return errors.New("multiple JSON documents")
	}
	return nil
}

var errContentType = errors.New("Content-Type must be application/json")

func writeDecodeError(w http.ResponseWriter, err error) {
	var large *http.MaxBytesError
	switch {
	case errors.As(err, &large):
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "body exceeds 256 KiB")
	case errors.Is(err, errContentType):
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", errContentType.Error())
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
	}
}

func healthz() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
}

func readyz(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d.Draining() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "draining"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if d.Store == nil || d.Store.Ping(ctx) != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "database unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})
}

func notImplemented(what string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Planned build step 7 (blueprint 11): circuit breaker wired into claim + retry/recover endpoints.
		writeError(w, http.StatusNotImplemented, "not_implemented", what+": not implemented yet")
	})
}

// --- endpoints ---

type endpointIn struct {
	URL        string   `json:"url"`
	EventTypes []string `json:"event_types"`
}

type endpointOut struct {
	ID                  uuid.UUID  `json:"id"`
	URL                 string     `json:"url"`
	EventTypes          []string   `json:"event_types"`
	Secret              string     `json:"secret,omitempty"` // only on create
	Disabled            bool       `json:"disabled"`
	ConsecutiveFailures int32      `json:"consecutive_failures"`
	CircuitOpenUntil    *time.Time `json:"circuit_open_until,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
}

func toEndpointOut(e db.Endpoint) endpointOut {
	return endpointOut{ID: e.ID, URL: e.Url, EventTypes: e.EventTypes, Disabled: e.DisabledAt != nil,
		ConsecutiveFailures: e.ConsecutiveFailures, CircuitOpenUntil: e.CircuitOpenUntil, CreatedAt: e.CreatedAt}
}

func validateURL(raw string, allowInsecure bool) error {
	if len(raw) > 2048 {
		return errors.New("url too long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return errors.New("url must be absolute, with a host and no credentials")
	}
	switch {
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && allowInsecure:
		return nil
	default:
		return errors.New("url must use https")
	}
}

func createEndpoint(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in endpointIn
		if err := decode(w, r, &in); err != nil {
			writeDecodeError(w, err)
			return
		}
		if err := validateURL(in.URL, d.AllowInsecureTargets); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_url", err.Error())
			return
		}
		if in.EventTypes == nil {
			in.EventTypes = []string{}
		}
		key, err := d.NewKey()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "could not generate secret")
			return
		}
		sealed, err := d.Sealer.Seal(key)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "could not seal secret")
			return
		}
		ep, err := d.Store.Q.CreateEndpoint(r.Context(), db.CreateEndpointParams{
			TenantID: tenantID(r), Url: in.URL, EventTypes: in.EventTypes, Secrets: [][]byte{sealed},
		})
		if err != nil {
			d.Log.ErrorContext(r.Context(), "create endpoint", "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "could not create endpoint")
			return
		}
		out := toEndpointOut(ep)
		out.Secret = FormatSecret(key) // returned once, never again
		writeJSON(w, http.StatusCreated, out)
	})
}

func getEndpoint(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "not_found", "endpoint not found")
			return
		}
		ep, err := d.Store.Q.GetEndpoint(r.Context(), db.GetEndpointParams{ID: id, TenantID: tenantID(r)})
		if store.IsNotFound(err) {
			writeError(w, http.StatusNotFound, "not_found", "endpoint not found")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "could not load endpoint")
			return
		}
		writeJSON(w, http.StatusOK, toEndpointOut(ep))
	})
}

// --- messages ---

type messageIn struct {
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
}

type deliveryOut struct {
	ID         uuid.UUID  `json:"id"`
	EndpointID uuid.UUID  `json:"endpoint_id"`
	State      string     `json:"state"`
	Attempt    int32      `json:"attempt"`
	RunAt      time.Time  `json:"run_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

type messageOut struct {
	ID         uuid.UUID       `json:"id"`
	EventType  string          `json:"event_type"`
	Payload    json.RawMessage `json:"payload"`
	CreatedAt  time.Time       `json:"created_at"`
	Deliveries []deliveryOut   `json:"deliveries"`
}

// IdempotencyKeyHeader is required on POST /v1/messages.
const IdempotencyKeyHeader = "Idempotency-Key"

// requestHash identifies "the same request" for idempotency: event type plus
// JSON payload canonicalised by decoding with UseNumber and encoding sorted object
// keys. Number spellings remain significant (1 differs from 1.0); no float rounding.
func requestHash(eventType string, compactPayload []byte) []byte {
	h := sha256.New()
	h.Write([]byte(eventType))
	h.Write([]byte{0})
	h.Write(compactPayload)
	return h.Sum(nil)
}

func traceCarrier(ctx context.Context) []byte {
	c := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, c)
	if len(c) == 0 {
		return nil
	}
	b, _ := json.Marshal(c)
	return b
}

func createMessage(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get(IdempotencyKeyHeader)
		if !validIdempotencyKey(key) {
			writeError(w, http.StatusBadRequest, "idempotency_key_required", "Idempotency-Key header (1-255 chars) is required")
			return
		}
		var in messageIn
		if err := decode(w, r, &in); err != nil {
			writeDecodeError(w, err)
			return
		}
		var compact bytes.Buffer
		if in.EventType == "" || len(in.EventType) > 255 || len(in.Payload) == 0 || in.Payload[0] != '{' || json.Compact(&compact, in.Payload) != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "event_type (1-255 chars) and a JSON object payload are required")
			return
		}
		var value any
		decoder := json.NewDecoder(bytes.NewReader(compact.Bytes()))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			writeDecodeError(w, err)
			return
		}
		canonical, err := json.Marshal(value)
		if err != nil {
			writeDecodeError(w, err)
			return
		}
		res, err := d.Store.Publish(r.Context(), store.PublishInput{
			TenantID: tenantID(r), EventType: in.EventType, Payload: compact.Bytes(),
			IdempotencyKey: key, RequestHash: requestHash(in.EventType, canonical),
			TraceContext: traceCarrier(r.Context()), Notify: d.Notify,
		})
		if errors.Is(err, store.ErrInvalidPayload) {
			writeError(w, http.StatusBadRequest, "invalid_request", "payload cannot be represented as Postgres JSON")
			return
		}
		if errors.Is(err, store.ErrIdempotencyConflict) {
			writeError(w, http.StatusConflict, "idempotency_conflict", "Idempotency-Key was already used with a different request")
			return
		}
		if err != nil {
			d.Log.ErrorContext(r.Context(), "publish", "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "could not publish message")
			return
		}
		status := http.StatusAccepted
		if !res.Created {
			status = http.StatusOK // idempotent replay returns the original
		}
		writeMessage(w, r, d, status, res.Message)
	})
}

func getMessage(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "not_found", "message not found")
			return
		}
		m, err := d.Store.Q.GetMessage(r.Context(), db.GetMessageParams{ID: id, TenantID: tenantID(r)})
		if store.IsNotFound(err) {
			writeError(w, http.StatusNotFound, "not_found", "message not found")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "could not load message")
			return
		}
		writeMessage(w, r, d, http.StatusOK, m)
	})
}

func writeMessage(w http.ResponseWriter, r *http.Request, d Deps, status int, m db.Message) {
	ds, err := d.Store.Q.ListDeliveriesForMessage(r.Context(), db.ListDeliveriesForMessageParams{MessageID: m.ID, TenantID: tenantID(r)})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "could not load deliveries")
		return
	}
	out := messageOut{ID: m.ID, EventType: m.EventType, Payload: m.Payload, CreatedAt: m.CreatedAt, Deliveries: make([]deliveryOut, 0, len(ds))}
	for _, x := range ds {
		out.Deliveries = append(out.Deliveries, deliveryOut{ID: x.ID, EndpointID: x.EndpointID, State: string(x.State),
			Attempt: x.Attempt, RunAt: x.RunAt, FinishedAt: x.FinishedAt})
	}
	writeJSON(w, status, out)
}

func validIdempotencyKey(key string) bool {
	if len(key) == 0 || len(key) > 255 {
		return false
	}
	for _, c := range key {
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}
