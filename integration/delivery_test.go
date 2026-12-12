//go:build e2e

// Package integration exercises the real compose services. The script owns the
// stack, isolated ports and cleanup. No cloud resources or external receivers.
package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	docker "github.com/moby/moby/client"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type harness struct {
	docker             *docker.Client
	project            string
	t                  *testing.T
	ctx                context.Context
	pool               *pgxpool.Pool
	client             *http.Client
	api, receiver, key string
	endpoint           uuid.UUID
}

func setup(t *testing.T) *harness {
	t.Helper()
	dsn := os.Getenv("HOOKRELAY_E2E_DSN")
	if dsn == "" {
		t.Fatal("run via make e2e or make chaos")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	project := os.Getenv("COMPOSE_PROJECT_NAME")
	if !strings.HasPrefix(project, "hookrelay-test-") {
		t.Fatal("only isolated test projects may be controlled")
	}
	cli, err := docker.New(docker.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	h := &harness{t: t, ctx: t.Context(), pool: pool, client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, api: os.Getenv("HOOKRELAY_E2E_API"), receiver: os.Getenv("HOOKRELAY_E2E_RECEIVER"), key: "integration-" + uuid.NewString()}
	hash := sha256.Sum256([]byte(h.key))
	if _, err := pool.Exec(h.ctx, `INSERT INTO tenants(name,api_key_hash) VALUES ($1,$2)`, h.key, hash[:]); err != nil {
		t.Fatal(err)
	}
	var ep struct {
		ID     uuid.UUID `json:"id"`
		Secret string    `json:"secret"`
	}
	h.call(http.MethodPost, h.api+"/v1/endpoints", map[string]any{"url": "http://fakereceiver:9090/hook"}, http.StatusCreated, &ep)
	h.endpoint = ep.ID
	h.docker = cli
	h.project = project
	h.call(http.MethodPost, h.receiver+"/admin/secret", ep.Secret, http.StatusNoContent, nil)
	return h
}
func (h *harness) call(method, target string, body any, status int, out any) {
	h.t.Helper()
	var data []byte
	if raw, ok := body.(string); ok {
		data = []byte(raw)
	} else if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			h.t.Fatal(err)
		}
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.User != nil {
		h.t.Fatal("integration URL must use loopback HTTP")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		h.t.Fatal("invalid integration port")
	}
	req, err := http.NewRequestWithContext(h.ctx, method, "http://127.0.0.1", bytes.NewReader(data))
	if err != nil {
		h.t.Fatal(err)
	}
	req.URL.Host = "127.0.0.1:" + strconv.Itoa(port)
	req.URL.Path = u.Path
	req.URL.RawQuery = u.RawQuery
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.key)
	req.Header.Set("Idempotency-Key", uuid.NewString())
	res, err := h.client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != status {
		h.t.Fatalf("%s %s returned %d, expected %d", method, req.URL.Path, res.StatusCode, status)
	}
	if out != nil {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			h.t.Fatal(err)
		}
	} else {
		_, _ = io.Copy(io.Discard, res.Body)
	}
}
func (h *harness) mode(mode string, extra map[string]any) {
	h.t.Helper()
	if extra == nil {
		extra = map[string]any{}
	}
	extra["mode"] = mode
	h.call(http.MethodPost, h.receiver+"/admin/mode", extra, http.StatusNoContent, nil)
}
func (h *harness) publish() (uuid.UUID, uuid.UUID) {
	h.t.Helper()
	var m struct {
		ID         uuid.UUID `json:"id"`
		Deliveries []struct {
			ID uuid.UUID `json:"id"`
		} `json:"deliveries"`
	}
	h.call(http.MethodPost, h.api+"/v1/messages", map[string]any{"event_type": "integration", "payload": map[string]any{"test": true}}, http.StatusAccepted, &m)
	if len(m.Deliveries) != 1 {
		h.t.Fatal("expected one delivery")
	}
	return m.ID, m.Deliveries[0].ID
}
func (h *harness) wait(what string, condition func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		select {
		case <-h.ctx.Done():
			h.t.Fatal(h.ctx.Err())
		case <-time.After(30 * time.Millisecond):
		}
	}
	h.t.Fatalf("timeout: %s", what)
}
func (h *harness) state(id uuid.UUID, state string) bool {
	var got string
	err := h.pool.QueryRow(h.ctx, `SELECT state::text FROM deliveries WHERE id=$1`, id).Scan(&got)
	return err == nil && got == state
}
func (h *harness) sql(statement string, args ...any) {
	h.t.Helper()
	if _, err := h.pool.Exec(h.ctx, statement, args...); err != nil {
		h.t.Fatal(err)
	}
}
func (h *harness) workers() []string {
	h.t.Helper()
	result, err := h.docker.ContainerList(h.ctx, docker.ContainerListOptions{Filters: docker.Filters{}.Add("label", "com.docker.compose.project="+h.project, "com.docker.compose.service=worker")})
	if err != nil {
		h.t.Fatal(err)
	}
	var ids []string
	for _, item := range result.Items {
		if item.Labels["com.docker.compose.project"] != h.project || item.Labels["com.docker.compose.service"] != "worker" {
			continue
		}
		ids = append(ids, item.ID)
	}
	return ids
}

func (h *harness) verified(ids []uuid.UUID) {
	h.t.Helper()
	var stats struct {
		Rejected   int            `json:"rejected_signatures"`
		Successful map[string]int `json:"successful_deliveries"`
	}
	h.call(http.MethodGet, h.receiver+"/admin/stats", nil, http.StatusOK, &stats)
	if stats.Rejected != 0 {
		h.t.Fatalf("%d rejected signatures", stats.Rejected)
	}
	for _, id := range ids {
		if stats.Successful[id.String()] < 1 {
			h.t.Errorf("message %s has no successful signed receive", id)
		}
	}
}

func TestE2E(t *testing.T) {
	h := setup(t)
	var messages []uuid.UUID
	id, d := h.publish()
	messages = append(messages, id)
	h.wait("signed success", func() bool { return h.state(d, "succeeded") })
	// The receiver initially trusts only the old key. Rotation must continue signing
	// with it, then the new key alone must work after the old expiry.
	var rotated struct {
		Secret string `json:"secret"`
	}
	h.call(http.MethodPatch, fmt.Sprintf("%s/v1/endpoints/%s", h.api, h.endpoint), map[string]any{"rotate_secret": true}, http.StatusOK, &rotated)
	id, d = h.publish()
	messages = append(messages, id)
	h.wait("old rotation signature", func() bool { return h.state(d, "succeeded") })
	h.call(http.MethodPost, h.receiver+"/admin/secret", rotated.Secret, http.StatusNoContent, nil)
	h.sql(`UPDATE endpoint_secret_history SET expires_at=now()-interval '1 second' WHERE endpoint_id=$1`, h.endpoint)
	id, d = h.publish()
	messages = append(messages, id)
	h.wait("new rotation signature", func() bool { return h.state(d, "succeeded") })
	// Retryable status and an explicit receiver-supplied Retry-After.
	for _, mode := range []string{"500", "429"} {
		h.mode(mode, map[string]any{"retry_after": "1"})
		id, d = h.publish()
		messages = append(messages, id)
		h.wait("retry recorded", func() bool {
			var n int
			err := h.pool.QueryRow(h.ctx, `SELECT count(*) FROM delivery_attempts WHERE delivery_id=$1 AND outcome='retry'`, d).Scan(&n)
			return err == nil && n >= 1
		})
		if mode == "429" {
			var delay float64
			if err := h.pool.QueryRow(h.ctx, `SELECT extract(epoch from(d.run_at-a.started_at))::float8 FROM deliveries d JOIN delivery_attempts a ON a.delivery_id=d.id AND a.attempt=d.attempt WHERE d.id=$1`, d).Scan(&delay); err != nil || delay < 1 {
				t.Fatalf("Retry-After delay %v %v", delay, err)
			}
		}
		h.mode("ok", nil)
		h.wait("retry success", func() bool { return h.state(d, "succeeded") })
	}
	// Permanent failure, explicit enable, then audited manual retry.
	h.mode("410", nil)
	id, d = h.publish()
	messages = append(messages, id)
	h.wait("DLQ", func() bool { return h.state(d, "dead") })
	h.mode("ok", nil)
	h.call(http.MethodPatch, fmt.Sprintf("%s/v1/endpoints/%s", h.api, h.endpoint), map[string]any{"disabled": false}, http.StatusOK, nil)
	h.call(http.MethodPost, fmt.Sprintf("%s/v1/deliveries/%s/retry", h.api, d), nil, http.StatusAccepted, nil)
	h.wait("manual retry", func() bool { return h.state(d, "succeeded") })
	// Open via five real failures. Move only the cooldown clock forward in SQL
	// instead of sleeping one minute; the claim/HTTP/probe/reset path stays real.
	h.mode("500", nil)
	id, d = h.publish()
	messages = append(messages, id)
	h.wait("circuit open", func() bool {
		var open bool
		err := h.pool.QueryRow(h.ctx, `SELECT circuit_open_until>now() FROM endpoints WHERE id=$1`, h.endpoint).Scan(&open)
		return err == nil && open
	})
	h.mode("ok", nil)
	h.sql(`UPDATE endpoints SET circuit_open_until=now()-interval '1 second' WHERE id=$1`, h.endpoint)
	h.wait("probe success", func() bool { return h.state(d, "succeeded") })
	var failures int
	if err := h.pool.QueryRow(h.ctx, `SELECT consecutive_failures FROM endpoints WHERE id=$1`, h.endpoint).Scan(&failures); err != nil || failures != 0 {
		t.Fatal("circuit failed to close")
	}
	// Block real HTTP attempts, SIGTERM the extra workers, then finish on relay.
	h.mode("slow", map[string]any{"delay": "20s"})
	for range 24 {
		id, _ = h.publish()
		messages = append(messages, id)
	}
	h.wait("worker leases", func() bool {
		var n int
		err := h.pool.QueryRow(h.ctx, `SELECT count(*) FROM deliveries WHERE state='running' AND locked_by <> 'relay-0'`).Scan(&n)
		return err == nil && n > 0
	})
	for _, worker := range h.workers() {
		if _, err := h.docker.ContainerStop(h.ctx, worker, docker.ContainerStopOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	var running int
	if err := h.pool.QueryRow(h.ctx, `SELECT count(*) FROM deliveries WHERE state='running' AND locked_by <> 'relay-0'`).Scan(&running); err != nil || running != 0 {
		t.Fatalf("shutdown leases %d %v", running, err)
	}
	h.mode("ok", nil)
	h.wait("all drained work delivered", func() bool {
		// Attempts claimed during the slow phase time out (3s) and count as
		// failures; five of them open the circuit for a minute, longer than
		// this wait. How many land depends on claim timing, so skip any
		// cooldown here as the circuit scenario above does: this checks drain.
		h.sql(`UPDATE endpoints SET circuit_open_until=now()-interval '1 second' WHERE id=$1 AND circuit_open_until>now()`, h.endpoint)
		var n int
		err := h.pool.QueryRow(h.ctx, `SELECT count(*) FROM deliveries WHERE state<>'succeeded'`).Scan(&n)
		return err == nil && n == 0
	})
	h.verified(messages)
	t.Log("verified signatures, 500/429 Retry-After, DLQ/manual retry, open/probe/close and graceful worker shutdown")
}

func TestChaos(t *testing.T) {
	h := setup(t)
	// Relay remains the API and rescuer. The killed worker has a distinct ID.
	h.mode("slow", map[string]any{"delay": "20s"})
	var messages []uuid.UUID
	for range 80 {
		id, _ := h.publish()
		messages = append(messages, id)
	}
	workers := h.workers()
	if len(workers) == 0 {
		t.Fatal("no worker")
	}
	victim := workers[0]
	// Docker's hostname is the default worker ID prefix.
	inspect, err := h.docker.ContainerInspect(h.ctx, victim, docker.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	hostname := inspect.Container.Config.Hostname
	h.wait("victim mid-batch", func() bool {
		var n int
		err := h.pool.QueryRow(h.ctx, `SELECT count(*) FROM deliveries WHERE state='running' AND locked_by LIKE $1`, hostname+"-%").Scan(&n)
		return err == nil && n > 0
	})
	started := time.Now()
	if _, err := h.docker.ContainerKill(h.ctx, victim, docker.ContainerKillOptions{Signal: "KILL"}); err != nil {
		t.Fatal(err)
	}
	h.mode("ok", nil)
	h.wait("every message successfully delivered", func() bool {
		var n int
		err := h.pool.QueryRow(h.ctx, `SELECT count(*) FROM deliveries WHERE state<>'succeeded'`).Scan(&n)
		return err == nil && n == 0
	})
	elapsed := time.Since(started)
	var stuck int
	if err := h.pool.QueryRow(h.ctx, `SELECT count(*) FROM deliveries WHERE state='running' AND lease_expires_at<now()`).Scan(&stuck); err != nil || stuck != 0 {
		t.Fatalf("stuck leases %d %v", stuck, err)
	}
	h.verified(messages)
	t.Logf("kill -9 recovery: %s; %d messages each received successfully at least once; no expired running leases", elapsed.Round(time.Millisecond), len(messages))
}
