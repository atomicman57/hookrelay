package engine

import (
	"math/rand/v2"
	"time"
)

// DefaultSchedule is the Standard Webhooks example schedule (blueprint 4.2):
// entry i is the delay before attempt i+1, so 10 entries = 10 attempts, then dead (~3 days).
var DefaultSchedule = []time.Duration{
	0, 5 * time.Second, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour,
	5 * time.Hour, 10 * time.Hour, 14 * time.Hour, 20 * time.Hour, 24 * time.Hour,
}

// DefaultJitter is the +-20% spread applied to every scheduled delay.
const DefaultJitter = 0.20

// Jitter spreads d by +-frac using r in [0,1): r=0 gives d*(1-frac), r->1 gives d*(1+frac).
func Jitter(d time.Duration, frac, r float64) time.Duration {
	if d <= 0 || frac <= 0 {
		return d
	}
	return time.Duration(float64(d) * (1 + frac*(2*r-1)))
}

// NextRunAt decides what happens after attempt number `attempt` (1-based) failed
// with a retryable outcome. ok=false means the budget is exhausted: the delivery
// goes dead. retryAfter (from the receiver) is honoured when longer than the
// scheduled delay, but never beyond retryAfterCap. rnd may be nil (math/rand/v2).
func NextRunAt(now time.Time, attempt int, schedule []time.Duration, retryAfter, retryAfterCap time.Duration, rnd func() float64) (next time.Time, ok bool) {
	if attempt < 1 || attempt >= len(schedule) {
		return time.Time{}, false
	}
	if rnd == nil {
		rnd = rand.Float64
	}
	delay := Jitter(schedule[attempt], DefaultJitter, rnd())
	if retryAfter > 0 {
		delay = max(delay, min(retryAfter, retryAfterCap))
	}
	return now.Add(delay), true
}

// MaxAttempts is the attempt budget implied by a schedule.
func MaxAttempts(schedule []time.Duration) int { return len(schedule) }
