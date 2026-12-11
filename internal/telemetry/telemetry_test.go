package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.opentelemetry.io/otel"
)

func TestLoggerAddsTraceIDs(t *testing.T) {
	shutdown, err := SetupTracing(t.Context(), "test", "dev", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shutdown(context.Background()) }()
	var buf bytes.Buffer
	log := NewLogger(&buf, "debug").With("component", "x")
	ctx, span := otel.Tracer("t").Start(t.Context(), "op")
	log.InfoContext(ctx, "hello")
	span.End()
	log.Info("no span")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	var first, second map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &first)
	_ = json.Unmarshal([]byte(lines[1]), &second)
	if first["trace_id"] != span.SpanContext().TraceID().String() || first["component"] != "x" {
		t.Fatalf("missing trace id or attrs: %s", lines[0])
	}
	if _, ok := second["trace_id"]; ok {
		t.Fatalf("trace id without a span: %s", lines[1])
	}
}

func TestEightMetricsRegistered(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	m := NewMetrics(reg)
	reg.MustRegister(NewQueueCollector(func(context.Context) (QueueStats, error) {
		return QueueStats{Depth: map[string]int64{"queued": 3}, OldestQueuedAge: 2 * time.Second, OpenCircuitsCount: 1}, nil
	}))
	m.AttemptFinished("succeeded", 50*time.Millisecond)
	m.QueueWait(time.Second)
	m.LeaseRecovered(2)
	m.Dead(1)

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, mf := range mfs {
		names = append(names, mf.GetName())
	}
	sort.Strings(names)
	want := []string{
		"relay_attempt_duration_seconds", "relay_circuit_open_endpoints", "relay_dead_total",
		"relay_deliveries_total", "relay_lease_recoveries_total", "relay_oldest_queued_age_seconds",
		"relay_queue_depth", "relay_queue_wait_seconds",
	}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("metrics = %v\nwant      %v", names, want)
	}
	if got := testutil.ToFloat64(m.leaseRecoveries); got != 2 {
		t.Fatalf("lease recoveries = %v", got)
	}
}

func TestQueueCollectorError(t *testing.T) {
	reg := prometheus.NewRegistry()
	reg.MustRegister(NewQueueCollector(func(context.Context) (QueueStats, error) { return QueueStats{}, errors.New("db down") }))
	if _, err := reg.Gather(); err == nil || !strings.Contains(err.Error(), "db down") {
		t.Fatalf("gather err = %v", err)
	}
}

func TestDashboardDoesNotSumGlobalQueueDepth(t *testing.T) {
	raw, err := os.ReadFile("../../observability/grafana/relay.json")
	if err != nil {
		t.Fatal(err)
	}
	var dashboard struct {
		Panels []struct {
			Title   string `json:"title"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(raw, &dashboard); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, panel := range dashboard.Panels {
		if panel.Title == "Queue depth" {
			found = true
			for _, target := range panel.Targets {
				if !strings.HasPrefix(target.Expr, "max by (state)") {
					t.Fatalf("each replica reads global DB depth; summing it overcounts: %s", target.Expr)
				}
			}
		}
	}
	if !found {
		t.Fatal("queue depth panel missing")
	}
}
