package telemetry

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics holds the push-style metrics (blueprint 8). The scrape-time gauges
// (queue depth, oldest queued age, open circuits) live in QueueCollector.
// Method names match engine.Observer so *Metrics can be passed to engine.New.
type Metrics struct {
	deliveries      *prometheus.CounterVec
	attemptDuration prometheus.Histogram
	queueWait       prometheus.Histogram
	leaseRecoveries prometheus.Counter
	dead            prometheus.Counter
}

// NewMetrics registers the five push metrics on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		deliveries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "relay_deliveries_total", Help: "Delivery attempts by outcome (succeeded|retry|permanent).",
		}, []string{"outcome"}),
		attemptDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "relay_attempt_duration_seconds", Help: "Duration of one HTTP delivery attempt.",
			Buckets: []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 15, 30},
		}),
		queueWait: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "relay_queue_wait_seconds", Help: "Time from run_at to claim.",
			Buckets: []float64{.01, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 300},
		}),
		leaseRecoveries: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "relay_lease_recoveries_total", Help: "Expired leases recovered by the reaper (workers dying mid-attempt).",
		}),
		dead: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "relay_dead_total", Help: "Deliveries moved to dead.",
		}),
	}
	reg.MustRegister(m.deliveries, m.attemptDuration, m.queueWait, m.leaseRecoveries, m.dead)
	return m
}

// AttemptFinished records one attempt.
func (m *Metrics) AttemptFinished(outcome string, took time.Duration) {
	m.deliveries.WithLabelValues(outcome).Inc()
	m.attemptDuration.Observe(took.Seconds())
}

// QueueWait records the claim delay of one delivery.
func (m *Metrics) QueueWait(d time.Duration) { m.queueWait.Observe(d.Seconds()) }

// LeaseRecovered counts reaped leases.
func (m *Metrics) LeaseRecovered(n int) { m.leaseRecoveries.Add(float64(n)) }

// Dead counts deliveries that went dead.
func (m *Metrics) Dead(n int) { m.dead.Add(float64(n)) }

// QueueStats is computed at scrape time with cheap queries on the partial indexes.
type QueueStats struct {
	Depth             map[string]int64 // by delivery_state
	OldestQueuedAge   time.Duration
	OpenCircuitsCount int64
}

// QueueCollector exposes relay_queue_depth{state}, relay_oldest_queued_age_seconds
// and relay_circuit_open_endpoints by calling stats on every scrape. It takes a
// function so telemetry does not import store.
type QueueCollector struct {
	stats   func(context.Context) (QueueStats, error)
	timeout time.Duration
	depth   *prometheus.Desc
	oldest  *prometheus.Desc
	open    *prometheus.Desc
}

// States lists every delivery_state so absent states report 0, not nothing.
var States = []string{"queued", "running", "succeeded", "dead", "cancelled"}

// NewQueueCollector builds the scrape-time collector.
func NewQueueCollector(stats func(context.Context) (QueueStats, error)) *QueueCollector {
	return &QueueCollector{
		stats:   stats,
		timeout: 2 * time.Second,
		depth:   prometheus.NewDesc("relay_queue_depth", "Deliveries by state.", []string{"state"}, nil),
		oldest:  prometheus.NewDesc("relay_oldest_queued_age_seconds", "Age of the oldest due queued delivery.", nil, nil),
		open:    prometheus.NewDesc("relay_circuit_open_endpoints", "Endpoints whose circuit breaker is open.", nil, nil),
	}
}

// Describe implements prometheus.Collector.
func (c *QueueCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.depth
	ch <- c.oldest
	ch <- c.open
}

// Collect implements prometheus.Collector.
func (c *QueueCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	s, err := c.stats(ctx)
	if err != nil {
		ch <- prometheus.NewInvalidMetric(c.depth, err)
		return
	}
	for _, st := range States {
		ch <- prometheus.MustNewConstMetric(c.depth, prometheus.GaugeValue, float64(s.Depth[st]), st)
	}
	ch <- prometheus.MustNewConstMetric(c.oldest, prometheus.GaugeValue, s.OldestQueuedAge.Seconds())
	ch <- prometheus.MustNewConstMetric(c.open, prometheus.GaugeValue, float64(s.OpenCircuitsCount))
}
