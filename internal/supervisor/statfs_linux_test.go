package supervisor

import (
	"syscall"
	"testing"
)

// Free space is what an unprivileged user can still write, not the blocks
// root keeps back.
func TestFreeBytes(t *testing.T) {
	st := syscall.Statfs_t{Bavail: 3, Bfree: 5}
	st.Bsize = 4096
	if got := freeBytes(&st); got != 3*4096 {
		t.Fatalf("free %d, want %d", got, 3*4096)
	}
}
