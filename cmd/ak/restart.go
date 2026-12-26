package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// testFailRestarted makes a restarted image fail to start, for tests. Set
// to testFailOpened, the restarted image fails only as Open records the
// leader, after its fingerprint, and an image that wasn't restarted first
// appends whether a fingerprint is there to testFingerprintSeen in AK_HOME.
const (
	testFailRestarted   = "AK_TEST_FAIL_RESTARTED"
	testFailOpened      = "opened"
	testFingerprintSeen = "fingerprint-seen"
)

// failOpen is testFailOpened's failure.
var failOpen bool

// restartNote passes word across an in-place restart's exec, in
// AK_HOME/restart-note rather than the environment, which must stay as it
// was. From is the build the new image came from and goes back to if it
// can't start. Failed is why it went back, for that build to record. PID
// ties the note to the one process, so one left by a crash is ignored.
type restartNote struct {
	PID    int    `json:"pid"`
	From   string `json:"from,omitempty"`
	Failed string `json:"failed,omitempty"`
}

func restartNotePath(h string) string { return filepath.Join(h, "restart-note") }

func writeRestartNote(h string, n restartNote) error {
	n.PID = os.Getpid()
	b, err := json.Marshal(n)
	if err != nil {
		return err
	}
	return os.WriteFile(restartNotePath(h), b, 0o600)
}

// takeRestartNote reads and removes this process's note, if it has one.
func takeRestartNote(h string) restartNote {
	p := restartNotePath(h)
	b, err := os.ReadFile(p)
	if err != nil {
		return restartNote{}
	}
	os.Remove(p)
	var n restartNote
	if json.Unmarshal(b, &n) != nil || n.PID != os.Getpid() {
		return restartNote{}
	}
	return n
}

// supervise runs the supervisor, restarting it in place on SIGUSR1; see
// superviseMain and runUntilRestart. A restarted image that fails before
// it opens the store execs the build it came from, so a build that runs
// `version` but can't start doesn't leave the home without a supervisor.
func supervise(args []string) error {
	// First thing: exec put SIGUSR1 back to its default, which kills, so a
	// restart request that comes while this image starts must find a
	// handler as early as can be. It waits in the channel until it runs.
	// Not SIGHUP: a supervisor run in a terminal gets that when the terminal
	// closes, and stops on it as it always has.
	usr1 := make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	defer signal.Stop(usr1)
	h := home()
	note := takeRestartNote(h)
	from := note.From
	started := false
	var err error
	switch fail := os.Getenv(testFailRestarted); {
	case fail == testFailOpened:
		failOpen = from != ""
		if from == "" {
			seen := "absent"
			if _, serr := os.Stat(supervisor.FingerprintPath(h)); serr == nil {
				seen = "present"
			}
			if f, ferr := os.OpenFile(filepath.Join(h, testFingerprintSeen), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); ferr == nil {
				fmt.Fprintln(f, seen)
				f.Close()
			}
		}
		err = superviseMain(args, usr1, note.Failed, func() { started = true })
	case from != "" && fail != "":
		err = errors.New("failing a restarted supervisor for a test")
	default:
		err = superviseMain(args, usr1, note.Failed, func() { started = true })
	}
	if err == nil || from == "" || started {
		return err
	}
	self, _ := os.Executable()
	why := fmt.Sprintf("restart failed: %s could not start: %v", self, err)
	fmt.Fprintf(os.Stderr, "ak: %s; going back to %s\n", why, from)
	xerr := writeRestartNote(h, restartNote{Failed: why})
	if xerr == nil {
		xerr = syscall.Exec(from, os.Args, os.Environ())
		os.Remove(restartNotePath(h))
	}
	return fmt.Errorf("%s, and going back to %s failed: %v", why, from, xerr)
}

// restartRecord is store.RestartMeta: what the supervisor last said about
// restarting in place. At tells one record from the next.
type restartRecord struct {
	Epoch int64  `json:"epoch"`
	PID   int    `json:"pid"`
	Build string `json:"build"`           // the binary it runs
	Error string `json:"error,omitempty"` // why it refused or failed the last restart
	At    int64  `json:"at"`              // unix nanoseconds
}

func writeRestart(q store.Q, r restartRecord) error {
	r.At = time.Now().UnixNano()
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return store.SetMeta(q, store.RestartMeta, string(b))
}

func readRestart(q store.Q) (*restartRecord, error) {
	v, ok, err := store.MetaValue(q, store.RestartMeta)
	if err != nil || !ok {
		return nil, err
	}
	var r restartRecord
	if err := json.Unmarshal([]byte(v), &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// managedBuild is the build ak-mcp keeps current, $AK_HOME/bin/ak, with its
// symlink resolved: a restart runs that exact file.
func managedBuild(h string) (string, error) {
	p := filepath.Join(h, "bin", "ak")
	bin, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("no build at %s: %w", p, err)
	}
	return bin, nil
}

// restartTarget finds the build a restart would exec and checks it runs, so
// a broken build can't take the supervisor down.
func restartTarget(ctx context.Context, h string) (string, error) {
	bin, err := managedBuild(h)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "version").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s version failed (%v): %s", bin, err, strings.TrimSpace(clean(string(out))))
	}
	return bin, nil
}

// runUntilRestart runs sv until ctx ends, leadership is lost or a SIGUSR1 on
// usr1 asks for a restart on a build that runs. It returns that build, or ""
// when the supervisor should exit. A SIGUSR1 whose build fails its check is
// recorded and the supervisor keeps running.
func runUntilRestart(ctx context.Context, sv *supervisor.Supervisor, interval time.Duration, h, self string,
	usr1 <-chan os.Signal) (string, error) {
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	next := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-rctx.Done():
				return
			case <-usr1:
			}
			bin, err := restartTarget(rctx, h)
			if rctx.Err() != nil {
				return
			}
			if err == nil {
				// The new build records its own fingerprint as it opens.
				// Until then, or if it records none or fails to open, this
				// one's must not speak for it. Removed here, while this
				// supervisor still holds the leader lock, and a fingerprint
				// that can't be removed refuses the restart.
				if rerr := os.Remove(supervisor.FingerprintPath(h)); rerr != nil && !os.IsNotExist(rerr) {
					err = fmt.Errorf("remove the fingerprint: %w", rerr)
				}
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "ak: restart refused, still running %s: %v\n", self, err)
				if werr := writeRestart(sv.S.DB, restartRecord{Epoch: sv.Epoch(), PID: os.Getpid(), Build: self,
					Error: "restart refused: " + err.Error()}); werr != nil {
					fmt.Fprintf(os.Stderr, "ak: record restart: %v\n", werr)
				}
				continue
			}
			next <- bin
			cancel()
			return
		}
	}()
	err := sv.Run(rctx, interval)
	cancel()
	<-done
	if err != nil || ctx.Err() != nil {
		return "", err
	}
	select {
	case bin := <-next:
		return bin, nil
	default:
		return "", nil
	}
}

// notInWorker refuses cmd inside a lane's worker or judge, as ak
// mcp-captain does: restarting the supervisor or copying the user's store
// anywhere is the user's to do.
func notInWorker(cmd string) error {
	if os.Getenv("AK_TOKEN") != "" {
		return fmt.Errorf("%s acts for the user, and this is a worker run (AK_TOKEN is set)", cmd)
	}
	return nil
}

// exitCodeError is an error ak exits with code for.
type exitCodeError struct {
	code int
	err  error
}

func (e *exitCodeError) Error() string { return e.err.Error() }
func (e *exitCodeError) Unwrap() error { return e.err }

// Exit codes of ak supervise -restart when there is no supervisor to restart
// in place, so the caller knows to fall back to stopping it.
const (
	exitNoSupervisor = 4
	exitTooOld       = 5
)

// restartCmd asks the running supervisor to restart itself in place on the
// build in $AK_HOME/bin and waits until it has.
func restartCmd(h string, wait time.Duration) error {
	if err := notInWorker("ak supervise -restart"); err != nil {
		return err
	}
	o := captain.Leader(h)
	if o == nil {
		return &exitCodeError{exitNoSupervisor, errors.New("no supervisor is running; the next captain tool call that lists or changes lanes starts one")}
	}
	s, err := store.OpenPeek(supervisor.DBPath(h))
	if err != nil {
		return err
	}
	defer s.Close()
	// A supervisor writes its record as it takes the leader epoch, a moment
	// after the lock, so give one that is just starting a few seconds.
	var before *restartRecord
	for start := time.Now(); ; {
		if before, err = readyRecord(s.DB, o.PID); before != nil || time.Since(start) > 5*time.Second {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if before == nil && err != nil {
		return err
	}
	if before == nil {
		return &exitCodeError{exitTooOld, fmt.Errorf("the supervisor (pid %d) is from an ak that can't restart in place; "+
			"stop it with `%s` (its workers keep running), then run ensure_setup or `ak ensure` to start one", o.PID,
			captain.KillCmd(o.PID, o.PIDStart))}
	}
	target, err := managedBuild(h)
	if err != nil {
		return err
	}
	// Only to the process that took the lock: a supervisor that exited since
	// may have left its pid to another.
	if err := proc.Signal(o.PID, o.PIDStart, syscall.SIGUSR1); err != nil {
		return fmt.Errorf("signal the supervisor (pid %d): %w", o.PID, err)
	}
	logPath := filepath.Join(h, "supervise.log")
	deadline := time.Now().Add(wait)
	gone := 0 // polls in a row that saw no process and no leader
	for {
		time.Sleep(200 * time.Millisecond)
		r, err := readRestart(s.DB)
		if err == nil && r != nil && r.At != before.At {
			switch {
			case r.Error != "":
				return fmt.Errorf("the supervisor (pid %d) keeps running %s: %s", r.PID, r.Build, r.Error)
			case r.Build != target:
				return fmt.Errorf("the supervisor (pid %d) restarted on %s, not %s", r.PID, r.Build, target)
			}
			if lo := captain.Leader(h); lo == nil || lo.PID != o.PID {
				return fmt.Errorf("the supervisor (pid %d) restarted, then let go of the leader lock; see %s", o.PID, logPath)
			}
			fmt.Printf("supervisor restarted in place: pid %d, build %s, leader epoch %d (was %d)\n",
				r.PID, r.Build, r.Epoch, before.Epoch)
			return nil
		}
		// The lock is free for a moment while the new image starts and takes
		// it again, so only a process that is gone has exited. An exec from a
		// thread other than the group leader also shows the leader as a
		// zombie for a moment, so it must look gone on a few polls in a row.
		if captain.Leader(h) == nil && !proc.Alive(o.PID, o.PIDStart) {
			if gone++; gone >= 3 {
				return fmt.Errorf("the supervisor (pid %d) exited during its restart: %s", o.PID, lastLines(logPath, 5))
			}
		} else {
			gone = 0
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the supervisor (pid %d) did not restart within %v; see %s", o.PID, wait, logPath)
		}
	}
}

// readyRecord is the restart record of the supervisor with pid, when it is
// the current leader's: that supervisor restarts in place on SIGUSR1.
func readyRecord(q store.Q, pid int) (*restartRecord, error) {
	r, err := readRestart(q)
	if err != nil || r == nil || r.PID != pid {
		return nil, err
	}
	l, err := store.CurrentLeader(q)
	if err != nil || l.Epoch != r.Epoch {
		// No leader table yet: the supervisor is still creating the store.
		return nil, nil
	}
	return r, nil
}

func lastLines(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	lines := strings.Split(strings.TrimRight(clean(string(b)), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// backupCmd writes a consistent copy of ak.db beside it, without upgrading
// its schema, and prints the copy's path.
func backupCmd(args []string) error {
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	out := fs.String("o", "", "where to write the copy (default: ak.db.backup-<unix time> beside ak.db)")
	fs.Parse(args)
	if err := notInWorker("ak backup"); err != nil {
		return err
	}
	h := home()
	dst := *out
	if dst == "" {
		dst = supervisor.DBPath(h) + fmt.Sprintf(".backup-%d", time.Now().Unix())
	}
	if err := store.Backup(supervisor.DBPath(h), dst); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists; pass -o with a new path", dst)
		}
		return err
	}
	fmt.Println(dst)
	return nil
}
