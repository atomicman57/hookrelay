package engine

import "time"

// SetClock replaces the worker clock, to simulate skew against the database clock.
func SetClock(e *Engine, now func() time.Time) { e.now = now }
