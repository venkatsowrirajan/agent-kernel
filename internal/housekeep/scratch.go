package housekeep

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// MaxScratch is the longest scratch path a lane gets. Tests a worker runs
// make sockets under TMPDIR, and sun_path holds only 108 bytes. It matches
// the lane checks' own limit for their TMPDIR.
const MaxScratch = 40

// maxID is the lane id length ScratchRoot leaves room for: a plain lane's
// l and 7 more. A review's or judge's id adds -rN or -jN, so its dir can
// pass MaxScratch by a few bytes, still far inside sun_path.
const maxID = 8

// ScratchRoot is where an AK_HOME keeps its lanes' scratch dirs:
// AK_HOME/tmp, or /tmp/ak-<hash of AK_HOME> when a lane's dir under
// AK_HOME/tmp could be longer than MaxScratch.
func ScratchRoot(home string) string {
	if d := filepath.Join(home, "tmp"); len(d)+1+maxID <= MaxScratch {
		return d
	}
	sum := sha256.Sum256([]byte(filepath.Clean(home)))
	return filepath.Join("/tmp", "ak-"+hex.EncodeToString(sum[:4]))
}

// ScratchDir is lane id's scratch dir. Workers get it as TMPDIR and
// GOTMPDIR, and it goes with the lane's worktree.
func ScratchDir(home, id string) string { return filepath.Join(ScratchRoot(home), id) }

// MakeScratch makes lane id's scratch dir, private to this user, and returns
// it. A dir on its path that another user owns, or that isn't a dir, is
// refused.
func MakeScratch(home, id string) (string, error) {
	if !plainName(id) {
		return "", fmt.Errorf("lane id %q can't name a scratch dir", id)
	}
	root := ScratchRoot(home)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	if err := ownDir(root); err != nil {
		return "", err
	}
	d := filepath.Join(root, id)
	if err := os.Mkdir(d, 0o700); err != nil && !os.IsExist(err) {
		return "", err
	}
	if err := ownDir(d); err != nil {
		return "", err
	}
	return d, os.Chmod(d, 0o700)
}

// ownDir refuses p unless it is a dir, not a symlink, that this user owns
// and no one else can write.
func ownDir(p string) error {
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || !ok || int(st.Uid) != os.Getuid() || fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is not a dir only this user can write", p)
	}
	return nil
}

// RemoveScratch removes lane id's scratch dir and returns its size in bytes.
// A dir already gone is no error.
func RemoveScratch(home, id string) (int64, error) {
	if !plainName(id) {
		return 0, nil
	}
	root := ScratchRoot(home)
	if _, err := os.Lstat(root); os.IsNotExist(err) {
		return 0, nil
	}
	// A root that isn't the user's own private dir, a symlink say, could
	// point removal outside the kernel's dirs.
	if err := ownDir(root); err != nil {
		return 0, err
	}
	d := filepath.Join(root, id)
	fi, err := os.Lstat(d)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !fi.IsDir() {
		return 0, fmt.Errorf("%s is not a dir", d)
	}
	n := Size(d)
	return n, removeTree(d)
}

// plainName is a name that is one path element of its own.
func plainName(s string) bool {
	return s != "" && s != "." && s != ".." && filepath.Base(s) == s
}

// Size is the bytes of the files under p, not following symlinks.
func Size(p string) int64 {
	var n int64
	filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.Mode().IsRegular() {
			n += fi.Size()
		}
		return nil
	})
	return n
}

// removeTree removes p, making its dirs writable first if a plain remove
// fails, as it does on a Go module cache a test made read-only.
func removeTree(p string) error {
	if os.RemoveAll(p) == nil {
		return nil
	}
	filepath.WalkDir(p, func(q string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(q, 0o700)
		}
		return nil
	})
	return os.RemoveAll(p)
}

// HumanBytes is n in the largest unit that keeps it at least 1.
func HumanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%c", float64(n)/float64(div), "KMGTPE"[exp])
}
