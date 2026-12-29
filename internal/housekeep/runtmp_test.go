package housekeep

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// shortCache points the user's cache dir at a fresh dir short enough for
// run tmp dirs to go in it.
func shortCache(t *testing.T) string {
	t.Helper()
	return setCache(t, shortHome(t))
}

// setCache points os.UserCacheDir under dir and returns it. On macOS that
// is $HOME/Library/Caches, which ignores XDG_CACHE_HOME.
func setCache(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS == "darwin" {
		t.Setenv("HOME", dir)
		return filepath.Join(dir, "Library", "Caches")
	}
	t.Setenv("XDG_CACHE_HOME", dir)
	return dir
}

// A run's tmp dir is a fresh private dir in the user's cache dir, recorded in
// the run dir, and removal takes it and the record.
func TestRunTmp(t *testing.T) {
	c := shortCache(t)
	run := filepath.Join(t.TempDir(), "runs", "l1", "1")
	d, err := MakeRunTmp(run)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(d) != c || !strings.HasPrefix(filepath.Base(d), runTmpPrefix) {
		t.Fatalf("tmp dir %s, want one in %s", d, c)
	}
	if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("tmp dir %s: %v %v", d, fi.Mode(), err)
	}
	if d2, err := MakeRunTmp(filepath.Join(filepath.Dir(run), "2")); err != nil || d2 == d {
		t.Fatalf("second run got %s: %v", d2, err)
	} else {
		t.Cleanup(func() { removeTree(d2) })
	}
	if b, err := os.ReadFile(filepath.Join(run, RunTmp)); err != nil || string(b) != d+"\n" {
		t.Fatalf("record %q: %v", b, err)
	}
	write(t, filepath.Join(d, "go-build1", "x"), 5)
	os.Chmod(filepath.Join(d, "go-build1"), 0o500)
	if n, err := RemoveRunTmp(run); err != nil || n != 5 || exists(d) || exists(filepath.Join(run, RunTmp)) {
		t.Fatalf("removed %d: %v; dir left %v", n, err, exists(d))
	}
	if n, err := RemoveRunTmp(run); err != nil || n != 0 {
		t.Fatalf("second removal %d: %v", n, err)
	}
}

// A cache dir too long for sockets under it moves run tmp dirs to /tmp.
func TestRunTmpLongCache(t *testing.T) {
	setCache(t, filepath.Join(shortHome(t), strings.Repeat("c", MaxScratch)))
	run := t.TempDir()
	d, err := MakeRunTmp(run)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeTree(d) })
	if filepath.Dir(d) != "/tmp" {
		t.Fatalf("tmp dir %s, want one in /tmp", d)
	}
	if _, err := RemoveRunTmp(run); err != nil || exists(d) {
		t.Fatalf("%v; dir left %v", err, exists(d))
	}
}

// A record that names anything but a run tmp dir removes nothing.
func TestRemoveRunTmpRefuses(t *testing.T) {
	c := shortCache(t)
	victim := filepath.Join(c, "precious")
	write(t, filepath.Join(victim, "f"), 1)
	other := filepath.Join(c, runTmpPrefix+"other")
	write(t, filepath.Join(other, "f"), 1)
	os.Chmod(other, 0o770)
	// Run tmp dirs in every way but where they are.
	nested := filepath.Join(c, "sub", runTmpPrefix+"x")
	outside := filepath.Join(t.TempDir(), runTmpPrefix+"y")
	for _, d := range []string{nested, outside} {
		write(t, filepath.Join(d, "f"), 1)
		os.Chmod(d, 0o700)
	}
	// A run tmp dir's name, in the right place, that links to another dir.
	target := t.TempDir()
	write(t, filepath.Join(target, "f"), 1)
	link := filepath.Join(c, runTmpPrefix+"link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for _, rec := range []string{"", "\n", c, victim, "precious", filepath.Join(other, "..", "precious"),
		filepath.Join(c, runTmpPrefix+"x", "..", "precious"), other, nested, outside, link, "/", "/tmp"} {
		run := t.TempDir()
		write(t, filepath.Join(run, RunTmp), 0)
		os.WriteFile(filepath.Join(run, RunTmp), []byte(rec), 0o600)
		if _, err := RemoveRunTmp(run); err == nil {
			t.Errorf("record %q: no error", rec)
		}
	}
	if !exists(filepath.Join(victim, "f")) || !exists(filepath.Join(other, "f")) ||
		!exists(filepath.Join(nested, "f")) || !exists(filepath.Join(outside, "f")) ||
		!exists(filepath.Join(target, "f")) || !exists(link) {
		t.Fatal("removal reached a dir the kernel didn't make")
	}
}
