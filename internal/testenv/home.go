package testenv

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/housekeep"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Home is a kernel home private to one test: a fresh AK_HOME under
// t.TempDir() with its own ak.db, never ~/.agent-kernel.
type Home struct {
	Dir string
}

// NewHome makes an isolated kernel home. The directory is created by the
// supervisor or the first command that opens the store, and removed with the
// test's temp dir.
func NewHome(t testing.TB) *Home {
	t.Helper()
	h := &Home{Dir: filepath.Join(t.TempDir(), "home")}
	// Without a $HOME there is no ~/.agent-kernel to land in.
	if real, err := os.UserHomeDir(); err == nil && within(filepath.Join(real, ".agent-kernel"), h.Dir) {
		t.Fatalf("test home %s is inside the user's kernel home", h.Dir)
	}
	// A test home's path is too long for lane scratch dirs inside it, so
	// they go under /tmp, which the test's own cleanup doesn't reach.
	t.Cleanup(func() {
		if r := housekeep.ScratchRoot(h.Dir); !within(h.Dir, r) {
			os.RemoveAll(r)
		}
	})
	return h
}

// Env is the variable that points the ak binary at this home.
func (h *Home) Env() string { return "AK_HOME=" + h.Dir }

// DBPath is the home's ak.db, the path supervisor.DBPath gives for Dir.
func (h *Home) DBPath() string { return filepath.Join(h.Dir, "ak.db") }

// CheckDB fails the test unless path lies inside this home. Use it on the DB
// path a command or Config ends up with, to prove the test never touched
// another home.
func (h *Home) CheckDB(t testing.TB, path string) {
	t.Helper()
	if !within(h.Dir, path) {
		t.Fatalf("database %s is not under the test home %s", path, h.Dir)
	}
}

// within says whether path lies in dir, after both resolve their symlinks,
// so a symlinked TMPDIR or DB path can't hide where a file really is.
func within(dir, path string) bool {
	rel, err := filepath.Rel(resolve(dir), resolve(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolve makes path absolute and resolves the symlinks in its longest
// existing prefix. The rest need not exist yet.
func resolve(path string) string {
	path, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	var rest []string
	for p := path; ; p = filepath.Dir(p) {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(append([]string{real}, rest...)...)
		}
		if filepath.Dir(p) == p {
			return path
		}
		rest = append([]string{filepath.Base(p)}, rest...)
	}
}

// readyLine is what `ak supervise` prints once supervisor.Open has returned,
// that is after the lock, the store, the leader row and the leader's meta.
//
// TODO: wait on the restart work's ready record (readyRecord in
// cmd/ak/restart.go) once it is on main, instead of this line.
const readyLine = "ak: supervising "

// Supervisor is an `ak supervise` process a test started through
// Home.Supervise.
type Supervisor struct {
	Cmd *exec.Cmd
	log syncBuf
	// exited closes once Cmd.Wait returns.
	exited chan struct{}
}

// Supervise starts cmd, an `ak supervise` command whose Env must carry
// h.Env(), and waits until the supervisor is ready: it has printed its
// supervising line naming this home, and ak.db under this home records its
// PID as the leader.
// The leader lock alone is not enough, since the lock is taken before the
// store is made and reads right after it fail with "no such table". Output
// still goes to cmd.Stdout and cmd.Stderr when set. The process runs in its
// own process group. A t.Cleanup stops it and waits for it, and logs its
// output if the test failed.
func (h *Home) Supervise(t testing.TB, cmd *exec.Cmd) *Supervisor {
	t.Helper()
	if !envHas(cmd.Env, h.Env()) {
		t.Fatalf("supervisor env does not set %s", h.Env())
	}
	sv := &Supervisor{Cmd: cmd, exited: make(chan struct{})}
	if cmd.Stdout == cmd.Stderr {
		cmd.Stdout = tee(&sv.log, cmd.Stdout)
		cmd.Stderr = cmd.Stdout
	} else {
		cmd.Stdout, cmd.Stderr = tee(&sv.log, cmd.Stdout), tee(&sv.log, cmd.Stderr)
	}
	// A child that outlives the supervisor holds the output pipe, and Wait
	// would wait for it forever.
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = 5 * time.Second
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { cmd.Wait(); close(sv.exited) }()
	t.Cleanup(func() {
		sv.Stop()
		if t.Failed() {
			t.Logf("supervisor log:\n%s", sv.Log())
		}
	})
	deadline := time.Now().Add(30 * time.Second)
	for {
		err := h.ready(sv)
		if err == nil {
			return sv
		}
		select {
		case <-sv.exited:
			t.Fatalf("supervisor exited before it was ready: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("supervisor not ready after 30s: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (h *Home) ready(sv *Supervisor) error {
	if !strings.Contains(sv.Log(), readyLine+h.Dir+" ") {
		return errors.New("no supervising line for this home yet")
	}
	s, err := store.OpenReadOnly(h.DBPath())
	if err != nil {
		return err
	}
	defer s.Close()
	l, err := store.CurrentLeader(s.DB)
	if err != nil {
		return err
	}
	if l.PID != sv.Cmd.Process.Pid {
		return errors.New("ak.db names another leader")
	}
	return nil
}

// Log is everything the supervisor printed so far.
func (sv *Supervisor) Log() string { return sv.log.String() }

// Exited is closed once the process has been reaped.
func (sv *Supervisor) Exited() <-chan struct{} { return sv.exited }

// Stop sends SIGTERM, then SIGKILL if the supervisor is still up after 30s,
// waits for it, and kills what is left of its process group. It is safe to
// call more than once.
func (sv *Supervisor) Stop() {
	select {
	case <-sv.exited:
	default:
		sv.Cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-sv.exited:
		case <-time.After(30 * time.Second):
			sv.Cmd.Process.Kill()
			<-sv.exited
		}
	}
	syscall.Kill(-sv.Cmd.Process.Pid, syscall.SIGKILL)
}

func envHas(env []string, kv string) bool {
	k, _, _ := strings.Cut(kv, "=")
	found := false
	for _, e := range env {
		if strings.HasPrefix(e, k+"=") {
			found = e == kv // the last one wins
		}
	}
	return found
}

func tee(own io.Writer, w io.Writer) io.Writer {
	if w == nil {
		return own
	}
	return io.MultiWriter(own, w)
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
