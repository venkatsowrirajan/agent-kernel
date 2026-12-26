package housekeep

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, p string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, make([]byte, n), 0o600); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// shortHome is an AK_HOME short enough that scratch dirs go inside it.
func shortHome(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "akh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeTree(d) })
	return d
}

// A short home keeps scratch inside it; a long one moves it to /tmp, under
// MaxScratch either way. Removal takes read-only trees too.
func TestScratch(t *testing.T) {
	home := shortHome(t)
	d, err := MakeScratch(home, "l1234567")
	if err != nil {
		t.Fatal(err)
	}
	if d != filepath.Join(home, "tmp", "l1234567") || len(d) > MaxScratch {
		t.Fatalf("scratch %s", d)
	}
	if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("scratch mode %v: %v", fi, err)
	}
	write(t, filepath.Join(d, "mod", "x"), 7)
	os.Chmod(filepath.Join(d, "mod"), 0o500)
	if n, err := RemoveScratch(home, "l1234567"); err != nil || n != 7 || exists(d) {
		t.Fatalf("removed %d: %v", n, err)
	}
	if n, err := RemoveScratch(home, "l1234567"); err != nil || n != 0 {
		t.Fatalf("second remove %d: %v", n, err)
	}

	long := filepath.Join(t.TempDir(), strings.Repeat("h", 40))
	ld := ScratchDir(long, "l1234567")
	if !strings.HasPrefix(ld, "/tmp/ak-") || len(ld) > MaxScratch || ScratchDir(long, "l1234567") != ld ||
		ScratchDir(long+"x", "l1234567") == ld {
		t.Fatalf("long home's scratch %s", ld)
	}
	t.Cleanup(func() { os.RemoveAll(ScratchRoot(long)) })
	if _, err := MakeScratch(long, "l1234567"); err != nil {
		t.Fatal(err)
	}
	if _, err := MakeScratch(home, "../x"); err == nil {
		t.Fatal("a lane id with a slash made a scratch dir")
	}
	// A symlink where the scratch dir goes is refused.
	os.MkdirAll(filepath.Join(home, "tmp"), 0o700)
	os.Symlink(t.TempDir(), filepath.Join(home, "tmp", "lsym"))
	if _, err := MakeScratch(home, "lsym"); err == nil {
		t.Fatal("a symlinked scratch dir was taken")
	}
}

func TestFromEnv(t *testing.T) {
	l, err := FromEnv(func(k string) string { return map[string]string{UnmergedEnv: "3"}[k] })
	if err != nil || l.UnmergedDays != 3 {
		t.Fatalf("%+v: %v", l, err)
	}
	if l, err := FromEnv(func(string) string { return "" }); err != nil || l != Defaults {
		t.Fatalf("%+v: %v", l, err)
	}
	l, err = FromEnv(func(k string) string { return map[string]string{UnmergedEnv: "0"}[k] })
	if err == nil || !strings.Contains(err.Error(), UnmergedEnv) || l.UnmergedDays != 7 {
		t.Fatalf("%+v: %v", l, err)
	}
	if _, err := FromEnv(func(k string) string { return map[string]string{UnmergedEnv: "3651"}[k] }); err == nil {
		t.Fatal("a grace over the cap was taken")
	}
	if l, err := FromEnv(func(k string) string { return map[string]string{UnmergedEnv: "3650"}[k] }); err != nil || l.UnmergedDays != 3650 {
		t.Fatalf("%+v: %v", l, err)
	}
	if got := (Limits{}).WithDefaults(); got != Defaults {
		t.Fatalf("%+v", got)
	}
	if l, err := FromEnv(func(k string) string { return map[string]string{EventRetentionEnv: "5"}[k] }); err != nil ||
		l.EventRetentionDays != 5 || l.KeepEvents {
		t.Fatalf("%+v: %v", l, err)
	}
	// 0 turns the prune off rather than taking the default.
	if l, err := FromEnv(func(k string) string { return map[string]string{EventRetentionEnv: "0"}[k] }); err != nil ||
		!l.KeepEvents || !l.WithDefaults().KeepEvents {
		t.Fatalf("%+v: %v", l, err)
	}
	for _, bad := range []string{"-1", "3651", "two"} {
		l, err := FromEnv(func(k string) string { return map[string]string{EventRetentionEnv: bad}[k] })
		if err == nil || !strings.Contains(err.Error(), EventRetentionEnv) || l.EventRetentionDays != 3 || l.KeepEvents {
			t.Fatalf("%s: %+v: %v", bad, l, err)
		}
	}
}

// Only a dir this user owns and no one else can write passes.
func TestOwnDir(t *testing.T) {
	if err := ownDir("/"); err == nil {
		t.Fatal("/ passed as this user's own dir")
	}
	d := t.TempDir()
	os.Chmod(d, 0o700)
	if err := ownDir(d); err != nil {
		t.Fatal(err)
	}
	os.Chmod(d, 0o770)
	if err := ownDir(d); err == nil {
		t.Fatal("a group-writable dir passed")
	}
	os.Chmod(d, 0o700)
}

// A scratch root that is a symlink is refused for removal too, so removal
// can't reach outside the kernel's dirs.
func TestRemoveScratchSymlinkedRoot(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("h", 40))
	root := ScratchRoot(long)
	if !strings.HasPrefix(root, "/tmp/ak-") {
		t.Fatalf("root %s", root)
	}
	victim := t.TempDir()
	write(t, filepath.Join(victim, "l1234567", "precious"), 4)
	os.RemoveAll(root)
	if err := os.Symlink(victim, root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(root) })
	if _, err := MakeScratch(long, "l1234567"); err == nil {
		t.Fatal("made a scratch dir under a symlinked root")
	}
	if _, err := RemoveScratch(long, "l1234567"); err == nil {
		t.Fatal("removal under a symlinked root went ahead")
	}
	if !exists(filepath.Join(victim, "l1234567", "precious")) {
		t.Fatal("removal followed the symlinked root")
	}
}
