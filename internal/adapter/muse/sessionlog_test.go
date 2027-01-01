package muse

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
)

const (
	started  = `{"payload":{"kind":"run","run_id":"%s","event":{"kind":"started","prompt":"p"}}}` + "\n"
	terminal = `{"payload":{"kind":"run","run_id":"%s","event":{"kind":"terminal","terminal":"%s"}}}` + "\n"
	// Decoys seen in real logs: a tool batch reuses the started event shape,
	// and a cleanup effect carries a nested terminal record.
	toolBatch = `{"payload_type":"tool_batch.effect.started","payload":{"kind":"effect","event":{"kind":"started"}}}` + "\n"
	cleanup   = `{"payload":{"kind":"effect","record":{"kind":"terminal"}}}` + "\n"
)

func writeLog(t *testing.T, data, day, id, root string) string {
	t.Helper()
	dir := filepath.Join(sessionsDir(data), day, id)
	os.MkdirAll(dir, 0o700)
	p := filepath.Join(dir, "session.jsonl")
	meta := fmt.Sprintf(`{"payload_type":"runtime.session.metadata","payload":{"kind":"metadata","record":{"workspace_root":%q}}}`+"\n", root)
	if err := os.WriteFile(p, []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func appendLog(t *testing.T, p, s string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(s)
	f.Close()
}

// LogState folds only run records of the run's own main log: busy while a
// run is open, idle once all have ended, nothing before the first.
func TestLogState(t *testing.T) {
	data, run, wt := t.TempDir(), t.TempDir(), t.TempDir()
	b := binding{Data: data, Roots: []string{wt}, Since: time.Now().Unix()}
	writeBinding(run, b)
	// A log from before the run and another workspace's log don't count.
	old := writeLog(t, data, "2027/01/01", "11111111-1111-4111-8111-111111111111", wt)
	past := time.Now().Add(-time.Hour)
	os.Chtimes(old, past, past)
	writeLog(t, data, "2027/01/01", "22222222-2222-4222-8222-222222222222", "/elsewhere")
	a := &Adapter{}
	if s, _ := a.LogState(adapter.Handle{}, run); s != "" {
		t.Fatalf("no log: %q", s)
	}
	p := writeLog(t, data, "2027/01/01", "33333333-3333-4333-8333-333333333333", wt)
	if s, _ := a.LogState(adapter.Handle{}, run); s != "" {
		t.Fatalf("no run yet: %q", s)
	}
	if got, _ := readBinding(run); got.Log != p {
		t.Fatalf("pinned %q, want %q", got.Log, p)
	}
	appendLog(t, p, fmt.Sprintf(started, "r1")+toolBatch)
	s, m1 := a.LogState(adapter.Handle{}, run)
	if s != adapter.HookBusy {
		t.Fatalf("open run: %q", s)
	}
	appendLog(t, p, cleanup)
	if s, m2 := a.LogState(adapter.Handle{}, run); s != adapter.HookBusy || m2 == m1 {
		t.Fatalf("a nested terminal closed the run: %q, mark %q then %q", s, m1, m2)
	}
	// A partial line waits for its end.
	line := fmt.Sprintf(terminal, "r1", "cancelled")
	appendLog(t, p, line[:10])
	if s, _ := a.LogState(adapter.Handle{}, run); s != adapter.HookBusy {
		t.Fatalf("partial line: %q", s)
	}
	appendLog(t, p, line[10:])
	if s, _ := a.LogState(adapter.Handle{}, run); s != adapter.HookIdle {
		t.Fatalf("cancelled run: %q", s)
	}
	// A new adapter (a restarted supervisor) folds the whole pinned log.
	if s, _ := (&Adapter{}).LogState(adapter.Handle{}, run); s != adapter.HookIdle {
		t.Fatalf("fresh fold: %q", s)
	}
	os.Remove(p)
	if s, _ := a.LogState(adapter.Handle{}, run); s != "" {
		t.Fatalf("missing pinned log: %q", s)
	}
}

// Two new logs for the same worktree leave the run unbound.
func TestLogStateAmbiguous(t *testing.T) {
	data, run, wt := t.TempDir(), t.TempDir(), t.TempDir()
	writeBinding(run, binding{Data: data, Roots: []string{wt}, Since: time.Now().Unix()})
	for _, id := range []string{"44444444-4444-4444-8444-444444444444", "55555555-5555-4555-8555-555555555555"} {
		appendLog(t, writeLog(t, data, "2027/01/01", id, wt), fmt.Sprintf(started, id))
	}
	if s, _ := (&Adapter{}).LogState(adapter.Handle{}, run); s != "" {
		t.Fatalf("ambiguous: %q", s)
	}
	if b, _ := readBinding(run); b.Log != "" {
		t.Fatalf("pinned %q", b.Log)
	}
}

// A resume names the log of the latest earlier run with the same kernel
// session, skipping other sessions and runs that never bound one.
func TestResumeLog(t *testing.T) {
	lane := t.TempDir()
	dir := func(n int) string { d := filepath.Join(lane, fmt.Sprint(n)); os.MkdirAll(d, 0o700); return d }
	u1, u2 := "/d/muse/sessions/2027/01/01/66666666-6666-4666-8666-666666666666/session.jsonl",
		"/d/muse/sessions/2027/01/01/77777777-7777-4777-8777-777777777777/session.jsonl"
	writeBinding(dir(1), binding{Session: "s", Log: u1, Since: 1})
	writeBinding(dir(2), binding{Session: "s", Log: u2, Since: 2})
	writeBinding(dir(3), binding{Session: "s", Since: 3})
	writeBinding(dir(4), binding{Session: "other", Log: u1, Since: 4})
	writeBinding(dir(5), binding{Session: "s", Log: "/d/not-a-uuid/session.jsonl", Since: 5})
	if got := resumeLog(dir(6), "s"); got != u2 {
		t.Fatalf("resumeLog = %q, want %q", got, u2)
	}
	if got := resumeLog(dir(6), ""); got != "" {
		t.Fatalf("no session: %q", got)
	}
}

// A log an earlier run of the lane bound is never a fresh run's, even when
// it was last written in the second the fresh run was prepared.
func TestLogStateSkipsSiblingLog(t *testing.T) {
	data, lane, wt := t.TempDir(), t.TempDir(), t.TempDir()
	run1, run2 := filepath.Join(lane, "1"), filepath.Join(lane, "2")
	os.MkdirAll(run1, 0o700)
	os.MkdirAll(run2, 0o700)
	now := time.Now().Unix()
	old := writeLog(t, data, "2027/01/01", "88888888-8888-4888-8888-888888888888", wt)
	appendLog(t, old, fmt.Sprintf(started, "cut-off"))
	writeBinding(run1, binding{Session: "s", Data: data, Roots: []string{wt}, Since: now - 60, Log: old})
	writeBinding(run2, binding{Session: "s", Data: data, Roots: []string{wt}, Since: now})
	p := writeLog(t, data, "2027/01/01", "99999999-9999-4999-8999-999999999999", wt)
	appendLog(t, p, fmt.Sprintf(started, "r1"))
	if s, _ := (&Adapter{}).LogState(adapter.Handle{}, run2); s != adapter.HookBusy {
		t.Fatalf("state %q", s)
	}
	if b, _ := readBinding(run2); b.Log != p {
		t.Fatalf("pinned %q, want %q", b.Log, p)
	}
}
