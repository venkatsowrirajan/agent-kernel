package contain

import "testing"

// A run never gets more room than the cap asked for: under a hard limit too
// low for Hard(cap), the cap drops to fit, but a cap already below what
// fits stays as it is.
func TestLimits(t *testing.T) {
	const inf = ^uint64(0)
	for _, c := range []struct {
		limit int
		own   uint64
		cap   int
		hard  uint64
	}{
		{4096, inf, 4096, 8192},
		{4096, 60000, 4096, 8192},
		{100, 1000, 100, 1000},
		{100, 1124, 100, 1124},
		{600, 1000, 500, 1000},
		{4096, 3000, 1500, 3000},
		{100000, 150000, 75000, 150000},
	} {
		if cp, hard := limits(c.limit, c.own); cp != c.cap || hard != c.hard {
			t.Errorf("limits(%d, %d) = %d, %d, want %d, %d", c.limit, c.own, cp, hard, c.cap, c.hard)
		}
	}
}
