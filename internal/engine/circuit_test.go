package engine

import (
	"testing"
	"time"
)

func TestNextCircuit(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		prev     Circuit
		outcome  Outcome
		wantFail int
		wantOpen time.Duration // 0 = closed
	}{
		{"success on healthy stays closed", Circuit{}, Succeeded, 0, 0},
		{"first failure counts, stays closed", Circuit{}, Retry, 1, 0},
		{"fourth failure still closed", Circuit{ConsecutiveFailures: 3, FirstFailureAt: t0}, Retry, 4, 0},
		{"fifth failure opens for 1m", Circuit{ConsecutiveFailures: 4, FirstFailureAt: t0}, Retry, 5, time.Minute},
		{"failed probe doubles to 2m", Circuit{ConsecutiveFailures: 5, FirstFailureAt: t0}, Retry, 6, 2 * time.Minute},
		{"then 4m", Circuit{ConsecutiveFailures: 6, FirstFailureAt: t0}, Permanent, 7, 4 * time.Minute},
		{"capped at 1h", Circuit{ConsecutiveFailures: 40, FirstFailureAt: t0}, Retry, 41, time.Hour},
		{"successful probe resets", Circuit{ConsecutiveFailures: 9, FirstFailureAt: t0, OpenUntil: t0}, Succeeded, 0, 0},
	}
	now := t0.Add(time.Hour)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NextCircuit(tt.prev, tt.outcome, now)
			if got.ConsecutiveFailures != tt.wantFail {
				t.Fatalf("failures = %d, want %d", got.ConsecutiveFailures, tt.wantFail)
			}
			if tt.wantOpen == 0 {
				if got.Open(now) {
					t.Fatalf("circuit open until %v, want closed", got.OpenUntil)
				}
				return
			}
			if got.OpenUntil.Sub(now) != tt.wantOpen {
				t.Fatalf("open for %v, want %v", got.OpenUntil.Sub(now), tt.wantOpen)
			}
			if !got.Open(now) || got.Open(got.OpenUntil) {
				t.Fatal("Open() boundary wrong: open before OpenUntil, closed at it")
			}
		})
	}
}

func TestCircuitFailingFor(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	c := NextCircuit(Circuit{}, Retry, t0)
	if c.FirstFailureAt != t0 {
		t.Fatalf("first failure = %v", c.FirstFailureAt)
	}
	c = NextCircuit(c, Retry, t0.Add(48*time.Hour))
	if c.FirstFailureAt != t0 || c.FailingFor(t0.Add(5*24*time.Hour)) != 5*24*time.Hour {
		t.Fatalf("FailingFor wrong: %+v", c)
	}
	if (Circuit{}).FailingFor(t0) != 0 {
		t.Fatal("healthy endpoint is not failing")
	}
}

func TestOutcomeString(t *testing.T) {
	for o, want := range map[Outcome]string{Succeeded: "succeeded", Retry: "retry", Permanent: "permanent", 0: "unknown"} {
		if o.String() != want {
			t.Errorf("%d.String() = %q", o, o.String())
		}
	}
}
