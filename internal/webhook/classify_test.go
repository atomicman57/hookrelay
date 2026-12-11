package webhook

import (
	"net/http"
	"testing"
	"time"

	"github.com/atomicman57/hookrelay/internal/engine"
)

func TestClassify(t *testing.T) {
	tests := []struct {
		code     int
		want     engine.Outcome
		throttle bool
	}{
		{200, engine.Succeeded, false}, {201, engine.Succeeded, false}, {204, engine.Succeeded, false}, {299, engine.Succeeded, false},
		{301, engine.Retry, false}, {302, engine.Retry, false}, {308, engine.Retry, false},
		{400, engine.Retry, false}, {401, engine.Retry, false}, {404, engine.Retry, false}, {413, engine.Retry, false},
		{410, engine.Permanent, false},
		{429, engine.Retry, true}, {502, engine.Retry, true}, {503, engine.Retry, true}, {504, engine.Retry, true},
		{500, engine.Retry, false}, {501, engine.Retry, false},
		{0, engine.Retry, false}, {100, engine.Retry, false},
	}
	for _, tt := range tests {
		got, throttle := Classify(tt.code)
		if got != tt.want || throttle != tt.throttle {
			t.Errorf("Classify(%d) = %v,%v want %v,%v", tt.code, got, throttle, tt.want, tt.throttle)
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	limit := time.Hour
	tests := []struct {
		in   string
		want time.Duration
	}{
		{"", 0},
		{"0", 0},
		{"-5", 0},
		{"120", 2 * time.Minute},
		{" 30 ", 30 * time.Second},
		{"86400", time.Hour},               // capped
		{"999999999999999999999", 0},       // overflow is malformed
		{"9223372036854775807", time.Hour}, // huge but valid: capped, no overflow
		{now.Add(10 * time.Minute).Format(http.TimeFormat), 10 * time.Minute},
		{now.Add(-time.Minute).Format(http.TimeFormat), 0}, // in the past
		{now.Add(48 * time.Hour).Format(http.TimeFormat), time.Hour},
		{"soon", 0},
	}
	for _, tt := range tests {
		if got := ParseRetryAfter(tt.in, now, limit); got != tt.want {
			t.Errorf("ParseRetryAfter(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
