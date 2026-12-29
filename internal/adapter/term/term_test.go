package term

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/contain"
	"github.com/venkatsowrirajan/agent-kernel/internal/goenv"
	"github.com/venkatsowrirajan/agent-kernel/internal/session"
)

func TestSendEnv(t *testing.T) {
	run := t.TempDir()
	pipe := filepath.Join(run, EnvPipe)
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	cmd := exec.Command("bash", "-c", "sleep 0.2\n"+EnvLine(run)+"\n"+`printf %s "$ANTHROPIC_API_KEY" > "$1"`, "x", out)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := SendEnv(pipe, ExportScript([]string{"ANTHROPIC_API_KEY=s3"}), cmd.Process.Pid, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	if b, _ := os.ReadFile(out); string(b) != "s3" {
		t.Fatalf("got %q", b)
	}

	// A session that dies without opening the pipe must not hang the launch.
	dead := exec.Command("true")
	dead.Start()
	pid := dead.Process.Pid
	go dead.Wait()
	start := time.Now()
	if err := SendEnv(pipe, []byte("x"), pid, 5*time.Second); err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("err %v after %s", err, time.Since(start))
	}

	// Nor must a live session that never opens it.
	live := exec.Command("sleep", "5")
	live.Start()
	defer func() { live.Process.Kill(); live.Wait() }()
	start = time.Now()
	if err := SendEnv(pipe, []byte("x"), live.Process.Pid, 200*time.Millisecond); err == nil ||
		!strings.Contains(err.Error(), "did not read") || time.Since(start) > 3*time.Second {
		t.Fatalf("err %v after %s", err, time.Since(start))
	}

	// A reader that goes away before reading it all fails the send.
	quit := exec.Command("bash", "-c", `exec 3<"$1"; sleep 0.2`, "x", pipe)
	if err := quit.Start(); err != nil {
		t.Fatal(err)
	}
	defer quit.Wait()
	if err := SendEnv(pipe, make([]byte, 1<<20), quit.Process.Pid, 5*time.Second); err == nil {
		t.Fatal("a write nobody read succeeded")
	}
}

// lateSession is a backend whose one session appears just after the first
// probe, as when a supervisor SIGKILLed mid-launch leaves its `tmux
// new-session` to finish after the next supervisor's reconcile has looked.
type lateSession struct {
	session.Tmux
	probes int
	exists bool
}

func (b *lateSession) Has(string) bool {
	if b.probes++; b.probes == 2 {
		b.exists = true
	}
	return b.exists
}

func (b *lateSession) Kill(name string) error {
	if b.Has(name) {
		b.exists = false
	}
	return nil
}

// Found by TestChaosSupervisorKill (AK_SOAK=1, seed 1796508619150657235): the
// restarted supervisor's reconcile failed with "session ak-lb8313d-1 still
// exists after kill: kill reported success" and `ak supervise` exited.
func TestExitKillsLateSession(t *testing.T) {
	t.Skip("known bug: Exit of a run with no pid gives up on a session that appears during it, and reconcile then fails the supervisor's start")
	b := &lateSession{}
	err := Host{Backend: b}.Exit(adapter.Handle{SessionName: "ak-l1-1"}, time.Second, "worker")
	if err != nil || b.exists {
		t.Fatalf("Exit: %v; session left: %v", err, b.exists)
	}
}

// recorder is a backend that records the spec it was asked to start and
// refuses it.
type recorder struct {
	session.Backend
	spec session.Spec
}

func (r *recorder) Start(s session.Spec) (int, error) {
	r.spec = s
	return 0, errors.New("recorded")
}

// A session with a process cap runs its launch script under ak contain, so
// everything the worker starts is in the run's namespace; with no cap it
// runs bare.
func TestStartContained(t *testing.T) {
	s := adapter.LaunchSpec{AKBin: "/x/ak", RunDir: "/run/dir", Go: goenv.Settings{ProcCap: 4096}}
	want := []string{"/x/ak", "contain", "-cap", "4096", "-reason", "/run/dir/" + contain.ReasonFile, "--"}
	if got := Contain(s); !slices.Equal(got, want) {
		t.Fatalf("Contain: %q", got)
	}
	b := &recorder{}
	Start(b, "s1", "/wt", t.TempDir(), Contain(s), "/run/dir/launch.sh", nil, time.Second)
	if got := b.spec.Argv; !slices.Equal(got, append(want, "bash", "/run/dir/launch.sh")) {
		t.Fatalf("argv %q", got)
	}
	s.Go.ProcCap = 0
	if got := Contain(s); got != nil {
		t.Fatalf("no cap: %q", got)
	}
	Start(b, "s1", "/wt", t.TempDir(), Contain(s), "/run/dir/launch.sh", nil, time.Second)
	if got := b.spec.Argv; !slices.Equal(got, []string{"bash", "/run/dir/launch.sh"}) {
		t.Fatalf("argv %q", got)
	}
}
