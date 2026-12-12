package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atomicman57/hookrelay/internal/testutil"
)

func TestMain(m *testing.M) { testutil.Main(m) }

// Smoke test of the real binary wiring: migrate, seed, serve, publish, shut down.
// The worker sends to a local receiver and shutdown drains its work.
func TestServeSmoke(t *testing.T) {
	dsn := testutil.NewDSN(t)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	addr := listener.Addr().String()
	t.Setenv("RELAY_DATABASE_URL", dsn)
	t.Setenv("RELAY_HTTP_ADDR", addr)
	t.Setenv("RELAY_SECRETS_KEY", "aG9va3JlbGF5LWRldi1vbmx5LW5vdC1hLXNlY3JldCE=")
	t.Setenv("RELAY_LOG_LEVEL", "error")
	t.Setenv("RELAY_ALLOW_INSECURE_TARGETS", "true")
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(receiver.Close)
	ctx := t.Context()

	var out bytes.Buffer
	if err := run(ctx, []string{"migrate", "up"}, &out); err != nil || !strings.Contains(out.String(), "[1 2 3]") {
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
	go func() { done <- serveOn(sctx, nil, listener) }()
	var stopped sync.Once
	stop := func() {
		stopped.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("serve shutdown: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Error("serve did not stop")
			}
		})
	}
	t.Cleanup(stop)
	base := "http://" + addr
	client := &http.Client{Timeout: 2 * time.Second}
	get := func(path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return nil, err
		}
		return client.Do(req)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		resp, err := get("/readyz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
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
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	if code, _ := call("POST", "/v1/endpoints", map[string]any{"url": receiver.URL}, nil); code != 201 {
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
	deadline = time.Now().Add(10 * time.Second)
	for {
		_, got := call("GET", fmt.Sprintf("/v1/messages/%v", msg["id"]), nil, nil)
		deliveries := got["deliveries"].([]any)
		if deliveries[0].(map[string]any)["state"] == "succeeded" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker did not deliver")
		}
		time.Sleep(20 * time.Millisecond)
	}
	resp, err := get("/metrics")
	if err != nil {
		t.Fatal(err)
	}
	metrics, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(metrics), `relay_queue_depth{state="succeeded"} 1`) {
		t.Fatalf("metrics: %s", metrics)
	}

	stop()
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestMigrateReportsOutputFailure(t *testing.T) {
	t.Setenv("RELAY_DATABASE_URL", testutil.NewDSN(t))
	if err := migrate(t.Context(), []string{"up"}, failingWriter{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("output failure: %v", err)
	}
}
