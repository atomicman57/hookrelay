package httpapi

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// route is one row of the API table. Keeping routes as data lets the contract
// test check them against api/openapi.yaml.
type route struct {
	pattern string // Go 1.22 ServeMux pattern: "METHOD /path/{param}"
	auth    bool
	handler http.Handler
}

func routes(d Deps) []route {
	lim := newLimiter(d.RateLimit, d.RateBurst)
	return []route{
		{"GET /healthz", false, healthz()},
		{"GET /readyz", false, readyz(d)},
		{"GET /metrics", false, promhttp.HandlerFor(d.Gatherer, promhttp.HandlerOpts{})},

		{"POST /v1/endpoints", true, lim.wrap(createEndpoint(d))},
		{"GET /v1/endpoints/{id}", true, lim.wrap(getEndpoint(d))},
		{"PATCH /v1/endpoints/{id}", true, lim.wrap(requireOwnership(d, true, patchEndpoint(d)))},
		{"POST /v1/endpoints/{id}/recover", true, lim.wrap(requireOwnership(d, true, recoverEndpoint(d)))},

		{"POST /v1/messages", true, lim.wrap(createMessage(d))},
		{"GET /v1/messages/{id}", true, lim.wrap(getMessage(d))},

		{"GET /v1/deliveries", true, lim.wrap(listDeliveries(d))},
		{"POST /v1/deliveries/{id}/retry", true, lim.wrap(requireOwnership(d, false, retryDelivery(d)))},
	}
}

func addRoutes(mux *http.ServeMux, d Deps) {
	for _, r := range routes(d) {
		if r.auth && d.OpsOnly {
			continue
		}
		if d.DemoLocked && r.pattern == "GET /metrics" {
			continue
		}
		h := r.handler
		if r.auth && d.DemoLocked {
			// Before authentication, so a leaked or guessed key still cannot
			// register an endpoint or publish to an arbitrary URL.
			h = demoLockedHandler()
		} else if r.auth {
			h = authenticate(d, h)
		}
		mux.Handle(r.pattern, h)
	}
}

func demoLockedHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusForbidden, "demo_locked", "the public demo does not accept tenant API calls; the sandbox page only delivers to the built-in receiver")
	})
}
