//go:build !linux

package contain

import (
	"os/exec"
	"time"
)

// Box is a contained command. Off Linux, Wrap never returns one.
type Box struct {
	Cap int
	NS  uint64
}

// Wrap fails off Linux.
func Wrap(cmd *exec.Cmd, limit int) (*Box, error) { return nil, ErrNeedsLinux }

// Probe says containment needs Linux.
func Probe() error { return ErrNeedsLinux }

func (b *Box) Release() error                  { return ErrNeedsLinux }
func (b *Box) Close()                          {}
func (b *Box) Wait(onCap func()) (bool, error) { return false, ErrNeedsLinux }
func (b *Box) Tasks() int                      { return 0 }
func (b *Box) Watch(done <-chan struct{}) bool { return false }
func (b *Box) Sweep(timeout time.Duration) int { return 0 }
