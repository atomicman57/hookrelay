package engine

import (
	"testing"
	"time"
)

func TestDefaultScheduleMatchesStandardWebhooks(t *testing.T) {
	want := []time.Duration{0, 5 * time.Second, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 5 * time.Hour, 10 * time.Hour, 14 * time.Hour, 20 * time.Hour, 24 * time.Hour}
	if len(DefaultSchedule) != len(want) {
		t.Fatalf("len = %d", len(DefaultSchedule))
	}
	var total time.Duration
	for i := range want {
		if DefaultSchedule[i] != want[i] {
			t.Fatalf("schedule[%d] = %v, want %v", i, DefaultSchedule[i], want[i])
		}
		total += want[i]
	}
	if MaxAttempts(DefaultSchedule) != 10 {
		t.Fatalf("max attempts = %d", MaxAttempts(DefaultSchedule))
	}
	if total < 75*time.Hour || total > 76*time.Hour {
		t.Fatalf("total span = %v, spec says ~75h", total)
	}
}

func TestJitterBounds(t *testing.T) {
	d := 10 * time.Minute
	tests := []struct {
		r    float64
		want time.Duration
	}{{0, 8 * time.Minute}, {0.5, 10 * time.Minute}, {0.999999, 12 * time.Minute}}
	for _, tt := range tests {
		got := Jitter(d, DefaultJitter, tt.r)
		if diff := got - tt.want; diff < -time.Millisecond || diff > time.Millisecond {
			t.Errorf("Jitter(r=%v) = %v, want ~%v", tt.r, got, tt.want)
		}
	}
	if Jitter(0, DefaultJitter, 0.9) != 0 {
		t.Error("zero delay must stay zero")
	}
}

func TestNextRunAt(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	mid := func() float64 { return 0.5 } // no jitter
	tests := []struct {
		name       string
		attempt    int
		retryAfter time.Duration
		wantDelay  time.Duration
		wantOK     bool
	}{
		{"after attempt 1 wait 5s", 1, 0, 5 * time.Second, true},
		{"after attempt 2 wait 5m", 2, 0, 5 * time.Minute, true},
		{"after attempt 9 wait 24h", 9, 0, 24 * time.Hour, true},
		{"attempt 10 exhausts the budget", 10, 0, 0, false},
		{"beyond budget", 11, 0, 0, false},
		{"invalid attempt 0", 0, 0, 0, false},
		{"longer Retry-After wins", 1, 2 * time.Minute, 2 * time.Minute, true},
		{"shorter Retry-After ignored", 3, time.Second, 30 * time.Minute, true},
		{"Retry-After capped", 1, 48 * time.Hour, time.Hour, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := NextRunAt(now, tt.attempt, DefaultSchedule, tt.retryAfter, time.Hour, mid)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if ok && got.Sub(now) != tt.wantDelay {
				t.Fatalf("delay = %v, want %v", got.Sub(now), tt.wantDelay)
			}
		})
	}
}

func TestNextRunAtJitterStaysInBand(t *testing.T) {
	now := time.Now()
	for i := range 1000 {
		next, ok := NextRunAt(now, 2, DefaultSchedule, 0, time.Hour, nil)
		d := next.Sub(now)
		if !ok || d < 4*time.Minute || d > 6*time.Minute {
			t.Fatalf("iteration %d: delay %v outside 5m +-20%%", i, d)
		}
	}
}
