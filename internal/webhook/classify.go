package webhook

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/atomicman57/hookrelay/internal/engine"
)

// Classify maps an HTTP status to an outcome (blueprint 4.2, Standard Webhooks):
//   - 2xx: success.
//   - 410 Gone: permanent; the engine also disables the endpoint.
//   - 429, 502, 503, 504: retry and honour Retry-After (throttle = true).
//   - everything else, including 3xx (redirects are not followed) and other 4xx:
//     retry. Receivers often fix a bug and redeploy, so 4xx is not permanent.
func Classify(status int) (outcome engine.Outcome, throttle bool) {
	switch {
	case status >= 200 && status < 300:
		return engine.Succeeded, false
	case status == http.StatusGone:
		return engine.Permanent, false
	case status == http.StatusTooManyRequests, status == http.StatusBadGateway,
		status == http.StatusServiceUnavailable, status == http.StatusGatewayTimeout:
		return engine.Retry, true
	default:
		return engine.Retry, false
	}
}

// ParseRetryAfter reads a Retry-After value (delta-seconds or HTTP-date) and
// caps it at limit. Missing, malformed or past values give 0.
func ParseRetryAfter(v string, now time.Time, limit time.Duration) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	var d time.Duration
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		if secs > int64(limit/time.Second) {
			return limit
		}
		d = time.Duration(secs) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	} else {
		return 0
	}
	return max(0, min(d, limit))
}
