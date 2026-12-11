package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/atomicman57/hookrelay/internal/testutil"
)

func TestMain(m *testing.M) { testutil.Main(m) }

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

// Smoke test of the real binary wiring: migrate, seed, serve, publish, shut down.
// The engine is a stub today, so the delivery stays queued and the API keeps serving.
func TestServeSmoke(t *testing.T) {
	dsn := testutil.NewDSN(t)
	addr := freeAddr(t)
	t.Setenv("RELAY_DATABASE_URL", dsn)
	t.Setenv("RELAY_HTTP_ADDR", addr)
	t.Setenv("RELAY_SECRETS_KEY", "aG9va3JlbGF5LWRldi1vbmx5LW5vdC1hLXNlY3JldCE=")
	t.Setenv("RELAY_LOG_LEVEL", "error")
	ctx := t.Context()

	var out bytes.Buffer
	if err := run(ctx, []string{"migrate", "up"}, &out); err != nil || !strings.Contains(out.String(), "[1]") {
		t.Fatalf("migrate: %v %s", err, out.String())
	}
	out.Reset()
	if err := run(ctx, []string{"seed", "-tenant", "smoke"}, &out); err != nil {
		t.Fatalf("seed: %v", err)
	}
	key := regexp.MustCompile(`hr_[A-Za-z0-9_-]+`).FindString(out.String())
	if key == "" {
		t.Fatalf("no API key printed: %s", out.String())
	}

	sctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- run(sctx, []string{"serve"}, io.Discard) }()
	base := "http://" + addr
	deadline := time.Now().Add(15 * time.Second)
	for {
		resp, err := http.Get(base + "/readyz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("relay never became ready: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}

	call := func(method, path string, body any, hdr map[string]string) (int, map[string]any) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+key)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	if code, _ := call("POST", "/v1/endpoints", map[string]any{"url": "https://example.com/hook"}, nil); code != 201 {
		t.Fatalf("create endpoint = %d", code)
	}
	code, msg := call("POST", "/v1/messages", map[string]any{"event_type": "smoke", "payload": map[string]any{"ok": true}}, map[string]string{"Idempotency-Key": "smoke-1"})
	if code != 202 {
		t.Fatalf("publish = %d %v", code, msg)
	}
	code, got := call("GET", fmt.Sprintf("/v1/messages/%v", msg["id"]), nil, nil)
	ds, _ := got["deliveries"].([]any)
	if code != 200 || len(ds) != 1 {
		t.Fatalf("get message = %d %v", code, got)
	}
	resp, err := http.Get(base + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	metrics, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(metrics), `relay_queue_depth{state="queued"} 1`) {
		t.Fatalf("metrics should show one queued delivery:\n%s", metrics)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v after SIGTERM-equivalent, want nil", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not stop")
	}
}
