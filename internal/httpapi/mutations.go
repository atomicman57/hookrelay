package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/atomicman57/hookrelay/internal/store"
	"github.com/atomicman57/hookrelay/internal/store/db"
	"github.com/google/uuid"
)

// Match the sender's bounded signature header. Refuse rotation rather than
// prematurely expiring an old key or making all future sends permanent failures.
const maxActiveSigningSecrets = 16

var errRotationLimit = errors.New("too many unexpired signing secrets")

func patchEndpoint(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Disabled     *bool `json:"disabled"`
			RotateSecret *bool `json:"rotate_secret"`
		}
		if err := decode(w, r, &in); err != nil {
			writeDecodeError(w, err)
			return
		}
		if in.Disabled == nil && in.RotateSecret == nil {
			writeError(w, 400, "invalid_request", "disabled or rotate_secret is required")
			return
		}
		ctx := r.Context()
		id, _ := uuid.Parse(r.PathValue("id"))
		var ep db.Endpoint
		var key []byte
		err := d.Store.Tx(ctx, func(q *db.Queries) error {
			var err error
			ep, err = q.LockTenantEndpoint(ctx, db.LockTenantEndpointParams{ID: id, TenantID: tenantID(r)})
			if err != nil {
				return err
			}
			if in.Disabled != nil {
				ep, err = q.SetEndpointDisabled(ctx, db.SetEndpointDisabledParams{ID: id, TenantID: tenantID(r), Disabled: *in.Disabled})
				if err != nil {
					return err
				}
			}
			if in.RotateSecret != nil && *in.RotateSecret {
				history, err := q.ActiveEndpointSecrets(ctx, id)
				if err != nil {
					return err
				}
				if len(ep.Secrets)+len(history) >= maxActiveSigningSecrets {
					return errRotationLimit
				}
				key, err = d.NewKey()
				if err != nil {
					return err
				}
				sealed, err := d.Sealer.Seal(key)
				if err != nil {
					return err
				}
				if err := q.ArchiveEndpointSecret(ctx, id); err != nil {
					return err
				}
				ep, err = q.RotateEndpointSecret(ctx, db.RotateEndpointSecretParams{ID: id, TenantID: tenantID(r), Secrets: [][]byte{sealed}})
				if err != nil {
					return err
				}
			}
			return q.Notify(ctx)
		})
		if errors.Is(err, errRotationLimit) {
			writeError(w, http.StatusConflict, "rotation_limit", err.Error())
			return
		}
		if mutationError(w, err) {
			return
		}
		out := toEndpointOut(ep)
		if key != nil {
			out.Secret = FormatSecret(key)
		}
		writeJSON(w, http.StatusOK, out)
	})
}

func recoverEndpoint(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		since, err := time.Parse(time.RFC3339, values.Get("since"))
		if err != nil || len(values["since"]) != 1 || len(values) != 1 {
			writeError(w, 400, "invalid_request", "since must be a single RFC3339 timestamp")
			return
		}
		ctx := r.Context()
		id, _ := uuid.Parse(r.PathValue("id"))
		var n int64
		err = d.Store.Tx(ctx, func(q *db.Queries) error {
			// Requeue and audit atomically before updating endpoint health. Completion
			// transactions also lock deliveries before endpoints, avoiding lock inversion.
			n, err = q.RecoverSince(ctx, db.RecoverSinceParams{EndpointID: id, TenantID: tenantID(r), Since: since})
			if err != nil {
				return err
			}
			if err := q.ResetEndpointHealth(ctx, db.ResetEndpointHealthParams{ID: id, TenantID: tenantID(r)}); err != nil {
				return err
			}
			return q.Notify(ctx)
		})
		if mutationError(w, err) {
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]int64{"requeued": n})
	})
}

var errNotDead = errors.New("delivery is not dead")

func retryDelivery(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		id, _ := uuid.Parse(r.PathValue("id"))
		var delivery db.Delivery
		err := d.Store.Tx(ctx, func(q *db.Queries) error {
			n, err := q.RetryDeadDelivery(ctx, db.RetryDeadDeliveryParams{ID: id, TenantID: tenantID(r)})
			if err != nil {
				return err
			}
			if n == 0 {
				return errNotDead
			}
			delivery, err = q.GetTenantDelivery(ctx, db.GetTenantDeliveryParams{ID: id, TenantID: tenantID(r)})
			if err != nil {
				return err
			}
			return q.Notify(ctx)
		})
		if errors.Is(err, errNotDead) {
			writeError(w, http.StatusConflict, "not_dead", err.Error())
			return
		}
		if mutationError(w, err) {
			return
		}
		writeJSON(w, http.StatusAccepted, toDeliveryOut(delivery))
	})
}

func toDeliveryOut(d db.Delivery) deliveryOut {
	return deliveryOut{ID: d.ID, EndpointID: d.EndpointID, State: string(d.State), Attempt: d.Attempt, RunAt: d.RunAt, FinishedAt: d.FinishedAt}
}

func mutationError(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	if store.IsNotFound(err) {
		writeError(w, 404, "not_found", "resource not found")
	} else {
		writeError(w, 500, "internal", "could not update resource")
	}
	return true
}

func listDeliveries(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		values := r.URL.Query()
		params := db.ListTenantDeliveriesParams{TenantID: tenantID(r), MaxRows: 101}
		for key, v := range values {
			if len(v) != 1 || v[0] == "" {
				writeError(w, 400, "invalid_request", "query parameters must have one nonempty value")
				return
			}
			switch key {
			case "state":
				state := db.DeliveryState(v[0])
				if !state.Valid() {
					writeError(w, 400, "invalid_request", "invalid state")
					return
				}
				params.FilterState = &v[0]
			case "endpoint_id", "cursor":
				id, err := uuid.Parse(v[0])
				if err != nil {
					writeError(w, 400, "invalid_request", "invalid UUID")
					return
				}
				if key == "endpoint_id" {
					params.EndpointID = &id
				} else {
					params.CursorID = &id
				}
			case "limit":
				limit, err := strconv.Atoi(v[0])
				if err != nil || limit < 1 || limit > 100 {
					writeError(w, 400, "invalid_request", "limit must be 1-100")
					return
				}
				params.MaxRows = int32(limit + 1)
			default:
				writeError(w, 400, "invalid_request", "unknown query parameter")
				return
			}
		}
		if params.EndpointID != nil {
			_, err := d.Store.Q.GetEndpoint(ctx, db.GetEndpointParams{ID: *params.EndpointID, TenantID: tenantID(r)})
			if mutationError(w, err) {
				return
			}
		}
		rows, err := d.Store.Q.ListTenantDeliveries(ctx, params)
		if mutationError(w, err) {
			return
		}
		out := struct {
			Data       []deliveryOut `json:"data"`
			NextCursor string        `json:"next_cursor,omitempty"`
		}{Data: make([]deliveryOut, 0, len(rows))}
		if len(rows) == int(params.MaxRows) {
			rows = rows[:len(rows)-1]
			out.NextCursor = rows[len(rows)-1].ID.String()
		}
		for _, row := range rows {
			out.Data = append(out.Data, toDeliveryOut(row))
		}
		writeJSON(w, http.StatusOK, out)
	})
}
