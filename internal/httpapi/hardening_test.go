package httpapi

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atomicman57/hookrelay/internal/testutil"
	"github.com/google/uuid"
	"golang.org/x/time/rate"
)

func TestStrictJSONRequests(t *testing.T) {
	f := newFixture(t, Deps{})
	for _, tc := range []struct {
		body, media, key string
		status           int
	}{
		{`{"event_type":"x","payload":{"v":"\u0000"}}`, "application/json", "nul", 400},
		{`{"event_type":"x","payload":{"v":1e1000000}}`, "application/json", "number", 400},
		{`{"event_type":"x","payload":{}} {}`, "application/json", "k", 400},
		{`{"event_type":"x","payload":{}} garbage`, "application/json", "k", 400},
		{`{"event_type":"x","payload":{}}`, "text/plain", "k", 415},
		{`{"event_type":"x","payload":{}}`, "", "k", 415},
		{`{"event_type":"x","payload":{"x":"` + strings.Repeat("x", maxBody) + `"}}`, "application/json", "k", 413},
		{`{"event_type":"x","payload":{}}` + strings.Repeat(" ", maxBody), "application/json", "k", 413},
		{`{"event_type":"x","payload":{}}`, "application/json", "bad key", 400},
		{`{"event_type":"x","payload":{}}`, "application/json", "é", 400},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+f.key)
		req.Header.Set("Content-Type", tc.media)
		req.Header.Set(IdempotencyKeyHeader, tc.key)
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("media=%q key=%q: got %d want %d body=%s", tc.media, tc.key, rec.Code, tc.status, rec.Body.String())
		}
		var e apiError
		if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Error.Code == "" {
			t.Fatalf("invalid error shape: %s", rec.Body.String())
		}
	}
}

func TestCanonicalIdempotency(t *testing.T) {
	f := newFixture(t, Deps{})
	var id uuid.UUID
	for i, payload := range []string{`{"b":9007199254740993,"a":{"z":1,"x":2}}`, `{"a":{"x":2,"z":1},"b":9007199254740993}`} {
		res, body := do(t, f.h, "POST", "/v1/messages", f.key, map[string]any{"event_type": "x", "payload": json.RawMessage(payload)}, map[string]string{IdempotencyKeyHeader: "canonical"})
		var message messageOut
		if err := json.Unmarshal(body, &message); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			id = message.ID
			if res.StatusCode != http.StatusAccepted {
				t.Fatalf("first: %d %s", res.StatusCode, body)
			}
		} else if res.StatusCode != http.StatusOK || message.ID != id {
			t.Fatalf("reordered: %d %s", res.StatusCode, body)
		}
	}
	var count int
	if err := f.s.Pool.QueryRow(t.Context(), `SELECT count(*) FROM messages`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("messages=%d err=%v", count, err)
	}
}

func TestEndpointIsolationAndFanOut(t *testing.T) {
	f := newFixture(t, Deps{})
	otherKey := "other-key"
	other := testutil.Tenant(t, f.s.Pool, "other", otherKey)
	ep := testutil.Endpoint(t, f.s.Pool, other, "https://other.example", nil)
	resp, _ := do(t, f.h, "GET", "/v1/endpoints/"+ep.String(), f.key, nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign endpoint read: %d", resp.StatusCode)
	}
	resp, body := do(t, f.h, "POST", "/v1/messages", f.key, map[string]any{"event_type": "x", "payload": map[string]any{}}, map[string]string{IdempotencyKeyHeader: "isolated"})
	var msg messageOut
	if err := json.Unmarshal(body, &msg); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusAccepted || len(msg.Deliveries) != 0 {
		t.Fatalf("foreign endpoint delivery: %d %s", resp.StatusCode, body)
	}
	var count int
	if err := f.s.Pool.QueryRow(t.Context(), `SELECT count(*) FROM deliveries WHERE endpoint_id=$1`, ep).Scan(&count); err != nil || count != 0 {
		t.Fatalf("cross tenant deliveries: %d %v", count, err)
	}
}

func TestStrictBearerAndUniformFailures(t *testing.T) {
	f := newFixture(t, Deps{})
	var original []byte
	for _, auth := range []string{"", "Basic x", "bearer " + f.key, "Bearer  " + f.key, "Bearer " + f.key + " ", "Bearer " + f.key + " extra", "Bearer invalid"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/messages/"+uuid.NewString(), nil)
		req.Header.Set("Authorization", auth)
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Fatalf("malformed authorization accepted: %d", rec.Code)
		}
		if original == nil {
			original = rec.Body.Bytes()
		} else if !bytes.Equal(original, rec.Body.Bytes()) {
			t.Fatal("auth failures differ")
		}
	}
}

func TestLimiterCapEvictionAndConcurrency(t *testing.T) {
	l := newLimiter(rate.Limit(1), 1)
	first := uuid.New()
	bucket := l.get(first)
	if !bucket.Allow() || bucket.Allow() {
		t.Fatal("bucket budget not enforced")
	}
	for len(l.m) < maxTenantLimiters {
		l.get(uuid.New())
	}
	if l.get(uuid.New()) != nil {
		t.Fatal("cap exceeded")
	}
	if l.get(first) != bucket {
		t.Fatal("active budget reset")
	}
	expired := uuid.New()
	delete(l.m, first)
	l.m[expired] = limiterEntry{bucket: rate.NewLimiter(1, 1), touched: time.Now().Add(-time.Hour)}
	if l.get(uuid.New()) == nil || len(l.m) > maxTenantLimiters {
		t.Fatal("expired entry not evicted")
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for range 100 {
				l.get(uuid.New())
			}
		})
	}
	wg.Wait()
	if len(l.m) > maxTenantLimiters {
		t.Fatal("concurrent cap exceeded")
	}
}

func TestDecodeUnknownAndSingleDocument(t *testing.T) {
	for _, raw := range []string{`{"url":"https://example.com","extra":true}`, `{} {}`, `null garbage`} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		if err := decode(httptest.NewRecorder(), r, new(endpointIn)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestForeignMutationIDsAreNotFound(t *testing.T) {
	f := newFixture(t, Deps{})
	ep := testutil.Deliveries(t, f.s.Pool, 1)
	var delivery uuid.UUID
	if err := f.s.Pool.QueryRow(t.Context(), `SELECT id FROM deliveries`).Scan(&delivery); err != nil {
		t.Fatal(err)
	}
	for _, route := range [][2]string{{"PATCH", "/v1/endpoints/" + ep.String()}, {"POST", "/v1/endpoints/" + ep.String() + "/recover"}, {"POST", "/v1/deliveries/" + delivery.String() + "/retry"}} {
		res, _ := do(t, f.h, route[0], route[1], f.key, nil, nil)
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("%v: %d", route, res.StatusCode)
		}
	}
}

func TestStatusWriterKeepsFirstStatus(t *testing.T) {
	for _, writeBody := range []bool{false, true} {
		rec := httptest.NewRecorder()
		writer := &statusWriter{ResponseWriter: rec}
		if writeBody {
			if _, err := writer.Write([]byte("ok")); err != nil {
				t.Fatal(err)
			}
		} else {
			writer.WriteHeader(http.StatusCreated)
		}
		writer.WriteHeader(http.StatusInternalServerError)
		if writer.status != rec.Code || writer.status == http.StatusInternalServerError {
			t.Fatalf("status=%d wire=%d", writer.status, rec.Code)
		}
	}
}

func TestUnknownRouteHasJSONError(t *testing.T) {
	resp, body := do(t, NewServer(Deps{}), "GET", "/missing", "", nil, nil)
	var errBody apiError
	if err := json.Unmarshal(body, &errBody); err != nil || resp.StatusCode != http.StatusNotFound || errBody.Error.Code != "not_found" {
		t.Fatalf("unknown route: %d %s", resp.StatusCode, body)
	}
}

func TestLogsOmitPanicValuesAndRawPaths(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	secret := "never-log-this-value"
	handler := recoverer(logger, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(secret) }))
	do(t, handler, "GET", "/"+secret, "", nil, nil)
	do(t, NewServer(Deps{Log: logger}), "GET", "/"+secret, "", nil, nil)
	if strings.Contains(output.String(), secret) {
		t.Fatalf("request data leaked into logs: %s", output.String())
	}
}

func TestDeliveryListTenantIsolation(t *testing.T) {
	f := newFixture(t, Deps{})
	foreign := testutil.Deliveries(t, f.s.Pool, 2)
	res, body := do(t, f.h, "GET", "/v1/deliveries", f.key, nil, nil)
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), `"data":[]`) {
		t.Fatalf("foreign rows leaked: %d %s", res.StatusCode, body)
	}
	res, _ = do(t, f.h, "GET", "/v1/deliveries?endpoint_id="+foreign.String(), f.key, nil, nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign endpoint filter = %d", res.StatusCode)
	}
}
