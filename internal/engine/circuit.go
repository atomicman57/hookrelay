package engine

import "time"

// Circuit breaker policy (blueprint 4.3). The state lives on the endpoints row so
// every worker sees it; ClaimDeliveries skips endpoints whose circuit is open.
const (
	CircuitThreshold = 5           // consecutive failures before opening
	CircuitBase      = time.Minute // first cooldown
	CircuitMax       = time.Hour   // cooldown cap
)

// Circuit mirrors endpoints.{consecutive_failures, circuit_open_until, first_failure_at}.
type Circuit struct {
	ConsecutiveFailures int
	OpenUntil           time.Time // zero = closed
	FirstFailureAt      time.Time // zero = currently healthy
}

// Open reports whether claims for the endpoint should be skipped at now.
func (c Circuit) Open(now time.Time) bool { return now.Before(c.OpenUntil) }

// FailingFor is how long the endpoint has been failing without a success.
func (c Circuit) FailingFor(now time.Time) time.Duration {
	if c.FirstFailureAt.IsZero() {
		return 0
	}
	return now.Sub(c.FirstFailureAt)
}

// NextCircuit is the pure breaker transition. Success closes and resets. A
// failure while the circuit is closed (or its cooldown has elapsed) increments
// the counter; from the threshold on, each such failure (including a failed
// probe after the cooldown) re-opens with the cooldown doubled: 1m, 2m, 4m ...
// capped at 1h. There is no explicit half-open state: the first delivery claimed
// after OpenUntil is the probe.
//
// A failure that lands while the circuit is still open is ignored: it comes from
// an attempt claimed before the circuit opened, so it is no new evidence. Without
// this, N attempts in flight when a receiver stalls (all timing out together)
// would count as N consecutive failures and push the cooldown straight to the cap.
//
// now must come from the clock that gates claims (Postgres now(), see LockEndpoint),
// so "still open" here means the same thing it meant when the probe was claimed.
func NextCircuit(prev Circuit, outcome Outcome, now time.Time) Circuit {
	if outcome == Succeeded {
		return Circuit{}
	}
	if prev.Open(now) {
		return prev
	}
	next := prev
	next.ConsecutiveFailures++
	if next.FirstFailureAt.IsZero() {
		next.FirstFailureAt = now
	}
	if next.ConsecutiveFailures >= CircuitThreshold {
		next.OpenUntil = now.Add(cooldown(next.ConsecutiveFailures - CircuitThreshold))
	}
	return next
}

func cooldown(n int) time.Duration {
	d := CircuitBase
	for range n {
		d *= 2
		if d >= CircuitMax {
			return CircuitMax
		}
	}
	return d
}
