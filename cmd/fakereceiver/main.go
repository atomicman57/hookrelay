// Command fakereceiver is a deliberately flaky webhook receiver for demos and chaos
// tests. It verifies Standard Webhooks signatures, dedupes on webhook-id, and
// switches behaviour at runtime:
//
//	curl -X POST localhost:9090/admin/secret -d 'whsec_...'           # trust a secret
//	curl -X POST localhost:9090/admin/mode -d '{"mode":"500"}'         # ok|500|429|slow|410|flaky
//	curl -X POST localhost:9090/admin/mode -d '{"mode":"429","retry_after":"30"}'
//	curl -X POST localhost:9090/admin/mode -d '{"mode":"slow","delay":"20s"}'
//	curl -X POST localhost:9090/admin/mode -d '{"mode":"flaky","fail_rate":0.5}'
//	curl localhost:9090/admin/stats
//
// Local development only: the admin endpoints are unauthenticated.
package main

import (
	"encoding/json"
	"flag"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/atomicman57/hookrelay/internal/webhook"
)

// Mode is the receiver's current behaviour.
type Mode struct {
	Mode       string  `json:"mode"`                  // ok|500|429|slow|410|flaky
	RetryAfter string  `json:"retry_after,omitempty"` // for 429
	Delay      string  `json:"delay,omitempty"`       // for slow, Go duration
	FailRate   float64 `json:"fail_rate,omitempty"`   // for flaky, 0..1
}

// Stats is returned by GET /admin/stats.
type Stats struct {
	Mode       Mode           `json:"mode"`
	Received   int            `json:"received"`
	Unique     int            `json:"unique_webhook_ids"`
	Rejected   int            `json:"rejected_signatures"`
	Successful map[string]int `json:"successful_deliveries"`
}

type receiver struct {
	mu      sync.Mutex
	mode    Mode
	keys    [][]byte
	seen    map[string]int
	stats   Stats
	log     *slog.Logger
	now     func() time.Time
	sleep   func(time.Duration, <-chan struct{})
	randOne func() float64
}

func newReceiver(log *slog.Logger) *receiver {
	return &receiver{mode: Mode{Mode: "ok"}, seen: map[string]int{}, stats: Stats{Successful: map[string]int{}}, log: log, now: time.Now, randOne: rand.Float64, //nolint:gosec // randomness only selects induced demo failures, never keys or IDs
		sleep: func(d time.Duration, done <-chan struct{}) {
			select {
			case <-time.After(d):
			case <-done:
			}
		}}
}

func (rc *receiver) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	mux.HandleFunc("POST /admin/secret", rc.addSecret)
	mux.HandleFunc("POST /admin/mode", rc.setMode)
	mux.HandleFunc("GET /admin/stats", rc.getStats)
	mux.HandleFunc("POST /", rc.hook)
	return mux
}

func (rc *receiver) addSecret(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
	key, err := webhook.ParseSecret(strings.TrimSpace(string(b)))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rc.mu.Lock()
	rc.keys = append([][]byte{key}, rc.keys...)
	rc.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (rc *receiver) setMode(w http.ResponseWriter, r *http.Request) {
	var m Mode
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&m); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	switch m.Mode {
	case "ok", "500", "429", "slow", "410", "flaky":
	default:
		http.Error(w, "mode must be ok|500|429|slow|410|flaky", http.StatusBadRequest)
		return
	}
	rc.mu.Lock()
	rc.mode = m
	rc.mu.Unlock()
	rc.log.Info("mode changed", "mode", m.Mode)
	w.WriteHeader(http.StatusNoContent)
}

func (rc *receiver) getStats(w http.ResponseWriter, _ *http.Request) {
	rc.mu.Lock()
	s := rc.stats
	s.Mode, s.Unique = rc.mode, len(rc.seen)
	s.Successful = make(map[string]int, len(rc.stats.Successful))
	for id, n := range rc.stats.Successful {
		s.Successful[id] = n
	}
	rc.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s)
}

func (rc *receiver) hook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	rc.mu.Lock()
	keys, mode := rc.keys, rc.mode
	rc.stats.Received++
	verr := webhook.Verify(keys, r.Header, body, rc.now(), webhook.DefaultTolerance)
	if verr != nil {
		rc.stats.Rejected++
	} else {
		rc.seen[r.Header.Get(webhook.HeaderID)]++
	}
	dup := rc.seen[r.Header.Get(webhook.HeaderID)] > 1
	rc.mu.Unlock()
	if verr != nil {
		rc.log.Warn("signature rejected", "err", verr, "webhook_id", r.Header.Get(webhook.HeaderID))
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	rc.log.Info("webhook received", "webhook_id", r.Header.Get(webhook.HeaderID), "duplicate", dup, "mode", mode.Mode)

	switch mode.Mode {
	case "500":
		http.Error(w, "induced failure", http.StatusInternalServerError)
	case "429":
		w.Header().Set("Retry-After", cmpOr(mode.RetryAfter, "5"))
		http.Error(w, "slow down", http.StatusTooManyRequests)
	case "410":
		http.Error(w, "gone", http.StatusGone)
	case "slow":
		d, _ := time.ParseDuration(cmpOr(mode.Delay, "20s"))
		rc.sleep(d, r.Context().Done())
		rc.succeed(w, r)
	case "flaky":
		if rc.randOne() < mode.FailRate {
			http.Error(w, "flaky failure", http.StatusInternalServerError)
			return
		}
		rc.succeed(w, r)
	default:
		rc.succeed(w, r)
	}
}

func (rc *receiver) succeed(w http.ResponseWriter, r *http.Request) {
	if r.Context().Err() != nil {
		return
	}
	rc.mu.Lock()
	rc.stats.Successful[r.Header.Get(webhook.HeaderID)]++
	rc.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func cmpOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func main() {
	addr := flag.String("addr", ":9090", "listen address")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	rc := newReceiver(log)
	if s := os.Getenv("FAKERECEIVER_SECRET"); s != "" {
		key, err := webhook.ParseSecret(s)
		if err != nil {
			log.Error("FAKERECEIVER_SECRET", "err", err)
			os.Exit(1)
		}
		rc.keys = [][]byte{key}
	}
	log.Info("fakereceiver listening", "addr", *addr)
	srv := &http.Server{Addr: *addr, Handler: rc.routes(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 2 * time.Minute, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10}
	if err := srv.ListenAndServe(); err != nil {
		log.Error("listen", "err", err)
		os.Exit(1)
	}
}
