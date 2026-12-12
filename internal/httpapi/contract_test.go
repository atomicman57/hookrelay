package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/google/uuid"
	"golang.org/x/time/rate"
)

const specPath = "../../api/openapi.yaml"

type apiSpec struct {
	doc    *openapi3.T
	router routers.Router
	base   string // first server URL; requests are built against it so the router matches
}

// loadSpec parses and validates api/openapi.yaml once per test binary.
var loadSpec = sync.OnceValues(func() (*apiSpec, error) {
	ctx := context.Background()
	doc, err := openapi3.NewLoader().LoadFromFile(specPath)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", specPath, err)
	}
	if err := doc.Validate(ctx); err != nil {
		return nil, fmt.Errorf("%s is not a valid OpenAPI document: %w", specPath, err)
	}
	router, err := gorillamux.NewRouter(doc)
	if err != nil {
		return nil, fmt.Errorf("router: %w", err)
	}
	return &apiSpec{doc: doc, router: router, base: doc.Servers[0].URL}, nil
})

// kin-openapi does not check format: uuid unless told to.
var schemaOptions = []openapi3.SchemaValidationOption{
	openapi3.WithStringFormatValidator("uuid", openapi3.NewRegexpFormatValidator(openapi3.FormatOfStringForUUIDOfRFC9562)),
}

func mustSpec(t *testing.T) *apiSpec {
	t.Helper()
	spec, err := loadSpec()
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

// exchange is one HTTP request sent to the real handler and checked against the
// contract in both directions.
type exchange struct {
	method, path string
	key          string            // bearer API key; empty sends no Authorization header
	body         string            // raw request body
	contentType  string            // defaults to application/json when body is set
	header       map[string]string // extra request headers
	want         int               // expected status from the handler
	// specRejects marks requests the handler must refuse and the contract must
	// also reject (missing required header, schema violation, missing auth...).
	// Otherwise the request itself must satisfy the contract.
	specRejects bool
}

// bearerAuth is the contract's view of the apiKey scheme: a non-empty bearer
// token must be present. Whether the key is valid is the handler's business.
func bearerAuth(_ context.Context, in *openapi3filter.AuthenticationInput) error {
	token, ok := strings.CutPrefix(in.RequestValidationInput.Request.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return errors.New("missing bearer token")
	}
	return nil
}

// run sends ex to h, asserts the status, validates the request and the actual
// response (status, headers, Content-Type and body) with openapi3filter, and
// returns the response body.
func (ex exchange) run(t *testing.T, h http.Handler) []byte {
	t.Helper()
	spec := mustSpec(t)
	name := ex.method + " " + ex.path
	newRequest := func() *http.Request {
		req := httptest.NewRequestWithContext(t.Context(), ex.method, spec.base+ex.path, strings.NewReader(ex.body))
		if ex.body != "" {
			ct := ex.contentType
			if ct == "" {
				ct = "application/json"
			}
			req.Header.Set("Content-Type", ct)
		}
		if ex.key != "" {
			req.Header.Set("Authorization", "Bearer "+ex.key)
		}
		for k, v := range ex.header {
			req.Header.Set(k, v)
		}
		return req
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newRequest())
	body := rec.Body.Bytes()
	if rec.Code != ex.want {
		t.Fatalf("%s = %d, want %d: %s", name, rec.Code, ex.want, body)
	}

	// The handler consumed its own copy of the body; validate a fresh one.
	req := newRequest()
	route, params, err := spec.router.FindRoute(req)
	if err != nil {
		t.Fatalf("%s: not in the contract: %v", name, err)
	}
	in := &openapi3filter.RequestValidationInput{
		Request:    req,
		PathParams: params,
		Route:      route,
		Options: &openapi3filter.Options{
			AuthenticationFunc:      bearerAuth,
			MultiError:              true,
			SchemaValidationOptions: schemaOptions,
		},
	}
	reqErr := openapi3filter.ValidateRequest(t.Context(), in)
	switch {
	case ex.specRejects && reqErr == nil:
		t.Errorf("%s: handler returned %d but the contract accepts the request", name, rec.Code)
	case !ex.specRejects && reqErr != nil:
		t.Errorf("%s: request violates the contract: %v", name, reqErr)
	}

	respErr := openapi3filter.ValidateResponse(t.Context(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: in,
		Status:                 rec.Code,
		Header:                 rec.Header(),
		Body:                   io.NopCloser(bytes.NewReader(body)),
		Options: &openapi3filter.Options{
			IncludeResponseStatus:   true,
			MultiError:              true,
			SchemaValidationOptions: schemaOptions,
		},
	})
	if respErr != nil {
		t.Errorf("%s: %d response violates the contract: %v\nbody: %s", name, rec.Code, respErr, body)
	}
	return body
}

func decodeInto[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decode %T: %v", v, err)
	}
	return v
}

// Contract check: every route in routes.go is in api/openapi.yaml and vice versa.
func TestRoutesMatchOpenAPI(t *testing.T) {
	spec := mustSpec(t)
	inSpec := map[string]bool{}
	for path, item := range spec.doc.Paths.Map() {
		for method := range item.Operations() {
			inSpec[method+" "+path] = true
		}
	}
	inCode := map[string]bool{}
	for _, r := range routes(Deps{}) {
		inCode[r.pattern] = true
		if !inSpec[r.pattern] {
			t.Errorf("routes.go serves %q, which api/openapi.yaml does not document", r.pattern)
		}
	}
	for op := range inSpec {
		if !inCode[op] {
			t.Errorf("api/openapi.yaml documents %q, which routes.go does not serve", op)
		}
	}
}

// Routes that need no database: operations endpoints and authentication failures.
func TestOperationsAndAuthMatchOpenAPI(t *testing.T) {
	h := NewServer(Deps{})
	exchanges := []exchange{
		{method: "GET", path: "/healthz", want: 200},
		{method: "GET", path: "/readyz", want: 503}, // no store: database unavailable
		{method: "GET", path: "/metrics", want: 200},
	}
	for _, r := range routes(Deps{}) {
		if !r.auth {
			continue
		}
		method, path, _ := strings.Cut(r.pattern, " ")
		path = strings.ReplaceAll(path, "{id}", uuid.NewString())
		if strings.HasSuffix(path, "/recover") {
			path += "?since=" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339))
		}
		ex := exchange{method: method, path: path, want: 401, specRejects: true}
		if method == "POST" || method == "PATCH" {
			ex.body = `{}`
		}
		exchanges = append(exchanges, ex)
	}
	for _, ex := range exchanges {
		ex.run(t, h)
	}
	draining := NewServer(Deps{Draining: func() bool { return true }})
	exchange{method: "GET", path: "/readyz", want: 503}.run(t, draining)
}

// Every API route against a real database: success paths and the error paths a
// client can trigger (400, 401, 404, 409, 413, 415, 429). The API has no 422.
func TestDatabaseRoutesMatchOpenAPI(t *testing.T) {
	f := newFixture(t, Deps{})
	key := f.key
	idem := func(k string) map[string]string { return map[string]string{IdempotencyKeyHeader: k} }

	// Endpoints.
	ep := decodeInto[endpointOut](t, exchange{method: "POST", path: "/v1/endpoints", key: key,
		body: `{"url":"https://example.com/hook","event_types":["order.created"]}`, want: 201}.run(t, f.h))
	epPath := "/v1/endpoints/" + ep.ID.String()
	for _, ex := range []exchange{
		{method: "POST", path: "/v1/endpoints", key: key, body: `{"url":"http://example.com/hook"}`, want: 400},
		{method: "POST", path: "/v1/endpoints", key: key, body: `{"url":"https://example.com","extra":1}`, want: 400, specRejects: true},
		{method: "POST", path: "/v1/endpoints", key: key, body: `{"url":"https://example.com"}`, contentType: "text/plain", want: 415, specRejects: true},
		{method: "POST", path: "/v1/endpoints", key: key, body: `{"url":"https://example.com","event_types":["` + strings.Repeat("a", 300<<10) + `"]}`, want: 413},
		{method: "POST", path: "/v1/endpoints", key: "wrong-key", body: `{"url":"https://example.com"}`, want: 401},
		{method: "GET", path: epPath, key: key, want: 200},
		{method: "GET", path: "/v1/endpoints/" + uuid.NewString(), key: key, want: 404},
		{method: "GET", path: "/v1/endpoints/not-a-uuid", key: key, want: 404, specRejects: true},
		{method: "PATCH", path: epPath, key: key, body: `{"rotate_secret":true}`, want: 200},
		{method: "PATCH", path: epPath, key: key, body: `{"disabled":false}`, want: 200},
		{method: "PATCH", path: epPath, key: key, body: `{}`, want: 400, specRejects: true},
		{method: "PATCH", path: "/v1/endpoints/" + uuid.NewString(), key: key, body: `{"disabled":true}`, want: 404},
	} {
		ex.run(t, f.h)
	}
	for range 20 { // rotate until the unexpired-secret limit is reached
		if res, _ := do(t, f.h, "PATCH", epPath, key, map[string]any{"rotate_secret": true}, nil); res.StatusCode == http.StatusConflict {
			break
		}
	}
	exchange{method: "PATCH", path: epPath, key: key, body: `{"rotate_secret":true}`, want: 409}.run(t, f.h)

	// Messages: publish, idempotent replay, conflict and invalid input.
	msgBody := `{"event_type":"order.created","payload":{"id":1}}`
	msg := decodeInto[messageOut](t, exchange{method: "POST", path: "/v1/messages", key: key, body: msgBody, header: idem("contract-1"), want: 202}.run(t, f.h))
	if len(msg.Deliveries) != 1 {
		t.Fatalf("message fanned out to %d endpoints, want 1", len(msg.Deliveries))
	}
	for _, ex := range []exchange{
		{method: "POST", path: "/v1/messages", key: key, body: msgBody, header: idem("contract-1"), want: 200},
		{method: "POST", path: "/v1/messages", key: key, body: `{"event_type":"order.created","payload":{"id":2}}`, header: idem("contract-1"), want: 409},
		{method: "POST", path: "/v1/messages", key: key, body: msgBody, want: 400, specRejects: true},
		{method: "POST", path: "/v1/messages", key: key, body: `{"event_type":"x","payload":[1]}`, header: idem("contract-2"), want: 400, specRejects: true},
		{method: "POST", path: "/v1/messages", key: key, body: `{"event_type":"","payload":{}}`, header: idem("contract-3"), want: 400, specRejects: true},
		{method: "GET", path: "/v1/messages/" + msg.ID.String(), key: key, want: 200},
		{method: "GET", path: "/v1/messages/" + uuid.NewString(), key: key, want: 404},
	} {
		ex.run(t, f.h)
	}

	// Deliveries: listing, filters and replay of a dead row.
	deliveryID := msg.Deliveries[0].ID.String()
	for _, ex := range []exchange{
		{method: "GET", path: "/v1/deliveries", key: key, want: 200},
		{method: "GET", path: "/v1/deliveries?state=queued&limit=1&endpoint_id=" + ep.ID.String(), key: key, want: 200},
		{method: "GET", path: "/v1/deliveries?limit=0", key: key, want: 400, specRejects: true},
		{method: "GET", path: "/v1/deliveries?state=bogus", key: key, want: 400, specRejects: true},
		{method: "POST", path: "/v1/deliveries/" + deliveryID + "/retry", key: key, want: 409}, // still queued
		{method: "POST", path: "/v1/deliveries/" + uuid.NewString() + "/retry", key: key, want: 404},
	} {
		ex.run(t, f.h)
	}
	if _, err := f.s.Pool.Exec(t.Context(), `UPDATE deliveries SET state='dead', attempt=3, finished_at=now()`); err != nil {
		t.Fatal(err)
	}
	since := url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	for _, ex := range []exchange{
		{method: "GET", path: "/v1/deliveries?state=dead", key: key, want: 200},
		{method: "POST", path: "/v1/deliveries/" + deliveryID + "/retry", key: key, want: 202},
		{method: "POST", path: epPath + "/recover?since=" + since, key: key, want: 202},
		{method: "POST", path: epPath + "/recover", key: key, want: 400, specRejects: true},
		{method: "POST", path: epPath + "/recover?since=yesterday", key: key, want: 400, specRejects: true},
		{method: "POST", path: "/v1/endpoints/" + uuid.NewString() + "/recover?since=" + since, key: key, want: 404},
	} {
		ex.run(t, f.h)
	}

	// Rate limiting documents and sends Retry-After.
	limited := newFixture(t, Deps{RateLimit: rate.Limit(0.001), RateBurst: 1})
	exchange{method: "GET", path: "/v1/messages/" + uuid.NewString(), key: limited.key, want: 404}.run(t, limited.h)
	exchange{method: "GET", path: "/v1/messages/" + uuid.NewString(), key: limited.key, want: 429}.run(t, limited.h)
}
