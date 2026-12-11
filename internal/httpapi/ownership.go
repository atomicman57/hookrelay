package httpapi

import (
	"net/http"

	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/store/db"
	"github.com/google/uuid"
)

// requireOwnership keeps unfinished mutation routes from exposing foreign IDs.
func requireOwnership(d Deps, endpoint bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "not_found", "resource not found")
			return
		}
		if endpoint {
			_, err = d.Store.Q.GetEndpoint(r.Context(), db.GetEndpointParams{ID: id, TenantID: tenantID(r)})
		} else {
			_, err = d.Store.Q.GetTenantDelivery(r.Context(), db.GetTenantDeliveryParams{ID: id, TenantID: tenantID(r)})
		}
		if store.IsNotFound(err) {
			writeError(w, http.StatusNotFound, "not_found", "resource not found")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "could not load resource")
			return
		}
		next.ServeHTTP(w, r)
	})
}
