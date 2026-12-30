package supervisor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// notifier runs the configured command for one outbox note at a time, with
// the note's body as JSON on stdin and a timeout, on its own goroutine so a
// slow or failing command never holds up a tick. It never touches the store:
// the supervisor marks a note sending before handing it over and records the
// result the notifier reports.
type notifier struct {
	cmd     string
	timeout time.Duration
	logf    func(string, ...any)
	run     func(store.OutboxRow) store.NoteResult
	jobs    chan store.OutboxRow
	results chan noteDone
	done    chan struct{}
	ctx     context.Context
	cancel  context.CancelFunc

	// Only the supervisor's goroutine reads or writes these. inFlight is the
	// note handed over and not yet recorded, and got is its result once
	// it arrived.
	inFlight int64
	got      *noteDone
}

type noteDone struct {
	id  int64
	res store.NoteResult
}

func startNotifier(cmd string, timeout time.Duration, logf func(string, ...any)) *notifier {
	n := newNotifier(timeout, logf)
	n.cmd, n.run = cmd, n.runCmd
	go n.serve()
	return n
}

func newNotifier(timeout time.Duration, logf func(string, ...any)) *notifier {
	n := &notifier{timeout: timeout, logf: logf, jobs: make(chan store.OutboxRow, 1),
		results: make(chan noteDone, 1), done: make(chan struct{})}
	n.ctx, n.cancel = context.WithCancel(context.Background())
	return n
}

func (n *notifier) serve() {
	defer close(n.done)
	for r := range n.jobs {
		n.results <- noteDone{r.ID, n.run(r)}
	}
}

// send hands over a note already marked sending. The caller sends only when
// busy is false, so it never blocks.
func (n *notifier) send(r store.OutboxRow) {
	n.inFlight = r.ID
	n.jobs <- r
}

func (n *notifier) busy() bool { return n.inFlight != 0 }

// result returns the finished send's result, waiting for it when wait is
// set, or nil when there is none.
func (n *notifier) result(wait bool) *noteDone {
	if n.got == nil && n.inFlight != 0 {
		if wait {
			d := <-n.results
			n.got = &d
		} else {
			select {
			case d := <-n.results:
				n.got = &d
			default:
			}
		}
	}
	return n.got
}

// recorded clears the result once the store has it.
func (n *notifier) recorded() { n.inFlight, n.got = 0, nil }

// stop lets the send in flight run for up to one timeout, then kills it,
// since nothing would kill it once the supervisor exits. A killed send's
// outcome is unknown.
func (n *notifier) stop() {
	close(n.jobs)
	select {
	case <-n.done:
	case <-time.After(n.timeout):
		n.logf("notify: stopped the send of note %d", n.inFlight)
		n.cancel()
		<-n.done
	}
}

// noteOutput is how much of a failed command's output its note keeps.
const noteOutput = 500

func (n *notifier) runCmd(r store.OutboxRow) store.NoteResult {
	ctx, cancel := context.WithTimeout(n.ctx, n.timeout)
	defer cancel()
	c := exec.CommandContext(ctx, "/bin/sh", "-c", n.cmd)
	c.Stdin = strings.NewReader(r.Body + "\n")
	// Kill the whole process group on timeout, and stop waiting for output a
	// stray child may still hold open.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	c.WaitDelay = time.Second
	out, err := c.CombinedOutput()
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay) && c.ProcessState.Success():
		return store.NoteResult{Sent: true}
	case n.ctx.Err() != nil:
		return store.NoteResult{Unknown: true, Err: "outcome unknown: the supervisor stopped during the send"}
	case ctx.Err() != nil:
		return store.NoteResult{Unknown: true, Err: fmt.Sprintf("outcome unknown: timed out after %s", n.timeout)}
	}
	out = bytes.TrimSpace(out)
	if len(out) > noteOutput {
		out = out[:noteOutput]
	}
	return store.NoteResult{Err: strings.TrimSpace(fmt.Sprintf("%v: %s", err, out))}
}
