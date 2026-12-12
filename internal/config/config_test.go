package config

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func env(kv map[string]string) LookupFunc {
	return func(k string) (string, bool) { v, ok := kv[k]; return v, ok }
}

var testKey = base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))

func TestLoadDefaults(t *testing.T) {
	c, err := Load(env(map[string]string{"RELAY_DATABASE_URL": "postgres://u:p@h/db"})) //nolint:gosec // deliberately fake DSN for parser tests
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":8080" || c.Concurrency != 16 || c.MaxInflightPerEndpoint != 8 || c.PollInterval != time.Second || !c.Notify {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.Lease() != 30*time.Second {
		t.Fatalf("lease = %v, want 2 x 15s", c.Lease())
	}
	want := []time.Duration{0, 5 * time.Second, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 5 * time.Hour, 10 * time.Hour, 14 * time.Hour, 20 * time.Hour, 24 * time.Hour}
	if diff := cmp.Diff(want, c.RetrySchedule); diff != "" {
		t.Fatalf("schedule (-want +got):\n%s", diff)
	}
	if !c.HasRole("api") || !c.HasRole("worker") {
		t.Fatal("default roles should be api,worker")
	}
	if err := c.ValidateServe(); err == nil {
		t.Fatal("ValidateServe should require RELAY_SECRETS_KEY")
	}
}

func TestLoadOverrides(t *testing.T) {
	c, err := Load(env(map[string]string{
		"RELAY_DATABASE_URL": "postgres://x", "RELAY_ROLES": "worker", "RELAY_CONCURRENCY": "4", "RELAY_MAX_INFLIGHT_PER_ENDPOINT": "0",
		"RELAY_POLL_INTERVAL": "250ms", "RELAY_NOTIFY": "off", "RELAY_RETRY_SCHEDULE": "0s, 1s,2s",
		"RELAY_SECRETS_KEY": testKey, "RELAY_ALLOW_INSECURE_TARGETS": "true",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.HasRole("api") || !c.HasRole("worker") || c.Concurrency != 4 || c.MaxInflightPerEndpoint != 0 || c.Notify || !c.AllowInsecureTargets {
		t.Fatalf("overrides not applied: %+v", c)
	}
	if len(c.RetrySchedule) != 3 || c.RetrySchedule[2] != 2*time.Second {
		t.Fatalf("schedule = %v", c.RetrySchedule)
	}
	if err := c.ValidateServe(); err != nil {
		t.Fatal(err)
	}
}

func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"missing db", map[string]string{}, "RELAY_DATABASE_URL is required"},
		{"poll too slow", map[string]string{"RELAY_POLL_INTERVAL": "5s"}, "RELAY_POLL_INTERVAL"},
		{"bad duration", map[string]string{"RELAY_SOFT_STOP": "soon"}, "RELAY_SOFT_STOP"},
		{"bad role", map[string]string{"RELAY_ROLES": "api,cron"}, "unknown role"},
		{"bad bool", map[string]string{"RELAY_NOTIFY": "maybe"}, "RELAY_NOTIFY"},
		{"short key", map[string]string{"RELAY_SECRETS_KEY": base64.StdEncoding.EncodeToString([]byte("short"))}, "want 32"},
		{"bad schedule", map[string]string{"RELAY_RETRY_SCHEDULE": "0s,-1s"}, "RELAY_RETRY_SCHEDULE"},
		{"zero concurrency", map[string]string{"RELAY_CONCURRENCY": "0"}, "RELAY_CONCURRENCY"},
		{"negative inflight cap", map[string]string{"RELAY_MAX_INFLIGHT_PER_ENDPOINT": "-1"}, "RELAY_MAX_INFLIGHT_PER_ENDPOINT"},
		{"bad inflight cap", map[string]string{"RELAY_MAX_INFLIGHT_PER_ENDPOINT": "many"}, "RELAY_MAX_INFLIGHT_PER_ENDPOINT"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, ok := tt.env["RELAY_DATABASE_URL"]; !ok && tt.name != "missing db" {
				tt.env["RELAY_DATABASE_URL"] = "postgres://x"
			}
			_, err := Load(env(tt.env))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestRedacted(t *testing.T) {
	c, err := Load(env(map[string]string{"RELAY_DATABASE_URL": "postgres://relay:hunter2@db:5432/relay?sslmode=disable", "RELAY_SECRETS_KEY": testKey})) //nolint:gosec // deliberately fake password proves redaction
	if err != nil {
		t.Fatal(err)
	}
	out := fmt.Sprint(c.Redacted()...)
	if strings.Contains(out, "hunter2") || strings.Contains(out, testKey) {
		t.Fatalf("secret leaked in %s", out)
	}
	if !strings.Contains(out, "relay:xxxxx@db:5432") {
		t.Fatalf("expected redacted url in %s", out)
	}
	if got := RedactURL("host=db password=hunter2"); got != "<redacted>" {
		t.Fatalf("keyword DSN not redacted: %s", got)
	}
}

func TestRejectNonFiniteRateAndInvalidRoles(t *testing.T) {
	for _, value := range []string{"NaN", "Inf", "-Inf"} {
		if _, err := Load(env(map[string]string{"RELAY_DATABASE_URL": "postgres://db", "RELAY_RATE_LIMIT_RPS": value})); err == nil {
			t.Errorf("accepted rate %s", value)
		}
	}
	for _, role := range []string{"", "api,unknown", "worker,"} {
		if err := (Config{Roles: role, SecretsKey: make([]byte, 32)}).ValidateServe(); err == nil {
			t.Errorf("accepted roles %q", role)
		}
	}
	for _, key := range []string{"RELAY_RETAIN_SUCCEEDED", "RELAY_RETAIN_DEAD", "RELAY_DISABLE_AFTER"} {
		if _, err := Load(env(map[string]string{"RELAY_DATABASE_URL": "postgres://db", key: "-1s"})); err == nil {
			t.Errorf("accepted negative %s", key)
		}
	}
}
