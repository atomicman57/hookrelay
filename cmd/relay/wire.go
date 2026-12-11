package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/atomicman57/hookrelay/internal/config"
	"github.com/atomicman57/hookrelay/internal/engine"
	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/telemetry"
)

// runWorker runs the engine. While the engine loop is still a stub (TODO(blessing))
// it logs that clearly and returns nil, so the API role in the same process keeps serving.
func runWorker(ctx context.Context, log *slog.Logger, run func(context.Context) error) error {
	err := run(ctx)
	switch {
	case errors.Is(err, engine.ErrNotImplemented):
		log.Warn("engine not implemented yet (TODO(blessing)): worker role is idle, API keeps serving")
		return nil
	case err == nil, errors.Is(err, context.Canceled):
		return nil
	default:
		return err
	}
}

func engineConfig(c config.Config) engine.Config {
	return engine.Config{
		WorkerID: c.WorkerID, Concurrency: c.Concurrency, PollInterval: c.PollInterval, Notify: c.Notify,
		AttemptTimeout: c.AttemptTimeout, Lease: c.Lease(), SoftStop: c.SoftStop, ReapEvery: c.ReapEvery,
		CleanEvery: c.CleanEvery, RetainSucceed: c.RetainSucceed, RetainDead: c.RetainDead,
		Schedule: c.RetrySchedule, RetryAfterCap: c.RetryAfterCap, DisableAfter: c.DisableAfter,
	}
}

func newRegistry(s *store.Store) (*prometheus.Registry, *telemetry.Metrics) {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m := telemetry.NewMetrics(reg)
	reg.MustRegister(telemetry.NewQueueCollector(func(ctx context.Context) (telemetry.QueueStats, error) {
		rows, err := s.Q.QueueDepth(ctx)
		if err != nil {
			return telemetry.QueueStats{}, err
		}
		qs := telemetry.QueueStats{Depth: make(map[string]int64, len(rows))}
		for _, r := range rows {
			qs.Depth[string(r.State)] = r.N
		}
		age, err := s.Q.OldestQueuedAgeSeconds(ctx)
		if err != nil {
			return qs, err
		}
		qs.OldestQueuedAge = time.Duration(age * float64(time.Second))
		qs.OpenCircuitsCount, err = s.Q.CountOpenCircuits(ctx)
		return qs, err
	}))
	return reg, m
}
