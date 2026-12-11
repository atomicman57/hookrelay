package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/atomicman57/hookrelay/internal/store/db"
	"github.com/atomicman57/hookrelay/internal/webhook"
	"github.com/google/uuid"
)

func TestEndpointPatchAndRotation(t *testing.T) {
	f := newFixture(t, Deps{})
	res, body := do(t, f.h, "POST", "/v1/endpoints", f.key, map[string]any{"url": "https://example.com"}, nil)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create: %s", body)
	}
	var ep endpointOut
	if err := json.Unmarshal(body, &ep); err != nil {
		t.Fatal(err)
	}
	path := "/v1/endpoints/" + ep.ID.String()
	original := ep.Secret
	for _, in := range []any{map[string]any{"disabled": true, "rotate_secret": true}, map[string]any{"disabled": false}} {
		res, body = do(t, f.h, "PATCH", path, f.key, in, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("patch %d: %s", res.StatusCode, body)
		}
		assertResponseContract(t, "/v1/endpoints/{id}", "patch", 200, body)
	}
	secrets, err := f.s.Q.ActiveEndpointSecrets(t.Context(), ep.ID)
	if err != nil || len(secrets) != 1 {
		t.Fatalf("old secrets %d %v", len(secrets), err)
	}
	key, err := f.sealer.Open(secrets[0])
	if err != nil || FormatSecret(key) != original {
		t.Fatal("old key was lost")
	}
	res, body = do(t, f.h, "GET", path, f.key, nil, nil)
	if res.StatusCode != http.StatusOK || strings.Contains(string(body), "whsec_") || strings.Contains(string(body), `"disabled":true`) {
		t.Fatalf("read %s", body)
	}
	for _, in := range []any{nil, map[string]any{}, map[string]any{"url": "https://example.com"}, map[string]any{"disabled": "yes"}, map[string]any{"disabled": nil}} {
		res, _ = do(t, f.h, "PATCH", path, f.key, in, nil)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("accepted %#v: %d", in, res.StatusCode)
		}
	}
	if _, err := f.s.Pool.Exec(t.Context(), `UPDATE endpoint_secret_history SET expires_at=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	secrets, err = f.s.Q.ActiveEndpointSecrets(t.Context(), ep.ID)
	if err != nil || len(secrets) != 0 {
		t.Fatal("expired key still active")
	}
}

func TestDeliveryReplayListAndRecovery(t *testing.T) {
	f := newFixture(t, Deps{})
	_, body := do(t, f.h, "POST", "/v1/endpoints", f.key, map[string]any{"url": "https://example.com"}, nil)
	var ep endpointOut
	if err := json.Unmarshal(body, &ep); err != nil {
		t.Fatal(err)
	}
	var ids []uuid.UUID
	for _, key := range []string{"one", "two", "three"} {
		res, b := do(t, f.h, "POST", "/v1/messages", f.key, map[string]any{"event_type": "x", "payload": map[string]any{}}, map[string]string{IdempotencyKeyHeader: key})
		if res.StatusCode != http.StatusAccepted {
			t.Fatalf("publish: %s", b)
		}
		var m messageOut
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.Deliveries[0].ID)
	}
	ctx := t.Context()
	if _, err := f.s.Pool.Exec(ctx, `UPDATE deliveries SET state='dead', attempt=3, finished_at=now()`); err != nil {
		t.Fatal(err)
	}
	path := "/v1/deliveries/" + ids[0].String() + "/retry"
	res, body := do(t, f.h, "POST", path, f.key, nil, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("retry %d: %s", res.StatusCode, body)
	}
	assertResponseContract(t, "/v1/deliveries/{id}/retry", "post", 202, body)
	row, err := f.s.Q.GetDelivery(ctx, ids[0])
	if err != nil || row.Attempt != 3 || row.BudgetBase != 3 {
		t.Fatalf("replay %#v %v", row, err)
	}
	if res, _ = do(t, f.h, "POST", path, f.key, nil, nil); res.StatusCode != http.StatusConflict {
		t.Fatal("retry should conflict")
	}
	// Claiming again advances the fence; the old completion cannot match.
	claimed, err := f.s.Claim(ctx, "replay", 1, time.Minute, 100)
	if err != nil || len(claimed) != 1 || claimed[0].Attempt != 4 {
		t.Fatalf("claim %v %v", claimed, err)
	}
	if n, err := f.s.Q.FinishDelivery(ctx, db.FinishDeliveryParams{ID: row.ID, Attempt: 3, State: db.DeliveryStateSucceeded, RunAt: time.Now()}); err != nil || n != 0 {
		t.Fatal("stale result accepted")
	}
	recoverPath := "/v1/endpoints/" + ep.ID.String() + "/recover"
	for _, query := range []string{"", "?since=bad", "?since=2026-12-11", "?since=x&since=y"} {
		res, _ = do(t, f.h, "POST", recoverPath+query, f.key, nil, nil)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("bad since accepted: %s", query)
		}
	}
	if _, err := f.s.Pool.Exec(ctx, `UPDATE endpoints SET disabled_at=now(),consecutive_failures=8,circuit_open_until=now()+interval '1 hour',first_failure_at=now()-interval '1 day' WHERE id=$1`, ep.ID); err != nil {
		t.Fatal(err)
	}
	since := url.QueryEscape(time.Now().Add(-time.Hour).Format(time.RFC3339))
	res, body = do(t, f.h, "POST", recoverPath+"?since="+since, f.key, nil, nil)
	if res.StatusCode != http.StatusAccepted || string(body) != "{\"requeued\":2}\n" {
		t.Fatalf("recover: %d %s", res.StatusCode, body)
	}
	recovered, err := f.s.Q.GetEndpoint(ctx, db.GetEndpointParams{ID: ep.ID, TenantID: f.tenant})
	if err != nil || recovered.DisabledAt != nil || recovered.CircuitOpenUntil != nil || recovered.FirstFailureAt != nil || recovered.ConsecutiveFailures != 0 {
		t.Fatalf("recovery health not reset: %v", err)
	}
	assertResponseContract(t, "/v1/endpoints/{id}/recover", "post", 202, body)
	res, body = do(t, f.h, "POST", recoverPath+"?since="+since, f.key, nil, nil)
	if res.StatusCode != http.StatusAccepted || !strings.Contains(string(body), `"requeued":0`) {
		t.Fatalf("repeat recovery %s", body)
	}
	var audits int
	if err := f.s.Pool.QueryRow(ctx, `SELECT count(*) FROM delivery_replays`).Scan(&audits); err != nil || audits != 3 {
		t.Fatalf("audits=%d %v", audits, err)
	}
	var cursor string
	seen := map[uuid.UUID]bool{}
	for range 3 {
		res, body = do(t, f.h, "GET", "/v1/deliveries?limit=1&endpoint_id="+ep.ID.String()+cursor, f.key, nil, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("list %s", body)
		}
		assertResponseContract(t, "/v1/deliveries", "get", 200, body)
		var page struct {
			Data   []deliveryOut `json:"data"`
			Cursor string        `json:"next_cursor"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Data) != 1 || seen[page.Data[0].ID] {
			t.Fatalf("bad page %s", body)
		}
		seen[page.Data[0].ID] = true
		cursor = "&cursor=" + page.Cursor
	}
	for _, query := range []string{"state=invalid", "limit=0", "limit=101", "limit=no", "endpoint_id=bad", "cursor=bad", "extra=x", "state=dead&state=queued"} {
		res, _ = do(t, f.h, "GET", "/v1/deliveries?"+query, f.key, nil, nil)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("accepted %s: %d", query, res.StatusCode)
		}
	}
	res, body = do(t, f.h, "GET", "/v1/deliveries?state=dead", f.key, nil, nil)
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), `"data":[]`) {
		t.Fatalf("filter %s", body)
	}
}

func TestRepeatedRotationsPreserveExpiryAndAtomicFailure(t *testing.T) {
	f := newFixture(t, Deps{})
	_, body := do(t, f.h, "POST", "/v1/endpoints", f.key, map[string]any{"url": "https://example.com"}, nil)
	var ep endpointOut
	if err := json.Unmarshal(body, &ep); err != nil {
		t.Fatal(err)
	}
	path := "/v1/endpoints/" + ep.ID.String()
	res, _ := do(t, f.h, "PATCH", path, f.key, map[string]any{"rotate_secret": true}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatal("first rotation")
	}
	var first time.Time
	if err := f.s.Pool.QueryRow(t.Context(), `SELECT expires_at FROM endpoint_secret_history WHERE endpoint_id=$1`, ep.ID).Scan(&first); err != nil {
		t.Fatal(err)
	}
	res, _ = do(t, f.h, "PATCH", path, f.key, map[string]any{"rotate_secret": true}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatal("second rotation")
	}
	var preserved bool
	if err := f.s.Pool.QueryRow(t.Context(), `SELECT count(*)=2 AND count(*) FILTER(WHERE expires_at=$2)=1 FROM endpoint_secret_history WHERE endpoint_id=$1`, ep.ID, first).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("expiry changed: %v %v", preserved, err)
	}
	// The disabled change and rotation must roll back together if key generation fails.
	failing := NewServer(Deps{Store: f.s, Sealer: f.sealer, NewKey: func() ([]byte, error) { return nil, errors.New("unavailable") }})
	res, _ = do(t, failing, "PATCH", path, f.key, map[string]any{"disabled": true, "rotate_secret": true}, nil)
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatal("generation failure accepted")
	}
	stored, err := f.s.Q.GetEndpoint(t.Context(), db.GetEndpointParams{ID: ep.ID, TenantID: f.tenant})
	if err != nil || stored.DisabledAt != nil {
		t.Fatal("partial update escaped transaction")
	}
}

func TestRotationNeverExceedsSenderSignatureLimit(t *testing.T) {
	if maxActiveSigningSecrets != webhook.MaxSignatures {
		t.Fatal("API and sender signing bounds differ")
	}
	f := newFixture(t, Deps{})
	_, body := do(t, f.h, "POST", "/v1/endpoints", f.key, map[string]any{"url": "https://example.com"}, nil)
	var ep endpointOut
	if err := json.Unmarshal(body, &ep); err != nil {
		t.Fatal(err)
	}
	path := "/v1/endpoints/" + ep.ID.String()
	for range maxActiveSigningSecrets - 1 {
		res, _ := do(t, f.h, "PATCH", path, f.key, map[string]any{"rotate_secret": true}, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatal("rotation below limit failed")
		}
	}
	res, body := do(t, f.h, "PATCH", path, f.key, map[string]any{"rotate_secret": true, "disabled": true}, nil)
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("rotation limit returned %d", res.StatusCode)
	}
	assertResponseContract(t, "/v1/endpoints/{id}", "patch", http.StatusConflict, body)
	stored, err := f.s.Q.GetEndpoint(t.Context(), db.GetEndpointParams{ID: ep.ID, TenantID: f.tenant})
	if err != nil || stored.DisabledAt != nil {
		t.Fatal("rejected rotation changed endpoint")
	}
}
