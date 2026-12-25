//go:build !linux

package supervisor

// diskFree is unknown off Linux, so the gate skips the disk check there.
func diskFree(string) int64 { return -1 }
