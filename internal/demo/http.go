package demo

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/time/rate"

	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/store/db"
	"github.com/atomicman57/hookrelay/internal/webhook"
)

//go:embed web/index.html
var pageFS embed.FS

// RepoURL is the source repository linked from the sandbox page.
const RepoURL = "https://github.com/atomicman57/hookrelay"

// maxDemoBody is the JSON body cap for sandbox writes (tighter than the tenant API).
const maxDemoBody = 8 << 10

// Options configure the sandbox process.
type Options struct {
	Store           *store.Store
	Sealer          *store.Sealer
	Log             *slog.Logger
	Notify          bool
	WriteRate       rate.Limit
	WriteBurst      int
	Schedule        []time.Duration
	RateRPS         float64
	RateBurst       int
	RetainSucceeded time.Duration
}

// Runtime is the built-in receiver plus the browser sandbox.
type Runtime struct {
	store      *store.Store
	log        *slog.Logger
	notify     bool
	tenantID   uuid.UUID
	endpointID uuid.UUID
	targetURL  string
	rc         *receiver
	srv        *http.Server
	page       []byte
	schedule   []string
	rateRPS    float64
	rateBurst  int
	retain     time.Duration
	write      *gate
	read       *gate
	mux        *http.ServeMux
	closeOnce  sync.Once
	closeErr   error
}

// Start binds the mock receiver on 127.0.0.1, seeds one endpoint that points at
// it, and disables every other endpoint. Close releases the listener.
func Start(ctx context.Context, opt Options) (*Runtime, error) {
	if opt.Store == nil || opt.Sealer == nil {
		return nil, errors.New("demo: store and sealer are required")
	}
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	if opt.WriteBurst < 1 {
		opt.WriteBurst = 8
	}
	if opt.WriteRate == 0 {
		opt.WriteRate = 2
	}
	if opt.RateRPS == 0 {
		opt.RateRPS = float64(opt.WriteRate)
	}
	if opt.RateBurst == 0 {
		opt.RateBurst = opt.WriteBurst
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("demo: listen: %w", err)
	}
	target := "http://" + ln.Addr().String() + "/hook"
	if !webhook.LoopbackURL(target) {
		_ = ln.Close()
		return nil, errors.New("demo: receiver did not bind to loopback")
	}
	key := make([]byte, 24)
	if _, err := rand.Read(key); err != nil {
		_ = ln.Close()
		return nil, err
	}
	tenantID, endpointID, err := seedSandbox(ctx, opt.Store, opt.Sealer, target, key)
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	rc := newReceiver(opt.Log)
	rc.setKey(key)
	for i := range key {
		key[i] = 0
	}
	page, err := pageFS.ReadFile("web/index.html")
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	sched := make([]string, len(opt.Schedule))
	for i, d := range opt.Schedule {
		sched[i] = d.String()
	}
	rt := &Runtime{
		store: opt.Store, log: opt.Log, notify: opt.Notify, tenantID: tenantID, endpointID: endpointID,
		targetURL: target, rc: rc, page: page, schedule: sched, rateRPS: opt.RateRPS, rateBurst: opt.RateBurst,
		retain: opt.RetainSucceeded,
		write:  newGate(opt.WriteRate, opt.WriteBurst, opt.WriteRate, opt.WriteBurst),
		read:   newGate(20, 40, 4, 8),
	}
	rt.srv = &http.Server{
		Handler: rc.routes(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	rt.routes()
	go func() {
		if err := rt.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			opt.Log.Error("demo receiver stopped", "err", err)
		}
	}()
	opt.Log.Info("demo sandbox ready", "receiver", "loopback")
	return rt, nil
}

// TargetURL is the only address the sandbox endpoint delivers to.
func (rt *Runtime) TargetURL() string { return rt.targetURL }

// Close shuts down the mock receiver. ctx is detached from cancellation so a
// shutting-down parent still gets a short drain.
func (rt *Runtime) Close(ctx context.Context) error {
	if rt == nil || rt.srv == nil {
		return nil
	}
	rt.closeOnce.Do(func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		rt.closeErr = rt.srv.Shutdown(cctx)
	})
	return rt.closeErr
}

// Wrap serves the sandbox page and /demo/* and forwards every other request.
func (rt *Runtime) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/demo/") {
			rt.mux.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (rt *Runtime) routes() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", rt.protect(rt.pageHandler))
	mux.HandleFunc("GET /demo/status", rt.protect(rt.readLimited(rt.status)))
	mux.HandleFunc("POST /demo/events", rt.protect(rt.writeLimited(rt.postEvent)))
	mux.HandleFunc("GET /demo/events/{id}", rt.protect(rt.readLimited(rt.getEvent)))
	mux.HandleFunc("POST /demo/receiver", rt.protect(rt.writeLimited(rt.postReceiver)))
	mux.HandleFunc("POST /demo/deliveries/{id}/retry", rt.protect(rt.writeLimited(rt.postRetry)))
	rt.mux = mux
}

func (rt *Runtime) protect(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				rt.log.Error("demo panic", "path", r.URL.Path)
				writeDemoError(w, http.StatusInternalServerError, "internal", "internal error")
			}
		}()
		securityHeaders(w)
		h(w, r)
	}
}

func (rt *Runtime) readLimited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !rt.read.allow(clientIP(r)) {
			writeDemoError(w, http.StatusTooManyRequests, "rate_limited", "too many reads; wait a moment")
			return
		}
		h(w, r)
	}
}

func (rt *Runtime) writeLimited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !rt.write.allow(clientIP(r)) {
			w.Header().Set("Retry-After", "1")
			writeDemoError(w, http.StatusTooManyRequests, "rate_limited", "the sandbox write limit was reached; it is shared by every visitor")
			return
		}
		h(w, r)
	}
}

func (rt *Runtime) pageHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(rt.page)
}

func (rt *Runtime) status(w http.ResponseWriter, r *http.Request) {
	stats, _ := rt.rc.snapshot()
	ep, err := rt.endpointHealth(r.Context())
	if err != nil {
		rt.log.ErrorContext(r.Context(), "demo status", "err", err)
		writeDemoError(w, http.StatusInternalServerError, "internal", "could not load sandbox status")
		return
	}
	writeJSON(w, http.StatusOK, statusBody(rt, stats, ep))
}

func (rt *Runtime) postReceiver(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode         string `json:"mode"`
		RetryAfter   string `json:"retry_after,omitempty"`
		Delay        string `json:"delay,omitempty"`
		ResetCircuit bool   `json:"reset_circuit,omitempty"`
	}
	if err := decodeDemo(w, r, &in); err != nil {
		writeDecodeError(w, err)
		return
	}
	if err := rt.rc.setMode(in.Mode, in.RetryAfter, in.Delay); err != nil {
		writeDemoError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if in.ResetCircuit {
		tag, err := rt.store.Pool.Exec(r.Context(), `
UPDATE endpoints SET
    consecutive_failures = 0, circuit_open_until = NULL, first_failure_at = NULL, disabled_at = NULL
WHERE id = $1 AND tenant_id = $2 AND url = $3`, rt.endpointID, rt.tenantID, rt.targetURL)
		if err != nil || tag.RowsAffected() != 1 {
			rt.log.ErrorContext(r.Context(), "demo reset circuit", "err", err)
			writeDemoError(w, http.StatusConflict, "invalid_request", "could not reset the built-in endpoint")
			return
		}
	}
	rt.status(w, r)
}

func (rt *Runtime) postEvent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		EventType string          `json:"event_type"`
		Payload   json.RawMessage `json:"payload"`
	}
	if err := decodeDemo(w, r, &in); err != nil {
		writeDecodeError(w, err)
		return
	}
	if !validEventType(in.EventType) {
		writeDemoError(w, http.StatusBadRequest, "invalid_request", "event_type must be 1-64 characters: letters, digits, dot, underscore or hyphen")
		return
	}
	var compact bytes.Buffer
	if len(in.Payload) == 0 || in.Payload[0] != '{' || json.Compact(&compact, in.Payload) != nil {
		writeDemoError(w, http.StatusBadRequest, "invalid_request", "payload must be a JSON object")
		return
	}
	var value any
	dec := json.NewDecoder(bytes.NewReader(compact.Bytes()))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		writeDemoError(w, http.StatusBadRequest, "invalid_request", "payload must be a JSON object")
		return
	}
	if _, ok := value.(map[string]any); !ok {
		writeDemoError(w, http.StatusBadRequest, "invalid_request", "payload must be a JSON object")
		return
	}
	ctx := r.Context()
	n, err := rt.messageCount(ctx)
	if err != nil {
		rt.log.ErrorContext(ctx, "demo count", "err", err)
		writeDemoError(w, http.StatusInternalServerError, "internal", "could not publish")
		return
	}
	if n >= maxDemoMessages {
		if err := rt.trimFinished(ctx); err != nil {
			rt.log.ErrorContext(ctx, "demo trim", "err", err)
			writeDemoError(w, http.StatusTooManyRequests, "demo_full", "the sandbox is full of recent events; try again shortly")
			return
		}
		n, err = rt.messageCount(ctx)
		if err != nil || n >= maxDemoMessages {
			writeDemoError(w, http.StatusTooManyRequests, "demo_full", "the sandbox is full of in-flight events; try again shortly")
			return
		}
	}
	idem := "demo-" + uuid.NewString()
	sum := sha256.New()
	sum.Write([]byte(in.EventType))
	sum.Write([]byte{0})
	sum.Write(compact.Bytes())
	res, err := rt.store.Publish(ctx, store.PublishInput{
		TenantID: rt.tenantID, EventType: in.EventType, Payload: compact.Bytes(),
		IdempotencyKey: idem, RequestHash: sum.Sum(nil), Notify: rt.notify, MaxMessages: maxDemoMessages,
	})
	if errors.Is(err, store.ErrMessageLimit) {
		writeDemoError(w, http.StatusTooManyRequests, "demo_full", "the sandbox is full; try again shortly")
		return
	}
	if err != nil {
		rt.log.ErrorContext(ctx, "demo publish", "err", err)
		writeDemoError(w, http.StatusInternalServerError, "internal", "could not publish")
		return
	}
	out, err := rt.eventView(ctx, res.Message.ID)
	if err != nil {
		writeDemoError(w, http.StatusInternalServerError, "internal", "could not load the event")
		return
	}
	writeJSON(w, http.StatusAccepted, out)
}

func (rt *Runtime) getEvent(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeDemoError(w, http.StatusNotFound, "not_found", "event not found")
		return
	}
	out, err := rt.eventView(r.Context(), id)
	if store.IsNotFound(err) {
		writeDemoError(w, http.StatusNotFound, "not_found", "event not found")
		return
	}
	if err != nil {
		rt.log.ErrorContext(r.Context(), "demo get event", "err", err)
		writeDemoError(w, http.StatusInternalServerError, "internal", "could not load the event")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (rt *Runtime) postRetry(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeDemoError(w, http.StatusNotFound, "not_found", "delivery not found")
		return
	}
	ctx := r.Context()
	var messageID uuid.UUID
	err = rt.store.Tx(ctx, func(q *db.Queries) error {
		d, err := q.GetTenantDelivery(ctx, db.GetTenantDeliveryParams{ID: id, TenantID: rt.tenantID})
		if err != nil {
			return err
		}
		if d.State != db.DeliveryStateDead {
			return errNotDead
		}
		n, err := q.RetryDeadDelivery(ctx, db.RetryDeadDeliveryParams{ID: id, TenantID: rt.tenantID})
		if err != nil {
			return err
		}
		if n == 0 {
			return errNotDead
		}
		messageID = d.MessageID
		if rt.notify {
			return q.Notify(ctx)
		}
		return nil
	})
	if store.IsNotFound(err) {
		writeDemoError(w, http.StatusNotFound, "not_found", "delivery not found")
		return
	}
	if errors.Is(err, errNotDead) {
		writeDemoError(w, http.StatusConflict, "not_dead", "only a dead delivery can be retried")
		return
	}
	if err != nil {
		rt.log.ErrorContext(ctx, "demo retry", "err", err)
		writeDemoError(w, http.StatusInternalServerError, "internal", "could not retry")
		return
	}
	out, err := rt.eventView(ctx, messageID)
	if err != nil {
		writeDemoError(w, http.StatusInternalServerError, "internal", "could not load the event")
		return
	}
	writeJSON(w, http.StatusAccepted, out)
}

func (rt *Runtime) eventView(ctx context.Context, id uuid.UUID) (eventBody, error) {
	m, err := rt.store.Q.GetMessage(ctx, db.GetMessageParams{ID: id, TenantID: rt.tenantID})
	if err != nil {
		return eventBody{}, err
	}
	ds, err := rt.store.Q.ListDeliveriesForMessage(ctx, db.ListDeliveriesForMessageParams{MessageID: m.ID, TenantID: rt.tenantID})
	if err != nil {
		return eventBody{}, err
	}
	ep, err := rt.endpointHealth(ctx)
	if err != nil {
		return eventBody{}, err
	}
	out := eventBody{
		ID: m.ID, EventType: m.EventType, Payload: m.Payload, CreatedAt: m.CreatedAt,
		Deliveries: make([]deliveryBody, 0, len(ds)), Endpoint: ep,
		Signatures: signatures(rt.rc.receiptsFor(m.ID.String())),
	}
	for _, d := range ds {
		body := deliveryBody{ID: d.ID, State: string(d.State), Attempt: d.Attempt, RunAt: d.RunAt, FinishedAt: d.FinishedAt}
		attempts, err := rt.attempts(ctx, d.ID)
		if err != nil {
			return eventBody{}, err
		}
		body.Attempts = attempts
		out.Deliveries = append(out.Deliveries, body)
	}
	return out, nil
}

func (rt *Runtime) attempts(ctx context.Context, id uuid.UUID) ([]attemptBody, error) {
	rows, err := rt.store.Pool.Query(ctx, `
SELECT attempt, started_at, duration_ms, status_code, error, outcome
FROM delivery_attempts WHERE delivery_id = $1 ORDER BY attempt`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []attemptBody
	for rows.Next() {
		var a attemptBody
		var status *int32
		var errText *string
		if err := rows.Scan(&a.Attempt, &a.StartedAt, &a.DurationMs, &status, &errText, &a.Outcome); err != nil {
			return nil, err
		}
		if status != nil {
			code := int(*status)
			a.StatusCode = &code
		}
		if errText != nil {
			s := clip(*errText, 300)
			a.Error = &s
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (rt *Runtime) endpointHealth(ctx context.Context) (endpointBody, error) {
	var out endpointBody
	var open *time.Time
	err := rt.store.Pool.QueryRow(ctx, `
SELECT consecutive_failures, circuit_open_until, disabled_at IS NOT NULL
FROM endpoints WHERE id = $1 AND tenant_id = $2`, rt.endpointID, rt.tenantID).Scan(&out.ConsecutiveFailures, &open, &out.Disabled)
	if err != nil {
		return endpointBody{}, err
	}
	out.CircuitOpenUntil = open
	return out, nil
}

var errNotDead = errors.New("delivery is not dead")

type endpointBody struct {
	ConsecutiveFailures int32      `json:"consecutive_failures"`
	CircuitOpenUntil    *time.Time `json:"circuit_open_until,omitempty"`
	Disabled            bool       `json:"disabled"`
}

type attemptBody struct {
	Attempt    int32     `json:"attempt"`
	StartedAt  time.Time `json:"started_at"`
	DurationMs int32     `json:"duration_ms"`
	StatusCode *int      `json:"status_code,omitempty"`
	Error      *string   `json:"error,omitempty"`
	Outcome    string    `json:"outcome"`
}

type deliveryBody struct {
	ID         uuid.UUID     `json:"id"`
	State      string        `json:"state"`
	Attempt    int32         `json:"attempt"`
	RunAt      time.Time     `json:"run_at"`
	FinishedAt *time.Time    `json:"finished_at,omitempty"`
	Attempts   []attemptBody `json:"attempts"`
}

type signatureBody struct {
	WebhookID        string    `json:"webhook_id"`
	WebhookTimestamp string    `json:"webhook_timestamp"`
	WebhookSignature string    `json:"webhook_signature"`
	Verified         bool      `json:"verified"`
	ReceivedAt       time.Time `json:"received_at"`
	StatusReturned   int       `json:"status_returned"`
}

type eventBody struct {
	ID         uuid.UUID       `json:"id"`
	EventType  string          `json:"event_type"`
	Payload    json.RawMessage `json:"payload"`
	CreatedAt  time.Time       `json:"created_at"`
	Deliveries []deliveryBody  `json:"deliveries"`
	Signatures []signatureBody `json:"signatures"`
	Endpoint   endpointBody    `json:"endpoint"`
}

type statusBodyView struct {
	Demo           bool         `json:"demo"`
	Repo           string       `json:"repo"`
	SharedReceiver bool         `json:"shared_receiver"`
	ReceiverMode   string       `json:"receiver_mode"`
	Notes          []string     `json:"notes"`
	Limits         limitsBody   `json:"limits"`
	Receiver       statsBody    `json:"receiver"`
	Endpoint       endpointBody `json:"endpoint"`
}

type limitsBody struct {
	MaxBodyBytes    int      `json:"max_body_bytes"`
	MaxMessages     int      `json:"max_messages"`
	RateLimitRPS    float64  `json:"rate_limit_rps"`
	RateLimitBurst  int      `json:"rate_limit_burst"`
	RetrySchedule   []string `json:"retry_schedule"`
	RetainSucceeded string   `json:"retain_succeeded"`
}

type statsBody struct {
	Received           int `json:"received"`
	RejectedSignatures int `json:"rejected_signatures"`
	UniqueWebhookIDs   int `json:"unique_webhook_ids"`
}

func statusBody(rt *Runtime, stats receiverStats, ep endpointBody) statusBodyView {
	retain := rt.retain.String()
	if rt.retain == 0 {
		retain = ""
	}
	return statusBodyView{
		Demo: true, Repo: RepoURL, SharedReceiver: true, ReceiverMode: stats.Mode,
		Notes: []string{
			"Deliveries from this process go only to the built-in receiver on loopback. A destination URL cannot be set.",
			"The receiver is shared. Changing its mode affects the next deliveries for everyone using this sandbox.",
			"The retry schedule and retention in the limits are the values this process is using. They are capped for the public sandbox and are shorter than HookRelay's production defaults.",
			"Signing secrets stay on the server. webhook-signature is a Standard Webhooks HMAC, not the secret.",
			"HookRelay is a study of webhook delivery. Its README recommends River or Svix when you need this in production.",
		},
		Limits: limitsBody{
			MaxBodyBytes: maxDemoBody, MaxMessages: maxDemoMessages,
			RateLimitRPS: rt.rateRPS, RateLimitBurst: rt.rateBurst,
			RetrySchedule: rt.schedule, RetainSucceeded: retain,
		},
		Receiver: statsBody{Received: stats.Received, RejectedSignatures: stats.Rejected, UniqueWebhookIDs: stats.Unique},
		Endpoint: ep,
	}
}

func signatures(in []Receipt) []signatureBody {
	out := make([]signatureBody, 0, len(in))
	for _, r := range in {
		out = append(out, signatureBody{
			WebhookID: r.WebhookID, WebhookTimestamp: r.Timestamp, WebhookSignature: r.Signature,
			Verified: r.Verified, ReceivedAt: r.ReceivedAt, StatusReturned: r.Status,
		})
	}
	return out
}

func validEventType(s string) bool {
	if len(s) < 1 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.' || r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || host == "" {
		return "unknown"
	}
	return host
}

var errContentType = errors.New("Content-Type must be application/json")

func decodeDemo(w http.ResponseWriter, r *http.Request, v any) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return errContentType
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxDemoBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeDemoError(w http.ResponseWriter, status int, code, msg string) {
	securityHeaders(w)
	writeJSON(w, status, map[string]map[string]string{"error": {"code": code, "message": msg}})
}

func writeDecodeError(w http.ResponseWriter, err error) {
	var large *http.MaxBytesError
	switch {
	case errors.As(err, &large):
		writeDemoError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "body exceeds 8 KiB")
	case errors.Is(err, errContentType):
		writeDemoError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", errContentType.Error())
	default:
		writeDemoError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
	}
}

func securityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; img-src 'none'; base-uri 'none'; form-action 'self'")
	w.Header().Set("Cache-Control", "no-store")
}

type gate struct {
	global *rate.Limiter
	per    rate.Limit
	burst  int
	mu     sync.Mutex
	ips    map[string]*ipBucket
}

type ipBucket struct {
	lim  *rate.Limiter
	seen time.Time
}

func newGate(global rate.Limit, globalBurst int, per rate.Limit, perBurst int) *gate {
	if globalBurst < 1 {
		globalBurst = 1
	}
	if perBurst < 1 {
		perBurst = 1
	}
	return &gate{global: rate.NewLimiter(global, globalBurst), per: per, burst: perBurst, ips: map[string]*ipBucket{}}
}

func (g *gate) allow(ip string) bool {
	if g == nil || g.global == nil {
		return true
	}
	if !g.allowIP(ip) {
		return false
	}
	return g.global.Allow()
}

func (g *gate) allowIP(ip string) bool {
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.ips) >= 2048 {
		for k, v := range g.ips {
			if now.Sub(v.seen) > 10*time.Minute {
				delete(g.ips, k)
			}
		}
		if len(g.ips) >= 2048 {
			g.ips = map[string]*ipBucket{}
		}
	}
	b := g.ips[ip]
	if b == nil {
		b = &ipBucket{lim: rate.NewLimiter(g.per, g.burst)}
		g.ips[ip] = b
	}
	b.seen = now
	return b.lim.Allow()
}
