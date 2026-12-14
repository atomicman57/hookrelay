// Package httpapi is the REST API (blueprint 4.1): one NewServer constructor that
// takes every dependency and returns an http.Handler (Mat Ryer style).
package httpapi

import (
	"crypto/rand"
	"encoding/base64"
	"log/slog"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"golang.org/x/time/rate"

	"github.com/atomicman57/hookrelay/internal/store"
)

// Deps are everything the API needs. Store may be nil only in tests that never
// touch the database.
type Deps struct {
	Store                *store.Store
	Sealer               *store.Sealer
	Log                  *slog.Logger
	Gatherer             prometheus.Gatherer
	Draining             func() bool // true once SIGTERM arrived: /readyz -> 503
	Notify               bool        // pg_notify inside the publish transaction
	AllowInsecureTargets bool        // accept http:// endpoint URLs (local dev only)
	RateLimit            rate.Limit  // per tenant, per API replica (approximate by design)
	RateBurst            int
	NewKey               func() ([]byte, error) // endpoint signing key generator
	OpsOnly              bool                   // worker-only process: serve /healthz /readyz /metrics only
	DemoLocked           bool                   // public sandbox: refuse the tenant API entirely
}

// NewServer builds the handler tree.
func NewServer(d Deps) http.Handler {
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if d.Gatherer == nil {
		d.Gatherer = prometheus.NewRegistry()
	}
	if d.Draining == nil {
		d.Draining = func() bool { return false }
	}
	if d.RateLimit == 0 {
		d.RateLimit, d.RateBurst = rate.Inf, 1
	}
	if d.NewKey == nil {
		d.NewKey = randomKey
	}
	mux := http.NewServeMux()
	addRoutes(mux, d)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "route not found")
	})
	var h http.Handler = mux
	h = accessLog(d.Log, h)
	h = recoverer(d.Log, h)
	h = requestID(h)
	return otelhttp.NewHandler(h, "relay-api", otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
		return r.Method + " " + r.Pattern
	}))
}

func randomKey() ([]byte, error) {
	b := make([]byte, 24)
	_, err := rand.Read(b)
	return b, err
}

// FormatSecret renders a signing key in Standard Webhooks form.
func FormatSecret(key []byte) string { return "whsec_" + base64.StdEncoding.EncodeToString(key) }
