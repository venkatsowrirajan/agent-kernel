package proc

import (
	"os"
	"strconv"
	"syscall"
)

// nsGetParent is ioctl_ns(2)'s NS_GET_PARENT: _IO(0xb7, 0x2).
const nsGetParent = 0xb702

// UserNS is the inode of the user namespace pid runs in, or 0 if it can't
// be read. pid 0 means this process.
func UserNS(pid int) uint64 {
	p := "self"
	if pid > 0 {
		p = strconv.Itoa(pid)
	}
	var st syscall.Stat_t
	if syscall.Stat("/proc/"+p+"/ns/user", &st) != nil {
		return 0
	}
	return st.Ino
}

// inUserNS reports whether the process at dir runs in the user namespace ns
// or in one nested under it. A process can't leave its user namespace, so
// everything a run started in its own namespace is found, setsid'd and
// orphaned or not.
func inUserNS(dir string, ns, self uint64) bool {
	fd, err := syscall.Open(dir+"/ns/user", syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	for {
		var st syscall.Stat_t
		if syscall.Fstat(fd, &st) != nil || st.Ino == self || st.Ino == ns {
			syscall.Close(fd)
			return st.Ino == ns && ns != 0
		}
		// A nested namespace's parent chain leads to ns, or to this
		// process's own namespace, past which ioctl refuses.
		r, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), nsGetParent, 0)
		syscall.Close(fd)
		if errno != 0 {
			return false
		}
		fd = int(r)
	}
}

// InUserNS finds the processes in user namespace ns or nested under it.
// ns 0, or this process's own namespace, finds nothing.
func InUserNS(ns uint64) []P {
	self := UserNS(0)
	if ns == 0 || ns == self {
		return nil
	}
	return scan(func(dir string) bool { return inUserNS(dir, ns, self) })
}

// Tasks counts the tasks (threads included) of the processes in user
// namespace ns or nested under it: what RLIMIT_NPROC counts there.
func Tasks(ns uint64) int {
	n := 0
	for _, p := range InUserNS(ns) {
		ents, err := os.ReadDir("/proc/" + strconv.Itoa(p.PID) + "/task")
		if err == nil {
			n += len(ents)
		}
	}
	return n
}

// WithEnvNS is WithEnv plus every process in a user namespace, other than
// this process's own, where one of those processes runs. A run contained in
// a namespace of its own is found whole, even the processes that cleared
// their environment.
func WithEnvNS(key string, vals ...string) []P {
	tagged := WithEnv(key, vals...)
	self := UserNS(0)
	seen := map[uint64]bool{}
	var spaces []uint64
	for _, p := range tagged {
		if ns := UserNS(p.PID); ns != 0 && ns != self && !seen[ns] {
			seen[ns] = true
			spaces = append(spaces, ns)
		}
	}
	if len(spaces) == 0 {
		return tagged
	}
	hasEnv := envMatcher(key, vals)
	return scan(func(dir string) bool {
		for _, ns := range spaces {
			if inUserNS(dir, ns, self) {
				return true
			}
		}
		return hasEnv(dir)
	})
}
