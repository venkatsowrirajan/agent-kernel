package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
)

// fileURI is path as a SQLite file: URI, with the characters that would end
// or garble its path part escaped. The DSN's own query follows it.
func fileURI(path string) string {
	return "file:" + strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(path)
}

// Backup writes a consistent copy of the database at src to dst with VACUUM
// INTO, while other processes keep using src. It reads src without applying
// or upgrading its schema, so the copy is the database exactly as the ak that
// last opened it left it. dst must not exist; it is created readable by the
// owner only.
func Backup(src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNoDatabase
		}
		return err
	}
	// An empty file is one VACUUM INTO accepts, and this way it gets the
	// mode ak.db has rather than one from the umask.
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	// The plain driver: the read-only one refuses ATTACH, which VACUUM INTO
	// may be authorized as.
	db, err := sql.Open("sqlite", fileURI(src)+"?mode=ro&_pragma=busy_timeout(10000)")
	if err == nil {
		_, err = db.Exec(`VACUUM INTO ?`, dst)
		db.Close()
	}
	if err != nil {
		os.Remove(dst)
		return fmt.Errorf("back up %s: %w", src, err)
	}
	return nil
}
