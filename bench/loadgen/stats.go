package main

import (
	"math"
	"slices"
	"time"
)

// Percentiles summarises a sample in milliseconds. Percentiles use the
// nearest-rank method on the sorted sample, so every reported value is an
// observed one.
type Percentiles struct {
	Count int     `json:"count"`
	Min   float64 `json:"min_ms"`
	P50   float64 `json:"p50_ms"`
	P95   float64 `json:"p95_ms"`
	P99   float64 `json:"p99_ms"`
	Max   float64 `json:"max_ms"`
	Mean  float64 `json:"mean_ms"`
}

// summarize sorts samples in place and returns their percentiles.
func summarize(samples []float64) Percentiles {
	if len(samples) == 0 {
		return Percentiles{}
	}
	slices.Sort(samples)
	var sum float64
	for _, v := range samples {
		sum += v
	}
	return Percentiles{
		Count: len(samples),
		Min:   samples[0],
		P50:   nearestRank(samples, 50),
		P95:   nearestRank(samples, 95),
		P99:   nearestRank(samples, 99),
		Max:   samples[len(samples)-1],
		Mean:  sum / float64(len(samples)),
	}
}

// nearestRank returns the p-th percentile of a sorted, non-empty sample.
func nearestRank(sorted []float64, p float64) float64 {
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	return sorted[min(max(rank, 1), len(sorted))-1]
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// Result is one scenario's raw outcome, written as JSON to bench/results.
type Result struct {
	Scenario string            `json:"scenario"`
	Meta     map[string]string `json:"meta,omitempty"` // settings the caller passed with -meta k=v
	Started  time.Time         `json:"started"`
	Finished time.Time         `json:"finished"`
	Submit   *SubmitStats      `json:"submit,omitempty"`
	Delivery *DeliveryStats    `json:"delivery,omitempty"`
	Drain    *DrainStats       `json:"drain,omitempty"`
	Chaos    *ChaosStats       `json:"chaos,omitempty"`
	Tables   []TableStats      `json:"tables,omitempty"`
	Warnings []string          `json:"warnings,omitempty"`
}

// SubmitStats describes POST /v1/messages calls made during the measured window.
type SubmitStats struct {
	Rate           float64        `json:"target_rate"` // 0 = closed loop
	Concurrency    int            `json:"concurrency"`
	WarmupSeconds  float64        `json:"warmup_seconds"`
	WindowSeconds  float64        `json:"window_seconds"`
	Requests       int            `json:"requests"`
	Accepted       int            `json:"accepted"` // 202
	Errors         int            `json:"errors"`   // transport errors and non-202 statuses
	ErrorsByStatus map[string]int `json:"errors_by_status,omitempty"`
	PerSecond      float64        `json:"accepted_per_second"`
	Latency        Percentiles    `json:"latency"` // client-side, request start to response read
}

// DeliveryStats describes the deliveries of messages accepted in the measured
// window, read back from Postgres after the load stopped.
type DeliveryStats struct {
	Deliveries   int         `json:"deliveries"`
	Succeeded    int         `json:"succeeded"`
	Unfinished   int         `json:"unfinished"` // still queued or running when waiting stopped
	Dead         int         `json:"dead"`
	WaitedFor    float64     `json:"waited_seconds"` // after the load stopped
	EndToEnd     Percentiles `json:"end_to_end"`     // message created_at to successful finished_at
	InWindowRate float64     `json:"succeeded_per_second_in_window"`
}

// DrainStats is the rate at which workers finished a pre-filled backlog.
type DrainStats struct {
	WarmupSeconds  float64 `json:"warmup_seconds"`
	WindowSeconds  float64 `json:"window_seconds"`
	BacklogStart   int     `json:"backlog_at_window_start"`
	BacklogEnd     int     `json:"backlog_at_window_end"`
	Succeeded      int     `json:"succeeded_in_window"`
	PerSecond      float64 `json:"succeeded_per_second"`
	BacklogDrained bool    `json:"backlog_drained_in_window"` // true means the rate is a lower bound
}

// ChaosStats describes a worker killed with SIGKILL during the load.
type ChaosStats struct {
	WorkerID        string  `json:"worker_id"`
	KilledAfter     float64 `json:"killed_after_seconds"`
	HeldAtKill      int     `json:"running_rows_held_at_kill"`
	Recovered       int     `json:"held_rows_succeeded"`
	RecoverySeconds float64 `json:"recovery_seconds"` // kill to the last held row succeeding
	StuckRunning    int     `json:"rows_still_running"`
	WithoutSuccess  int     `json:"messages_without_success"`
}

// TableStats is a pg_stat_user_tables snapshot (asynchronously updated by Postgres).
type TableStats struct {
	Table          string `json:"table"`
	LiveTuples     int64  `json:"n_live_tup"`
	DeadTuples     int64  `json:"n_dead_tup"`
	Autovacuums    int64  `json:"autovacuum_count"`
	HOTUpdates     int64  `json:"n_tup_hot_upd"`
	Updates        int64  `json:"n_tup_upd"`
	TotalSizeBytes int64  `json:"total_relation_size_bytes"`
}
