package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/atomicman57/hookrelay/internal/engine"
)

// Options configure a Sender.
type Options struct {
	Timeout              time.Duration // per attempt; engine also bounds ctx
	AllowInsecureTargets bool          // allow http:// and private/loopback IPs (local dev only)
	RetryAfterCap        time.Duration
	UserAgent            string
}

// Sender is the engine.Handler for webhook delivery.
type Sender struct {
	client *http.Client
	opts   Options
	now    func() time.Time
}

var _ engine.Handler = (*Sender)(nil)

// SnippetLimit bounds how much of a response body is read (and stored for debugging).
const SnippetLimit = 1024

// NewSender builds the SSRF-safe client: dial-time IP filtering, no proxy (a proxy
// would bypass the dial check), no redirects, hard timeout.
func NewSender(o Options) *Sender {
	if o.Timeout <= 0 {
		o.Timeout = 15 * time.Second
	}
	if o.RetryAfterCap <= 0 {
		o.RetryAfterCap = time.Hour
	}
	if o.UserAgent == "" {
		o.UserAgent = "hookrelay"
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second, Control: DialControl(o.AllowInsecureTargets)}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: o.Timeout,
	}
	return &Sender{
		opts: o,
		now:  time.Now,
		client: &http.Client{
			Transport:     otelhttp.NewTransport(transport),
			Timeout:       o.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Body is the JSON envelope Standard Webhooks recommends.
type Body struct {
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

// ErrInsecureTarget is returned for http:// URLs unless AllowInsecureTargets.
var ErrInsecureTarget = errors.New("webhook: only https targets are allowed")

// Handle performs one signed attempt. It never panics on bad input and always
// respects ctx.
func (s *Sender) Handle(ctx context.Context, d engine.Delivery) engine.Result {
	u, err := url.Parse(d.URL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return engine.Result{Outcome: engine.Permanent, Err: fmt.Errorf("webhook: invalid url %q", d.URL)}
	}
	if u.Scheme == "http" && !s.opts.AllowInsecureTargets {
		return engine.Result{Outcome: engine.Permanent, Err: ErrInsecureTarget}
	}
	body, err := json.Marshal(Body{Type: d.EventType, Timestamp: d.MessageAt.UTC(), Data: d.Payload})
	if err != nil {
		return engine.Result{Outcome: engine.Permanent, Err: fmt.Errorf("webhook: encode body: %w", err)}
	}
	now := s.now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return engine.Result{Outcome: engine.Permanent, Err: err}
	}
	msgID := d.MessageID.String()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", s.opts.UserAgent)
	req.Header.Set(HeaderID, msgID) // stable across retries: receivers dedupe on it
	req.Header.Set(HeaderTimestamp, fmt.Sprint(now.Unix()))
	req.Header.Set(HeaderSignature, SignatureHeader(d.Secrets, msgID, now, body))

	resp, err := s.client.Do(req)
	if err != nil {
		return engine.Result{Outcome: engine.Retry, Err: err} // network error, timeout, blocked dial
	}
	defer func() { _ = resp.Body.Close() }()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, SnippetLimit))
	outcome, throttle := Classify(resp.StatusCode)
	res := engine.Result{Outcome: outcome, StatusCode: resp.StatusCode}
	if throttle {
		res.RetryAfter = ParseRetryAfter(resp.Header.Get("Retry-After"), now, s.opts.RetryAfterCap)
	}
	if outcome != engine.Succeeded {
		res.Err = &StatusError{Code: resp.StatusCode, Snippet: string(snippet)}
	}
	return res
}

// StatusError carries a non-2xx status and up to SnippetLimit bytes of the body.
type StatusError struct {
	Code    int
	Snippet string
}

func (e *StatusError) Error() string { return fmt.Sprintf("webhook: receiver returned %d", e.Code) }
