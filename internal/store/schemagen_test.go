package store

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
)

// The schema check reads the stamp through OpenPeek and names each of its
// three outcomes, without changing the database.
func TestSchemaState(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stamp int
		want  string
		newer bool
	}{
		{"current", SchemaGen, fmt.Sprintf("up to date (schema generation %d)", SchemaGen), false},
		{"older", SchemaGen - 3, fmt.Sprintf("migration needed (%d -> %d)", SchemaGen-3, SchemaGen), false},
		{"newer", SchemaGen + 1, fmt.Sprintf("database is newer than this build (schema generation %d, the build writes %d)", SchemaGen+1, SchemaGen), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ak.db")
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			// Set by hand: Open's MAX never lowers a stamp.
			if _, err := s.DB.Exec(`UPDATE meta SET value = ? WHERE key = ?`, tc.stamp, SchemaGenMeta); err != nil {
				t.Fatal(err)
			}
			before := dumpAll(t, s.DB)
			p, err := OpenPeek(path)
			if err != nil {
				t.Fatal(err)
			}
			have, err := StoredSchemaGen(p.DB)
			p.Close()
			if err != nil || have != tc.stamp {
				t.Fatalf("StoredSchemaGen = %d, %v; want %d", have, err, tc.stamp)
			}
			st := SchemaState{Have: have, Want: SchemaGen}
			if st.String() != tc.want || st.Newer() != tc.newer {
				t.Fatalf("state = %q (newer %v), want %q (newer %v)", st, st.Newer(), tc.want, tc.newer)
			}
			if after := dumpAll(t, s.DB); after != before {
				t.Fatalf("the check changed the database")
			}
		})
	}
}

func TestStoredSchemaGenUnstamped(t *testing.T) {
	s := open(t)
	if err := ClearMeta(s.DB, SchemaGenMeta); err != nil {
		t.Fatal(err)
	}
	if have, err := StoredSchemaGen(s.DB); err != nil || have != 0 {
		t.Fatalf("StoredSchemaGen = %d, %v; want 0", have, err)
	}
}

func TestBusyLanes(t *testing.T) {
	s := open(t)
	for i, state := range []string{"queued", "running", "parked", "verifying", "following", "done"} {
		if err := InsertLane(s.DB, &Lane{ID: fmt.Sprintf("l%d", i), State: state, WorktreeState: "none"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := BusyLanes(s.DB)
	if want := []string{"l1 (running)", "l3 (verifying)"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("BusyLanes = %q, %v; want %q", got, err, want)
	}
}
