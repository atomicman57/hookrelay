package httpapi

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// This validates the schema subset used by our responses with the existing YAML
// dependency. It is not a replacement for a full OpenAPI validator in CI.
func assertResponseContract(t *testing.T, path, method string, status int, body []byte) {
	t.Helper()
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	object := func(v any) map[string]any {
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("expected spec object, got %T", v)
		}
		return m
	}
	resolve := func(node map[string]any) map[string]any {
		if ref, ok := node["$ref"].(string); ok {
			var value any = doc
			for _, key := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
				value = object(value)[key]
			}
			return object(value)
		}
		return node
	}
	response := resolve(object(object(object(object(doc["paths"])[path])[method])["responses"])[strconv.Itoa(status)].(map[string]any))
	schema := object(object(object(response["content"])["application/json"])["schema"])
	var data any
	if err := json.Unmarshal(body, &data); err != nil {
		t.Fatal(err)
	}
	var validate func(map[string]any, any, string)
	validate = func(schema map[string]any, value any, at string) {
		schema = resolve(schema)
		switch schema["type"] {
		case "object":
			data, ok := value.(map[string]any)
			if !ok {
				t.Errorf("%s: expected object", at)
				return
			}
			if required, ok := schema["required"].([]any); ok {
				for _, key := range required {
					if _, ok := data[key.(string)]; !ok {
						t.Errorf("%s missing %s", at, key)
					}
				}
			}
			if props, ok := schema["properties"].(map[string]any); ok {
				for key, child := range props {
					if v, ok := data[key]; ok {
						validate(object(child), v, at+"."+key)
					}
				}
			}
		case "array":
			data, ok := value.([]any)
			if !ok {
				t.Errorf("%s: expected array", at)
				return
			}
			for i, v := range data {
				validate(object(schema["items"]), v, fmt.Sprintf("%s[%d]", at, i))
			}
		case "string":
			if _, ok := value.(string); !ok {
				t.Errorf("%s: expected string", at)
			}
		case "boolean":
			if _, ok := value.(bool); !ok {
				t.Errorf("%s: expected boolean", at)
			}
		case "integer":
			if n, ok := value.(float64); !ok || n != math.Trunc(n) {
				t.Errorf("%s: expected integer", at)
			}
		}
		if enum, ok := schema["enum"].([]any); ok {
			found := false
			for _, item := range enum {
				if item == value {
					found = true
				}
			}
			if !found {
				t.Errorf("%s: invalid enum %v", at, value)
			}
		}
	}
	validate(schema, data, "response")
}

func TestResponseShapesMatchOpenAPI(t *testing.T) {
	f := newFixture(t, Deps{})
	for _, tc := range []struct {
		path, method string
		body         any
		headers      map[string]string
	}{
		{"/healthz", "GET", nil, nil},
		{"/readyz", "GET", nil, nil},
		{"/v1/endpoints", "POST", map[string]any{"url": "https://example.com"}, nil},
		{"/v1/messages", "POST", map[string]any{"event_type": "x", "payload": map[string]any{}}, map[string]string{IdempotencyKeyHeader: "contract"}},
		{"/v1/messages", "POST", map[string]any{"event_type": "x", "payload": map[string]any{}}, map[string]string{IdempotencyKeyHeader: "contract"}},
		{"/v1/messages", "POST", map[string]any{"event_type": "y", "payload": map[string]any{}}, map[string]string{IdempotencyKeyHeader: "contract"}},
		{"/v1/messages", "POST", map[string]any{}, nil},
	} {
		resp, body := do(t, f.h, tc.method, tc.path, f.key, tc.body, tc.headers)
		assertResponseContract(t, tc.path, strings.ToLower(tc.method), resp.StatusCode, body)
	}
}
