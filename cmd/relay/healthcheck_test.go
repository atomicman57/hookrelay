package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthcheckStatusAndRedirect(t *testing.T) {
	for _, status := range []int{200, 302, 503} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "/readyz")
			w.WriteHeader(status)
		}))
		err := checkReadiness(t.Context(), server.URL)
		server.Close()
		if (err == nil) != (status == 200) {
			t.Errorf("status %d: %v", status, err)
		}
	}
}
