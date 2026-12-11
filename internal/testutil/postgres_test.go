package testutil

import "testing"

// Without Docker (or HOOKRELAY_TEST_DSN) DB tests must skip, not fail.
// This package has no TestMain, so adminDSN is empty here: exactly the no-Docker state.
func TestNewPoolSkipsWithoutDatabase(t *testing.T) {
	oldReason := skipReason
	skipReason = "Postgres unavailable (simulated)"
	t.Cleanup(func() { skipReason = oldReason })

	for name, open := range map[string]func(testing.TB){
		"NewPool":      func(tb testing.TB) { NewPool(tb) },
		"NewEmptyPool": func(tb testing.TB) { NewEmptyPool(tb) },
		"NewDSN":       func(tb testing.TB) { NewDSN(tb) },
	} {
		var skipped bool
		t.Run(name, func(t *testing.T) {
			defer func() { skipped = t.Skipped() }()
			open(t)
			t.Error("returned without a database instead of skipping")
		})
		if !skipped {
			t.Fatalf("%s did not skip", name)
		}
	}
	if ok, reason := Available(); ok || reason != "Postgres unavailable (simulated)" {
		t.Fatalf("Available() = %v, %q", ok, reason)
	}
}
