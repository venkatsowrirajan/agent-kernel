package worker

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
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

// A detail of characters JSON escapes still fits a line DrainSpool reads,
// cut short as needed.
func TestSpoolEscapedDetail(t *testing.T) {
	s, _, r := setup(t)
	dir := t.TempDir()
	if err := Spool(dir, SpoolEntry{Token: "tok1", Kind: "fatal", Event: "StopFailure", Detail: strings.Repeat("<", 5000), At: 7}); err != nil {
		t.Fatal(err)
	}
	es := spoolLines(t, dir)
	if len(es) != 1 || es[0].Detail == "" || strings.Trim(es[0].Detail, "<") != "" {
		t.Fatalf("spool %+v", es)
	}
	if n, err := DrainSpool(s, 1000, dir, r); err != nil || n != 1 {
		t.Fatalf("drain: %d %v", n, err)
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

func writeSpool(t *testing.T, dir, name string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func hookEvents(t *testing.T, s *store.Store) []store.Event {
	t.Helper()
	rows, err := s.DB.Query(`SELECT id FROM events WHERE source = 'hook' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var evs []store.Event
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ev, err := store.GetEvent(s.DB, id)
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, *ev)
	}
	return evs
}

// DrainSpool replays the newest spooled hook as the event the relay would
// have made, stamped when the harness fired it, and removes the spool.
func TestDrainSpool(t *testing.T) {
	s, _, r := setup(t)
	r.StartedAt = 100
	dir := t.TempDir()
	writeSpool(t, dir, SpoolName,
		`{"token":"tok1","kind":"busy","event":"UserPromptSubmit","at":150}`,
		`{"token":"tok1","kind":"idle","event":"Stop","detail":"why","at":160}`,
		`{"token":"tok1","kind":"busy","event":"UserPromptSubmit","at":155}`)
	if n, err := DrainSpool(s, 1000, dir, r); err != nil || n != 1 {
		t.Fatalf("drain: %d %v", n, err)
	}
	evs := hookEvents(t, s)
	if len(evs) != 1 || evs[0].Type != "hook.idle" || evs[0].CreatedAt != 160 || evs[0].RunID != r.ID ||
		evs[0].Token != r.Token || string(evs[0].Payload) != `{"detail":"why","event":"Stop"}` {
		t.Fatalf("events %+v", evs)
	}
	for _, f := range []string{SpoolName, drainingName} {
		if _, err := os.Stat(filepath.Join(dir, f)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s after drain: %v", f, err)
		}
	}
	if n, err := DrainSpool(s, 1000, dir, r); err != nil || n != 0 {
		t.Fatalf("drain with no spool: %d %v", n, err)
	}
}

// A spooled fatal hook wins over any later entry, and the time comes clamped
// into the run's life.
func TestDrainSpoolFatalAndClamp(t *testing.T) {
	for _, c := range []struct {
		lines []string
		typ   string
		at    int64
	}{
		{[]string{`{"token":"tok1","kind":"fatal","event":"StopFailure","detail":"not logged in","at":150}`,
			`{"token":"tok1","kind":"idle","event":"Stop","at":160}`}, "hook.fatal", 150},
		{[]string{`{"token":"tok1","kind":"idle","event":"Stop","at":5}`}, "hook.idle", 100},
		{[]string{`{"token":"tok1","kind":"idle","event":"Stop","at":5000}`}, "hook.idle", 1000},
	} {
		s, _, r := setup(t)
		r.StartedAt = 100
		dir := t.TempDir()
		writeSpool(t, dir, SpoolName, c.lines...)
		if _, err := DrainSpool(s, 1000, dir, r); err != nil {
			t.Fatal(err)
		}
		if evs := hookEvents(t, s); len(evs) != 1 || evs[0].Type != c.typ || evs[0].CreatedAt != c.at {
			t.Fatalf("%v: events %+v", c.lines, evs)
		}
	}
}

// The worker can write the spool, so a line with another token, an unknown
// kind or bad JSON is skipped with the reason in hook-errors.log.
func TestDrainSpoolRejects(t *testing.T) {
	s, _, r := setup(t)
	dir := t.TempDir()
	writeSpool(t, dir, SpoolName,
		`{"token":"tok2","kind":"idle","event":"Stop","at":160}`,
		`{"token":"tok1","kind":"activity","event":"PostToolUse","at":160}`,
		`{"token":"tok1","kind":"idle"`,
		`{"token":"tok1","kind":"idle","event":"Stop","detail":"`+strings.Repeat("x", maxSpoolLine)+`","at":160}`)
	if n, err := DrainSpool(s, 1000, dir, r); err != nil || n != 0 {
		t.Fatalf("drain: %d %v", n, err)
	}
	if evs := hookEvents(t, s); len(evs) != 0 {
		t.Fatalf("events %+v", evs)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "hook-errors.log"))
	for _, want := range []string{"line 1: token", "line 2: kind", "line 3: ", "line 4: over"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("hook-errors.log lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "tok2") {
		t.Errorf("hook-errors.log names the token:\n%s", b)
	}
}

// A drain that crashed after its insert leaves the draining file. The next
// drain uses it and inserts nothing new, and a spool appended since waits for
// the drain after.
func TestDrainSpoolAgain(t *testing.T) {
	s, _, r := setup(t)
	dir := t.TempDir()
	line := `{"token":"tok1","kind":"idle","event":"Stop","at":160}`
	writeSpool(t, dir, SpoolName, line)
	if _, err := DrainSpool(s, 1000, dir, r); err != nil {
		t.Fatal(err)
	}
	writeSpool(t, dir, drainingName, line)
	writeSpool(t, dir, SpoolName, `{"token":"tok1","kind":"busy","event":"UserPromptSubmit","at":170}`)
	if n, err := DrainSpool(s, 1000, dir, r); err != nil || n != 0 {
		t.Fatalf("re-drain: %d %v", n, err)
	}
	if evs := hookEvents(t, s); len(evs) != 1 {
		t.Fatalf("events %+v", evs)
	}
	if n, err := DrainSpool(s, 1000, dir, r); err != nil || n != 1 {
		t.Fatalf("drain of the later spool: %d %v", n, err)
	}
}

// A spooled hook older than a hook already stored for the run is stale: a
// live busy after the restart isn't overwritten by an earlier idle.
func TestDrainSpoolStale(t *testing.T) {
	s, _, r := setup(t)
	dir := t.TempDir()
	if err := Hook(s, 170, r.Token, "busy", "UserPromptSubmit", ""); err != nil {
		t.Fatal(err)
	}
	writeSpool(t, dir, SpoolName, `{"token":"tok1","kind":"idle","event":"Stop","at":160}`)
	if n, err := DrainSpool(s, 1000, dir, r); err != nil || n != 0 {
		t.Fatalf("drain: %d %v", n, err)
	}
	if evs := hookEvents(t, s); len(evs) != 1 || evs[0].Type != "hook.busy" {
		t.Fatalf("events %+v", evs)
	}
	if _, err := os.Stat(filepath.Join(dir, drainingName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("draining file after a stale drain: %v", err)
	}
}

// makeSocket puts a socket file at p. macOS lets only root mknod one, so
// there it binds one through a short link to p's dir, since a socket path
// holds only about 104 bytes.
func makeSocket(p string) error {
	err := syscall.Mknod(p, syscall.S_IFSOCK|0o600, 0)
	if !errors.Is(err, syscall.EPERM) {
		return err
	}
	d, err := os.MkdirTemp("/tmp", "aks")
	if err != nil {
		return err
	}
	defer os.RemoveAll(d)
	link := filepath.Join(d, "d")
	if err := os.Symlink(filepath.Dir(p), link); err != nil {
		return err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(link, filepath.Base(p)), Net: "unix"})
	if err != nil {
		return err
	}
	l.SetUnlinkOnClose(false)
	return l.Close()
}

// The worker can put anything at the spool's names. A FIFO must not block the
// drain and a directory must not fail every drain after it: each is noted in
// hook-errors.log and removed, and the next spool drains as usual.
func TestDrainSpoolNotRegular(t *testing.T) {
	const notRegular = "isn't a regular file"
	for _, c := range []struct {
		name, log string
		make      func(path string) error
	}{
		{"fifo", notRegular, func(p string) error { return syscall.Mkfifo(p, 0o600) }},
		{"dir", notRegular, func(p string) error { return os.MkdirAll(filepath.Join(p, "x"), 0o700) }},
		{"symlink", notRegular, func(p string) error { return os.Symlink("/dev/zero", p) }},
		{"socket", notRegular, makeSocket},
		{"dir-readonly", notRegular, func(p string) error {
			// RemoveAll can't empty the read-only dir inside.
			ro := filepath.Join(p, "ro")
			if err := os.MkdirAll(ro, 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(ro, "x"), nil, 0o600); err != nil {
				return err
			}
			return os.Chmod(ro, 0o500)
		}},
		{"mode000", "permission denied", func(p string) error { return os.WriteFile(p, []byte("{}\n"), 0) }},
	} {
		if c.name == "mode000" && os.Geteuid() == 0 {
			continue // root reads it anyway
		}
		for _, at := range []string{SpoolName, drainingName} {
			t.Run(c.name+"/"+at, func(t *testing.T) {
				s, _, r := setup(t)
				dir := t.TempDir()
				t.Cleanup(func() {
					filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
						if err == nil && d.IsDir() {
							os.Chmod(p, 0o700)
						}
						return nil
					})
				})
				if err := c.make(filepath.Join(dir, at)); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() {
					_, err := DrainSpool(s, 1000, dir, r)
					done <- err
				}()
				select {
				case err := <-done:
					if err != nil {
						t.Fatalf("drain: %v", err)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("drain blocked")
				}
				if b, _ := os.ReadFile(filepath.Join(dir, "hook-errors.log")); !strings.Contains(string(b), c.log) {
					t.Fatalf("hook-errors.log: %q", b)
				}
				writeSpool(t, dir, SpoolName, `{"token":"tok1","kind":"idle","event":"Stop","at":160}`)
				if n, err := DrainSpool(s, 1000, dir, r); err != nil || n != 1 {
					t.Fatalf("drain after: %d %v", n, err)
				}
			})
		}
	}
	// hook-errors.log is the worker's too. A FIFO there must not block the
	// drain's note or take it, with or without a reader, and a symlink must
	// not send it elsewhere.
	var reader *os.File
	t.Cleanup(func() {
		if reader != nil {
			reader.Close()
		}
	})
	for _, c := range []struct {
		name string
		make func(path, outside string) error
	}{
		{"log-fifo", func(p, _ string) error { return syscall.Mkfifo(p, 0o600) }},
		{"log-fifo-reader", func(p, _ string) (err error) {
			if err := syscall.Mkfifo(p, 0o600); err != nil {
				return err
			}
			reader, err = os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
			return err
		}},
		{"log-symlink", func(p, outside string) error { return os.Symlink(outside, p) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, r := setup(t)
			dir := t.TempDir()
			outside := filepath.Join(t.TempDir(), "elsewhere")
			if err := c.make(filepath.Join(dir, "hook-errors.log"), outside); err != nil {
				t.Fatal(err)
			}
			if reader != nil {
				defer func() {
					buf := make([]byte, 512)
					if n, _ := reader.Read(buf); n > 0 {
						t.Errorf("note went to the FIFO: %q", buf[:n])
					}
				}()
			}
			writeSpool(t, dir, SpoolName, `{"token":"tok2","kind":"idle","event":"Stop","at":160}`)
			done := make(chan error, 1)
			go func() {
				_, err := DrainSpool(s, 1000, dir, r)
				done <- err
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("drain: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("drain blocked on hook-errors.log")
			}
			if _, err := os.Stat(outside); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("note went through the symlink: %v", err)
			}
		})
	}
}

// A hook that opened the spool just before a drain renamed it writes into the
// file the drain is reading or has read. Spool sees the spool moved and
// writes its line again to the fresh one, so the hook isn't lost.
func TestSpoolDuringDrain(t *testing.T) {
	s, _, r := setup(t)
	dir := t.TempDir()
	writeSpool(t, dir, SpoolName, `{"token":"tok1","kind":"busy","event":"UserPromptSubmit","at":150}`)
	afterSpoolOpen = func() {
		afterSpoolOpen = nil
		if n, err := DrainSpool(s, 1000, dir, r); err != nil || n != 1 {
			t.Errorf("drain: %d %v", n, err)
		}
	}
	t.Cleanup(func() { afterSpoolOpen = nil })
	if err := Spool(dir, SpoolEntry{Token: "tok1", Kind: "idle", Event: "Stop", At: 160}); err != nil {
		t.Fatal(err)
	}
	if es := spoolLines(t, dir); len(es) != 1 || es[0].Kind != "idle" {
		t.Fatalf("spool after the drain %+v", es)
	}
}
