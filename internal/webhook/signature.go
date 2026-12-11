// Package webhook implements engine.Handler for Standard Webhooks v1:
// signing, an SSRF-safe HTTP client, and status-code classification.
package webhook

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Standard Webhooks header names.
const (
	HeaderID        = "webhook-id"
	HeaderTimestamp = "webhook-timestamp"
	HeaderSignature = "webhook-signature"

	secretPrefix = "whsec_"
	// DefaultTolerance is how far webhook-timestamp may drift from the receiver clock.
	DefaultTolerance = 5 * time.Minute

	// MaxSignatureHeader bounds parser work and allocation.
	MaxSignatureHeader = 4096
	// MaxSignatures bounds the rotation list accepted by a verifier.
	MaxSignatures = 16
)

// Verification errors.
var (
	ErrMissingHeaders   = errors.New("webhook: missing webhook-id, webhook-timestamp or webhook-signature")
	ErrBadTimestamp     = errors.New("webhook: invalid webhook-timestamp")
	ErrTimestampSkew    = errors.New("webhook: timestamp outside tolerance")
	ErrNoMatchingSecret = errors.New("webhook: no signature matched")
)

// NewSecret returns a fresh "whsec_<base64>" secret (24 random bytes).
func NewSecret() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return secretPrefix + base64.StdEncoding.EncodeToString(b), nil
}

// ParseSecret decodes "whsec_<base64>" (the prefix is optional) into key bytes.
func ParseSecret(s string) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, secretPrefix))
	if err != nil || len(b) == 0 {
		return nil, errors.New("webhook: secret must be whsec_<base64>")
	}
	return b, nil
}

// Sign returns "v1,<base64 HMAC-SHA256(key, id.timestamp.body)>".
func Sign(key []byte, msgID string, ts time.Time, body []byte) string {
	return "v1," + base64.StdEncoding.EncodeToString(mac(key, msgID, ts.Unix(), body))
}

// SignatureHeader signs with every key (newest first) and joins them with spaces,
// so receivers holding either the old or the new secret verify during rotation.
func SignatureHeader(keys [][]byte, msgID string, ts time.Time, body []byte) string {
	sigs := make([]string, len(keys))
	for i, k := range keys {
		sigs[i] = Sign(k, msgID, ts, body)
	}
	return strings.Join(sigs, " ")
}

func mac(key []byte, msgID string, unix int64, body []byte) []byte {
	h := hmac.New(sha256.New, key)
	_, _ = fmt.Fprintf(h, "%s.%d.", msgID, unix) // hash.Hash.Write never fails
	h.Write(body)
	return h.Sum(nil)
}

// ParseSignatures extracts the decoded v1 signatures from a webhook-signature
// header value. Unknown versions (e.g. v1a asymmetric) and malformed entries are skipped.
func ParseSignatures(header string) [][]byte {
	if len(header) > MaxSignatureHeader {
		return nil
	}
	var out [][]byte
	count := 0
	for part := range strings.FieldsSeq(header) {
		count++
		if count > MaxSignatures {
			return nil
		}
		version, sig, ok := strings.Cut(part, ",")
		if !ok || version != "v1" || len(sig) != base64.StdEncoding.EncodedLen(sha256.Size) {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(sig)
		if err != nil || len(b) != sha256.Size {
			continue
		}
		out = append(out, b)
	}
	return out
}

// Verify checks a request against any of keys. now and tolerance guard replay.
func Verify(keys [][]byte, h http.Header, body []byte, now time.Time, tolerance time.Duration) error {
	id, tsRaw, sigRaw := h.Get(HeaderID), h.Get(HeaderTimestamp), h.Get(HeaderSignature)
	if id == "" || tsRaw == "" || sigRaw == "" {
		return ErrMissingHeaders
	}
	unix, err := strconv.ParseInt(tsRaw, 10, 64)
	if err != nil {
		return ErrBadTimestamp
	}
	if d := now.Sub(time.Unix(unix, 0)); d > tolerance || d < -tolerance {
		return ErrTimestampSkew
	}
	sigs := ParseSignatures(sigRaw)
	for _, k := range keys {
		want := mac(k, id, unix, body)
		for _, s := range sigs {
			if hmac.Equal(s, want) {
				return nil
			}
		}
	}
	return ErrNoMatchingSecret
}
