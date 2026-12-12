package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSummarizeNearestRank(t *testing.T) {
	samples := make([]float64, 0, 100)
	for i := 100; i >= 1; i-- { // unsorted on purpose
		samples = append(samples, float64(i))
	}
	got := summarize(samples)
	want := Percentiles{Count: 100, Min: 1, P50: 50, P95: 95, P99: 99, Max: 100, Mean: 50.5}
	if got != want {
		t.Fatalf("summarize = %+v, want %+v", got, want)
	}
	if one := summarize([]float64{7}); one.P50 != 7 || one.P99 != 7 {
		t.Fatalf("single sample = %+v", one)
	}
	if empty := summarize(nil); empty != (Percentiles{}) {
		t.Fatalf("empty sample = %+v", empty)
	}
}

func TestMetaFlags(t *testing.T) {
	m := metaFlags{}
	if err := m.Set("workers=4"); err != nil || m["workers"] != "4" {
		t.Fatalf("Set = %v, %v", err, m)
	}
	for _, bad := range []string{"novalue", "=x"} {
		if err := m.Set(bad); err == nil {
			t.Errorf("Set(%q) accepted", bad)
		}
	}
}

// fakeAPI accepts every message and records the Idempotency-Keys it saw.
type fakeAPI struct {
	mu   sync.Mutex
	keys []string
	hits atomic.Int64
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" || r.Header.Get("Authorization") != "Bearer k1" ||
		r.Header.Get("Content-Type") != "application/json" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.hits.Add(1)
	f.mu.Lock()
	f.keys = append(f.keys, r.Header.Get("Idempotency-Key"))
	f.mu.Unlock()
	w.WriteHeader(http.StatusAccepted)
}

func TestRunLoadClosedLoopSeparatesWarmup(t *testing.T) {
	api := &fakeAPI{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	out := runLoad(t.Context(), loadConfig{
		API: srv.URL, Keys: []string{"k1"}, Run: "t1", Concurrency: 4,
		Warmup: 100 * time.Millisecond, Duration: 300 * time.Millisecond, PayloadBytes: 8,
	}, srv.Client())
	s := out.stats
	if s.Accepted == 0 || s.Errors != 0 || s.Latency.Count != s.Accepted {
		t.Fatalf("stats = %+v", s)
	}
	var warm, measured int
	api.mu.Lock()
	for _, k := range api.keys {
		switch {
		case strings.HasPrefix(k, idemPrefix("t1", phaseWarmup)):
			warm++
		case strings.HasPrefix(k, idemPrefix("t1", phaseMeasured)):
			measured++
		default:
			t.Errorf("unexpected Idempotency-Key %q", k)
		}
	}
	api.mu.Unlock()
	if warm == 0 || measured < s.Accepted {
		t.Fatalf("warm-up %d, measured %d, accepted in window %d", warm, measured, s.Accepted)
	}
	if got := out.windowEnd.Sub(out.windowStart); got != 300*time.Millisecond {
		t.Fatalf("window = %s", got)
	}
}

func TestRunLoadOpenLoopHoldsRate(t *testing.T) {
	api := &fakeAPI{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	out := runLoad(t.Context(), loadConfig{
		API: srv.URL, Keys: []string{"k1"}, Run: "t2", Rate: 200, Concurrency: 8, Duration: time.Second,
	}, srv.Client())
	// 200/s for 1s: allow for timer jitter on a busy CI runner.
	if out.stats.Accepted < 150 || out.stats.Accepted > 210 {
		t.Fatalf("accepted %d at 200/s for 1s", out.stats.Accepted)
	}
}

func TestRunLoadCountsErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	s := runLoad(t.Context(), loadConfig{API: srv.URL, Keys: []string{"k"}, Run: "t3", Concurrency: 2, Duration: 100 * time.Millisecond}, srv.Client()).stats
	if s.Accepted != 0 || s.Errors == 0 || s.ErrorsByStatus["429"] != s.Errors {
		t.Fatalf("stats = %+v", s)
	}
}

func TestRenderMarkdown(t *testing.T) {
	md := renderMarkdown([]Result{
		{Scenario: "submit", Meta: map[string]string{"workers": "0"}, Submit: &SubmitStats{Concurrency: 32, WindowSeconds: 30, Accepted: 300, PerSecond: 10,
			Latency: Percentiles{P50: 1.25, P95: 2, P99: 3}}},
		{Scenario: "drain", Drain: &DrainStats{WindowSeconds: 30, Succeeded: 90, PerSecond: 3, BacklogDrained: true}, Warnings: []string{"lower bound"}},
	})
	for _, want := range []string{"| submit | workers=0 | closed loop | 32 | 30 | 300 | 0 | 10.0 | 1.2 | 2.0 | 3.0 |", "| drain |  | 30.0 | 0 | 0 | 90 | 3.0 | true |", "**Warning** (drain ): lower bound"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "Chaos") {
		t.Error("empty tables must be omitted")
	}
}

func TestRenderMarkdownDrainSpread(t *testing.T) {
	var results []Result
	for i, rate := range []float64{30, 10, 20} {
		results = append(results, Result{Scenario: "drain", Meta: map[string]string{"workers": "2", "repeat": strconv.Itoa(i + 1)}, Drain: &DrainStats{PerSecond: rate}})
	}
	results = append(results, Result{Scenario: "drain", Meta: map[string]string{"workers": "4", "repeat": "1"}, Drain: &DrainStats{PerSecond: 5}})
	md := renderMarkdown(results)
	for _, want := range []string{"| drain | workers=2 | 3 | 10.0 | 20.0 | 30.0 |", "| drain | workers=4 | 1 | 5.0 | 5.0 | 5.0 |"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}
	if got := median([]float64{1, 2, 3, 4}); got != 2.5 {
		t.Errorf("median of 4 = %v", got)
	}
}

func TestRunIDPattern(t *testing.T) {
	for _, ok := range []string{"r1", "submit.workers_4"} {
		if !runIDPattern.MatchString(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"", "a%b", "a-b", strings.Repeat("x", 65)} {
		if runIDPattern.MatchString(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}
