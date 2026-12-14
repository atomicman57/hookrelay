package webhook

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atomicman57/hookrelay/internal/engine"
)

func delivery(url string, key []byte) engine.Delivery {
	return engine.Delivery{
		ID: uuid.New(), MessageID: uuid.New(), EndpointID: uuid.New(), Attempt: 1,
		EventType: "order.created", Payload: []byte(`{"id":42}`),
		MessageAt: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC), URL: url, Secrets: [][]byte{key},
	}
}

func TestSenderSignsAndSucceeds(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	var gotBody Body
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := Verify([][]byte{key}, r.Header, raw, time.Now(), DefaultTolerance); err != nil {
			t.Errorf("receiver could not verify: %v", err)
		}
		_ = json.Unmarshal(raw, &gotBody)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	d := delivery(srv.URL, key)
	res := NewSender(Options{AllowInsecureTargets: true}).Handle(t.Context(), d)
	if res.Outcome != engine.Succeeded || res.StatusCode != http.StatusNoContent || res.Err != nil {
		t.Fatalf("result = %+v", res)
	}
	if gotBody.Type != "order.created" || string(gotBody.Data) != `{"id":42}` || !gotBody.Timestamp.Equal(d.MessageAt) {
		t.Fatalf("body = %+v", gotBody)
	}
}

func TestSenderAllowURLIsLoopbackOnly(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	allowed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hook" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(allowed.Close)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("sender dialled a URL outside the allow-list")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(other.Close)

	sender := NewSender(Options{AllowURL: allowed.URL + "/hook", Timeout: 2 * time.Second})
	res := sender.Handle(t.Context(), delivery(allowed.URL+"/hook", key))
	if res.Outcome != engine.Succeeded || res.StatusCode != http.StatusNoContent {
		t.Fatalf("allow-listed loopback = %+v", res)
	}
	for _, target := range []string{other.URL, allowed.URL + "/admin", "http://169.254.169.254/latest/meta-data", "https://example.com/hook", "http://127.0.0.1:1/hook"} {
		res = sender.Handle(t.Context(), delivery(target, key))
		if res.Outcome != engine.Permanent || !errors.Is(res.Err, ErrBlockedAddress) {
			t.Errorf("target %s = %+v, want permanent blocked", target, res)
		}
	}
	// A non-loopback allow-list must not become a relay, even for its own URL.
	open := NewSender(Options{AllowURL: "https://example.com/hook", AllowInsecureTargets: true, Timeout: time.Second})
	res = open.Handle(t.Context(), delivery("https://example.com/hook", key))
	if res.Outcome != engine.Permanent || !errors.Is(res.Err, ErrBlockedAddress) {
		t.Fatalf("public allow-list = %+v", res)
	}
}

func TestSenderOutcomes(t *testing.T) {
	tests := []struct {
		name       string
		handler    http.HandlerFunc
		want       engine.Outcome
		retryAfter time.Duration
	}{
		{"500 retries", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, engine.Retry, 0},
		{"429 honours Retry-After", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
		}, engine.Retry, 7 * time.Second},
		{"500 ignores Retry-After", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusInternalServerError)
		}, engine.Retry, 0},
		{"410 is permanent", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGone) }, engine.Permanent, 0},
		{"redirect not followed", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
		}, engine.Retry, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			defer srv.Close()
			res := NewSender(Options{AllowInsecureTargets: true}).Handle(t.Context(), delivery(srv.URL, []byte("k")))
			if res.Outcome != tt.want || res.RetryAfter != tt.retryAfter {
				t.Fatalf("result = %+v", res)
			}
			var se *StatusError
			if !errors.As(res.Err, &se) {
				t.Fatalf("want StatusError, got %v", res.Err)
			}
		})
	}
}

func TestSenderTimeoutIsRetry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer srv.Close()
	res := NewSender(Options{AllowInsecureTargets: true, Timeout: 100 * time.Millisecond}).Handle(t.Context(), delivery(srv.URL, []byte("k")))
	if res.Outcome != engine.Retry || res.Err == nil {
		t.Fatalf("result = %+v", res)
	}
}

func TestSenderSnippetIsBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write(make([]byte, 10*SnippetLimit))
	}))
	defer srv.Close()
	res := NewSender(Options{AllowInsecureTargets: true}).Handle(t.Context(), delivery(srv.URL, []byte("k")))
	var se *StatusError
	if !errors.As(res.Err, &se) || len(se.Snippet) != SnippetLimit {
		t.Fatalf("snippet not bounded: %+v", res.Err)
	}
}

func TestSenderRefusesUnsafeTargets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("request reached a loopback server in strict mode")
	}))
	defer srv.Close()
	strict := NewSender(Options{})

	res := strict.Handle(t.Context(), delivery(srv.URL, []byte("k"))) // http:// in strict mode
	if res.Outcome != engine.Permanent || !errors.Is(res.Err, ErrInsecureTarget) {
		t.Fatalf("http target: %+v", res)
	}
	res = strict.Handle(t.Context(), delivery("https://127.0.0.1:1/hook", []byte("k")))
	if res.Outcome != engine.Retry || !errors.Is(res.Err, ErrBlockedAddress) {
		t.Fatalf("loopback https target: %+v", res)
	}
	res = strict.Handle(t.Context(), delivery("::not a url", []byte("k")))
	if res.Outcome != engine.Permanent {
		t.Fatalf("invalid url: %+v", res)
	}
}
