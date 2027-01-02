// Package app is the line between the kernel and the apps that run lanes on
// it (docs/design/kernel-app-split.md). The kernel owns lanes, runs, events,
// timers, the judge machinery and the transaction every step commits in. An
// app owns what its lanes do: how they launch, what a worker's completion
// means, the I/O that follows, and the pollers that watch the outside world.
//
// Every hook that changes state works as the judge's act does: any I/O runs
// first, and the hook returns a Change, which the kernel commits together
// with the lane's transition and the event's ack in one transaction. So a
// crash between the I/O and the commit leaves nothing half done, and the
// retried event runs the hook again. I/O that must not run twice goes
// through RunEffect, which looks for an earlier result before doing it.
package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Change is an app's database writes for one step. The kernel runs it in the
// transaction that moves the lane and acks the event, before the move, so
// fields it sets on the lane are saved with the move.
type Change func(tx *sql.Tx) error

// Then runs each change in order, skipping nil ones.
func Then(cs ...Change) Change {
	return func(tx *sql.Tx) error {
		for _, c := range cs {
			if c == nil {
				continue
			}
			if err := c(tx); err != nil {
				return err
			}
		}
		return nil
	}
}

// Lane is the kernel's lane row. Phase 1 keeps the schema as is, so app
// fields still live on it.
type Lane = store.Lane

// ErrPending from a hook means its I/O is still running off the tick. The
// event stays claimed, and the hook runs again once a source says the work
// ended.
var ErrPending = errors.New("app work in progress")

// Refusal is a hook declining an event, or the captain's command, for a
// reason the captain reads. The kernel acks the event as rejected with Msg
// instead of retrying it.
type Refusal struct{ Msg string }

func (r *Refusal) Error() string { return r.Msg }

// Refuse makes a Refusal.
func Refuse(format string, args ...any) error {
	return &Refusal{fmt.Sprintf(format, args...)}
}

// Completion is a worker's completion, as the kernel hands it to Finish once
// the lane is waiting on its app.
type Completion struct {
	EventID  int64
	RunID    int64
	NoChange bool
	Summary  string
}

// Event is what Observe sees: a kernel event addressed to the app's lane
// (Stored set), or the result of a read one of its sources made (Data set).
type Event struct {
	Type   string
	Stored *store.Event
	Data   any
}

// Profile is how the kernel runs a lane of one of the app's kinds.
type Profile struct {
	Priority   int    // queued lanes launch lowest first
	Nudge      string // typed into an idle worker
	QuickNudge bool   // the first idle check comes after the judge's shorter wait
	Memory     bool   // the brief carries memory notes
	// Finish: a worker's complete waits on the app's Finish. Otherwise the
	// completion is the lane's result, and the lane is done.
	Finish bool
	// Intake: the lane is new work, which the kernel holds before its first
	// run while its workspace is over its attention budget.
	Intake bool
}

// Run is what the kernel has gathered for a run's brief.
type Run struct {
	Incarnation int
	Dir         string
	Answered    []store.Decision
	Unread      []store.Message
	Memory      string
	Unblocked   *string // why the lane was blocked, when a resume unblocked it
	// DeadEnd, when set, is the error the last run's conversation ended on
	// that a resume would meet again, so this run starts a fresh one. Its
	// brief must hand the work over, since the worker remembers nothing.
	DeadEnd string
	// SkillCall says how the run's harness invokes skill from the plugin
	// named plugin, or "" when it can't. A plan that loads a plugin dir
	// names its starting skill in the brief this way.
	SkillCall func(plugin, skill string) string
	// After is the lane this one was submitted to wait for, nil for none.
	After *After
}

// After is a lane another waited for, as that lane's brief quotes it.
type After struct {
	Lane, Kind, State string
	// Text is the summary or findings its worker ended with: a worker's
	// words, which the brief quotes as data.
	Text string
}

// Skill is a skill a run's prompt tells the worker to start with: its
// plugin, its name and how the harness invokes it. Call is "" for none.
type Skill struct {
	Plugin, Name, Call string
}

// LaunchPlan is what the app gives a run. The kernel refuses a plan the
// lane's harness can't run (a model it can't pick, or no built-in tools).
type LaunchPlan struct {
	Brief string
	// Workdir, when set, is where the run works instead of the lane's
	// worktree: a directory inside Run.Dir, which the kernel creates.
	Workdir string
	// Model is the model to run, as the provider names it; "" is the
	// harness's default.
	Model string
	// NoTools starts the run with none of the harness's built-in tools, and
	// Tools names the kernel MCP tools it keeps.
	NoTools bool
	Tools   []string
	// Fresh starts a new harness session even when the last run's could be
	// resumed.
	Fresh bool
	// Skills is a plugin dir the run loads, inside Run.Dir; "" for none. The
	// kernel refuses it when the harness can't load one, or its login
	// doesn't reach the harness home the plugin loads in.
	Skills string
	// Record, if set, runs in the transaction that records the run. A
	// *Relaunch from it abandons the launch, and the lane launches again.
	Record Change
}

// Waiting from Acquire or Launch leaves the lane queued without a slot while
// work it needs runs off the tick, such as a download. Why is what the
// captain sees meanwhile.
type Waiting struct{ Why string }

func (w *Waiting) Error() string { return w.Why }

// Relaunch from a LaunchPlan's Record abandons a launch whose plan went
// stale while it prepared. Why says what changed.
type Relaunch struct{ Why string }

func (r *Relaunch) Error() string { return r.Why }

// Stopped is what Stop leaves: a note for the captain about what may be left
// outside, and the change to commit with the stop.
type Stopped struct {
	Note   string
	Change Change
}

// Phase is when in a tick a source polls.
type Phase int

const (
	BeforeEvents Phase = iota // before pending events: hands in ended work
	AfterEvents               // after pending events: starts work they asked for
	AfterRuns                 // after runs are checked
)

// Source is a poller the kernel runs each tick.
type Source struct {
	Name  string
	Phase Phase
	Poll  func() error
}

// App is one app's hooks. A hook that returns a *Refusal declines; any other
// error retries the event.
type App interface {
	Name() string
	Kinds() []string
	Profile(l *Lane) Profile

	// Acquire readies the lane's workspace before a launch.
	Acquire(ctx context.Context, l *Lane) error
	// Launch writes what the run reads and returns its brief.
	Launch(ctx context.Context, l *Lane, run Run) (LaunchPlan, error)

	// Finish runs when a lane whose profile has Finish completes.
	Finish(ctx context.Context, l *Lane, c Completion) (Step, Change, error)
	// Observe runs for an app event on the lane, or a read of its sources.
	Observe(ctx context.Context, l *Lane, ev Event) (Step, Change, error)
	// Transition hears every move of the app's lanes, in its transaction.
	Transition(q store.Q, l *Lane, from, to lane.State) error

	// Stop halts the lane's app work before a pause or cancel.
	Stop(ctx context.Context, l *Lane, ev lane.Event, eventID int64) (Stopped, error)
	// Release frees the lane's workspace for a cleanup, or with force a
	// discard, in event eventID, and says what it did. It may return
	// ErrPending while its I/O runs off the tick.
	Release(ctx context.Context, l *Lane, force bool, eventID int64) (string, error)
	// Close stops all the app's work when the kernel shuts down.
	Close()

	Sources() []Source
	Policies() []JudgePolicy
}

// Kernel is the services an app gets from the kernel.
type Kernel interface {
	Now() int64
	Logf(format string, args ...any)
	Context() context.Context
	Store() *store.Store
	Audit(q store.Q, l *Lane, runID, eventID int64, action, detail string) error
	// Move moves one of the app's own lanes (a child it made) by the kernel.
	Move(q store.Q, l *Lane, ev lane.Event, eventID, runID int64, detail string) error
	// Take turns a step into the event's result and the change that commits
	// it, as the kernel does with what Finish and Observe return.
	Take(eventID, runID int64, l *Lane, st Step, ch Change) (string, Change, error)
	// Effect runs e for lane laneID through RunEffect.
	Effect(ctx context.Context, laneID string, e Effect) (Result, error)
}
