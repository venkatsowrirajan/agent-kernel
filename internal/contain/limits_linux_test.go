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
		{4096, 1024, 512, 1024},
		{4096, 1025, 512, 1025},
		{4096, 1500, 750, 1500},
		{4096, 2048, 1024, 2048},
		{100, 1025, 100, 1025},
	} {
		if cp, hard := limits(c.limit, c.own); cp != c.cap || hard != c.hard {
			t.Errorf("limits(%d, %d) = %d, %d, want %d, %d", c.limit, c.own, cp, hard, c.cap, c.hard)
		}
	}
}

// A higher hard limit never gives a run a lower cap.
func TestLimitsMonotonic(t *testing.T) {
	prev := 0
	for own := uint64(1); own <= 3*hardRoom; own++ {
		cp, _ := limits(4096, own)
		if cp < prev || cp < 1 || Hard(cp) > int(own) && own >= 2*hardRoom {
			t.Fatalf("limits(4096, %d) = %d, after %d", own, cp, prev)
		}
		prev = cp
	}
}
