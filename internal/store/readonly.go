package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"

	"modernc.org/sqlite"
)

// readOnlyDriver opens OpenReadOnly's connections. mode=ro covers only the
// main database: one ATTACHed by path opens read-write, so every connection
// gets an authorizer that refuses ATTACH. It is a driver of its own so the
// authorizer never reaches the kernel's connections.
const readOnlyDriver = "sqlite-ak-ro"

func init() {
	d := &sqlite.Driver{}
	d.RegisterConnectionHook(func(c sqlite.ExecQuerierContext, _ string) error {
		r, ok := c.(sqlite.AuthorizerRegisterer)
		if !ok {
			return errors.New("the SQLite driver has no authorizer to refuse ATTACH")
		}
		return r.RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, _, _, _, _ string) sqlite.AuthorizerReturnCode {
			if action == sqlite.AuthAttach {
				return sqlite.AuthorizerDeny
			}
			return sqlite.AuthorizerOK
		})
	})
	sql.Register(readOnlyDriver, d)
}

// SQLite result codes OpenReadOnly explains in its own words.
const (
	sqliteCantOpen          = 14
	sqliteReadOnlyDirectory = 1544 // SQLITE_READONLY_DIRECTORY
)

// ErrNoDatabase means there is no ak.db yet: no lane was ever submitted.
var ErrNoDatabase = errors.New("there is no ak.db yet, so there are no lanes to show; submit one and it appears here")

// ErrReadOnlyDir means SQLite can't create ak.db-wal and ak.db-shm beside
// the database, which even a reader of a WAL database needs.
var ErrReadOnlyDir = errors.New("SQLite needs to create ak.db-wal and ak.db-shm beside ak.db, " +
	"and this user can't write that directory; run it as the owner of the ak home")

// SchemaGenError means the database was last opened by an ak of another
// schema generation, so this build can't read it safely.
type SchemaGenError struct {
	Have, Want int // Have is 0 when no ak stamped it
}

func (e *SchemaGenError) Error() string {
	if e.Have > e.Want {
		return fmt.Sprintf("ak.db is from a newer ak (schema generation %d, this ak reads %d); use the newer ak",
			e.Have, e.Want)
	}
	return fmt.Sprintf("ak.db is from an older ak (schema generation %d, this ak reads %d); run `ak status` once to upgrade it",
		e.Have, e.Want)
}

// OpenReadOnly opens the database at path for reading only. It applies no
// schema and adds no columns, and SQLite refuses every write through it,
// even after PRAGMA query_only is turned off, and it refuses ATTACH. The database must be of this
// build's SchemaGen. Errors for a missing database, a directory SQLite can't
// write and another schema generation are ErrNoDatabase, ErrReadOnlyDir and
// a *SchemaGenError.
func OpenReadOnly(path string) (*Store, error) {
	s, err := OpenPeek(path)
	if err != nil {
		return nil, err
	}
	if err := CheckSchemaGen(s.DB); err != nil {
		s.Close()
		return nil, readOnlyErr(path, err)
	}
	return s, nil
}

// OpenPeek is OpenReadOnly for a database of any schema generation. It is
// for the few records every ak since the leader table writes the same way,
// like the leader and meta rows, read by an ak that must not upgrade the
// database under the supervisor that runs it.
func OpenPeek(path string) (*Store, error) {
	db, err := sql.Open(readOnlyDriver, fileURI(path)+"?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, readOnlyErr(path, err)
	}
	return &Store{DB: db}, nil
}

// CheckSchemaGen returns a *SchemaGenError unless the database q reads is of
// this build's SchemaGen. A long-lived reader runs it in each read
// transaction, since a newer ak can upgrade the database under it.
func CheckSchemaGen(q Q) error {
	var have int
	err := q.QueryRow(`SELECT CAST(value AS INTEGER) FROM meta WHERE key = ?`, SchemaGenMeta).Scan(&have)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	if err != nil {
		return err
	}
	if have != SchemaGen {
		return &SchemaGenError{Have: have, Want: SchemaGen}
	}
	return nil
}

func readOnlyErr(path string, err error) error {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return err
	}
	switch code := se.Code(); {
	case code == sqliteReadOnlyDirectory:
		return fmt.Errorf("%w (%v)", ErrReadOnlyDir, err)
	case code&0xff == sqliteCantOpen:
		if _, serr := os.Stat(path); errors.Is(serr, os.ErrNotExist) {
			return ErrNoDatabase
		}
		return fmt.Errorf("can't open %s (%w); run it as the owner of the ak home", path, err)
	}
	return err
}
