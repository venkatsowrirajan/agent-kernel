package supervisor

import "syscall"

// diskFree is the space an unprivileged user can still write on the
// filesystem holding dir, or -1 if it can't be read.
func diskFree(dir string) int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return -1
	}
	return int64(st.Bavail) * st.Bsize
}
