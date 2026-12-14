package demo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/time/rate"

	"github.com/atomicman57/hookrelay/internal/engine"
	"github.com/atomicman57/hookrelay/internal/httpapi"
	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/testutil"
	"github.com/atomicman57/hookrelay/internal/webhook"
)

func TestMain(m *testing.M) { testutil.Main(m) }

func TestReceiverVerifiesAndRejectsModes(t *testing.T) {
	rc := newReceiver(nil)
	if err := rc.setMode("410", "", ""); err == nil {
		t.Fatal("410 must be rejected; it would disable the shared endpoint")
	}
	if err := rc.setMode("slow", "", "1m"); err == nil {
		t.Fatal("long delay accepted")
	}
	if err := rc.setMode("429", "2", ""); err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef")
	rc.setKey(key)
	body := []byte(`{"type":"order.created","data":{}}`)
	ts := time.Now()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1/hook", bytes.NewReader(body))
	req.Header.Set(webhook.HeaderID, "msg-1")
	req.Header.Set(webhook.HeaderTimestamp, strconv.FormatInt(ts.Unix(), 10))
	req.Header.Set(webhook.HeaderSignature, webhook.Sign(key, "msg-1", ts, body))
	rec := httptest.NewRecorder()
	rc.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "2" {
		t.Fatalf("signed 429 = %d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	got := rc.receiptsFor("msg-1")
	if len(got) != 1 || !got[0].Verified || got[0].Signature == "" {
		t.Fatalf("receipt = %+v", got)
	}
	bad := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1/hook", bytes.NewReader(body))
	bad.Header.Set(webhook.HeaderID, "msg-2")
	bad.Header.Set(webhook.HeaderTimestamp, strconv.FormatInt(ts.Unix(), 10))
	bad.Header.Set(webhook.HeaderSignature, "v1,aaaa")
	rec = httptest.NewRecorder()
	rc.routes().ServeHTTP(rec, bad)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature = %d", rec.Code)
	}
	admin := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1/admin/mode", strings.NewReader(`{"mode":"ok"}`))
	rec = httptest.NewRecorder()
	rc.routes().ServeHTTP(rec, admin)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("admin route = %d", rec.Code)
	}
}

func TestWriteGateCapsOneAddress(t *testing.T) {
	g := newGate(rate.Inf, 1, 0, 1)
	if !g.allow("203.0.113.4") || g.allow("203.0.113.4") {
		t.Fatal("per-address burst of 1 did not hold")
	}
	if !g.allow("203.0.113.5") {
		t.Fatal("a second address was blocked by the first")
	}
}

func TestSandboxDeliveryAndLockdown(t *testing.T) {
	rt, h, cancel := startSandbox(t, []time.Duration{0, 100 * time.Millisecond})
	defer cancel()

	var disabled bool
	if err := rt.store.Pool.QueryRow(t.Context(), `SELECT disabled_at IS NOT NULL FROM endpoints WHERE url = 'https://example.com/hook'`).Scan(&disabled); err != nil || !disabled {
		t.Fatalf("foreign endpoint disabled=%v err=%v", disabled, err)
	}
	var enabled int
	var only string
	if err := rt.store.Pool.QueryRow(t.Context(), `SELECT count(*) FROM endpoints WHERE disabled_at IS NULL`).Scan(&enabled); err != nil || enabled != 1 {
		t.Fatalf("enabled endpoints = %d err=%v", enabled, err)
	}
	if err := rt.store.Pool.QueryRow(t.Context(), `SELECT url FROM endpoints WHERE disabled_at IS NULL`).Scan(&only); err != nil || only != rt.targetURL {
		t.Fatalf("enabled url = %q want %q (%v)", only, rt.targetURL, err)
	}

	rec := request(t, h, http.MethodPost, "/v1/endpoints", `{"url":"https://example.com/hook"}`)
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "example.com") {
		t.Fatalf("tenant API = %d %s", rec.Code, rec.Body.String())
	}
	rec = request(t, h, http.MethodPost, "/demo/events", `{"event_type":"order.created","payload":{"id":"1"},"url":"http://169.254.169.254/"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("url field accepted: %d %s", rec.Code, rec.Body.String())
	}
	page := request(t, h, http.MethodGet, "/", "")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), RepoURL) {
		t.Fatalf("page = %d", page.Code)
	}
	if strings.Contains(page.Body.String(), rt.targetURL) {
		t.Fatal("page contains the receiver address")
	}

	rec = request(t, h, http.MethodPost, "/demo/receiver", `{"mode":"ok"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("mode = %d %s", rec.Code, rec.Body.String())
	}
	rec = request(t, h, http.MethodPost, "/demo/events", `{"event_type":"order.created","payload":{"id":"1001"}}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body.String())
	}
	var created eventBody
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	view := waitEvent(t, h, created.ID, func(ev eventBody) bool {
		return len(ev.Deliveries) == 1 && ev.Deliveries[0].State == "succeeded" && len(ev.Signatures) > 0 && ev.Signatures[0].Verified
	})
	raw, _ := json.Marshal(view)
	if bytes.Contains(raw, []byte(rt.targetURL)) || bytes.Contains(raw, []byte("whsec_")) {
		t.Fatalf("event response leaked internal data: %s", raw)
	}
	if view.Signatures[0].WebhookSignature == "" || view.Signatures[0].WebhookID != created.ID.String() {
		t.Fatalf("signature = %+v", view.Signatures[0])
	}
}

func TestSandboxRetryAfterFailure(t *testing.T) {
	_, h, cancel := startSandbox(t, []time.Duration{0, 80 * time.Millisecond})
	defer cancel()
	if rec := request(t, h, http.MethodPost, "/demo/receiver", `{"mode":"500"}`); rec.Code != http.StatusOK {
		t.Fatalf("mode = %d %s", rec.Code, rec.Body.String())
	}
	rec := request(t, h, http.MethodPost, "/demo/events", `{"event_type":"order.failed","payload":{"id":"9"}}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body.String())
	}
	var created eventBody
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	dead := waitEvent(t, h, created.ID, func(ev eventBody) bool {
		return len(ev.Deliveries) == 1 && ev.Deliveries[0].State == "dead"
	})
	if len(dead.Signatures) == 0 || !dead.Signatures[0].Verified || dead.Signatures[0].StatusReturned != http.StatusInternalServerError {
		t.Fatalf("failure signatures = %+v", dead.Signatures)
	}
	if rec := request(t, h, http.MethodPost, "/demo/receiver", `{"mode":"ok","reset_circuit":true}`); rec.Code != http.StatusOK {
		t.Fatalf("reset = %d %s", rec.Code, rec.Body.String())
	}
	rec = request(t, h, http.MethodPost, "/demo/deliveries/"+dead.Deliveries[0].ID.String()+"/retry", `{}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", rec.Code, rec.Body.String())
	}
	done := waitEvent(t, h, created.ID, func(ev eventBody) bool {
		if len(ev.Deliveries) != 1 || ev.Deliveries[0].State != "succeeded" {
			return false
		}
		for _, sig := range ev.Signatures {
			if sig.Verified && sig.StatusReturned == http.StatusOK {
				return true
			}
		}
		return false
	})
	if done.Deliveries[0].Attempt < 2 {
		t.Fatalf("attempt = %d", done.Deliveries[0].Attempt)
	}
}

func startSandbox(t *testing.T, schedule []time.Duration) (*Runtime, http.Handler, context.CancelFunc) {
	t.Helper()
	pool := testutil.NewPool(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (name, api_key_hash) VALUES ('other', $1)`, bytes.Repeat([]byte{9}, 32)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO endpoints (tenant_id, url, event_types, secrets)
SELECT id, 'https://example.com/hook', '{}', $1 FROM tenants WHERE name = 'other'`, [][]byte{[]byte("sealed-placeholder")}); err != nil {
		t.Fatal(err)
	}
	s := store.New(pool)
	sealer, err := store.NewSealer(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	rt, err := Start(runCtx, Options{
		Store: s, Sealer: sealer, Notify: false, WriteRate: rate.Inf, WriteBurst: 1,
		Schedule: schedule, RetainSucceeded: 15 * time.Minute,
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(t.Context()) })
	sender := webhook.NewSender(webhook.Options{AllowURL: rt.targetURL, Timeout: 3 * time.Second, RetryAfterCap: time.Second, UserAgent: "hookrelay-test"})
	eng := engine.New(engine.Config{
		Concurrency: 2, PollInterval: 20 * time.Millisecond, AttemptTimeout: 3 * time.Second,
		Lease: 6 * time.Second, SoftStop: 200 * time.Millisecond, Schedule: schedule,
		ReapEvery: time.Hour, CleanEvery: time.Hour, RetainSucceed: time.Hour, RetainDead: time.Hour,
		RetryAfterCap: time.Second, DisableAfter: time.Hour, Notify: false,
	}, s, sender, sealer.Open, nil, nil)
	go func() { _ = eng.Run(runCtx) }()
	api := httpapi.NewServer(httpapi.Deps{Store: s, Sealer: sealer, DemoLocked: true, Notify: false})
	return rt, rt.Wrap(api), cancel
}

func request(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequestWithContext(t.Context(), method, path, rdr)
	req.RemoteAddr = "203.0.113.10:1234"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func waitEvent(t *testing.T, h http.Handler, id uuid.UUID, done func(eventBody) bool) eventBody {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var last eventBody
	var raw []byte
	for time.Now().Before(deadline) {
		rec := request(t, h, http.MethodGet, "/demo/events/"+id.String(), "")
		raw = rec.Body.Bytes()
		if rec.Code != http.StatusOK {
			t.Fatalf("poll = %d %s", rec.Code, raw)
		}
		if err := json.Unmarshal(raw, &last); err != nil {
			t.Fatal(err)
		}
		if done(last) {
			return last
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for event: %s", raw)
	return last
}

func TestReceiverSeenCap(t *testing.T) {
	rc := newReceiver(nil)
	key := bytes.Repeat([]byte{3}, 24)
	rc.setKey(key)
	for i := 0; i < maxSeen+10; i++ {
		id := strconv.Itoa(i)
		ts := time.Now()
		req := httptest.NewRequestWithContext(t.Context(), "POST", "/hook", strings.NewReader("{}"))
		req.Header.Set(webhook.HeaderID, id)
		req.Header.Set(webhook.HeaderTimestamp, strconv.FormatInt(ts.Unix(), 10))
		req.Header.Set(webhook.HeaderSignature, webhook.Sign(key, id, ts, []byte("{}")))
		rec := httptest.NewRecorder()
		rc.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("receiver: %d", rec.Code)
		}
	}
	stats, receipts := rc.snapshot()
	if stats.Unique != maxSeen || len(receipts) != maxReceipts {
		t.Fatalf("bounds: %+v, receipts=%d", stats, len(receipts))
	}
}

func TestDemoBodyLimitAndMetrics(t *testing.T) {
	rt := &Runtime{log: slog.New(slog.DiscardHandler)}
	h := rt.Wrap(httpapi.NewServer(httpapi.Deps{DemoLocked: true}))
	for _, body := range []string{strings.Repeat(" ", maxDemoBody+1), `{"event_type":"test","payload":{"value":"` + strings.Repeat("x", maxDemoBody) + `"}}`} {
		rec := request(t, http.HandlerFunc(rt.postEvent), "POST", "/demo/events", body)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized body: %d", rec.Code)
		}
	}
	if rec := request(t, h, "GET", "/metrics", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("demo metrics: %d", rec.Code)
	}
}

func TestPersistentKeyRestartRefreshesEndpoint(t *testing.T) {
	s := store.New(testutil.NewPool(t))
	sealer, err := store.NewSealer(bytes.Repeat([]byte{4}, 32))
	if err != nil {
		t.Fatal(err)
	}
	first, err := Start(t.Context(), Options{Store: s, Sealer: sealer})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close(t.Context()) }()
	// Keep the first port bound so the restart must choose another one.
	if _, err := s.Pool.Exec(t.Context(), `UPDATE endpoints SET disabled_at=now(), consecutive_failures=5, circuit_open_until=now()+interval '1 hour' WHERE id=$1`, first.endpointID); err != nil {
		t.Fatal(err)
	}
	second, err := Start(t.Context(), Options{Store: s, Sealer: sealer})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close(t.Context()) }()
	if first.endpointID != second.endpointID || first.tenantID != second.tenantID || first.targetURL == second.targetURL {
		t.Fatal("restart did not reuse identity and refresh target")
	}
	var target string
	var secrets [][]byte
	var healthy bool
	if err := s.Pool.QueryRow(t.Context(), `SELECT url, secrets, disabled_at IS NULL AND consecutive_failures=0 AND circuit_open_until IS NULL FROM endpoints WHERE id=$1`, first.endpointID).Scan(&target, &secrets, &healthy); err != nil {
		t.Fatal(err)
	}
	if !healthy || target != second.targetURL || len(secrets) != 1 {
		t.Fatal("stale endpoint after restart")
	}
	key, err := sealer.Open(secrets[0])
	if err != nil {
		t.Fatal(err)
	}
	ts := time.Now()
	req := httptest.NewRequestWithContext(t.Context(), "POST", "/hook", strings.NewReader("{}"))
	req.Header.Set(webhook.HeaderID, "restart")
	req.Header.Set(webhook.HeaderTimestamp, strconv.FormatInt(ts.Unix(), 10))
	req.Header.Set(webhook.HeaderSignature, webhook.Sign(key, "restart", ts, []byte("{}")))
	rec := httptest.NewRecorder()
	second.rc.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("persisted signing key not accepted: %d", rec.Code)
	}
}

func TestMessageCapIsAtomic(t *testing.T) {
	s := store.New(testutil.NewPool(t))
	var tenantID uuid.UUID
	if err := s.Pool.QueryRow(t.Context(), `INSERT INTO tenants(name, api_key_hash) VALUES ('cap-test', $1) RETURNING id`, bytes.Repeat([]byte{8}, 32)).Scan(&tenantID); err != nil {
		t.Fatal(err)
	}
	const cap = 2
	results := make(chan error, 12)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Publish(t.Context(), store.PublishInput{TenantID: tenantID, EventType: "test", Payload: []byte("{}"), IdempotencyKey: uuid.NewString(), RequestHash: bytes.Repeat([]byte{1}, 32), MaxMessages: cap})
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	accepted := 0
	for err := range results {
		if err == nil {
			accepted++
		} else if !errors.Is(err, store.ErrMessageLimit) {
			t.Fatal(err)
		}
	}
	var count int
	if err := s.Pool.QueryRow(t.Context(), `SELECT count(*) FROM messages WHERE tenant_id=$1`, tenantID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != cap || accepted != cap {
		t.Fatalf("cap violated: count=%d accepted=%d", count, accepted)
	}
}

func TestSandboxFullThenTrimsFinished(t *testing.T) {
	s := store.New(testutil.NewPool(t))
	sealer, err := store.NewSealer(bytes.Repeat([]byte{6}, 32))
	if err != nil {
		t.Fatal(err)
	}
	rt, err := Start(t.Context(), Options{Store: s, Sealer: sealer, WriteRate: rate.Inf, WriteBurst: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close(t.Context()) }()
	if _, err := s.Pool.Exec(t.Context(), `INSERT INTO messages(tenant_id,event_type,payload,idempotency_key,request_hash) SELECT $1,'test','{}',n::text,$2 FROM generate_series(1,$3) AS n`, rt.tenantID, bytes.Repeat([]byte{1}, 32), maxDemoMessages); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(t.Context(), `INSERT INTO deliveries(message_id,endpoint_id) SELECT id,$1 FROM messages WHERE tenant_id=$2`, rt.endpointID, rt.tenantID); err != nil {
		t.Fatal(err)
	}
	body := `{"event_type":"test","payload":{}}`
	if rec := request(t, rt.Wrap(http.NotFoundHandler()), "POST", "/demo/events", body); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("full sandbox: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := s.Pool.Exec(t.Context(), `UPDATE deliveries SET state='succeeded',finished_at=now() WHERE endpoint_id=$1`, rt.endpointID); err != nil {
		t.Fatal(err)
	}
	// The inclusive 8 KiB boundary must still accept a valid JSON request.
	body = strings.Repeat(" ", maxDemoBody-len(body)) + body
	if rec := request(t, rt.Wrap(http.NotFoundHandler()), "POST", "/demo/events", body); rec.Code != http.StatusAccepted {
		t.Fatalf("trimmed sandbox: %d %s", rec.Code, rec.Body.String())
	}
	n, err := rt.messageCount(t.Context())
	if err != nil || n != maxDemoMessages-99 {
		t.Fatalf("trimmed count: %d (%v)", n, err)
	}
}
