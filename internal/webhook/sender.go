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
	"strconv"
	"strings"
	"syscall"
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
	// AllowURL is the public-demo allow-list. When set, Handle dials that URL
	// and no other. The host must be a loopback IP; public, private and
	// metadata destinations are permanent failures. It does not turn on
	// AllowInsecureTargets. http is accepted only for this exact URL.
	AllowURL string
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
	if o.Timeout <= 0 || o.Timeout > 15*time.Second {
		o.Timeout = 15 * time.Second
	}
	if o.RetryAfterCap <= 0 {
		o.RetryAfterCap = time.Hour
	}
	if o.UserAgent == "" {
		o.UserAgent = "hookrelay"
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second, Control: dialControl(o)}
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            dialer.DialContext,
		ForceAttemptHTTP2:      true,
		MaxIdleConns:           100,
		IdleConnTimeout:        90 * time.Second,
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  o.Timeout,
		DisableCompression:     true,
		MaxIdleConnsPerHost:    10,
		MaxConnsPerHost:        32,
		MaxResponseHeaderBytes: 32 << 10,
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
	if len(d.Secrets) == 0 || len(d.Secrets) > MaxSignatures {
		return engine.Result{Outcome: engine.Permanent, Err: errors.New("webhook: invalid signing key set")}
	}
	for _, key := range d.Secrets {
		if len(key) == 0 {
			return engine.Result{Outcome: engine.Permanent, Err: errors.New("webhook: empty signing key")}
		}
	}
	u, err := url.Parse(d.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || len(d.URL) > 2048 || (u.Scheme != "https" && u.Scheme != "http") {
		return engine.Result{Outcome: engine.Permanent, Err: errors.New("webhook: invalid target URL")}
	}
	if s.opts.AllowURL != "" {
		// Exact string match: a different path on the same port is still refused,
		// before any dial. Non-loopback hosts are refused even if AllowURL names them.
		if d.URL != s.opts.AllowURL || !loopbackHost(u.Hostname()) {
			return engine.Result{Outcome: engine.Permanent, Err: ErrBlockedAddress}
		}
	} else if u.Scheme == "http" && !s.opts.AllowInsecureTargets {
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
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(now.Unix(), 10))
	req.Header.Set(HeaderSignature, SignatureHeader(d.Secrets, msgID, now, body))

	resp, err := s.client.Do(req)
	if err != nil {
		return engine.Result{Outcome: engine.Retry, Err: safeSendError(err)} // retain error identity without exposing URL credentials or query
	}
	defer func() { _ = resp.Body.Close() }() // best effort after bounded read/drain
	snippet, readErr := io.ReadAll(io.LimitReader(resp.Body, SnippetLimit))
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4*SnippetLimit)) // bounded best-effort reuse; total client timeout still applies
	if readErr != nil {
		return engine.Result{Outcome: engine.Retry, StatusCode: resp.StatusCode, Err: errors.New("webhook: read response failed")}
	}
	for _, values := range req.Header {
		for _, value := range values {
			if value != "" {
				snippet = []byte(strings.ReplaceAll(string(snippet), value, "<redacted>"))
			}
		}
	}
	for _, secret := range d.Secrets {
		if len(secret) > 0 {
			snippet = []byte(strings.ReplaceAll(string(snippet), string(secret), "<redacted>"))
		}
	}
	snippet = snippet[:min(len(snippet), SnippetLimit)]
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

// ResponseSnippet exposes bounded, redacted receiver text for the attempt audit.
func (e *StatusError) ResponseSnippet() string { return e.Snippet }

func (e *StatusError) Error() string { return fmt.Sprintf("webhook: receiver returned %d", e.Code) }

// sendError preserves classification without allowing net/http URL errors into logs.
type sendError struct{ cause error }

func (e *sendError) Error() string  { return "webhook: request failed" }
func (e *sendError) Unwrap() error  { return e.cause }
func safeSendError(err error) error { return &sendError{cause: err} }

// dialControl picks the SSRF policy. AllowURL is a loopback exact-address
// allow-list and wins over AllowInsecureTargets, so a demo process cannot be
// widened into an open relay by setting both.
func dialControl(o Options) func(network, address string, c syscall.RawConn) error {
	if o.AllowURL != "" {
		return DialControlLoopback(loopbackAllowlist(o.AllowURL))
	}
	return DialControl(o.AllowInsecureTargets)
}
