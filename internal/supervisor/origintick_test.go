package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

const (
	oldOrigin = "https://github.com/old/r.git"
	newOrigin = "https://github.com/new/r.git"
)

// hangOrigin moves lane id's origin as a rename would and points the forge at
// a gh that hangs while hang exists, touching called first. Once hang is
// gone it answers as fake-gh does, which reads old/r and new/r as the same
// repo. The origin check's own timeout is long enough to fail a tick bound.
func hangOrigin(t *testing.T, e *env, id string) (hang, called string) {
	t.Helper()
	if err := store.SetLaneOrigin(e.sv.S.DB, id, oldOrigin, oldOrigin, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	git(t, e.repo, "remote", "set-url", "origin", newOrigin)
	fake := prRenameGH(t).Bin
	dir := t.TempDir()
	called, hang = filepath.Join(dir, "called"), filepath.Join(dir, "hang")
	if err := os.WriteFile(hang, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(dir, "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\n[ -e "+hang+" ] && : > "+called+"\nwhile [ -e "+hang+" ]; do sleep 0.1; done\nexec "+fake+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	e.sv.cfg.Forge = devlane.GH{Bin: gh}
	oldTimeout := originCheckTimeout
	originCheckTimeout = 10 * time.Second
	t.Cleanup(func() { originCheckTimeout = oldTimeout })
	return hang, called
}

// waitFile waits for gh to touch called.
func waitFile(t *testing.T, called string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(called); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("gh was never asked about the origin")
		}
	}
}

// quickTick ticks once and fails if the tick took more than 2s, as one that
// waited on the hung gh would.
func quickTick(t *testing.T, e *env, what string) {
	t.Helper()
	start := time.Now()
	e.tickOnce()
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("tick blocked %v on %s", d.Round(time.Second), what)
	}
}

// A no-change completion checks a moved origin off the tick: a hung gh
// holds up no tick, and a cancel stops the check. A cleanup then checks it
// off the tick too, and finishes once gh answers.
func TestNoChangeAndCleanupReadOriginOffTick(t *testing.T) {
	e := newEnv(t, hooked, nil)
	id := e.submit("task")
	e.tick()
	r := e.launches(1)
	hang, called := hangOrigin(t, e, id)

	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "already done"})
	quickTick(t, e, "a no-change completion's origin check")
	waitFile(t, called)
	quickTick(t, e, "a no-change completion's origin check")
	if len(e.sv.deliveries) != 1 {
		t.Fatalf("%d jobs, want the origin check's", len(e.sv.deliveries))
	}
	if _, err := Send(e.sv.S, e.clk.Now(), CmdCancel, id, Command{}); err != nil {
		t.Fatal(err)
	}
	quickTick(t, e, "a cancelled origin check")
	e.tick()
	e.want(id, "cancelled")
	if len(e.sv.deliveries) != 0 {
		t.Fatalf("%d jobs left", len(e.sv.deliveries))
	}

	// The cleanup's origin check hangs too, and the tick goes on.
	os.Remove(called)
	ev, err := Send(e.sv.S, e.clk.Now(), CmdCleanup, id, Command{})
	if err != nil {
		t.Fatal(err)
	}
	quickTick(t, e, "a cleanup's origin check")
	waitFile(t, called)
	quickTick(t, e, "a cleanup's origin check")
	if got, err := store.GetEvent(e.sv.S.DB, ev); err != nil || got.Status != "claimed" {
		t.Fatalf("cleanup event %+v, %v: want it claimed while origin is read", got, err)
	}
	// Once gh answers, the cleanup verifies the rename and goes on to the
	// landed check, which fails without reaching github.com.
	if err := os.Remove(hang); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	e.tick()
	got, err := store.GetEvent(e.sv.S.DB, ev)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got.Result, "origin in") || !strings.Contains(got.Result+got.LastError, "landed check") {
		t.Fatalf("cleanup: %+v", got)
	}
	if l := e.lane(id); l.OriginURL != newOrigin {
		t.Fatalf("rename not saved: %s", l.OriginURL)
	}
}

// A discard stops a cleanup's hung origin check rather than waiting it out.
func TestDiscardStopsCleanupOriginRead(t *testing.T) {
	e := newEnv(t, hooked, nil)
	id := e.submit("task")
	e.tick()
	e.launches(1)
	e.send(CmdCancel, id, Command{})
	e.want(id, "cancelled")
	_, called := hangOrigin(t, e, id)

	if _, err := Send(e.sv.S, e.clk.Now(), CmdCleanup, id, Command{}); err != nil {
		t.Fatal(err)
	}
	quickTick(t, e, "a cleanup's origin check")
	waitFile(t, called)
	if _, err := Send(e.sv.S, e.clk.Now(), CmdDiscard, id, Command{}); err != nil {
		t.Fatal(err)
	}
	quickTick(t, e, "a discarded lane's origin check")
	e.tick()
	if l := e.lane(id); l.WorktreeState != "removed" {
		t.Fatalf("worktree %s after discard", l.WorktreeState)
	}
	if len(e.sv.deliveries) != 0 {
		t.Fatalf("%d jobs left", len(e.sv.deliveries))
	}
}

// A launch checks origin in its worktree prep, off the tick: a hung gh holds
// up no tick, and a cancel stops it. Once gh verifies the rename the prep
// goes on with the new origin.
func TestAcquireReadsOriginOffTick(t *testing.T) {
	e := newEnv(t, hooked, func(c *Config) { c.PrepWait = 10 * time.Millisecond })
	a, b := e.submitQueued("a"), e.submitQueued("b")
	hang, called := hangOrigin(t, e, a)
	if err := store.SetLaneOrigin(e.sv.S.DB, b, oldOrigin, oldOrigin, e.clk.Now()); err != nil {
		t.Fatal(err)
	}

	quickTick(t, e, "a launch's origin check")
	waitFile(t, called)
	quickTick(t, e, "a launch's origin check")
	e.launches(0)
	if _, err := Send(e.sv.S, e.clk.Now(), CmdCancel, a, Command{}); err != nil {
		t.Fatal(err)
	}
	quickTick(t, e, "a cancelled launch's origin check")
	e.want(a, "cancelled")
	if e.sv.preps[a] != nil {
		t.Fatal("the cancelled lane's prep is still running")
	}

	// Once gh answers, b's prep verifies the rename, saves it and goes on to
	// fetch from the new origin, which fails without reaching github.com.
	if err := os.Remove(hang); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	e.tick()
	for i := 0; i < 100 && e.lane(b).State == "queued"; i++ {
		time.Sleep(20 * time.Millisecond)
		e.tick()
	}
	l := e.want(b, "failed")
	if strings.Contains(l.OutcomeReason, "origin in") || !strings.Contains(l.OutcomeReason, "git fetch") {
		t.Fatalf("lane failed with %q, want the fetch after the origin check", l.OutcomeReason)
	}
	if l.OriginURL != newOrigin || l.PushURL != newOrigin {
		t.Fatalf("rename not kept: origin %s (push %s)", l.OriginURL, l.PushURL)
	}
}

// cleanedEvent ticks until cleanup event ev is handled and returns it.
func cleanedEvent(t *testing.T, e *env, ev int64) *store.Event {
	t.Helper()
	for range 10 {
		e.tick()
		got, err := store.GetEvent(e.sv.S.DB, ev)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != "claimed" && got.Status != "pending" {
			return got
		}
		e.clk.Add(3600) // past a failed attempt's backoff
	}
	t.Fatalf("cleanup event %d never ended", ev)
	return nil
}

// reachedLanded says whether a cleanup got past the origin check to the
// landed check, which fails without reaching github.com.
func reachedLanded(ev *store.Event) bool {
	return !strings.Contains(ev.Result, "origin in") && strings.Contains(ev.Result+ev.LastError, "landed check")
}

// Two cleanups of one lane while gh is slow don't cut short each other's
// origin check. Each one's check runs to its end, and both reach the landed
// check rather than failing as stopped.
func TestConcurrentCleanupsKeepOriginChecks(t *testing.T) {
	e := newEnv(t, hooked, nil)
	id := e.submit("task")
	e.tick()
	e.launches(1)
	e.send(CmdCancel, id, Command{})
	hang, called := hangOrigin(t, e, id)

	first, err := Send(e.sv.S, e.clk.Now(), CmdCleanup, id, Command{})
	if err != nil {
		t.Fatal(err)
	}
	quickTick(t, e, "a cleanup's origin check")
	waitFile(t, called)
	second, err := Send(e.sv.S, e.clk.Now(), CmdCleanup, id, Command{})
	if err != nil {
		t.Fatal(err)
	}
	quickTick(t, e, "a second cleanup's origin check")
	if n := len(e.sv.deliveries); n != 2 {
		t.Fatalf("%d origin checks running, want both cleanups'", n)
	}
	for _, j := range e.sv.deliveries {
		if j.ended() {
			t.Fatal("the second cleanup stopped the first one's origin check")
		}
	}
	if err := os.Remove(hang); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	e.tick()
	for _, ev := range []int64{first, second} {
		got, err := store.GetEvent(e.sv.S.DB, ev)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got.LastError, errOriginStopped.Error()) || !reachedLanded(got) {
			t.Fatalf("cleanup %d: %+v", ev, got)
		}
	}
}

// An origin check stopped before it ended fails its event rather than
// reading as a moved origin, and the retry checks again.
func TestStoppedOriginCheckRetries(t *testing.T) {
	e := newEnv(t, hooked, nil)
	id := e.submit("task")
	e.tick()
	e.launches(1)
	e.send(CmdCancel, id, Command{})
	hang, called := hangOrigin(t, e, id)

	ev, err := Send(e.sv.S, e.clk.Now(), CmdCleanup, id, Command{})
	if err != nil {
		t.Fatal(err)
	}
	quickTick(t, e, "a cleanup's origin check")
	waitFile(t, called)
	for _, j := range e.sv.deliveries {
		j.cancel() // as a shutdown would
	}
	e.waitDeliveries()
	e.tick()
	got, err := store.GetEvent(e.sv.S.DB, ev)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "pending" || got.LastError != errOriginStopped.Error() {
		t.Fatalf("stopped cleanup: %+v", got)
	}

	os.Remove(called)
	if err := os.Remove(hang); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	e.clk.Add(3600)
	if got := cleanedEvent(t, e, ev); !reachedLanded(got) {
		t.Fatalf("retried cleanup: %+v", got)
	}
	if l := e.lane(id); l.OriginURL != newOrigin {
		t.Fatalf("the retry didn't verify the rename: origin %s", l.OriginURL)
	}
}

// A no-change completion whose origin moved, and gh can't verify it as a
// rename, goes dead for the captain to restore the remote and redrive.
func TestNoChangeMovedOriginGoesDead(t *testing.T) {
	e := newEnv(t, hooked, func(c *Config) { c.MaxAttempts = 2 })
	id := e.submit("task")
	e.tick()
	r := e.launches(1)
	if err := store.SetLaneOrigin(e.sv.S.DB, id, oldOrigin, oldOrigin, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	git(t, e.repo, "remote", "set-url", "origin", newOrigin)
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	e.sv.cfg.Forge = devlane.GH{Bin: gh}

	e.declare(r, worker.Declaration{Kind: worker.Complete, NoChange: true, Note: "already done"})
	var dead []store.Event
	for range 6 {
		e.tick()
		if dead, _ = store.ListEvents(e.sv.S.DB, "dead", id, 10); len(dead) > 0 {
			break
		}
		e.clk.Add(3600)
	}
	if len(dead) != 1 || !strings.Contains(dead[0].LastError, "origin in") ||
		!strings.Contains(dead[0].LastError, "then redrive the delivery") {
		t.Fatalf("dead %+v", dead)
	}
	if l := e.lane(id); l.State == "done" || l.OriginURL != oldOrigin {
		t.Fatalf("lane %s with origin %s after a moved origin", l.State, l.OriginURL)
	}
}

// originRead starts one check per event and answers errDelivering until it
// ends, without starting another.
func TestOriginReadWaitsForItsJob(t *testing.T) {
	e := newEnv(t, hooked, nil)
	id := e.submitQueued("task")
	_, called := hangOrigin(t, e, id)
	l := e.lane(id)
	if _, err := e.sv.originRead(42, l); !errors.Is(err, errDelivering) {
		t.Fatalf("first read: %v", err)
	}
	job := e.sv.deliveries[42]
	waitFile(t, called)
	if _, err := e.sv.originRead(42, l); !errors.Is(err, errDelivering) || e.sv.deliveries[42] != job {
		t.Fatalf("read in flight: %v, job replaced %v", err, e.sv.deliveries[42] != job)
	}
	job.cancel()
	<-job.done
	if _, err := e.sv.originRead(42, l); !errors.Is(err, errOriginStopped) {
		t.Fatalf("stopped read: %v", err)
	}
	if e.sv.deliveries[42] != nil {
		t.Fatal("the ended job is still kept")
	}
}

// Only a real delivery counts as one. An origin check or a thread reply
// sharing an event's job doesn't, so set_checks never restarts it.
func TestOriginCheckIsNotADelivery(t *testing.T) {
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, c := range []struct {
		job  *deliverJob
		want bool
	}{
		{&deliverJob{lane: "a"}, true},
		{&deliverJob{lane: "a", check: "origin"}, false},
		{&deliverJob{lane: "a", check: "landed"}, false},
		{&deliverJob{lane: "a", forgeWrite: true}, false},
	} {
		if got := c.job.delivers(); got != c.want {
			t.Errorf("%+v delivers() = %v, want %v", c.job, got, c.want)
		}
		sv := &Supervisor{deliveries: map[int64]*deliverJob{1: c.job}}
		c.job.cancel, c.job.done = cancel, make(chan struct{})
		if got := sv.delivering("a"); got != c.want {
			t.Errorf("%+v: delivering = %v, want %v", c.job, got, c.want)
		}
	}
}
