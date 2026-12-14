// Package demo is the public sandbox: a browser page, a loopback-only mock
// receiver, and strict limits. It is not the tenant API.
package demo

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/atomicman57/hookrelay/internal/webhook"
)

var (
	errBadMode  = errors.New("mode must be ok, 500, 429 or slow, and retry_after must be 1 to 10 seconds")
	errBadDelay = errors.New("delay must be a duration from 0s to 2s")
)

const (
	maxReceipts   = 256
	maxSeen       = maxDemoMessages
	maxHookBody   = 64 << 10
	maxDelay      = 2 * time.Second
	maxRetryAfter = 10
)

// Receipt is one request the built-in receiver actually saw. Signature is the
// webhook-signature header (an HMAC), not the signing secret.
type Receipt struct {
	WebhookID  string
	Timestamp  string
	Signature  string
	Verified   bool
	ReceivedAt time.Time
	Status     int
}

type receiverStats struct {
	Received int
	Rejected int
	Unique   int
	Mode     string
}

type recvMode struct {
	name       string
	retryAfter string
	delay      time.Duration
}

type receiver struct {
	mu       sync.Mutex
	mode     recvMode
	keys     [][]byte
	seen     map[string]struct{}
	stats    receiverStats
	receipts []Receipt
	log      *slog.Logger
	now      func() time.Time
	sleep    func(time.Duration, <-chan struct{})
}

func newReceiver(log *slog.Logger) *receiver {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &receiver{
		mode: recvMode{name: "ok"},
		seen: map[string]struct{}{},
		log:  log,
		now:  time.Now,
		sleep: func(d time.Duration, done <-chan struct{}) {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-done:
			}
		},
	}
}

func (rc *receiver) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", rc.hook)
	return mux
}

func (rc *receiver) setKey(key []byte) {
	cp := append([]byte(nil), key...)
	rc.mu.Lock()
	rc.keys = [][]byte{cp}
	rc.mu.Unlock()
}

func (rc *receiver) setMode(name, retryAfter, delay string) error {
	mode := recvMode{name: name}
	switch name {
	case "ok", "500":
	case "429":
		if retryAfter == "" {
			retryAfter = "2"
		}
		n, err := strconv.Atoi(retryAfter)
		if err != nil || n < 1 || n > maxRetryAfter {
			return errBadMode
		}
		mode.retryAfter = strconv.Itoa(n)
	case "slow":
		if delay == "" {
			delay = "1s"
		}
		d, err := time.ParseDuration(delay)
		if err != nil || d < 0 || d > maxDelay {
			return errBadDelay
		}
		mode.delay = d
	default:
		return errBadMode
	}
	rc.mu.Lock()
	rc.mode = mode
	rc.mu.Unlock()
	rc.log.Info("demo receiver mode", "mode", name)
	return nil
}

func (rc *receiver) snapshot() (receiverStats, []Receipt) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	s := rc.stats
	s.Unique = len(rc.seen)
	s.Mode = rc.mode.name
	out := append([]Receipt(nil), rc.receipts...)
	return s, out
}

func (rc *receiver) receiptsFor(id string) []Receipt {
	_, all := rc.snapshot()
	out := make([]Receipt, 0, 4)
	for _, r := range all {
		if r.WebhookID == id {
			out = append(out, r)
		}
	}
	return out
}

func (rc *receiver) hook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxHookBody))
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	rc.mu.Lock()
	keys := append([][]byte(nil), rc.keys...)
	mode := rc.mode
	rc.stats.Received++
	verr := webhook.Verify(keys, r.Header, body, rc.now(), webhook.DefaultTolerance)
	verified := verr == nil
	if !verified {
		rc.stats.Rejected++
	} else {
		id := r.Header.Get(webhook.HeaderID)
		if _, exists := rc.seen[id]; !exists && len(rc.seen) >= maxSeen {
			// Unique is a bounded recent-ID estimate, not a lifetime counter.
			for old := range rc.seen {
				delete(rc.seen, old)
				break
			}
		}
		rc.seen[id] = struct{}{}
	}
	rc.mu.Unlock()

	status := http.StatusOK
	msg := "ok"
	if !verified {
		status = http.StatusUnauthorized
		msg = "invalid signature"
	} else {
		switch mode.name {
		case "500":
			status = http.StatusInternalServerError
			msg = "induced failure"
		case "429":
			status = http.StatusTooManyRequests
			msg = "slow down"
			if mode.retryAfter == "" {
				mode.retryAfter = "2"
			}
			w.Header().Set("Retry-After", mode.retryAfter)
		case "slow":
			rc.sleep(mode.delay, r.Context().Done())
			if r.Context().Err() != nil {
				return
			}
		}
	}
	rc.remember(Receipt{
		WebhookID:  clip(r.Header.Get(webhook.HeaderID), 128),
		Timestamp:  clip(r.Header.Get(webhook.HeaderTimestamp), 32),
		Signature:  clip(r.Header.Get(webhook.HeaderSignature), 512),
		Verified:   verified,
		ReceivedAt: rc.now(),
		Status:     status,
	})
	if status == http.StatusOK {
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Error(w, msg, status)
}

func (rc *receiver) remember(rec Receipt) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.receipts = append(rc.receipts, rec)
	if len(rc.receipts) > maxReceipts {
		rc.receipts = append([]Receipt(nil), rc.receipts[len(rc.receipts)-maxReceipts:]...)
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
