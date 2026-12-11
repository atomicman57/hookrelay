package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/atomicman57/hookrelay/internal/config"
)

func TestRunWorkerCleanShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := runWorker(ctx, nil, func(ctx context.Context) error { return ctx.Err() }); err != nil {
		t.Fatal(err)
	}
}

func TestRunWorkerPropagatesRealErrors(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	boom := errors.New("boom")
	if err := runWorker(t.Context(), log, func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("runWorker = %v, want boom", err)
	}
	if err := runWorker(t.Context(), log, func(context.Context) error { return context.Canceled }); err != nil {
		t.Fatalf("clean shutdown reported as error: %v", err)
	}
}

func TestVersionAndUsage(t *testing.T) {
	var out bytes.Buffer
	if err := run(t.Context(), []string{"--version"}, &out); err != nil || strings.TrimSpace(out.String()) != version {
		t.Fatalf("--version = %q, %v", out.String(), err)
	}
	if err := run(t.Context(), nil, &out); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("no args = %v", err)
	}
	if err := run(t.Context(), []string{"bogus"}, &out); err == nil {
		t.Fatal("unknown command accepted")
	}
}

func TestEngineConfigMapping(t *testing.T) {
	c, err := config.Load(func(k string) (string, bool) {
		return map[string]string{"RELAY_DATABASE_URL": "postgres://x", "RELAY_ATTEMPT_TIMEOUT": "10s"}[k], k == "RELAY_DATABASE_URL" || k == "RELAY_ATTEMPT_TIMEOUT"
	})
	if err != nil {
		t.Fatal(err)
	}
	ec := engineConfig(c)
	if ec.Lease != 20*time.Second || ec.AttemptTimeout != 10*time.Second || len(ec.Schedule) != 10 || ec.WorkerID == "" {
		t.Fatalf("engine config = %+v", ec)
	}
}
