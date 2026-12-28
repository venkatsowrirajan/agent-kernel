package worker

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func spoolLines(t *testing.T, dir string) []SpoolEntry {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, SpoolName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		t.Fatal(err)
	}
	var es []SpoolEntry
	for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		var e SpoolEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		es = append(es, e)
	}
	return es
}

// Spool appends one line per hook, private to the user, and stops at the cap
// with a note in hook-errors.log instead of growing.
func TestSpool(t *testing.T) {
	dir := t.TempDir()
	e := SpoolEntry{Token: "tok1", Kind: "idle", Event: "Stop", Detail: strings.Repeat("x", 5000), At: 7}
	if err := Spool(dir, e); err != nil {
		t.Fatal(err)
	}
	if err := Spool(dir, SpoolEntry{Token: "tok1", Kind: "busy", Event: "UserPromptSubmit", At: 8}); err != nil {
		t.Fatal(err)
	}
	es := spoolLines(t, dir)
	if len(es) != 2 || es[0].Kind != "idle" || es[0].At != 7 || len(es[0].Detail) != maxSpoolDetail || es[1].Kind != "busy" {
		t.Fatalf("spool %+v", es)
	}
	fi, err := os.Stat(filepath.Join(dir, SpoolName))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("spool mode %v %v", fi, err)
	}

	if err := os.Truncate(filepath.Join(dir, SpoolName), maxSpool-10); err != nil {
		t.Fatal(err)
	}
	if err := Spool(dir, e); err == nil {
		t.Fatal("spooled past the cap")
	}
	if fi, _ := os.Stat(filepath.Join(dir, SpoolName)); fi.Size() != maxSpool-10 {
		t.Fatalf("full spool grew to %d", fi.Size())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "hook-errors.log")); !strings.Contains(string(b), "Stop: ") {
		t.Fatalf("hook-errors.log: %q", b)
	}
}

// An ended run's hooks are stale, so nothing is spooled for them.
func TestSpoolEnded(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, EndedName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Spool(dir, SpoolEntry{Token: "tok1", Kind: "idle", Event: "Stop", At: 7}); !errors.Is(err, ErrStale) {
		t.Fatalf("ended: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, SpoolName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("spool after ended: %v", err)
	}
}

// A relayed call that finds no supervisor says so with ErrUnreachable, which
// a broker's refusal and an ended run don't.
func TestRelayUnreachable(t *testing.T) {
	s, _, r := setup(t)
	dir := t.TempDir()
	k := Relay{RunDir: dir, Token: r.Token}
	if err := k.Hook("idle", "Stop", ""); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("no broker: %v", err)
	}
	b := listen(t, s, dir, r.Token)
	s.Close()
	if err := k.Hook("idle", "Stop", ""); err == nil || errors.Is(err, ErrUnreachable) {
		t.Fatalf("refused by the broker: %v", err)
	}
	b.End()
	if err := k.Hook("idle", "Stop", ""); !errors.Is(err, ErrStale) || errors.Is(err, ErrUnreachable) {
		t.Fatalf("ended: %v", err)
	}
}
