package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/atomicman57/hookrelay/internal/webhook"
)

func signed(t *testing.T, key []byte, id string) *http.Request {
	t.Helper()
	body := `{"type":"x","timestamp":"2026-12-11T00:00:00Z","data":{}}`
	now := time.Now()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hook", strings.NewReader(body))
	r.Header.Set(webhook.HeaderID, id)
	r.Header.Set(webhook.HeaderTimestamp, strconv.FormatInt(now.Unix(), 10))
	r.Header.Set(webhook.HeaderSignature, webhook.Sign(key, id, now, []byte(body)))
	return r
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestReceiverModes(t *testing.T) {
	rc := newReceiver(slog.New(slog.DiscardHandler))
	rc.sleep = func(time.Duration, <-chan struct{}) {}
	rc.randOne = func() float64 { return 0.3 }
	h := rc.routes()
	secret, _ := webhook.NewSecret()
	key, _ := webhook.ParseSecret(secret)

	if w := serve(h, signed(t, key, "msg_1")); w.Code != http.StatusUnauthorized {
		t.Fatalf("no trusted secret yet: %d", w.Code)
	}
	if w := serve(h, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/admin/secret", strings.NewReader(secret))); w.Code != http.StatusNoContent {
		t.Fatalf("add secret: %d", w.Code)
	}
	tests := []struct {
		mode string
		want int
	}{
		{`{"mode":"ok"}`, 200}, {`{"mode":"500"}`, 500}, {`{"mode":"429","retry_after":"9"}`, 429},
		{`{"mode":"410"}`, 410}, {`{"mode":"slow","delay":"1h"}`, 200},
		{`{"mode":"flaky","fail_rate":0.5}`, 500}, {`{"mode":"flaky","fail_rate":0.1}`, 200},
	}
	for _, tt := range tests {
		if w := serve(h, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/admin/mode", strings.NewReader(tt.mode))); w.Code != http.StatusNoContent {
			t.Fatalf("set %s: %d", tt.mode, w.Code)
		}
		w := serve(h, signed(t, key, "msg_1"))
		if w.Code != tt.want {
			t.Errorf("mode %s: got %d, want %d", tt.mode, w.Code, tt.want)
		}
		if tt.want == 429 && w.Header().Get("Retry-After") != "9" {
			t.Errorf("Retry-After = %q", w.Header().Get("Retry-After"))
		}
	}
	if w := serve(h, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/admin/mode", strings.NewReader(`{"mode":"explode"}`))); w.Code != 400 {
		t.Fatalf("bad mode accepted: %d", w.Code)
	}
	bad := signed(t, []byte("wrong-key"), "msg_2")
	if w := serve(h, bad); w.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature: %d", w.Code)
	}
	var s Stats
	_ = json.Unmarshal(serve(h, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/stats", nil)).Body.Bytes(), &s)
	if s.Unique != 1 || s.Rejected != 2 || s.Received != 2+len(tests) {
		t.Fatalf("stats = %+v", s)
	}
}
