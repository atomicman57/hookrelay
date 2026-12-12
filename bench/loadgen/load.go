package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// loadConfig drives POST /v1/messages through the real API.
type loadConfig struct {
	API          string
	Keys         []string // tenant API keys; messages round-robin across them
	Run          string   // unique run id, prefix of every Idempotency-Key
	Rate         float64  // messages per second; 0 = closed loop
	Concurrency  int
	Warmup       time.Duration
	Duration     time.Duration // measured window after the warm-up
	PayloadBytes int
}

// submitPhase tags each message so the database can tell warm-up from measured traffic.
const (
	phaseWarmup   = "w"
	phaseMeasured = "m"
)

// idemPrefix is the Idempotency-Key prefix of messages in phase for run.
func idemPrefix(run, phase string) string { return run + "-" + phase + "-" }

type loadOutcome struct {
	stats       SubmitStats
	windowStart time.Time
	windowEnd   time.Time
}

type sample struct {
	measured bool
	status   int // 0 = transport error
	took     time.Duration
}

// runLoad sends messages until the warm-up and measured window have passed.
func runLoad(ctx context.Context, cfg loadConfig, client *http.Client) loadOutcome {
	start := time.Now()
	windowStart := start.Add(cfg.Warmup)
	end := windowStart.Add(cfg.Duration)
	ctx, cancel := context.WithDeadline(ctx, end)
	defer cancel()

	var seq atomic.Int64
	samples := make(chan sample, 4096)
	var collected []sample
	collectDone := make(chan struct{})
	go func() {
		defer close(collectDone)
		for s := range samples {
			if s.measured {
				collected = append(collected, s)
			}
		}
	}()

	payload := `{"pad":"` + strings.Repeat("x", max(cfg.PayloadBytes, 0)) + `"}`
	send := func() {
		n := seq.Add(1)
		phase := phaseWarmup
		if !time.Now().Before(windowStart) {
			phase = phaseMeasured
		}
		key := cfg.Keys[int(n)%len(cfg.Keys)]
		body := `{"event_type":"bench.event","payload":` + payload + `}`
		began := time.Now()
		status := post(ctx, client, cfg.API+"/v1/messages", key, idemPrefix(cfg.Run, phase)+strconv.FormatInt(n, 10), body)
		finished := time.Now()
		if ctx.Err() != nil && status == 0 {
			return // cut off by the end of the run, not an API error
		}
		samples <- sample{measured: phase == phaseMeasured && !finished.After(end), status: status, took: finished.Sub(began)}
	}

	var wg sync.WaitGroup
	if cfg.Rate > 0 {
		tokens := make(chan struct{}, cfg.Concurrency)
		for range cfg.Concurrency {
			wg.Go(func() {
				for range tokens {
					send()
				}
			})
		}
		interval := time.Duration(float64(time.Second) / cfg.Rate)
		next := start
	schedule:
		for {
			next = next.Add(interval)
			select {
			case <-ctx.Done():
				break schedule
			case <-time.After(time.Until(next)):
				select {
				case tokens <- struct{}{}:
				case <-ctx.Done():
					break schedule
				}
			}
		}
		close(tokens)
	} else {
		for range cfg.Concurrency {
			wg.Go(func() {
				for ctx.Err() == nil {
					send()
				}
			})
		}
	}
	wg.Wait()
	close(samples)
	<-collectDone

	out := SubmitStats{
		Rate: cfg.Rate, Concurrency: cfg.Concurrency,
		WarmupSeconds: cfg.Warmup.Seconds(), WindowSeconds: cfg.Duration.Seconds(),
		ErrorsByStatus: map[string]int{},
	}
	latencies := make([]float64, 0, len(collected))
	for _, s := range collected {
		out.Requests++
		if s.status == http.StatusAccepted {
			out.Accepted++
			latencies = append(latencies, ms(s.took))
			continue
		}
		out.Errors++
		label := "transport_error"
		if s.status != 0 {
			label = strconv.Itoa(s.status)
		}
		out.ErrorsByStatus[label]++
	}
	if len(out.ErrorsByStatus) == 0 {
		out.ErrorsByStatus = nil
	}
	out.Latency = summarize(latencies)
	out.PerSecond = float64(out.Accepted) / cfg.Duration.Seconds()
	return loadOutcome{stats: out, windowStart: windowStart, windowEnd: end}
}

// post publishes one message and returns the HTTP status (0 on transport error).
func post(ctx context.Context, client *http.Client, url, key, idem, body string) int {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return 0
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idem)
	resp, err := client.Do(req)
	if err != nil {
		return 0
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode
}

// createEndpoint registers url for the tenant behind key and returns its signing secret.
func createEndpoint(ctx context.Context, client *http.Client, api, key, url string) (string, error) {
	body := fmt.Sprintf(`{"url":%q}`, url)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api+"/v1/endpoints", strings.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("create endpoint: %d %s", resp.StatusCode, bytes.TrimSpace(raw))
	}
	var ep struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(raw, &ep); err != nil || ep.Secret == "" {
		return "", fmt.Errorf("create endpoint: no secret in response: %w", err)
	}
	return ep.Secret, nil
}

// trustSecret tells the fakereceiver to accept signatures made with secret.
func trustSecret(ctx context.Context, client *http.Client, receiver, secret string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, receiver+"/admin/secret", strings.NewReader(secret))
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("receiver /admin/secret: %d", resp.StatusCode)
	}
	return nil
}
