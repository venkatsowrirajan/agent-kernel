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
