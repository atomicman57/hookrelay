package webhook

import (
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/atomicman57/hookrelay/internal/engine"
)

func TestSignatureParserBounds(t *testing.T) {
	for _, header := range []string{strings.Repeat(" ", MaxSignatureHeader+1), strings.Repeat(vecWant+" ", MaxSignatures+1), "v1," + strings.Repeat("A", MaxSignatureHeader)} {
		if got := ParseSignatures(header); len(got) != 0 {
			t.Fatalf("accepted excessive header: %d signatures", len(got))
		}
	}
	if got := ParseSignatures(strings.Repeat(vecWant+" ", MaxSignatures)); len(got) != MaxSignatures {
		t.Fatalf("rotation boundary: %d", len(got))
	}
}

func TestBlockedSpecialRanges(t *testing.T) {
	for _, raw := range []string{
		"fec0::1", "4000::1", "2001:20::1", "3fff::1",
		"192.0.2.1", "198.51.100.1", "203.0.113.1", "198.18.0.1", "198.19.255.255", "192.0.0.1", "192.88.99.1",
		"240.0.0.1", "100.100.100.200", "fd00:ec2::254", "2001:db8::1", "100::1", "::192.168.1.1",
		"64:ff9b::a00:1", "64:ff9b:1::a00:1", "2002:a00:1::1", "2001:0:1:2:3:4:5:6", "fe80::1%en0",
		"::ffff:192.0.2.1", "::ffff:198.18.0.1", "::ffff:100.100.100.200", "::ffff:0.0.0.0",
		"::ffff:224.0.0.1", "::ffff:240.0.0.1",
	} {
		for _, dev := range []bool{false, true} {
			if !Blocked(netip.MustParseAddr(raw), dev) {
				t.Errorf("allowed %s dev=%v", raw, dev)
			}
		}
	}
	for _, raw := range []string{"::ffff:10.0.0.1", "::ffff:172.16.0.1", "::ffff:192.168.0.1", "::ffff:100.64.0.1", "fc00::1", "fdff::1"} {
		if !Blocked(netip.MustParseAddr(raw), false) {
			t.Errorf("allowed private %s", raw)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type countedBody struct{ read, closed int }

func (b *countedBody) Read(p []byte) (int, error) {
	b.read += len(p)
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}
func (b *countedBody) Close() error { b.closed++; return nil }

func TestSenderBoundsDrainAndCloses(t *testing.T) {
	b := &countedBody{}
	s := NewSender(Options{})
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: b}, nil
	})
	res := s.Handle(t.Context(), delivery("https://example.com/hook", []byte("secret")))
	var status *StatusError
	if !errors.As(res.Err, &status) || len(status.Snippet) != SnippetLimit || b.read != 5*SnippetLimit || b.closed != 1 {
		t.Fatalf("result=%v read=%d closed=%d", res.Err, b.read, b.closed)
	}
}

func TestSenderRejectsUserinfoAndRedactsEcho(t *testing.T) {
	s := NewSender(Options{})
	res := s.Handle(t.Context(), delivery("https://user:password@example.com", []byte("key")))
	if res.Outcome != engine.Permanent || strings.Contains(res.Err.Error(), "password") {
		t.Fatalf("userinfo: %v", res.Err)
	}
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(r.Header.Get(HeaderSignature) + " raw-key"))}, nil
	})
	res = s.Handle(t.Context(), delivery("https://example.com", []byte("raw-key")))
	var status *StatusError
	if !errors.As(res.Err, &status) || strings.Contains(status.Snippet, "v1,") || strings.Contains(status.Snippet, "raw-key") {
		t.Fatalf("echo leaked: %v", res.Err)
	}
}

func TestSenderRequiresSigningKeysAndCapsTimeout(t *testing.T) {
	s := NewSender(Options{Timeout: time.Minute})
	if s.client.Timeout != 15*time.Second {
		t.Fatalf("timeout=%s", s.client.Timeout)
	}
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("unsigned request sent")
		return nil, errors.New("unexpected request")
	})
	for _, keys := range [][][]byte{nil, {{}}, make([][]byte, MaxSignatures+1)} {
		d := delivery("https://example.com", nil)
		d.Secrets = keys
		if res := s.Handle(t.Context(), d); res.Outcome != engine.Permanent || res.Err == nil {
			t.Errorf("keys accepted: %v", res)
		}
	}
}

func TestEnvironmentProxyCannotBypassDialCheck(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	res := NewSender(Options{}).Handle(t.Context(), delivery("https://203.0.113.1/hook", []byte("key")))
	if !errors.Is(res.Err, ErrBlockedAddress) {
		t.Fatalf("expected dial policy despite env proxy: %v", res.Err)
	}
}
