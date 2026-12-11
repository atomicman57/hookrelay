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
		{"PATCH /v1/endpoints/{id}", true, lim.wrap(requireOwnership(d, true, notImplemented("enable/disable and secret rotation")))},
		{"POST /v1/endpoints/{id}/recover", true, lim.wrap(requireOwnership(d, true, notImplemented("recover-since replay (store.Q.RecoverSince exists)")))},

		{"POST /v1/messages", true, lim.wrap(createMessage(d))},
		{"GET /v1/messages/{id}", true, lim.wrap(getMessage(d))},

		{"GET /v1/deliveries", true, lim.wrap(notImplemented("list deliveries (store.Q.ListDeadDeliveries exists)"))},
		{"POST /v1/deliveries/{id}/retry", true, lim.wrap(requireOwnership(d, false, notImplemented("retry dead delivery (store.Q.RetryDeadDelivery exists)")))},
	}
}

func addRoutes(mux *http.ServeMux, d Deps) {
	for _, r := range routes(d) {
		if r.auth && d.OpsOnly {
			continue
		}
		h := r.handler
		if r.auth {
			h = authenticate(d, h)
		}
		mux.Handle(r.pattern, h)
	}
}
