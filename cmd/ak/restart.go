package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mattn/go-isatty"

	"github.com/venkata91/agent-kernel/internal/captain"
	"github.com/venkata91/agent-kernel/internal/store"
	"github.com/venkata91/agent-kernel/internal/supervisor"
)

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

// runUntilRestart runs sv until ctx ends, leadership is lost or a SIGHUP on
// hup asks for a restart on a build that runs. It returns that build, or ""
// when the supervisor should exit. A SIGHUP whose build fails its check is
// recorded and the supervisor keeps running.
func runUntilRestart(ctx context.Context, sv *supervisor.Supervisor, interval time.Duration, h, self string,
	hup <-chan os.Signal) (string, error) {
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
			case <-hup:
			}
			if onTerminal() {
				// A supervisor run in a terminal gets SIGHUP when the
				// terminal closes, and stops as it did before restarts.
				fmt.Fprintln(os.Stderr, "ak: hangup on the terminal; stopping")
				cancel()
				return
			}
			bin, err := restartTarget(rctx, h)
			if rctx.Err() != nil {
				return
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

// onTerminal reports whether stderr is a terminal. The captain's autostart
// sends it to supervise.log.
func onTerminal() bool {
	return isatty.IsTerminal(os.Stderr.Fd())
}

// Exit codes of ak supervise -restart when there is no supervisor to restart
// in place, so the caller knows to fall back to stopping it.
const (
	exitNoSupervisor = 4
	exitTooOld       = 5
)

// restartCmd asks the running supervisor to restart itself in place on the
// build in $AK_HOME/bin and waits until it has.
func restartCmd(h string, wait time.Duration) error {
	o := captain.Leader(h)
	if o == nil {
		fmt.Fprintln(os.Stderr, "ak: no supervisor is running; the next captain tool call that lists or changes lanes starts one")
		os.Exit(exitNoSupervisor)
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
		fmt.Fprintf(os.Stderr, "ak: the supervisor (pid %d) is from an ak that can't restart in place; "+
			"stop it with kill %d, and the next captain tool call that lists or changes lanes starts one\n", o.PID, o.PID)
		os.Exit(exitTooOld)
	}
	target, err := managedBuild(h)
	if err != nil {
		return err
	}
	if err := syscall.Kill(o.PID, syscall.SIGHUP); err != nil {
		return fmt.Errorf("signal the supervisor (pid %d): %w", o.PID, err)
	}
	logPath := filepath.Join(h, "supervise.log")
	deadline := time.Now().Add(wait)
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
		if captain.Leader(h) == nil {
			return fmt.Errorf("the supervisor (pid %d) exited during its restart: %s", o.PID, lastLines(logPath, 5))
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the supervisor (pid %d) did not restart within %v; see %s", o.PID, wait, logPath)
		}
	}
}

// readyRecord is the restart record of the supervisor with pid, when it is
// the current leader's: that supervisor restarts in place on SIGHUP.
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
