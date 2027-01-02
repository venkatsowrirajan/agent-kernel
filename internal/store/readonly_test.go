package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// schemaHashes records the hash of schema.sql and added at each SchemaGen.
var schemaHashes = map[int]string{
	1:  "6175d2998c34850e973b3b88667eb0e65c60e5bf5eb6cf64ded9c84ae1f0d012",
	2:  "4a236fa30365ed9940e334efab48ff425e339d017a35d6c880dc4c57e3d5ef0e",
	3:  "e8b03bc4bb39221ca488f622d4f8bf359f2af74083e7908f4d4f96922c69787f",
	4:  "0ca61451efe85f22e6d0497c847d84ea699d4e0d7df566243d839896a7d4561f",
	5:  "c5372b0b290adced78503d6ff628a6bd08b20feb547745c940e0bf668d7d8740",
	6:  "60705bfebe5911f748b4fea65e6550ea47eaba8ff4124ebb2ee698e74f858749",
	7:  "f2395ca9d3aa70b43d1d761a51d482317afbdf97a5645c13048e79f365e08d9d",
	8:  "b5fa9feca81f9acf20038dbc3d9fcca0a905df15c626f64b859b30b9b37966f2",
	9:  "adb0f594e970bc9733090adc486bdf548f437843a9c79014b690096910794d31",
	11: "808665bd04487c99b63ba605fe74cd30d239ff738101c9416b5dfc8f5b205e83",
	12: "bfb3336511fc3a329e9419b782db3e8ef203d723b5f25b1e6d8028c7772b63d1",
	13: "50111b0a7f894b95a425ae49a22bda8d26ad1bc7327a094416d8e0e4461cbb96",
	14: "dcf209bc22ebbdc06c1d70752da379f3c96f48327f1fa2f344056ddb5dce1d47",
	15: "2addffa50a82fe9dd98d121b1c75fea7f32a6bed4e025f1fc23754df5fc31522",
	16: "5609c2b33e5442cc37f3f2ed37a96484a4b49e73a40df17290001c3248f10907",
	17: "cc859a1fde4d7723ecb2735988c598b1a7ec4c3e7c46b994f83c972b3dc6d6c1",
	18: "5344f7c8909948e0bf9f281edb35da6918b6cfc65c7a6ba313f7916f7772f677",
	19: "48c042b411e1b2f2b926597566ebbb792f84ee6cc3f8b26af59d88ada4997f93",
	20: "d8b4d99201eb64b11f0028c6ccff9ef7213ffa7fdb241442e67597b152465d70",
	21: "f810689ca1889bc4ebb5e4b8178cea8dd26806f01f3345b6dcd3dd566769eb51",
	22: "897bddcb2b538d36272323ec3da0d3e9334c9de94ae0e246b9f7ae5f99c7d4c2",
	23: "91fcab9a9aa257e2c959571980f660016100187a085a170507bc747fbe675b20",
	24: "ee8f3ff58f6fbf761c9419202a0d13a99c10107141e72ff42e571f7420dc3b09",
	25: "e4a2565c31708bf59bea52c15bd3958567c3d6c2e8b8a6cb3685864724ae4f0f",
	26: "164e3fdf0353b7658121fe7fce45b5065c0cdb2aff7c2c8f60c3ef390face2d0",
	27: "51530df00fd9f81592e07419b352c0f53fb0cf593e3b045202bbba0723a95542",
	28: "d72d5eca0992623fb6da076b54c7f8bea8080f526ef2cc10e6e2cee7e31716bb",
	29: "3b22cb230c6577837cdef45ab81f323e6c17da1d7d313015d28bd2f0f6245cb7",
	30: "0f9abb8bd20aa0b49bc9a400d48d79dca3dbf1952c83a4b4a92820c63af727ba",
	31: "2adac8869d3141868f2d740687e49c11f784cc58c55bb1a4178741696fa4182a",
	32: "64fbdd3c63974c179106d36974b9469d5cd9bead3fe8c2960f250e208a2e71bd",
	33: "b9c0675e11b931660fd0ff9668225c7f51d9e37288021354d1e87cd77e2cc3ab",
	34: "f765af6becc8a0a82459aaad963cb647096ff7b26406fd041e108d5f17d506b5",
}

func TestSchemaGenHash(t *testing.T) {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00", schema)
	for _, c := range added {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00", c.table, c.column, c.def)
	}
	got := fmt.Sprintf("%x", h.Sum(nil))
	if want := schemaHashes[SchemaGen]; got != want {
		t.Fatalf("schema.sql or added changed at SchemaGen %d (hash %s, recorded %q): bump store.SchemaGen "+
			"and record the new hash in schemaHashes", SchemaGen, got, want)
	}
}

// closed makes a database at a fresh path and closes it, which leaves no
// -wal or -shm file.
func closed(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ak.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := InsertEvent(s.DB, 1, NewEvent{Source: "captain", Type: "x", DedupKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{path + "-wal", path + "-shm"} {
		if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s left behind: %v", f, err)
		}
	}
	return path
}

// dumpAll renders every table's rows and the user_version.
func dumpAll(t *testing.T, q Q) string {
	t.Helper()
	var b strings.Builder
	var v int
	if err := q.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&b, "user_version %d\n", v)
	rows, err := q.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		tables = append(tables, n)
	}
	rows.Close()
	for _, tb := range tables {
		rows, err := q.Query(`SELECT * FROM ` + tb)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "%s %v\n", tb, vals)
		}
		rows.Close()
	}
	return b.String()
}

func TestOpenReadOnlyRefusesWrites(t *testing.T) {
	path := closed(t)
	r, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	before := dumpAll(t, r.DB)
	for _, f := range []string{path + "-wal", path + "-shm"} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("reading made no %s: %v", f, err)
		}
	}
	c, err := r.DB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.ExecContext(t.Context(), `INSERT INTO meta (key, value) VALUES ('x', 'y')`); err == nil {
		t.Fatal("insert through the read handle succeeded")
	}
	if _, err := c.ExecContext(t.Context(), `PRAGMA query_only = 0`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`INSERT INTO meta (key, value) VALUES ('x', 'y')`, `DELETE FROM events`,
		`CREATE TABLE t (x)`} {
		if _, err := c.ExecContext(t.Context(), q); err == nil {
			t.Fatalf("%s through the read handle succeeded after query_only = 0", q)
		}
	}
	// An attached database would open read-write.
	if _, err := c.ExecContext(t.Context(), `ATTACH DATABASE ? AS w`, path); err == nil {
		c.ExecContext(t.Context(), `INSERT INTO w.meta (key, value) VALUES ('x', 'y')`)
		t.Fatal("ATTACH through the read handle succeeded")
	}
	c.Close()
	if after := dumpAll(t, r.DB); after != before {
		t.Fatalf("read handle changed the database:\n%s\nwant\n%s", after, before)
	}
}

func TestOpenReadOnlyNoDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ak.db")
	if _, err := OpenReadOnly(path); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("err = %v, want ErrNoDatabase", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("OpenReadOnly made %s: %v", path, err)
	}
}

func TestOpenReadOnlyUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	path := closed(t)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	_, err := OpenReadOnly(path)
	if err == nil || errors.Is(err, ErrNoDatabase) || !strings.Contains(err.Error(), "owner of the ak home") {
		t.Fatalf("err = %v, want advice to run as the owner", err)
	}
}

func TestOpenReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes any directory")
	}
	path := closed(t)
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	_, err := OpenReadOnly(path)
	if !errors.Is(err, ErrReadOnlyDir) {
		t.Fatalf("err = %v, want ErrReadOnlyDir", err)
	}
}

func TestOpenReadOnlySchemaGen(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stamp string // "" deletes it, as an ak before SchemaGen left it
		want  string
	}{
		{"unstamped", "", "older ak (schema generation 0"},
		{"older", fmt.Sprint(SchemaGen - 1), "run `ak status` once"},
		{"newer", fmt.Sprint(SchemaGen + 1), "use the newer ak"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ak.db")
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.stamp == "" {
				err = ClearMeta(s.DB, SchemaGenMeta)
			} else {
				err = SetMeta(s.DB, SchemaGenMeta, tc.stamp)
			}
			if err != nil {
				t.Fatal(err)
			}
			before := dumpAll(t, s.DB)
			_, err = OpenReadOnly(path)
			var ge *SchemaGenError
			if !errors.As(err, &ge) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want a SchemaGenError saying %q", err, tc.want)
			}
			if after := dumpAll(t, s.DB); after != before {
				t.Fatalf("OpenReadOnly changed the database:\n%s\nwant\n%s", after, before)
			}
			s.Close()
		})
	}
}

func TestOpenStampsSchemaGen(t *testing.T) {
	s := open(t)
	if v, _, err := MetaValue(s.DB, SchemaGenMeta); err != nil || v != fmt.Sprint(SchemaGen) {
		t.Fatalf("schema_gen = %q, %v; want %d", v, err, SchemaGen)
	}
	// An older ak opening a newer database leaves the newer stamp.
	newer := fmt.Sprint(SchemaGen + 1)
	if err := SetMeta(s.DB, SchemaGenMeta, newer); err != nil {
		t.Fatal(err)
	}
	if err := s.addColumns(); err != nil {
		t.Fatal(err)
	}
	if v, _, err := MetaValue(s.DB, SchemaGenMeta); err != nil || v != newer {
		t.Fatalf("schema_gen = %q, %v; want %s kept", v, err, newer)
	}
}

// A path holding '#', '%' or '?' must open the file it names: SQLite reads
// the DSN as a URI, and t.TempDir keeps these from subtest names.
func TestOpenOddPath(t *testing.T) {
	for _, name := range []string{"a#01", "b%41", "c%", "d?x=1", "e f"} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "ak.db")
		s, err := Open(path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		s.Close()
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s: Open made no database at its path: %v", name, err)
		}
		if ents, _ := os.ReadDir(filepath.Dir(dir)); len(ents) != 1 {
			t.Fatalf("%s: Open left %d entries beside the home", name, len(ents))
		}
		r, err := OpenReadOnly(path)
		if err != nil {
			t.Fatalf("%s: read-only: %v", name, err)
		}
		r.Close()
	}
}
