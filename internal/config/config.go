// Package config loads HookRelay's configuration from environment variables
// into one struct. No viper: os.LookupEnv + cmp.Or, validated at start.
package config

import (
	"cmp"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// DefaultRetrySchedule is the Standard Webhooks example schedule (blueprint 4.2).
// Entry i is the delay before attempt i+1, so len(schedule) is the attempt budget.
const DefaultRetrySchedule = "0s,5s,5m,30m,2h,5h,10h,14h,20h,24h"

// DefaultMaxInflightPerEndpoint keeps a wide drain at full speed (16 endpoints x 8
// fills 8 workers x 16 slots) while a single slow endpoint holds at most half of one
// default worker's pool instead of all of it.
const DefaultMaxInflightPerEndpoint = 8

// Config is the whole runtime configuration. Durations use Go syntax (e.g. 336h).
type Config struct {
	DatabaseURL string // RELAY_DATABASE_URL (required, redacted)
	HTTPAddr    string // RELAY_HTTP_ADDR
	Roles       string // RELAY_ROLES: comma list of api,worker
	WorkerID    string // RELAY_WORKER_ID (default host-pid)
	LogLevel    string // RELAY_LOG_LEVEL: debug|info|warn|error

	Concurrency int // RELAY_CONCURRENCY: max in-flight attempts per worker
	// RELAY_MAX_INFLIGHT_PER_ENDPOINT: max running deliveries per endpoint across all
	// workers, so one slow endpoint cannot occupy every worker slot. 0 = unlimited. Soft:
	// W workers claiming at the same moment can reach MaxInflightPerEndpoint * W.
	MaxInflightPerEndpoint int
	PollInterval           time.Duration // RELAY_POLL_INTERVAL: claim poll floor, must be <= 1s
	Notify                 bool          // RELAY_NOTIFY: LISTEN/NOTIFY accelerator (on|off)
	AttemptTimeout         time.Duration // RELAY_ATTEMPT_TIMEOUT: hard HTTP deadline per attempt
	SoftStop               time.Duration // RELAY_SOFT_STOP: drain window on SIGTERM
	ReapEvery              time.Duration // RELAY_REAP_EVERY
	CleanEvery             time.Duration // RELAY_CLEAN_EVERY
	RetainSucceed          time.Duration // RELAY_RETAIN_SUCCEEDED
	RetainDead             time.Duration // RELAY_RETAIN_DEAD
	RetrySchedule          []time.Duration
	RetryAfterCap          time.Duration // RELAY_RETRY_AFTER_CAP
	DisableAfter           time.Duration // RELAY_DISABLE_AFTER: auto-disable endpoints failing this long

	SecretsKey           []byte // RELAY_SECRETS_KEY: base64, 32 bytes (AES-256-GCM), redacted
	SecretsKeyEphemeral  bool   // demo mode generated a process-local key; not an env var
	AllowInsecureTargets bool   // RELAY_ALLOW_INSECURE_TARGETS: allow http:// and private IPs (local dev only)
	Demo                 bool   // RELAY_DEMO: public sandbox, deliveries only to the built-in receiver
	RateLimitRPS         float64
	RateLimitBurst       int
	OTLPEndpoint         string // OTEL_EXPORTER_OTLP_ENDPOINT (empty = tracing without export)
}

// Lease is the visibility timeout: 2 x attempt timeout (blueprint 2.1, ADR-0002).
func (c Config) Lease() time.Duration { return 2 * c.AttemptTimeout }

// HasRole reports whether role (api or worker) is enabled.
func (c Config) HasRole(role string) bool {
	for r := range strings.SplitSeq(c.Roles, ",") {
		if strings.TrimSpace(r) == role {
			return true
		}
	}
	return false
}

// LookupFunc matches os.LookupEnv so tests can inject an environment.
type LookupFunc func(string) (string, bool)

// FromEnv loads from the process environment.
func FromEnv() (Config, error) { return Load(os.LookupEnv) }

// Load parses and validates the environment. It requires RELAY_DATABASE_URL;
// RELAY_SECRETS_KEY is only required by ValidateServe.
func Load(lookup LookupFunc) (Config, error) {
	get := func(k string) string { v, _ := lookup(k); return strings.TrimSpace(v) }
	host, _ := os.Hostname()
	p := parser{get: get}
	c := Config{
		DatabaseURL:            get("RELAY_DATABASE_URL"),
		HTTPAddr:               cmp.Or(get("RELAY_HTTP_ADDR"), ":8080"),
		Roles:                  cmp.Or(get("RELAY_ROLES"), "api,worker"),
		WorkerID:               cmp.Or(get("RELAY_WORKER_ID"), fmt.Sprintf("%s-%d", cmp.Or(host, "relay"), os.Getpid())),
		LogLevel:               cmp.Or(get("RELAY_LOG_LEVEL"), "info"),
		Concurrency:            p.int("RELAY_CONCURRENCY", 16),
		MaxInflightPerEndpoint: p.int("RELAY_MAX_INFLIGHT_PER_ENDPOINT", DefaultMaxInflightPerEndpoint),
		PollInterval:           p.dur("RELAY_POLL_INTERVAL", time.Second),
		Notify:                 p.onOff("RELAY_NOTIFY", true),
		AttemptTimeout:         p.dur("RELAY_ATTEMPT_TIMEOUT", 15*time.Second),
		SoftStop:               p.dur("RELAY_SOFT_STOP", 20*time.Second),
		ReapEvery:              p.dur("RELAY_REAP_EVERY", 10*time.Second),
		CleanEvery:             p.dur("RELAY_CLEAN_EVERY", time.Minute),
		RetainSucceed:          p.dur("RELAY_RETAIN_SUCCEEDED", 24*time.Hour),
		RetainDead:             p.dur("RELAY_RETAIN_DEAD", 14*24*time.Hour),
		RetrySchedule:          p.schedule("RELAY_RETRY_SCHEDULE"),
		RetryAfterCap:          p.dur("RELAY_RETRY_AFTER_CAP", time.Hour),
		DisableAfter:           p.dur("RELAY_DISABLE_AFTER", 5*24*time.Hour),
		SecretsKey:             p.key("RELAY_SECRETS_KEY"),
		AllowInsecureTargets:   p.onOff("RELAY_ALLOW_INSECURE_TARGETS", false),
		Demo:                   p.onOff("RELAY_DEMO", false),
		RateLimitRPS:           p.float("RELAY_RATE_LIMIT_RPS", 50),
		RateLimitBurst:         p.int("RELAY_RATE_LIMIT_BURST", 100),
		OTLPEndpoint:           get("OTEL_EXPORTER_OTLP_ENDPOINT"),
	}
	if c.Demo && c.DatabaseURL == "" {
		c.DatabaseURL = cmp.Or(get("DATABASE_URL_UNPOOLED"), get("DATABASE_URL"))
	}
	errs := p.errs
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("RELAY_DATABASE_URL is required"))
	}
	if c.Concurrency < 1 {
		errs = append(errs, errors.New("RELAY_CONCURRENCY must be >= 1"))
	}
	if c.MaxInflightPerEndpoint < 0 {
		errs = append(errs, errors.New("RELAY_MAX_INFLIGHT_PER_ENDPOINT must be >= 0 (0 = unlimited)"))
	}
	if c.PollInterval <= 0 || c.PollInterval > time.Second {
		errs = append(errs, errors.New("RELAY_POLL_INTERVAL must be in (0, 1s]: polling is the correctness floor"))
	}
	for _, d := range []struct {
		name string
		v    time.Duration
	}{{"RELAY_ATTEMPT_TIMEOUT", c.AttemptTimeout}, {"RELAY_SOFT_STOP", c.SoftStop}, {"RELAY_REAP_EVERY", c.ReapEvery}, {"RELAY_CLEAN_EVERY", c.CleanEvery}, {"RELAY_RETRY_AFTER_CAP", c.RetryAfterCap}, {"RELAY_RETAIN_SUCCEEDED", c.RetainSucceed}, {"RELAY_RETAIN_DEAD", c.RetainDead}, {"RELAY_DISABLE_AFTER", c.DisableAfter}} {
		if d.v <= 0 {
			errs = append(errs, fmt.Errorf("%s must be > 0", d.name))
		}
	}
	for r := range strings.SplitSeq(c.Roles, ",") {
		if r = strings.TrimSpace(r); r != "api" && r != "worker" {
			errs = append(errs, fmt.Errorf("RELAY_ROLES: unknown role %q (want api, worker)", r))
		}
	}
	if math.IsNaN(c.RateLimitRPS) || math.IsInf(c.RateLimitRPS, 0) || c.RateLimitRPS <= 0 || c.RateLimitBurst < 1 {
		errs = append(errs, errors.New("RELAY_RATE_LIMIT_RPS must be > 0 and RELAY_RATE_LIMIT_BURST >= 1"))
	}
	return c, errors.Join(errs...)
}

// ValidateServe checks what `relay serve` needs beyond Load.
func (c Config) ValidateServe() error {
	if c.Roles == "" {
		return errors.New("RELAY_ROLES must contain api or worker")
	}
	for role := range strings.SplitSeq(c.Roles, ",") {
		if role = strings.TrimSpace(role); role != "api" && role != "worker" {
			return errors.New("RELAY_ROLES must contain only api or worker")
		}
	}
	if len(c.SecretsKey) != 32 {
		return errors.New("RELAY_SECRETS_KEY is required: base64 of exactly 32 random bytes")
	}
	return nil
}

// Redacted returns the effective config as key/value pairs safe to log.
func (c Config) Redacted() []any {
	sched := make([]string, len(c.RetrySchedule))
	for i, d := range c.RetrySchedule {
		sched[i] = d.String()
	}
	key := "<unset>"
	if len(c.SecretsKey) > 0 {
		key = "<redacted>"
	}
	return []any{
		"database_url", RedactURL(c.DatabaseURL), "http_addr", c.HTTPAddr, "roles", c.Roles,
		"worker_id", c.WorkerID, "log_level", c.LogLevel, "concurrency", c.Concurrency,
		"max_inflight_per_endpoint", c.MaxInflightPerEndpoint,
		"poll_interval", c.PollInterval.String(), "notify", c.Notify,
		"attempt_timeout", c.AttemptTimeout.String(), "lease", c.Lease().String(),
		"soft_stop", c.SoftStop.String(), "reap_every", c.ReapEvery.String(), "clean_every", c.CleanEvery.String(),
		"retain_succeeded", c.RetainSucceed.String(), "retain_dead", c.RetainDead.String(),
		"retry_schedule", strings.Join(sched, ","), "retry_after_cap", c.RetryAfterCap.String(),
		"disable_after", c.DisableAfter.String(), "secrets_key", key,
		"secrets_key_ephemeral", c.SecretsKeyEphemeral, "demo", c.Demo,
		"allow_insecure_targets", c.AllowInsecureTargets, "rate_limit_rps", c.RateLimitRPS,
		"rate_limit_burst", c.RateLimitBurst, "otlp_endpoint", c.OTLPEndpoint,
	}
}

// RedactURL hides the password in a postgres URL. Non-URL DSNs are fully redacted.
func RedactURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return "<redacted>"
	}
	if _, ok := u.User.Password(); ok {
		u.User = url.UserPassword(u.User.Username(), "xxxxx")
	}
	q := u.Query()
	if q.Has("password") {
		q.Set("password", "xxxxx")
		u.RawQuery = q.Encode()
	}
	return u.String()
}

type parser struct {
	get  func(string) string
	errs []error
}

func (p *parser) fail(k, v string, err error) {
	p.errs = append(p.errs, fmt.Errorf("%s=%q: %w", k, v, err))
}

func (p *parser) dur(k string, def time.Duration) time.Duration {
	v := p.get(k)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		p.fail(k, v, err)
		return def
	}
	return d
}

func (p *parser) int(k string, def int) int {
	v := p.get(k)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		p.fail(k, v, err)
		return def
	}
	return n
}

func (p *parser) float(k string, def float64) float64 {
	v := p.get(k)
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		p.fail(k, v, err)
		return def
	}
	return f
}

func (p *parser) onOff(k string, def bool) bool {
	switch v := strings.ToLower(p.get(k)); v {
	case "":
		return def
	case "1", "true", "on", "yes":
		return true
	case "0", "false", "off", "no":
		return false
	default:
		p.fail(k, v, errors.New("want on|off|true|false"))
		return def
	}
}

func (p *parser) schedule(k string) []time.Duration {
	v := cmp.Or(p.get(k), DefaultRetrySchedule)
	parts := strings.Split(v, ",")
	out := make([]time.Duration, 0, len(parts))
	for _, s := range parts {
		d, err := time.ParseDuration(strings.TrimSpace(s))
		if err != nil || d < 0 {
			p.fail(k, v, fmt.Errorf("bad entry %q", s))
			return nil
		}
		out = append(out, d)
	}
	return out
}

// ApplyDemoGuards tightens a RELAY_DEMO process so it can be left on the
// public internet. It refuses AllowInsecureTargets, generates a process-local
// sealing key when RELAY_SECRETS_KEY is unset, forces the api and worker roles,
// and caps rate, body-independent retry delay, retention and concurrency.
// Explicit env values are kept when they are already inside those caps.
func (c *Config) ApplyDemoGuards(lookup LookupFunc) error {
	if !c.Demo {
		return nil
	}
	if c.AllowInsecureTargets {
		return errors.New("RELAY_DEMO cannot be combined with RELAY_ALLOW_INSECURE_TARGETS")
	}
	get := func(k string) string {
		if lookup == nil {
			return ""
		}
		v, _ := lookup(k)
		return strings.TrimSpace(v)
	}
	if len(c.SecretsKey) != 32 {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return fmt.Errorf("demo sealing key: %w", err)
		}
		c.SecretsKey = key
		c.SecretsKeyEphemeral = true
	}
	c.Roles = "api,worker"
	if get("RELAY_RATE_LIMIT_RPS") == "" {
		c.RateLimitRPS = 2
	}
	if get("RELAY_RATE_LIMIT_BURST") == "" {
		c.RateLimitBurst = 8
	}
	if c.RateLimitRPS > 5 {
		c.RateLimitRPS = 5
	}
	if c.RateLimitBurst > 20 {
		c.RateLimitBurst = 20
	}
	if get("RELAY_RETRY_SCHEDULE") == "" {
		c.RetrySchedule = []time.Duration{0, 3 * time.Second, 6 * time.Second, 12 * time.Second, 24 * time.Second}
	}
	if len(c.RetrySchedule) > 8 {
		c.RetrySchedule = c.RetrySchedule[:8]
	}
	for i, d := range c.RetrySchedule {
		if d > 2*time.Minute {
			c.RetrySchedule[i] = 2 * time.Minute
		}
	}
	if get("RELAY_RETAIN_SUCCEEDED") == "" {
		c.RetainSucceed = 15 * time.Minute
	}
	if c.RetainSucceed > 24*time.Hour {
		c.RetainSucceed = 24 * time.Hour
	}
	if get("RELAY_RETAIN_DEAD") == "" {
		c.RetainDead = time.Hour
	}
	if c.RetainDead > 48*time.Hour {
		c.RetainDead = 48 * time.Hour
	}
	if get("RELAY_CLEAN_EVERY") == "" {
		c.CleanEvery = 30 * time.Second
	}
	if get("RELAY_RETRY_AFTER_CAP") == "" {
		c.RetryAfterCap = 15 * time.Second
	}
	if c.RetryAfterCap > time.Minute {
		c.RetryAfterCap = time.Minute
	}
	if get("RELAY_CONCURRENCY") == "" {
		c.Concurrency = 4
	}
	if c.Concurrency > 8 {
		c.Concurrency = 8
	}
	if get("RELAY_NOTIFY") == "" {
		c.Notify = false
	}
	if get("RELAY_POLL_INTERVAL") == "" {
		c.PollInterval = 200 * time.Millisecond
	}
	if c.AttemptTimeout > 10*time.Second {
		c.AttemptTimeout = 10 * time.Second
	}
	return nil
}

func (p *parser) key(k string) []byte {
	v := p.get(k)
	if v == "" {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		p.fail(k, "<redacted>", errors.New("not valid base64"))
		return nil
	}
	if len(b) != 32 {
		p.fail(k, "<redacted>", fmt.Errorf("decodes to %d bytes, want 32", len(b)))
		return nil
	}
	return b
}
