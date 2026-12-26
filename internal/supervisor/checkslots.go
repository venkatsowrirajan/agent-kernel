package supervisor

import (
	"slices"
	"sync"
)

// DefaultMaxChecks is how many lanes' checks run at once when nothing sets
// the cap. Each more running at once slows them all down: a check took 7m
// alone, 18m beside 3 others and 38m beside 4.
const DefaultMaxChecks = 3

// checkSlots lets at most n lanes' checks run at once, handing out slots
// first come, first served.
type checkSlots struct {
	mu    sync.Mutex
	free  int
	queue []*slotTicket
}

// slotTicket is one place in line. ready closes when it holds a slot.
type slotTicket struct{ ready chan struct{} }

func newCheckSlots(n int) *checkSlots { return &checkSlots{free: n} }

// join gets in line, behind everyone already there.
func (s *checkSlots) join() *slotTicket {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := &slotTicket{ready: make(chan struct{})}
	if s.free > 0 && len(s.queue) == 0 {
		s.free--
		close(t.ready)
	} else {
		s.queue = append(s.queue, t)
	}
	return t
}

// leave gives up t's slot to the next in line, or its place in line.
func (s *checkSlots) leave(t *slotTicket) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.queue, t); i >= 0 {
		s.queue = slices.Delete(s.queue, i, i+1)
		return
	}
	if len(s.queue) > 0 {
		next := s.queue[0]
		s.queue = s.queue[1:]
		close(next.ready)
		return
	}
	s.free++
}
