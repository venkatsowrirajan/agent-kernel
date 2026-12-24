package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestBackup(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "ak.db")
	s, err := Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := SetMeta(s.DB, "probe", "kept"); err != nil {
		t.Fatal(err)
	}
	// Taken while the store is open, as it is under a running supervisor.
	dst := filepath.Join(dir, "ak.db.pre-update-1")
	if err := Backup(src, dst); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dst); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup file: %v, %v; want mode 0600", fi, err)
	}
	b, err := OpenReadOnly(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if v, ok, err := MetaValue(b.DB, "probe"); err != nil || !ok || v != "kept" {
		t.Fatalf("backup's probe: %q %v %v", v, ok, err)
	}

	if err := Backup(src, dst); !errors.Is(err, os.ErrExist) {
		t.Fatalf("backup over an existing file: %v, want ErrExist", err)
	}
	if err := Backup(filepath.Join(dir, "none.db"), filepath.Join(dir, "x")); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("backup of no database: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "x")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a failed backup left a file behind")
	}
}

// TestBackupOddPath: a home whose path has characters a file: URI gives
// meaning to (?, # and %) still backs up, and the read-only open finds it.
func TestBackupOddPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a?b#c%20d")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Made at a plain path and copied in: Open builds its DSN by hand.
	plain := filepath.Join(t.TempDir(), "ak.db")
	s, err := Open(plain)
	if err != nil {
		t.Fatal(err)
	}
	if err := SetMeta(s.DB, "probe", "odd"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	b, err := os.ReadFile(plain)
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "ak.db")
	if err := os.WriteFile(src, b, 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "copy?#%.db")
	if err := Backup(src, dst); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{src, dst} {
		r, err := OpenPeek(p)
		if err != nil {
			t.Fatalf("OpenPeek %s: %v", p, err)
		}
		v, ok, err := MetaValue(r.DB, "probe")
		r.Close()
		if err != nil || !ok || v != "odd" {
			t.Fatalf("%s probe: %q %v %v", p, v, ok, err)
		}
	}
}
