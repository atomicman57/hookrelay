package httpapi

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/time/rate"

	"github.com/atomicman57/hookrelay/internal/store"
)

type ctxKey int

const (
	keyRequestID ctxKey = iota
	keyTenant
)

// RequestIDHeader is echoed back (or generated) on every response.
const RequestIDHeader = "X-Request-Id"

func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(RequestIDHeader)
		if id == "" || len(id) > 128 {
			id = uuid.NewString()
		}
		w.Header().Set(RequestIDHeader, id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyRequestID, id)))
	})
}

func recoverer(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func(ctx context.Context) {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler { //nolint:errorlint // sentinel compared by identity, as net/http does
					panic(v)
				}
				log.ErrorContext(ctx, "panic in handler", "request_id", w.Header().Get(RequestIDHeader))
				writeError(w, http.StatusInternalServerError, "internal", "internal error")
			}
		}(r.Context())
		next.ServeHTTP(w, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status != 0 {
		return
	}
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(body []byte) (int, error) {
	if s.status == 0 {
		s.WriteHeader(http.StatusOK)
	}
	return s.ResponseWriter.Write(body)
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func accessLog(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if r.URL.Path == "/healthz" || r.URL.Path == "/metrics" {
			return
		}
		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		rid, _ := r.Context().Value(keyRequestID).(string)
		log.InfoContext(r.Context(), "http request", "method", r.Method, "route", r.Pattern,
			"status", sw.status, "duration_ms", time.Since(start).Milliseconds(), "request_id", rid)
	})
}

// HashAPIKey is how tenant API keys are stored (SHA-256, never plaintext).
func HashAPIKey(key string) []byte {
	h := sha256.Sum256([]byte(key))
	return h[:]
}

// authenticate resolves "Authorization: Bearer <api key>" to a tenant.
func authenticate(d Deps, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || key == "" || strings.ContainsAny(key, " \t\r\n") || len(key) > 1024 {
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid bearer API key")
			return
		}
		t, err := d.Store.Q.GetTenantByAPIKeyHash(r.Context(), HashAPIKey(key))
		if store.IsNotFound(err) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid bearer API key")
			return
		}
		if err != nil {
			d.Log.ErrorContext(r.Context(), "auth lookup", "err", err)
			writeError(w, http.StatusServiceUnavailable, "unavailable", "try again")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyTenant, t.ID)))
	})
}

func tenantID(r *http.Request) uuid.UUID {
	id, _ := r.Context().Value(keyTenant).(uuid.UUID)
	return id
}

// limiter is an in-process per-tenant token bucket. With N API replicas the
// effective limit is N x RateLimit: approximate by design (blueprint 2.1).
type limiter struct {
	mu    sync.Mutex
	r     rate.Limit
	burst int
	m     map[uuid.UUID]limiterEntry
}

func newLimiter(r rate.Limit, burst int) *limiter {
	return &limiter{r: r, burst: burst, m: map[uuid.UUID]limiterEntry{}}
}

// Ten minutes of inactivity permits eviction without a background goroutine.
const maxTenantLimiters = 10000

type limiterEntry struct {
	bucket  *rate.Limiter
	touched time.Time
}

func (l *limiter) get(id uuid.UUID) *rate.Limiter {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if entry, ok := l.m[id]; ok {
		entry.touched = now
		l.m[id] = entry
		return entry.bucket
	}
	if len(l.m) >= maxTenantLimiters {
		for key, entry := range l.m {
			if now.Sub(entry.touched) > 10*time.Minute && entry.bucket.TokensAt(now) >= float64(l.burst) {
				delete(l.m, key)
			}
		}
		if len(l.m) >= maxTenantLimiters {
			return nil
		} // fail closed; never reset active tenants' budgets
	}
	bucket := rate.NewLimiter(l.r, l.burst)
	l.m[id] = limiterEntry{bucket: bucket, touched: now}
	return bucket
}

func (l *limiter) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bucket := l.get(tenantID(r))
		if bucket == nil || !bucket.Allow() {
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "slow down")
			return
		}
		next.ServeHTTP(w, r)
	})
}
