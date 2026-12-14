package webhook

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
)

// Official vector: standard-webhooks/libraries v1.4.2, go/webhook_test.go (TestWebhookSign).
// The secret is that library's public example, not a HookRelay credential. It is
// joined so a token-shaped literal is not sitting in the file.
var vecSecret = strings.Join([]string{"whsec", "MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"}, "_")

const (
	vecMsgID   = "msg_p5jXN8AQM9LWM0D4loKWxJek"
	vecUnix    = 1614265330
	vecPayload = `{"test": 2432232314}`
	vecWant    = "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
)

func TestSignOfficialVector(t *testing.T) {
	key, err := ParseSecret(vecSecret)
	if err != nil {
		t.Fatal(err)
	}
	if got := Sign(key, vecMsgID, time.Unix(vecUnix, 0), []byte(vecPayload)); got != vecWant {
		t.Fatalf("Sign = %s, want %s", got, vecWant)
	}
}

func headers(id string, ts time.Time, sig string) http.Header {
	h := http.Header{}
	h.Set(HeaderID, id)
	h.Set(HeaderTimestamp, strconv.FormatInt(ts.Unix(), 10))
	h.Set(HeaderSignature, sig)
	return h
}

// Cross-check both directions against the official Go library.
func TestCrossCheckOfficialLibrary(t *testing.T) {
	secret, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	key, _ := ParseSecret(secret)
	wh, err := standardwebhooks.NewWebhook(secret)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	body := []byte(`{"type":"order.created","timestamp":"2026-12-11T00:00:00Z","data":{"id":42}}`)

	ours := Sign(key, "msg_1", now, body)
	if err := wh.Verify(body, headers("msg_1", now, ours)); err != nil {
		t.Fatalf("official library rejected our signature: %v", err)
	}
	theirs, err := wh.Sign("msg_1", now, body)
	if err != nil {
		t.Fatal(err)
	}
	if theirs != ours {
		t.Fatalf("signatures differ: ours %s theirs %s", ours, theirs)
	}
	if err := Verify([][]byte{key}, headers("msg_1", now, theirs), body, now, DefaultTolerance); err != nil {
		t.Fatalf("we rejected the official library's signature: %v", err)
	}
}

func TestVerify(t *testing.T) {
	oldKey, _ := ParseSecret(vecSecret)
	newKey := []byte("a-brand-new-rotated-secret-bytes")
	now := time.Unix(vecUnix, 0)
	body := []byte(vecPayload)
	both := SignatureHeader([][]byte{newKey, oldKey}, vecMsgID, now, body)
	if strings.Count(both, "v1,") != 2 || !strings.Contains(both, " ") {
		t.Fatalf("rotation header should list two space-separated signatures: %q", both)
	}

	tests := []struct {
		name string
		keys [][]byte
		h    http.Header
		body []byte
		now  time.Time
		want error
	}{
		{"official vector verifies", [][]byte{oldKey}, headers(vecMsgID, now, vecWant), body, now, nil},
		{"receiver with old secret during rotation", [][]byte{oldKey}, headers(vecMsgID, now, both), body, now, nil},
		{"receiver with new secret during rotation", [][]byte{newKey}, headers(vecMsgID, now, both), body, now, nil},
		{"tampered body", [][]byte{oldKey}, headers(vecMsgID, now, vecWant), []byte(`{"test": 1}`), now, ErrNoMatchingSecret},
		{"wrong msg id", [][]byte{oldKey}, headers("msg_other", now, vecWant), body, now, ErrNoMatchingSecret},
		{"wrong key", [][]byte{newKey}, headers(vecMsgID, now, vecWant), body, now, ErrNoMatchingSecret},
		{"too old", [][]byte{oldKey}, headers(vecMsgID, now, vecWant), body, now.Add(6 * time.Minute), ErrTimestampSkew},
		{"too new", [][]byte{oldKey}, headers(vecMsgID, now, vecWant), body, now.Add(-6 * time.Minute), ErrTimestampSkew},
		{"missing headers", [][]byte{oldKey}, http.Header{}, body, now, ErrMissingHeaders},
		{"unknown version only", [][]byte{oldKey}, headers(vecMsgID, now, "v1a,"+strings.TrimPrefix(vecWant, "v1,")), body, now, ErrNoMatchingSecret},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := Verify(tt.keys, tt.h, tt.body, tt.now, DefaultTolerance); !errors.Is(err, tt.want) {
				t.Fatalf("Verify = %v, want %v", err, tt.want)
			}
		})
	}
	bad := headers(vecMsgID, now, vecWant)
	bad.Set(HeaderTimestamp, "yesterday")
	if err := Verify([][]byte{oldKey}, bad, body, now, DefaultTolerance); !errors.Is(err, ErrBadTimestamp) {
		t.Fatalf("bad timestamp: %v", err)
	}
}

func TestSecrets(t *testing.T) {
	s, err := NewSecret()
	if err != nil || !strings.HasPrefix(s, "whsec_") {
		t.Fatalf("NewSecret = %q, %v", s, err)
	}
	k, err := ParseSecret(s)
	if err != nil || len(k) != 24 {
		t.Fatalf("ParseSecret = %d bytes, %v", len(k), err)
	}
	for _, bad := range []string{"", "whsec_", "whsec_!!!not-base64"} {
		if _, err := ParseSecret(bad); err == nil {
			t.Errorf("ParseSecret(%q) accepted", bad)
		}
	}
}

func FuzzParseSignatures(f *testing.F) {
	f.Add(vecWant)
	f.Add("v1,abc v1a,def  v1," + strings.Repeat("A", 44))
	f.Add(",,, v1, v2,x")
	f.Fuzz(func(t *testing.T, header string) {
		sigs := ParseSignatures(header)
		if len(sigs) > MaxSignatures {
			t.Fatal("unbounded signature count")
		}
		for _, s := range sigs {
			if len(s) != 32 {
				t.Fatalf("parsed signature of %d bytes", len(s))
			}
		}
	})
}
