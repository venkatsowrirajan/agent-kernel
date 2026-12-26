package housekeep

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// RunTmp is the file in a run dir that names the run's TMPDIR, so the kernel
// can remove that dir when the run ends, or after a crash.
const RunTmp = "run.tmp"

const runTmpPrefix = "ak-run-"

// runTmpBases are the dirs a run's TMPDIR can go in, in order: the user's
// cache dir when it is short enough for the sockets tests make there, then
// /tmp, as the lane checks fall back. Not the kernel home, since
// testenv.NewHome refuses a test home inside ~/.agent-kernel, so tests a
// worker runs there would fail.
func runTmpBases() []string {
	var bases []string
	if c, err := os.UserCacheDir(); err == nil && filepath.IsAbs(c) && len(filepath.Clean(c)) <= MaxScratch {
		bases = append(bases, filepath.Clean(c))
	}
	return append(bases, "/tmp")
}

// MakeRunTmp makes a fresh private dir for the run in runDir, to be its
// TMPDIR and GOTMPDIR, and records it in runDir's RunTmp file.
func MakeRunTmp(runDir string) (string, error) {
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return "", err
	}
	var err error
	for _, base := range runTmpBases() {
		if err = os.MkdirAll(base, 0o700); err != nil {
			continue
		}
		var d string
		if d, err = os.MkdirTemp(base, runTmpPrefix); err != nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(runDir, RunTmp), []byte(d+"\n"), 0o600); err != nil {
			removeTree(d)
			return "", err
		}
		return d, nil
	}
	return "", err
}

// RemoveRunTmp removes the TMPDIR recorded in runDir, then the record, and
// returns the dir's size in bytes. No record is no error. It removes only a
// dir named as MakeRunTmp names them, directly in a dir it makes them in,
// that only this user can write, so a bad record can't reach anything else.
// The worker can write its run dir, though, so a record it rewrites can
// still name another run's tmp dir. A refused record is dropped, and the dir
// it once named stays.
func RemoveRunTmp(runDir string) (int64, error) {
	rec := filepath.Join(runDir, RunTmp)
	b, err := os.ReadFile(rec)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	d := strings.TrimSpace(string(b))
	if !filepath.IsAbs(d) || d != filepath.Clean(d) || !strings.HasPrefix(filepath.Base(d), runTmpPrefix) ||
		!slices.Contains(runTmpBases(), filepath.Dir(d)) {
		os.Remove(rec)
		return 0, fmt.Errorf("%s names %q, which is not a run's tmp dir", rec, d)
	}
	var n int64
	if _, err := os.Lstat(d); err == nil {
		if err := ownDir(d); err != nil {
			os.Remove(rec)
			return 0, err
		}
		n = Size(d)
		if err := removeTree(d); err != nil {
			return n, err
		}
	} else if !os.IsNotExist(err) {
		return 0, err
	}
	return n, os.Remove(rec)
}
