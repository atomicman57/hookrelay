package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/time/rate"
	"gopkg.in/yaml.v3"

	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/testutil"
)

func TestMain(m *testing.M) { testutil.Main(m) }

func do(t *testing.T, h http.Handler, method, path, apiKey string, body any, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result(), rec.Body.Bytes()
}

// --- no database needed ---

func TestHealthzAndRequestID(t *testing.T) {
	h := NewServer(Deps{})
	resp, body := do(t, h, "GET", "/healthz", "", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"ok"`) {
		t.Fatalf("healthz = %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get(RequestIDHeader) == "" {
		t.Fatal("missing request id")
	}
	resp, _ = do(t, h, "GET", "/healthz", "", nil, map[string]string{RequestIDHeader: "abc"})
	if resp.Header.Get(RequestIDHeader) != "abc" {
		t.Fatal("request id not echoed")
	}
}

func TestReadyzDraining(t *testing.T) {
	h := NewServer(Deps{Draining: func() bool { return true }})
	if resp, _ := do(t, h, "GET", "/readyz", "", nil, nil); resp.StatusCode != 503 {
		t.Fatalf("draining readyz = %d", resp.StatusCode)
	}
	if resp, _ := do(t, NewServer(Deps{}), "GET", "/readyz", "", nil, nil); resp.StatusCode != 503 {
		t.Fatalf("readyz without a store = %d", resp.StatusCode)
	}
}

func TestOpsOnlyServesNoAPI(t *testing.T) {
	h := NewServer(Deps{OpsOnly: true})
	if resp, _ := do(t, h, "GET", "/healthz", "", nil, nil); resp.StatusCode != 200 {
		t.Fatalf("healthz = %d", resp.StatusCode)
	}
	if resp, _ := do(t, h, "POST", "/v1/messages", "k", map[string]any{}, nil); resp.StatusCode != 404 {
		t.Fatalf("ops-only server exposed the API: %d", resp.StatusCode)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	if resp, _ := do(t, NewServer(Deps{}), "GET", "/metrics", "", nil, nil); resp.StatusCode != 200 {
		t.Fatalf("metrics = %d", resp.StatusCode)
	}
}

func TestAuthRequired(t *testing.T) {
	h := NewServer(Deps{})
	for _, r := range routes(Deps{}) {
		if !r.auth {
			continue
		}
		method, path, _ := strings.Cut(r.pattern, " ")
		path = strings.ReplaceAll(path, "{id}", uuid.NewString())
		if resp, _ := do(t, h, method, path, "", nil, nil); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s without a key = %d, want 401", r.pattern, resp.StatusCode)
		}
	}
}

func TestRecovererReturns500(t *testing.T) {
	h := recoverer(slog.New(slog.DiscardHandler), http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	resp, body := do(t, h, "GET", "/", "", nil, nil)
	if resp.StatusCode != 500 || !strings.Contains(string(body), `"internal"`) {
		t.Fatalf("panic = %d %s", resp.StatusCode, body)
	}
}

// Contract check: every route in routes.go is in api/openapi.yaml and vice versa.
func TestRoutesMatchOpenAPI(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	var inSpec, inCode []string
	for p, ops := range spec.Paths {
		for m := range ops {
			if m != "parameters" {
				inSpec = append(inSpec, strings.ToUpper(m)+" "+p)
			}
		}
	}
	for _, r := range routes(Deps{}) {
		inCode = append(inCode, r.pattern)
	}
	sort.Strings(inSpec)
	sort.Strings(inCode)
	if strings.Join(inSpec, "\n") != strings.Join(inCode, "\n") {
		t.Fatalf("routes.go and api/openapi.yaml disagree\ncode:\n%s\nspec:\n%s", strings.Join(inCode, "\n"), strings.Join(inSpec, "\n"))
	}
}

// --- database-backed (skipped without Docker / HOOKRELAY_TEST_DSN) ---

type fixture struct {
	h      http.Handler
	key    string
	tenant uuid.UUID
	s      *store.Store
}

func newFixture(t *testing.T, d Deps) fixture {
	t.Helper()
	pool := testutil.NewPool(t)
	s := store.New(pool)
	sealer, err := store.NewSealer(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	d.Store, d.Sealer = s, sealer
	key := "test-key-" + uuid.NewString()
	tenant := testutil.Tenant(t, pool, "acme-"+uuid.NewString()[:6], key)
	return fixture{h: NewServer(d), key: key, tenant: tenant, s: s}
}

func TestAuthInvalidKey(t *testing.T) {
	f := newFixture(t, Deps{})
	if resp, _ := do(t, f.h, "GET", "/v1/messages/"+uuid.NewString(), "wrong", nil, nil); resp.StatusCode != 401 {
		t.Fatalf("wrong key = %d", resp.StatusCode)
	}
	if resp, _ := do(t, f.h, "GET", "/v1/messages/"+uuid.NewString(), f.key, nil, nil); resp.StatusCode != 404 {
		t.Fatalf("valid key, unknown message = %d", resp.StatusCode)
	}
	if resp, _ := do(t, f.h, "GET", "/readyz", "", nil, nil); resp.StatusCode != 200 {
		t.Fatalf("readyz with db = %d", resp.StatusCode)
	}
}

func TestCreateEndpoint(t *testing.T) {
	f := newFixture(t, Deps{})
	resp, body := do(t, f.h, "POST", "/v1/endpoints", f.key, map[string]any{"url": "https://example.com/hook", "event_types": []string{"order.created"}}, nil)
	if resp.StatusCode != 201 {
		t.Fatalf("create = %d %s", resp.StatusCode, body)
	}
	var ep endpointOut
	_ = json.Unmarshal(body, &ep)
	if !strings.HasPrefix(ep.Secret, "whsec_") || ep.URL != "https://example.com/hook" {
		t.Fatalf("endpoint = %+v", ep)
	}
	row, err := f.s.Q.GetEndpointByID(t.Context(), ep.ID)
	if err != nil || len(row.Secrets) != 1 || bytes.Contains(row.Secrets[0], []byte(ep.Secret)) {
		t.Fatalf("secret must be stored sealed: %v", err)
	}
	resp, body = do(t, f.h, "GET", "/v1/endpoints/"+ep.ID.String(), f.key, nil, nil)
	if resp.StatusCode != 200 || strings.Contains(string(body), "whsec_") {
		t.Fatalf("get = %d %s (secret must not be returned again)", resp.StatusCode, body)
	}
	for _, bad := range []string{"http://example.com/hook", "ftp://x", "/relative", "https://user:pw@example.com"} {
		if resp, _ := do(t, f.h, "POST", "/v1/endpoints", f.key, map[string]any{"url": bad}, nil); resp.StatusCode != 400 {
			t.Errorf("url %q accepted (%d)", bad, resp.StatusCode)
		}
	}
	dev := newFixture(t, Deps{AllowInsecureTargets: true})
	if resp, _ := do(t, dev.h, "POST", "/v1/endpoints", dev.key, map[string]any{"url": "http://fakereceiver:9090/hook"}, nil); resp.StatusCode != 201 {
		t.Fatalf("insecure mode should accept http:// (%d)", resp.StatusCode)
	}
}

func TestMessagesIdempotency(t *testing.T) {
	f := newFixture(t, Deps{Notify: true})
	if resp, _ := do(t, f.h, "POST", "/v1/endpoints", f.key, map[string]any{"url": "https://example.com/a"}, nil); resp.StatusCode != 201 {
		t.Fatal("create endpoint")
	}
	msg := map[string]any{"event_type": "order.created", "payload": map[string]any{"id": 1}}
	idem := map[string]string{IdempotencyKeyHeader: "order-1"}

	if resp, _ := do(t, f.h, "POST", "/v1/messages", f.key, msg, nil); resp.StatusCode != 400 {
		t.Fatalf("missing Idempotency-Key = %d", resp.StatusCode)
	}
	resp, body := do(t, f.h, "POST", "/v1/messages", f.key, msg, idem)
	if resp.StatusCode != 202 {
		t.Fatalf("first publish = %d %s", resp.StatusCode, body)
	}
	var first messageOut
	_ = json.Unmarshal(body, &first)
	if len(first.Deliveries) != 1 || first.Deliveries[0].State != "queued" {
		t.Fatalf("deliveries = %+v", first.Deliveries)
	}

	// Same key, same body (different whitespace) -> 200 with the original message.
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{ "event_type": "order.created", "payload": { "id" : 1 } }`))
	req.Header.Set("Authorization", "Bearer "+f.key)
	req.Header.Set(IdempotencyKeyHeader, "order-1")
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	var replay messageOut
	_ = json.Unmarshal(rec.Body.Bytes(), &replay)
	if rec.Code != 200 || replay.ID != first.ID {
		t.Fatalf("replay = %d id %v, want 200 id %v", rec.Code, replay.ID, first.ID)
	}

	msg["payload"] = map[string]any{"id": 2}
	if resp, _ := do(t, f.h, "POST", "/v1/messages", f.key, msg, idem); resp.StatusCode != 409 {
		t.Fatalf("same key, different body = %d, want 409", resp.StatusCode)
	}
	resp, body = do(t, f.h, "GET", "/v1/messages/"+first.ID.String(), f.key, nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(string(body), first.ID.String()) {
		t.Fatalf("get message = %d %s", resp.StatusCode, body)
	}
}

func TestMessageTenantIsolation(t *testing.T) {
	f := newFixture(t, Deps{})
	resp, body := do(t, f.h, "POST", "/v1/messages", f.key, map[string]any{"event_type": "x", "payload": map[string]any{}}, map[string]string{IdempotencyKeyHeader: "k"})
	if resp.StatusCode != 202 {
		t.Fatalf("publish = %d %s", resp.StatusCode, body)
	}
	var m messageOut
	_ = json.Unmarshal(body, &m)
	otherKey := "other-" + uuid.NewString()
	testutil.Tenant(t, f.s.Pool, "other-"+uuid.NewString()[:6], otherKey)
	if resp, _ := do(t, f.h, "GET", "/v1/messages/"+m.ID.String(), otherKey, nil, nil); resp.StatusCode != 404 {
		t.Fatalf("other tenant read = %d, want 404", resp.StatusCode)
	}
}

func TestInvalidMessages(t *testing.T) {
	f := newFixture(t, Deps{})
	idem := map[string]string{IdempotencyKeyHeader: "k"}
	for _, body := range []any{
		map[string]any{"event_type": "", "payload": map[string]any{}},
		map[string]any{"event_type": "x", "payload": []int{1}},
		map[string]any{"event_type": "x"},
		map[string]any{"event_type": "x", "payload": map[string]any{}, "extra": 1},
	} {
		if resp, _ := do(t, f.h, "POST", "/v1/messages", f.key, body, idem); resp.StatusCode != 400 {
			t.Errorf("%v accepted (%d)", body, resp.StatusCode)
		}
	}
}

func TestNotImplementedRoutes(t *testing.T) {
	f := newFixture(t, Deps{})
	id := uuid.NewString()
	for _, r := range [][2]string{{"PATCH", "/v1/endpoints/" + id}, {"POST", "/v1/endpoints/" + id + "/recover"}, {"GET", "/v1/deliveries"}, {"POST", "/v1/deliveries/" + id + "/retry"}} {
		if resp, _ := do(t, f.h, r[0], r[1], f.key, nil, nil); resp.StatusCode != 501 {
			t.Errorf("%s %s = %d, want 501", r[0], r[1], resp.StatusCode)
		}
	}
}

func TestRateLimit(t *testing.T) {
	f := newFixture(t, Deps{RateLimit: rate.Limit(0.001), RateBurst: 1})
	if resp, _ := do(t, f.h, "GET", "/v1/messages/"+uuid.NewString(), f.key, nil, nil); resp.StatusCode != 404 {
		t.Fatalf("first = %d", resp.StatusCode)
	}
	resp, _ := do(t, f.h, "GET", "/v1/messages/"+uuid.NewString(), f.key, nil, nil)
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("second = %d, want 429 with Retry-After", resp.StatusCode)
	}
}
