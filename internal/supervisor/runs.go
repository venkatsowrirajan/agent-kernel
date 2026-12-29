package supervisor

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/contain"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/housekeep"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// NudgeText is typed into an idle dev worker that has not reported;
// ReportNudgeText into a report worker, who must not commit.
const (
	NudgeText = "agent-kernel: you are idle without reporting. If the task is finished, commit and call the complete tool; if it needs no change, commit nothing and call complete with no_change and why. " +
		"If you need the captain, call needs_decision. If you are stuck, call blocked." +
		" If you are waiting on a command running in the background, call progress with wait_minutes. Otherwise continue."
	ReportNudgeText = "agent-kernel: you are idle without reporting. If you have the answer, call the complete tool " +
		"with your findings as the summary. If you need the captain, call needs_decision. If you are stuck, call blocked." +
		" If you are waiting on a command running in the background, call progress with wait_minutes. Otherwise continue."
)

// ReviewNudgeText is typed into an idle reviewer.
const ReviewNudgeText = "agent-kernel: you are idle without reporting. If you have reviewed the change, call approve " +
	"or request_changes with your findings. If you are stuck, call blocked." +
	" If you are waiting on a command running in the background, call progress with wait_minutes. Otherwise continue."

// JudgeNudgeText is typed into an idle judge.
const JudgeNudgeText = "agent-kernel: you are idle without answering. Call exactly one of your answer tools, " +
	"or undecided if you can't tell."

func (sv *Supervisor) nudgeText(l *store.Lane) string { return sv.appOf(l).Profile(l).Nudge }

func handleOf(r *store.Run) adapter.Handle {
	return adapter.Handle{Backend: r.Backend, SessionName: r.SessionName, PID: r.PID, PIDStart: r.PIDStart, Token: r.Token}
}

// Screens the kernel saves in a run dir when it ends a run the worker did not
// report on: at launch grace, or at any later exit.
const (
	GraceCapture = "grace-capture.txt"
	ExitCapture  = "exit-capture.txt"
)

// RunDir is where a run keeps its files.
func RunDir(home, laneID string, inc int) string {
	return filepath.Join(home, "runs", laneID, strconv.Itoa(inc))
}

func (sv *Supervisor) runDir(laneID string, inc int) string { return RunDir(sv.cfg.Home, laneID, inc) }

// writePRPack writes the context of the PR a report lane reviews into dir.
// What the forge can't give is noted in the pack for the worker to report.
func (sv *Supervisor) writePRPack(l *store.Lane, dir string) error {
	p, ok := sv.cfg.Forge.(devlane.PRPacker)
	if !ok {
		return devlane.WritePRPackError(dir, "this kernel's forge cannot read PRs")
	}
	top, u, err := devlane.Origin(l.Repo)
	if err != nil {
		return devlane.WritePRPackError(dir, fmt.Sprintf("could not read the repo's origin: %v", err))
	}
	return p.WritePRPack(context.Background(), l.Repo, devlane.GHRepo(u, memory.OriginKey(u, top)), l.PR, dir)
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// keepScreen saves a captured screen in the run dir and returns its path, or
// "" if there was nothing to save or the write failed. It never fails the
// caller: losing the screen must not stop the exit that follows.
func (sv *Supervisor) keepScreen(r *store.Run, name, screen string) string {
	if strings.TrimSpace(screen) == "" {
		return ""
	}
	dir := sv.runDir(r.LaneID, r.Incarnation)
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		sv.logf("lane %s: save screen: %v", r.LaneID, err)
		return ""
	}
	if err := os.WriteFile(path, []byte(screen), 0o600); err != nil {
		sv.logf("lane %s: save screen: %v", r.LaneID, err)
		return ""
	}
	return path
}

// checkScreen captures the run's screen for a check that may end the run.
// A replay after a crash finds the session already ended, so a blank capture
// falls back to the screen saved as name before the crash, with its path.
func (sv *Supervisor) checkScreen(r *store.Run, name string) (screen, saved string) {
	screen = sv.adapterOf(r).Capture(handleOf(r))
	if strings.TrimSpace(screen) != "" {
		return screen, ""
	}
	p := filepath.Join(sv.runDir(r.LaneID, r.Incarnation), name)
	if b, err := os.ReadFile(p); err == nil {
		return string(b), p
	}
	return screen, ""
}

// keepChecked saves a screen from checkScreen unless it came from the file.
func (sv *Supervisor) keepChecked(r *store.Run, name, screen, saved string) string {
	if saved != "" {
		return saved
	}
	return sv.keepScreen(r, name, screen)
}

// LastScreen finds the newest screen the kernel saved for a lane's runs
// (oldest first): the run it belongs to, its path and its contents.
func LastScreen(home string, runs []store.Run) (*store.Run, string, string) {
	for i := len(runs) - 1; i >= 0; i-- {
		r := &runs[i]
		for _, name := range []string{ExitCapture, GraceCapture} {
			path := filepath.Join(RunDir(home, r.LaneID, r.Incarnation), name)
			if b, err := os.ReadFile(path); err == nil {
				return r, path, string(b)
			}
		}
	}
	return nil, "", ""
}

// captureExit saves the run's screen before the kernel ends its session.
func (sv *Supervisor) captureExit(r *store.Run) string {
	return sv.keepScreen(r, ExitCapture, sv.adapterOf(r).Capture(handleOf(r)))
}

func savedTo(path string) string {
	if path == "" {
		return "no screen saved"
	}
	return "screen saved to " + path
}

// ScreenTail returns the last n lines of a screen, ignoring blank ones at the
// end. Every line break counts, so each line it returns is one a reader sees.
func ScreenTail(screen string, n int) string {
	lines := strings.Split(strings.TrimRight(memory.Newlines(screen), " \t\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// Lines of a dead harness's screen kept in its run_lost row, and that
// row's cap on them.
const (
	screenEnds    = "; screen ends: "
	exitTailLines = 5
	exitTailRunes = 400
)

// exitTail is the end of a dead harness's screen on one line, for its
// run_lost reason: its last few non-blank lines joined with " | ".
func exitTail(screen string) string {
	var keep []string
	for _, line := range strings.Split(ScreenTail(screen, 3*exitTailLines), "\n") {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			keep = append(keep, line)
		}
	}
	keep = keep[max(0, len(keep)-exitTailLines):]
	r := []rune(strings.Join(keep, " | "))
	if len(r) > exitTailRunes {
		// The end is where the error is, so cut the front.
		r = append([]rune("..."), r[len(r)-exitTailRunes+3:]...)
	}
	return string(r)
}

// loginScreen reports whether the adapter reads screen as a login failure.
func loginScreen(a adapter.Adapter, screen string) (string, bool) {
	if ls, ok := a.(adapter.LoginScreen); ok {
		return ls.LoginScreen(screen)
	}
	return "", false
}

// hooklessFailure is the login or model failure on the screen of l's live
// run, read as launch grace reads it, while the run has sent no hook; or "".
func (sv *Supervisor) hooklessFailure(l *store.Lane) string {
	if l.CurrentRunID == 0 {
		return ""
	}
	r, err := store.GetRun(sv.S.DB, l.CurrentRunID)
	if err != nil || r.Phase == store.PhaseExited || r.LastHookAt > 0 {
		return ""
	}
	a := sv.adapterOf(r)
	why, _ := loginScreen(a, a.Capture(handleOf(r)))
	return why
}

func stallScreen(a adapter.Adapter, screen, stopError string) (string, bool) {
	if ss, ok := a.(adapter.StallScreen); ok {
		return ss.StallScreen(screen, stopError)
	}
	return "", false
}

// stopError is the error code the harness gave with idle hook event id.
func (sv *Supervisor) stopError(id int64) string {
	ev, err := store.GetEvent(sv.S.DB, id)
	if err != nil {
		return ""
	}
	var p struct {
		Detail string `json:"detail"`
	}
	json.Unmarshal(ev.Payload, &p)
	return p.Detail
}

// exitCurrent ends the lane's session if it has one, returning the run so the
// caller can record the end in its transaction.
func (sv *Supervisor) exitCurrent(l *store.Lane) (*store.Run, error) {
	if l.CurrentRunID == 0 {
		return nil, nil
	}
	r, err := store.GetRun(sv.S.DB, l.CurrentRunID)
	if err != nil || r.Phase == store.PhaseExited {
		return nil, err
	}
	sv.captureExit(r)
	if err := sv.adapterOf(r).Exit(handleOf(r), sv.cfg.ExitTimeout); err != nil {
		return nil, fmt.Errorf("exit run %d: %w", r.ID, err)
	}
	return r, nil
}

// endRun records that a run's process is confirmed gone and cancels its
// timers.
func (sv *Supervisor) endRun(q store.Q, r *store.Run, cause string) error {
	now := sv.now()
	r.Phase, r.EndedAt, r.EndCause, r.ExitConfirmed = store.PhaseExited, now, cause, true
	// The process is gone, so its tmp dir can go even if q rolls back.
	sv.dropRunTmp(sv.runDir(r.LaneID, r.Incarnation))
	if err := store.SaveRun(q, r); err != nil {
		return err
	}
	return store.CancelTimers(q, now, r.ID)
}

// dropRunTmp removes the tmp dir recorded in runDir. A failure only logs,
// and the dir stays.
func (sv *Supervisor) dropRunTmp(runDir string) {
	if _, err := housekeep.RemoveRunTmp(runDir); err != nil {
		sv.logf("removing a run's tmp dir: %v", err)
	}
}

// sweepRunTmps removes the tmp dirs of runs that ended while no supervisor
// was there to remove them.
func (sv *Supervisor) sweepRunTmps() error {
	runs, err := store.UnendedRuns(sv.S.DB)
	if err != nil {
		return err
	}
	live := map[string]bool{}
	for _, r := range runs {
		live[sv.runDir(r.LaneID, r.Incarnation)] = true
	}
	left, _ := filepath.Glob(filepath.Join(sv.cfg.Home, "runs", "*", "*", housekeep.RunTmp))
	for _, p := range left {
		if d := filepath.Dir(p); !live[d] {
			sv.dropRunTmp(d)
		}
	}
	return nil
}

// runLost ends a run that died or was given up on, and requeues its lane with
// backoff while the relaunch budget lasts.
// tail, if set, is the end of the run's screen. It is the worker's text, so
// it goes only at the end of audit details, where SplitWords quotes it.
func (sv *Supervisor) runLost(q store.Q, l *store.Lane, r *store.Run, eventID int64, cause, tail string) error {
	if err := sv.endRun(q, r, cause); err != nil {
		return err
	}
	if l.State != string(lane.Running) || l.CurrentRunID != r.ID {
		return sv.audit(q, l, r.ID, eventID, "run_ended", withTail(cause, tail))
	}
	if l.Relaunches < sv.cfg.MaxRelaunches {
		l.Relaunches++
		l.NotBefore = sv.now() + sv.cfg.RelaunchBackoff<<(l.Relaunches-1)
		return sv.move(q, l, lane.RunLost, lane.Kernel, eventID, r.ID,
			withTail(fmt.Sprintf("%s; relaunch %d of %d", cause, l.Relaunches, sv.cfg.MaxRelaunches), tail))
	}
	l.OutcomeReason = cause + "; relaunch budget spent"
	return sv.move(q, l, lane.RunLostFinal, lane.Kernel, eventID, r.ID, withTail(l.OutcomeReason, tail))
}

// runCapped ends a run that hit its process cap and fails its lane, without
// spending the relaunch budget on a run that would likely do it again.
func (sv *Supervisor) runCapped(q store.Q, l *store.Lane, r *store.Run, eventID int64, cause, tail string) error {
	if err := sv.endRun(q, r, cause); err != nil {
		return err
	}
	if l.State != string(lane.Running) || l.CurrentRunID != r.ID {
		return sv.audit(q, l, r.ID, eventID, "run_ended", withTail(cause, tail))
	}
	l.OutcomeReason = cause
	return sv.move(q, l, lane.RunLostFinal, lane.Kernel, eventID, r.ID, withTail(cause, tail))
}

func withTail(detail, tail string) string {
	if tail == "" {
		return detail
	}
	return detail + screenEnds + tail
}

// A run ends with cutShort when its supervisor died between recording it and
// seeing it start, so as a rule no worker ran. Up to maxCutShort of them in a
// row, since the lane's last run that went live, requeue without spending the
// relaunch budget; past that they spend it, so a launch that always takes the
// supervisor down still ends.
const (
	cutShort    = "launch interrupted by a supervisor restart"
	maxCutShort = 3
)

// A prefix match, so detail added to the cause later still counts.
func wasCutShort(r *store.Run) bool { return strings.HasPrefix(r.EndCause, cutShort) }

func (sv *Supervisor) launchInterrupted(q store.Q, l *store.Lane, r *store.Run) error {
	runs, err := store.LaneRuns(q, l.ID)
	if err != nil {
		return err
	}
	n := 0
	for i := len(runs) - 1; i >= 0; i-- {
		x := &runs[i]
		if x.ID == r.ID {
			continue
		}
		if wasCutShort(x) {
			n++
		} else if x.PIDStart != "" { // went live
			break
		}
	}
	if n >= maxCutShort || l.State != string(lane.Running) || l.CurrentRunID != r.ID {
		return sv.runLost(q, l, r, 0, cutShort, "")
	}
	if err := sv.endRun(q, r, cutShort); err != nil {
		return err
	}
	return sv.move(q, l, lane.RunLost, lane.Kernel, 0, r.ID,
		fmt.Sprintf("%s; not a relaunch (%d of %d free)", cutShort, n+1, maxCutShort))
}

// resumeFrom returns the lane's newest run that was not cut short or stuck
// at the trust dialog, starting from prev, its current one.
func (sv *Supervisor) resumeFrom(laneID string, prev *store.Run) (*store.Run, error) {
	if prev == nil || !wasCutShort(prev) && !wasTrustStuck(prev) {
		return prev, nil
	}
	runs, err := store.LaneRuns(sv.S.DB, laneID)
	if err != nil {
		return nil, err
	}
	for i := len(runs) - 1; i >= 0; i-- {
		if !wasCutShort(&runs[i]) && !wasTrustStuck(&runs[i]) {
			return &runs[i], nil
		}
	}
	return nil, nil
}

// launchQueued starts queued lanes, oldest first, into free slots.
func (sv *Supervisor) launchQueued() error {
	runs, err := store.UnendedRuns(sv.S.DB)
	if err != nil {
		return err
	}
	lanes, err := store.ListLanes(sv.S.DB, string(lane.Queued))
	if err != nil {
		return err
	}
	sv.sweepSkills(lanes)
	sv.sweepPreps(lanes)
	// A lane whose worktree is being made holds a slot.
	live := len(runs) + len(sv.preps)
	slots, err := sv.workspaceSlots(lanes)
	if err != nil {
		return err
	}
	sv.prepUntil = time.Now().Add(sv.cfg.PrepWait)
	// A judge has a deadline, and a review holds up a lane that is otherwise
	// finished, so they go first.
	first := func(l *store.Lane) int { return sv.appOf(l).Profile(l).Priority }
	sort.SliceStable(lanes, func(i, j int) bool { return first(&lanes[i]) < first(&lanes[j]) })
	if err := sv.recheckWaits(lanes); err != nil {
		return err
	}
	pf := &preflight{sv: sv, unended: map[int64]bool{}}
	for i := range runs {
		pf.unended[runs[i].ID] = true
	}
	hold := LaunchHold{Checks: sv.gate.checks, ChecksHeld: sv.gate.checksWhy}
	// Checks load the host as much as a worker, so they count toward the
	// gate's first free start, though not toward the cap.
	checks := sv.runningChecks()
	for i := range lanes {
		if sv.runCtx().Err() != nil {
			break
		}
		job := sv.preps[lanes[i].ID]
		held := job != nil
		if held && !job.ended() {
			// A write that failed on an earlier pass is tried again.
			sv.notePrep(&lanes[i], job)
			continue
		}
		if lanes[i].NotBefore > sv.now() {
			continue
		}
		if !held && live >= sv.cfg.MaxLive {
			pf.keepWait(&lanes[i], sv.lastHold)
			continue
		}
		if why := slots.full(lanes[i].WorkspaceID); !held && why != "" {
			pf.wait(lanes[i].ID, why)
			continue
		}
		// A judge has a deadline to meet, so the gate lets it through.
		judge := lanes[i].Pack == lane.KindJudge
		if short := sv.gated(live + checks); !held && !judge && short != "" {
			hold.Held = short
			pf.keepWait(&lanes[i], sv.lastHold)
			continue
		}
		ok, err := sv.launch(&lanes[i], pf)
		if err != nil {
			return fmt.Errorf("launch %s: %w", lanes[i].ID, err)
		}
		if ok && !held {
			live++
			slots.take(lanes[i].WorkspaceID)
			sv.started()
		}
	}
	if sv.runCtx().Err() == nil {
		hold.Waits = pf.waits
		hold.Live, hold.Max = live, sv.cfg.MaxLive
		sv.noteLaunchHold(hold)
	}
	return nil
}

// workspaceSlots are the live lanes of each workspace with a max_live of its
// own, and that cap. A nil one caps nothing.
type workspaceSlots map[int64]*workspaceSlot

type workspaceSlot struct {
	name      string
	live, max int
}

// workspaceSlots counts the slots held in each capped workspace: by unended
// runs, as launchQueued counts them, and by worktrees being made. With no
// workspace capped it reads nothing more, so launch order is as before.
func (sv *Supervisor) workspaceSlots(queued []store.Lane) (workspaceSlots, error) {
	ws, err := store.ListWorkspaces(sv.S.DB)
	if err != nil {
		return nil, err
	}
	slots := workspaceSlots{}
	for i := range ws {
		if ws[i].MaxLive > 0 && ws[i].Status == "active" {
			slots[ws[i].ID] = &workspaceSlot{name: ws[i].Name, max: ws[i].MaxLive}
		}
	}
	if len(slots) == 0 {
		return nil, nil
	}
	live, err := store.UnendedRunsByWorkspace(sv.S.DB)
	if err != nil {
		return nil, err
	}
	for id, n := range live {
		if s := slots[id]; s != nil {
			s.live += n
		}
	}
	of := map[string]int64{}
	for i := range queued {
		of[queued[i].ID] = queued[i].WorkspaceID
	}
	for id := range sv.preps {
		w, ok := of[id]
		if !ok {
			// It left the queue and holds its slot until its git ends.
			l, err := store.GetLane(sv.S.DB, id)
			if err != nil {
				return nil, err
			}
			w = l.WorkspaceID
		}
		slots.take(w)
	}
	return slots, nil
}

// full is why a lane in workspace id can't take a slot, or "" when it can.
func (s workspaceSlots) full(id int64) string {
	if w := s[id]; w != nil && w.live >= w.max {
		return fmt.Sprintf(workspaceWait+"%s's cap reached (%d/%d live)", w.name, w.live, w.max)
	}
	return ""
}

// take counts a slot taken in workspace id.
func (s workspaceSlots) take(id int64) {
	if w := s[id]; w != nil {
		w.live++
	}
}

// preflight reads each harness's version and login at most once per launch
// pass, and only once a lane gets that far. Neither result outlives the pass:
// a refusal fails the lane, so a login fixed since must count at once. A
// failed version read is not kept either, or one slow read would fail every
// lane in the pass.
type preflight struct {
	sv  *Supervisor
	got map[string]*harnessCheck // by adapter name
	// waits are the lanes launch left queued on a wait of their own, and
	// why, by lane id; see LaunchHold.Waits.
	waits map[string]string
	// unended are the ids of the runs that had not ended when the pass began.
	unended map[int64]bool
}

func (p *preflight) wait(id, why string) {
	if p.waits == nil {
		p.waits = map[string]string{}
	}
	p.waits[id] = why
}

// keepWait carries lane l's own wait over from the last pass, prev, when
// this pass doesn't try the lane: the cap or the gate holding it says
// nothing about that wait having ended. A wait that has ended since is
// dropped, so the lane shows what holds it now.
func (p *preflight) keepWait(l *store.Lane, prev *LaunchHold) {
	if prev == nil || prev.Waits[l.ID] == "" {
		return
	}
	why := prev.Waits[l.ID]
	switch {
	case strings.HasPrefix(why, runWait):
		if !p.unended[l.CurrentRunID] {
			return
		}
	case strings.HasPrefix(why, skillsWait):
		if !p.sv.cloning(l.ID) {
			return
		}
	case strings.HasPrefix(why, workspaceWait):
		// This pass didn't count the workspace's slots for it.
		return
	}
	p.wait(l.ID, why)
}

// The starts of a lane's own waits, which keepWait tells apart.
const (
	runWait       = "waiting for its run #"
	skillsWait    = "waiting for its skills pack "
	workspaceWait = "workspace "
)

type harnessCheck struct {
	verRead, loginRead, skillsRead bool
	ver                            string
	login, skillsLogin             adapter.Login
	loginOK, skillsOK              bool
}

func (p *preflight) of(a adapter.Adapter) *harnessCheck {
	if p.got == nil {
		p.got = map[string]*harnessCheck{}
	}
	c := p.got[a.Name()]
	if c == nil {
		c = &harnessCheck{}
		p.got[a.Name()] = c
	}
	return c
}

func (p *preflight) version(a adapter.Adapter) (string, error) {
	c := p.of(a)
	if !c.verRead {
		ver, err := p.sv.readVersion(a)
		if err != nil {
			return "", err
		}
		c.ver, c.verRead = ver, true
	}
	return c.ver, nil
}

func (p *preflight) checkLogin(a adapter.Adapter) (adapter.Login, bool) {
	c := p.of(a)
	if !c.loginRead {
		c.login, c.loginOK = p.sv.checkLogin(a)
		c.loginRead = true
	}
	return c.login, c.loginOK
}

// checkSkillsLogin is checkLogin for a lane that loads a skills pack.
func (p *preflight) checkSkillsLogin(a adapter.Adapter) (adapter.Login, bool) {
	c := p.of(a)
	if !c.skillsRead {
		if sc, ok := a.(adapter.SkillsLoginChecker); ok {
			c.skillsLogin, c.skillsOK = sc.CheckSkillsLogin(), true
		}
		c.skillsRead = true
	}
	return c.skillsLogin, c.skillsOK
}

// ActionRelaunchWait audits a lane held by leftovers, and
// ActionRelaunchWaitOver the end of that wait. Status reads them through
// relaunchWait to tell the captain.
const (
	ActionRelaunchWait     = "relaunch_wait"
	ActionRelaunchWaitOver = "relaunch_wait_over"
)

// wait is what holds a lane's relaunch (Detail, "" if nothing), since when,
// and when Detail was last audited.
type wait struct {
	Detail       string
	Since, Noted int64
}

// relaunchWait reads the lane's wait from its audit rows since its last move.
func relaunchWait(q store.Q, laneID string) (wait, error) {
	rows, err := store.SinceMove(q, laneID, ActionRelaunchWait, ActionRelaunchWaitOver)
	var w wait
	for _, r := range rows {
		switch {
		case r.Action == ActionRelaunchWaitOver:
			w = wait{}
		case w.Detail == "":
			w = wait{r.Detail, r.At, r.At}
		default:
			w.Detail, w.Noted = r.Detail, r.At
		}
	}
	return w, err
}

// leftovers ends processes the lane's earlier runs left running, found by
// their run token, and reports whether the relaunch must wait: one survived,
// or another process works in the worktree. That one may be the user's, so
// it is left alone, but a new run beside it would make two writers. A lane
// that waits retries after the relaunch backoff.
func (sv *Supervisor) leftovers(l *store.Lane) (bool, error) {
	left, err := sv.waitingOn(l, true)
	if err != nil || len(left) == 0 {
		if err == nil {
			err = sv.noteWait(l, nil, 0)
		}
		return false, err
	}
	l.NotBefore = sv.now() + sv.cfg.RelaunchBackoff
	if err := store.SaveLane(sv.S.DB, l, sv.now()); err != nil {
		return false, err
	}
	return true, sv.noteWait(l, left, 0)
}

// waitingOn lists what would hold the lane's relaunch, ending the earlier
// runs' processes first if kill is set.
func (sv *Supervisor) waitingOn(l *store.Lane, kill bool) ([]proc.P, error) {
	runs, err := store.LaneRuns(sv.S.DB, l.ID)
	if err != nil {
		return nil, err
	}
	tokens := make([]string, len(runs))
	for i := range runs {
		tokens[i] = runs[i].Token
	}
	find := func() []proc.P { return proc.WithEnv(adapter.TokenEnv, tokens...) }
	left := find()
	if kill {
		left = proc.Kill(find, sv.cfg.ExitTimeout/3)
	}
	for _, p := range proc.InDir(l.Worktree) {
		if !slices.Contains(left, p) {
			left = append(left, p)
		}
	}
	return left, nil
}

// noteWait audits a change in what holds the lane's relaunch, once per
// change rather than once per try, and a changed list at most once per
// every seconds. The end of a wait is audited at once.
func (sv *Supervisor) noteWait(l *store.Lane, left []proc.P, every int64) error {
	was, err := relaunchWait(sv.S.DB, l.ID)
	if err != nil {
		return err
	}
	if len(left) == 0 {
		if was.Detail == "" {
			return nil
		}
		sv.logf("lane %s: nothing holds the relaunch any more", l.ID)
		return sv.audit(sv.S.DB, l, l.CurrentRunID, 0, ActionRelaunchWaitOver, "nothing holds the relaunch any more")
	}
	names := make([]string, 0, 5)
	for _, p := range left[:min(len(left), 5)] {
		names = append(names, p.String())
	}
	if len(left) > 5 {
		names = append(names, fmt.Sprintf("%d more", len(left)-5))
	}
	detail := "relaunch waits until processes from an earlier run or in the worktree end: " + strings.Join(names, ", ")
	if detail == was.Detail || sv.now()-was.Noted < every {
		return nil
	}
	sv.logf("lane %s: %s", l.ID, detail)
	return sv.audit(sv.S.DB, l, l.CurrentRunID, 0, ActionRelaunchWait, detail)
}

// recheckWaits keeps each queued lane's shown wait current while
// launchQueued can't reach the lane (every slot busy, or the backoff not yet
// over), so the captain isn't told to end a process that has exited. A
// worktree whose processes keep changing (a build, a dev server) would
// otherwise write an audit row every tick, so a changed list is audited only
// as often as leftovers retries.
func (sv *Supervisor) recheckWaits(lanes []store.Lane) error {
	for i := range lanes {
		l := &lanes[i]
		if l.CurrentRunID == 0 {
			continue
		}
		was, err := relaunchWait(sv.S.DB, l.ID)
		if err != nil {
			return err
		}
		if was.Detail == "" {
			continue
		}
		left, err := sv.waitingOn(l, false)
		if err != nil {
			return err
		}
		if err := sv.noteWait(l, left, sv.cfg.RelaunchBackoff); err != nil {
			return err
		}
	}
	return nil
}

// launch starts a new run for a queued lane. Checks that cannot pass on a
// retry (harness version, worktree, Prepare) refuse the launch and fail the
// lane with the reason. It returns whether the lane now holds a slot: a live
// run, a stuck one (see stuckLaunch), or a worktree still being made.
func (sv *Supervisor) launch(l *store.Lane, pf *preflight) (bool, error) {
	refuse := func(reason string) (bool, error) {
		sv.logf("lane %s: launch refused: %s", l.ID, reason)
		l.OutcomeReason = reason
		return false, sv.S.Tx(func(tx *sql.Tx) error {
			return sv.move(tx, l, lane.LaunchRefused, lane.Kernel, 0, 0, reason)
		})
	}
	// A lane outlives the supervisor that took it, and the next one may not
	// have been given its harness.
	a, ok := sv.adapterNamed(l.Harness)
	if !ok {
		return refuse(fmt.Sprintf("harness %s is not configured on this supervisor (have %s)", l.Harness,
			strings.Join(sv.HarnessNames(), ", ")))
	}
	ver, err := pf.version(a)
	if err != nil {
		return refuse(fmt.Sprintf("cannot read the %s version: %v", a.Name(), err))
	}
	if newest, ok := adapter.NewerPatchOf(a, ver); ok {
		sv.logf("lane %s: warning: %s %s is a newer patch of verified %s, not itself verified; launching it",
			l.ID, a.Name(), ver, newest)
	} else if !a.Verified(ver) && !sv.cfg.AllowUnverified {
		return refuse(fmt.Sprintf("%s %s is outside the verified range, and only a newer patch of the newest verified "+
			"version runs without AK_ALLOW_UNVERIFIED=1. Set it where the supervisor starts to run this one anyway",
			a.Name(), ver))
	}
	login, ok := pf.checkLogin(a)
	if sv.runCtx().Err() != nil {
		// Shutdown stopped the check, so there is no answer to launch on.
		// The lane stays queued for the next supervisor.
		return false, nil
	}
	if ok && login.State == adapter.LoginMissing {
		return refuse("worker not logged in: " + login.Detail)
	}
	var prev *store.Run
	if l.CurrentRunID != 0 {
		if prev, err = store.GetRun(sv.S.DB, l.CurrentRunID); err != nil {
			return false, err
		}
		if prev.Phase != store.PhaseExited {
			sv.logf("lane %s: run %d has not ended; not launching", l.ID, prev.ID)
			pf.wait(l.ID, fmt.Sprintf(runWait+"%d to end", prev.Incarnation))
			return false, nil
		}
		if wait, err := sv.leftovers(l); err != nil || wait {
			return false, err
		}
	}
	ap := sv.appOf(l)
	var refused *rejectErr
	if err := ap.Acquire(sv.runCtx(), l); errors.Is(err, errPreparing) {
		return true, nil
	} else if errors.As(err, &refused) {
		return refuse(refused.Msg)
	} else if err != nil {
		return false, err
	}

	inc, err := store.MaxIncarnation(sv.S.DB, l.ID)
	if err != nil {
		return false, err
	}
	inc++
	spec := adapter.LaunchSpec{LaneID: l.ID, Incarnation: inc, Token: randHex(16), Worktree: l.Worktree,
		RunDir: sv.runDir(l.ID, inc), SessionName: fmt.Sprintf("ak-%s-%d", l.ID, inc), HarnessSessionID: newUUID(),
		AKBin: sv.cfg.AKBin, AKHome: sv.cfg.Home, Go: sv.cfg.Go}
	pack, err := sv.laneSkills(sv.S.DB, l, a, inc)
	if err != nil {
		return false, err
	}
	var entry app.Skill
	var starts string
	if pack.version != "" {
		wait, err := sv.skillsReady(l, pack.pin)
		if err != nil {
			return refuse(err.Error())
		}
		if wait {
			pf.wait(l.ID, skillsWait+pack.version+" to clone")
			return false, nil
		}
		if l.PRReviewOf != "" {
			spec.Skills, err = skills.PRReviewDir(sv.cfg.Home, pack.pin, l.Skills != "", spec.RunDir)
		} else {
			spec.Skills, err = skills.LaneDir(sv.cfg.Home, pack.pin, l.Pack, l.Skills != "", spec.RunDir)
		}
		if err != nil {
			return refuse(err.Error())
		}
		if spec.Skills != "" {
			if login, ok := pf.checkSkillsLogin(a); ok && login.State == adapter.LoginMissing {
				return refuse("worker not logged in: " + login.Detail)
			}
			// The first launch with a pack records the lane's starting
			// skills, and later ones reuse them, so a kernel whose map has
			// changed since doesn't change a lane's. A lane that loaded the
			// pack before they were recorded keeps its old prompt.
			starts = l.SkillsStart
			if l.Skills == "" {
				var warnings []string
				m := sv.cfg.StartSkills
				if m == nil {
					m = skills.Starts
				}
				starts, warnings = skills.Record(spec.Skills, l, m)
				for _, w := range warnings {
					sv.logf("lane %s: skills %s: %s", l.ID, skills.Short(pack.version), w)
				}
			}
			name, err := skills.Start(starts, skills.StartContext(l))
			if err != nil {
				sv.logf("lane %s: no starting skill: %v", l.ID, err)
			}
			sv.checkGraphStart(pack.version, l, name)
			plugin := skills.PluginName(spec.Skills)
			entry = app.Skill{Plugin: plugin, Name: name, Call: a.Caps().SkillCall(plugin, name)}
		}
	}
	if l.PRReviewOf != "" && spec.Skills == "" {
		return refuse("the kernel's PR reviews run the factory-reviewer skills, but this run has no skills pack; " +
			"pin one with ak skills pin TAG, then retry the review")
	}
	if l.Pack == lane.KindReview {
		// Every review runs factory-reviewer's review skill, never a review
		// without it.
		if why := reviewPackMissing(a, pack, spec.Skills, l.Skills == "" && inc > 1); why != "" {
			return refuse(why)
		}
	}
	answered, err := answeredDecisions(sv.S.DB, l.ID)
	if err != nil {
		return false, err
	}
	unread, err := store.Messages(sv.S.DB, l.ID, true)
	if err != nil {
		return false, err
	}
	// A reviewer's brief has no memory section, so its run loads none.
	var mem string
	var memIDs, memDropped []int64
	if ap.Profile(l).Memory {
		if mem, memIDs, memDropped, err = sv.memoryFor(l); err != nil {
			return false, err
		}
	}
	var unblocked *string
	if why, ok, err := store.ResumedFromBlock(sv.S.DB, l.ID); err != nil {
		return false, err
	} else if ok {
		unblocked = &why
	}
	plan, err := ap.Launch(sv.runCtx(), l, app.Run{Incarnation: inc, Dir: spec.RunDir, Answered: answered,
		Unread: unread, Memory: mem, Unblocked: unblocked, Skill: entry})
	if errors.As(err, &refused) {
		return refuse(refused.Msg)
	} else if err != nil {
		return false, err
	}
	spec.Prompt, spec.Model, spec.NoTools, spec.Tools = plan.Brief, plan.Model, plan.NoTools, plan.Tools
	if l.JudgeOf == "" {
		spec.Model = l.Model
	}
	spec.ReasoningEffort = l.ReasoningEffort
	if plan.Workdir != "" {
		spec.Worktree = plan.Workdir
	}
	if why := a.Caps().Refuses(spec); why != "" {
		return refuse(why)
	}
	if spec.Scratch, err = housekeep.MakeRunTmp(spec.RunDir); err != nil {
		// The worker keeps the supervisor's TMPDIR.
		sv.logf("lane %s: no tmp dir for run %d: %v", l.ID, inc, err)
	}
	// Until the run is recorded, nothing else would remove its tmp dir.
	recorded := false
	defer func() {
		if !recorded {
			sv.dropRunTmp(spec.RunDir)
		}
	}()
	if plan.Workdir != "" {
		if err := os.MkdirAll(spec.Worktree, 0o700); err != nil {
			return false, err
		}
	}
	// Resume only a conversation the harness is known to hold: the last run
	// took a prompt. One that saw only an exiting hook (a resume that found no
	// conversation, say) starts fresh, or every relaunch fails the same way.
	// Launches cut short never took a prompt, so look past them.
	if from, err := sv.resumeFrom(l.ID, prev); err != nil {
		return false, err
	} else if a.Caps().CanResume && !plan.Fresh && from != nil && from.HarnessSessionID != "" && from.LastActivityAt > 0 {
		spec.HarnessSessionID, spec.Resume = from.HarnessSessionID, true
	}
	if spec.GHShim, err = sv.ghShim(l, spec.RunDir); errors.As(err, &refused) {
		return refuse(refused.Msg)
	} else if err != nil {
		return false, err
	}
	if err := a.Prepare(spec); err != nil {
		return refuse("prepare: " + err.Error())
	}
	if err := sv.listen(spec.Token, spec.RunDir); err != nil {
		return refuse("worker socket: " + err.Error())
	}

	r := &store.Run{LaneID: l.ID, Incarnation: inc, Token: spec.Token, Adapter: a.Name(), AdapterVersion: ver,
		Backend: sv.cfg.Backend, SessionName: spec.SessionName, HarnessSessionID: spec.HarnessSessionID,
		Phase: store.PhaseLaunching, MemoryIDs: memIDs, Model: spec.Model, Effort: spec.ReasoningEffort,
		ModelSource: runSource(spec.Model, l.ModelSource), EffortSource: runSource(spec.ReasoningEffort, l.EffortSource)}
	if err := sv.S.Tx(func(tx *sql.Tx) error {
		// The pin may have changed while the launch prepared (a login check
		// can take seconds), and the version a lane takes is fixed here.
		if now, err := sv.laneSkills(tx, l, a, inc); err != nil {
			return err
		} else if now != pack {
			return errPinMoved
		}
		if err := store.InsertRun(tx, r); err != nil {
			return err
		}
		l.CurrentRunID, l.NotBefore = r.ID, 0
		if spec.Skills != "" {
			l.Skills, l.SkillsRepo, l.SkillsStart = pack.version, pack.pin.Repo, starts
		}
		detail := fmt.Sprintf("run %d (incarnation %d, %s %s), model %s, effort %s", r.ID, inc, a.Name(), ver,
			LaunchValue(r.Model, r.ModelSource), LaunchValue(r.Effort, r.EffortSource))
		if spec.Resume {
			detail += ", resuming " + spec.HarnessSessionID
		}
		if len(memIDs) > 0 {
			detail += ", memory " + noteIDs(memIDs)
		}
		if len(memDropped) > 0 {
			detail += fmt.Sprintf(", %d notes did not fit in the brief: %s", len(memDropped), noteIDs(memDropped))
		}
		return sv.move(tx, l, lane.Launch, lane.Kernel, 0, r.ID, detail)
	}); errors.Is(err, errPinMoved) {
		// Nothing was recorded: the lane stays queued, and its next launch
		// takes the pin as it is then.
		sv.logf("lane %s: the skills pin changed during the launch; launching again", l.ID)
		sv.unlisten(spec.Token)
		// Before the run dir goes with the record in it, which the deferred
		// drop would need.
		sv.dropRunTmp(spec.RunDir)
		os.RemoveAll(spec.RunDir)
		return false, nil
	} else if err != nil {
		// The incarnation isn't recorded, so the next launch reuses the run dir.
		sv.unlisten(spec.Token)
		return false, err
	}
	recorded = true

	h, lerr := a.Launch(spec)
	if lerr != nil {
		// A half-started session may remain. If it cannot be killed the run
		// stays unended, so the lane does not relaunch beside it. poll and
		// reconcile retry the kill.
		cause := "launch failed: " + lerr.Error()
		if err := a.Exit(adapter.Handle{SessionName: spec.SessionName, Token: spec.Token}, sv.cfg.ExitTimeout); err != nil {
			sv.logf("lane %s: launch failed (%v) and its session survives: %v", l.ID, lerr, err)
			r.EndCause = cause
			sv.triedStuck(r.ID)
			return true, sv.S.Tx(func(tx *sql.Tx) error {
				if err := store.SaveRun(tx, r); err != nil {
					return err
				}
				return sv.audit(tx, l, r.ID, 0, "launch_exit_failed", fmt.Sprintf("%s; exit: %v", cause, err))
			})
		}
		return false, sv.S.Tx(func(tx *sql.Tx) error {
			return sv.runLost(tx, l, r, 0, cause, "")
		})
	}
	r.PID, r.PIDStart, r.Phase, r.StartedAt = h.PID, h.PIDStart, store.PhaseLive, sv.now()
	sv.logf("lane %s: launched run %d (pid %d, session %s)", l.ID, r.ID, h.PID, h.SessionName)
	return true, sv.S.Tx(func(tx *sql.Tx) error {
		if err := store.SaveRun(tx, r); err != nil {
			return err
		}
		// The prompt carries these; ring only if the worker does not read them.
		for i := range unread {
			m := &unread[i]
			m.RunID, m.Via, m.DeliveredAt, m.Rings, m.RungAt, m.GaveUpAt = r.ID, "prompt", r.StartedAt, 0, r.StartedAt, 0
			if err := store.SaveMessage(tx, m); err != nil {
				return err
			}
		}
		if hasLiveness(a) {
			if err := store.ArmTimer(tx, r.StartedAt, store.NewTimer{FireAt: r.StartedAt + sv.cfg.LaunchGrace,
				Type: "launch_grace", LaneID: l.ID, RunID: r.ID, DedupKey: fmt.Sprintf("grace:%d", r.ID)}); err != nil {
				return err
			}
			if _, ok := a.(adapter.TrustPrompt); ok {
				if err := sv.armTrustCheck(tx, r, trustCheck{N: 1}); err != nil {
					return err
				}
			}
		}
		return sv.audit(tx, l, r.ID, 0, "live", fmt.Sprintf("pid %d, session %s", h.PID, h.SessionName))
	})
}

// errPinMoved abandons a first launch whose skills pin changed while it
// prepared.
var errPinMoved = errors.New("the skills pin changed during the launch")

// lanePack is the skills pack a launch loads; version "" is none.
type lanePack struct {
	version string
	pin     skills.Pin
}

// laneSkills is the pack a lane's launch loads: the version the lane recorded
// at its first run, or else the pin if its kind and harness can load a pack.
// The launch selects the plugin once the clone is ready and records a version
// only if that plugin exists. A refused launch takes the pin again next try.
func (sv *Supervisor) laneSkills(q store.Q, l *store.Lane, a adapter.Adapter, inc int) (lanePack, error) {
	if tag, sha, ok := skills.ParseVersion(l.Skills); ok {
		repo := l.SkillsRepo
		if repo == "" {
			repo = skills.DefaultRepo
		}
		p := skills.Pin{Repo: repo, Tag: tag, SHA: sha}
		return lanePack{l.Skills, p}, nil
	}
	if inc != 1 || l.Skills != "" || skills.KindRole(l.Pack) == "" || !a.Caps().LoadSkills {
		return lanePack{}, nil
	}
	cur, pinned, err := skills.Current(q)
	if err != nil || !pinned {
		return lanePack{}, err
	}
	if skills.KindRole(l.Pack) == skills.RoleReview && cur.Reviewer == skills.ReviewerAbsent {
		return lanePack{}, nil
	}
	return lanePack{cur.Version(), cur}, nil
}

// reviewPackLead starts every refusal of a review lane that has no
// factory-reviewer review skill to run.
const reviewPackLead = "review lanes run the factory-reviewer skills, but "

// reviewPackMissing says why a review lane launching with plugin dir (""
// for none) has no factory-reviewer review skill to run, and how to give it
// one, or "" when it has one. packless is a relaunch of a lane whose first
// run loaded no pack, which keeps none.
func reviewPackMissing(a adapter.Adapter, pack lanePack, dir string, packless bool) string {
	switch {
	case dir != "":
		if _, err := os.Stat(filepath.Join(dir, "skills", "review", "SKILL.md")); err == nil {
			return ""
		}
		return reviewPackLead + "the skills pack " + skills.Short(pack.version) + " has no review skill in its " +
			"review role; pin a version that has one with ak skills pin TAG, then retry the review"
	case packless:
		return reviewPackLead + "this review lane first ran without a skills pack and keeps none; " +
			"it needs a fresh review, so retry the reviewed lane"
	case pack.version != "":
		return reviewPackLead + "the skills pack " + skills.Short(pack.version) + " has no valid " + skills.ReviewerPlugin +
			" review role; pin a version that has one with ak skills pin TAG, then retry the review"
	case !a.Caps().LoadSkills:
		return reviewPackLead + "harness " + a.Name() + " can't load a skills pack; review with a harness that can " +
			"(review_harness), then retry the review"
	}
	return reviewPackLead + "no skills pack with " + skills.ReviewerPlugin + " is pinned; pin one with ak skills pin TAG, " +
		"then retry the review"
}

// skillsJob clones a lost skills pack off the tick, for every queued lane
// waiting on that version.
type skillsJob struct {
	pin    skills.Pin
	lanes  map[string]bool // the queued lanes waiting on it
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

// skillsReady checks the clone of p, and clones it again if it is gone. A
// clone can take minutes, so it runs in the background and wait is true until
// it ends: the lane stays queued, and other lanes launch meanwhile. A clone's
// result counts only for the lanes that waited on it.
func (sv *Supervisor) skillsReady(l *store.Lane, p skills.Pin) (wait bool, err error) {
	// Clone jobs share one key even if a lane predates presence metadata.
	p.Reviewer = ""
	// A supervisor shutting down stopped its clones: the lane waits for the
	// next one.
	if sv.runCtx().Err() != nil {
		return true, nil
	}
	// A lane waits on one version: the one it needs now.
	for q, job := range sv.skillsJobs {
		if q != p {
			delete(job.lanes, l.ID)
		}
	}
	if job, ok := sv.skillsJobs[p]; ok {
		select {
		case <-job.done:
			if job.lanes[l.ID] {
				delete(job.lanes, l.ID)
				if len(job.lanes) == 0 {
					delete(sv.skillsJobs, p)
				}
				if job.err != nil {
					return false, job.err
				}
			}
		default:
			job.lanes[l.ID] = true
			return true, nil
		}
	}
	missing, err := skills.Check(sv.cfg.Home, p)
	if !missing {
		return false, err
	}
	ctx, cancel := context.WithCancel(sv.runCtx())
	job := &skillsJob{pin: p, lanes: map[string]bool{l.ID: true}, cancel: cancel, done: make(chan struct{})}
	sv.skillsJobs[p] = job
	sv.logf("lane %s: cloning skills %s again", l.ID, skills.Short(p.Version()))
	home, hook := sv.cfg.Home, sv.beforeClone
	go func() {
		defer close(job.done)
		defer cancel()
		if hook != nil {
			hook(ctx)
		}
		// A stopped clone has no result.
		if err := skills.Ensure(ctx, home, p); ctx.Err() == nil {
			job.err = err
		}
	}()
	return true, nil
}

// cloning reports whether a skills clone lane id waits on still runs.
func (sv *Supervisor) cloning(id string) bool {
	for _, job := range sv.skillsJobs {
		if !job.lanes[id] {
			continue
		}
		select {
		case <-job.done:
		default:
			return true
		}
	}
	return false
}

// sweepSkills drops the lanes that left the queue from the clones they
// waited on. A clone no lane waits on is forgotten at once, and stopped if it
// still runs, so its result never reaches a later launch.
func (sv *Supervisor) sweepSkills(queued []store.Lane) {
	in := map[string]bool{}
	for i := range queued {
		in[queued[i].ID] = true
	}
	for p, job := range sv.skillsJobs {
		for id := range job.lanes {
			if !in[id] {
				delete(job.lanes, id)
			}
		}
		if len(job.lanes) > 0 {
			continue
		}
		delete(sv.skillsJobs, p)
		select {
		case <-job.done:
		default:
			job.cancel()
			sv.skillsStopping = append(sv.skillsStopping, job)
		}
	}
	running := sv.skillsStopping[:0]
	for _, job := range sv.skillsStopping {
		select {
		case <-job.done:
		default:
			running = append(running, job)
		}
	}
	sv.skillsStopping = running
}

// stopSkills stops the clones and waits for them to end.
func (sv *Supervisor) stopSkills() {
	for _, job := range sv.skillsJobs {
		job.cancel()
		<-job.done
	}
	for _, job := range sv.skillsStopping {
		<-job.done
	}
}

func newUUID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// poll checks live runs: a dead process becomes a run_exited event, handled
// after anything the worker reported before it died.
func (sv *Supervisor) poll() error {
	runs, err := store.UnendedRuns(sv.S.DB)
	if err != nil {
		return err
	}
	sv.syncBrokers(runs)
	now := sv.now()
	for i := range runs {
		r := &runs[i]
		if stuckLaunch(r) {
			if err := sv.retryStuck(r); err != nil {
				return err
			}
			continue
		}
		if r.Phase != store.PhaseLive {
			continue
		}
		if !proc.Alive(r.PID, r.PIDStart) {
			if _, _, err := store.InsertEvent(sv.S.DB, now, store.NewEvent{Source: "kernel", Type: "kernel.run_exited",
				LaneID: r.LaneID, RunID: r.ID, DedupKey: fmt.Sprintf("exited:%d", r.ID)}); err != nil {
				return err
			}
			continue
		}
		if err := sv.pollScreen(r, now); err != nil {
			return err
		}
		if err := sv.pollRing(r, now); err != nil {
			return err
		}
		if err := sv.pollBusy(r, now); err != nil {
			return err
		}
	}
	for id := range sv.busyRaised {
		if !slices.ContainsFunc(runs, func(r store.Run) bool { return r.ID == id }) {
			delete(sv.busyRaised, id)
		}
	}
	for id := range sv.screens {
		if !slices.ContainsFunc(runs, func(r store.Run) bool { return r.ID == id }) {
			delete(sv.screens, id)
		}
	}
	for id := range sv.fellBack {
		if !slices.ContainsFunc(runs, func(r store.Run) bool { return r.ID == id }) {
			delete(sv.fellBack, id)
		}
	}
	return nil
}

// pollBusy raises worker_stuck once for a busy-stale run (no hook for longer
// than BusyStale and no declared wait), in a repo with a judge, until rule 8's
// looks run out.
func (sv *Supervisor) pollBusy(r *store.Run, now int64) error {
	if r.Busy != adapter.HookBusy || r.WaitUntil > now || now-r.LastActivityAt <= sv.cfg.BusyStale ||
		r.JudgeLooks >= MaxJudgeLooks || sv.busyRaised[r.ID] == r.LastActivityAt {
		return nil
	}
	l, err := store.GetLane(sv.S.DB, r.LaneID)
	if err != nil {
		return err
	}
	if sv.busyRaised == nil {
		sv.busyRaised = map[int64]int64{}
	}
	sv.busyRaised[r.ID] = r.LastActivityAt
	if l.CurrentRunID != r.ID || l.State != string(lane.Running) || !sv.judging(l) {
		return nil
	}
	return sv.raiseDecision(sv.S.DB, l, r.ID, ClassWorkerStuck, "", fmt.Sprintf("busy:%d:%d", r.ID, r.LastActivityAt))
}

// screenRead is what pollScreen last saw on a run's screen.
type screenRead struct {
	at      int64
	state   string // the state it last recorded
	content string // ScreenContent of the last capture
}

const (
	// screenEvery spaces pollScreen's captures of one run, in seconds.
	screenEvery = 5
	// screenActivityEvery spaces the activity a busy, changing screen
	// records, which keeps busy-stale honest without a hook per capture.
	screenActivityEvery = 60
)

// pollScreen gives a run whose harness has no hooks the hooks its screen
// implies: busy or idle when the status row changes, and activity now and
// then while a busy screen's content keeps changing. These drive launch
// grace, idle checks and nudges as real hooks would. A screen that shows neither state
// (a dialog, or output that scrolled the row away) records nothing.
func (sv *Supervisor) pollScreen(r *store.Run, now int64) error {
	a := sv.adapterOf(r)
	sl, ok := a.(adapter.ScreenLiveness)
	if !ok || a.Caps().HookLiveness {
		return nil
	}
	if sv.screens == nil {
		sv.screens = map[int64]*screenRead{}
	}
	last := sv.screens[r.ID]
	if last == nil {
		// After a restart, what the run last recorded.
		last = &screenRead{state: r.Busy}
		sv.screens[r.ID] = last
	} else if now-last.at < screenEvery {
		return nil
	}
	screen := a.Capture(handleOf(r))
	content := sl.ScreenContent(screen)
	changed := content != last.content
	last.at, last.content = now, content
	kind := sl.ScreenState(screen)
	switch {
	case kind == "":
		return nil
	case kind != last.state:
	case kind == adapter.HookBusy && changed && now-r.LastActivityAt >= screenActivityEvery:
		kind = adapter.HookActivity
	default:
		return nil
	}
	if err := worker.Hook(sv.S, now, r.Token, kind, "screen", ""); err != nil && !errors.Is(err, worker.ErrStale) {
		return err
	}
	if kind != adapter.HookActivity {
		last.state = kind
	}
	return nil
}

// stuckLaunch reports whether r is a failed launch whose session survived
// the kill. Such a run is unended with its launch error as EndCause.
func stuckLaunch(r *store.Run) bool {
	return r.Phase == store.PhaseLaunching && r.EndCause != ""
}

// stuckRetryEvery spaces retryStuck's kills: each Exit can wait out
// ExitTimeout, and poll runs every tick.
const stuckRetryEvery = 60

// retryStuck kills a stuck launch's session again and, once it is gone, ends
// the run as the launch failure it was.
func (sv *Supervisor) retryStuck(r *store.Run) error {
	if last, ok := sv.stuckTried[r.ID]; ok && sv.now()-last < stuckRetryEvery {
		return nil
	}
	sv.triedStuck(r.ID)
	if sv.adapterOf(r).Exit(adapter.Handle{Backend: r.Backend, SessionName: r.SessionName, Token: r.Token}, sv.cfg.ExitTimeout) != nil {
		return nil // still there; poll tries again in a minute
	}
	l, err := store.GetLane(sv.S.DB, r.LaneID)
	if err != nil {
		return err
	}
	delete(sv.stuckTried, r.ID)
	sv.logf("lane %s: killed the session left by run %d's failed launch", l.ID, r.ID)
	return sv.S.Tx(func(tx *sql.Tx) error { return sv.runLost(tx, l, r, 0, r.EndCause, "") })
}

func (sv *Supervisor) triedStuck(id int64) {
	if sv.stuckTried == nil {
		sv.stuckTried = map[int64]int64{}
	}
	sv.stuckTried[id] = sv.now()
}

func (sv *Supervisor) handleKernel(ev *store.Event) (outcome, error) {
	switch ev.Type {
	case "kernel.thread_reply":
		return sv.threadReply(ev)
	case "kernel.review_log":
		return sv.reviewLogEvent(ev)
	case "kernel.run_exited":
		r, err := store.GetRun(sv.S.DB, ev.RunID)
		if err != nil {
			return outcome{}, err
		}
		if r.Phase == store.PhaseExited {
			return outcome{result: "run already ended"}, nil
		}
		// The process is gone; make sure its session is too, keeping its
		// screen first: why the harness exited is often only there.
		screen, saved := sv.checkScreen(r, ExitCapture)
		sv.keepChecked(r, ExitCapture, screen, saved)
		if err := sv.adapterOf(r).Exit(handleOf(r), sv.cfg.ExitTimeout); err != nil {
			return outcome{}, err
		}
		l, err := store.GetLane(sv.S.DB, r.LaneID)
		if err != nil {
			return outcome{}, err
		}
		// A run killed at its process cap would likely run away again, so it
		// fails rather than relaunching.
		if n := contain.ReadReason(filepath.Join(sv.runDir(r.LaneID, r.Incarnation), contain.ReasonFile)); n > 0 {
			cause := contain.CapMessage(n)
			return outcome{cause, func(tx *sql.Tx) error { return sv.runCapped(tx, l, r, ev.ID, cause, exitTail(screen)) }}, nil
		}
		// A run the trust check already ended on paper still relaunches free.
		if stuck, err := sv.runAudited(sv.S.DB, l, r, AuditTrustRelaunch); err != nil {
			return outcome{}, err
		} else if stuck {
			return outcome{trustStuck, func(tx *sql.Tx) error { return sv.trustRelaunch(tx, l, r, ev.ID) }}, nil
		}
		cause := "harness process exited"
		if r.LastHook != "" {
			cause += " (last hook " + r.LastHook + ")"
		}
		return outcome{cause, func(tx *sql.Tx) error { return sv.runLost(tx, l, r, ev.ID, cause, exitTail(screen)) }}, nil

	case "kernel.ring":
		return sv.ring(ev)

	case "kernel.deliver":
		l, err := store.GetLane(sv.S.DB, ev.LaneID)
		if err != nil {
			return outcome{}, err
		}
		if l.State != string(lane.Verifying) {
			return outcome{}, reject("lane is %s, not verifying", l.State)
		}
		// A redriven delivery of an earlier run would check this run's work
		// against that run's claim.
		if ev.RunID != l.CurrentRunID {
			return outcome{}, reject("stale: for run %d; the lane's run is %d", ev.RunID, l.CurrentRunID)
		}
		var p deliverPayload
		if len(ev.Payload) > 0 {
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				return outcome{}, reject("bad payload: %v", err)
			}
		}
		st, ch, err := sv.appOf(l).Finish(sv.runCtx(), l,
			app.Completion{EventID: ev.ID, RunID: ev.RunID, NoChange: p.NoChange, Summary: p.Summary})
		return sv.taken(ev, l, st, ch, err)

	case "kernel.cleanup", "kernel.checked", "kernel.reviewed":
		// A review's result is read before its lane, so a bad one is refused
		// even once the lane is gone, rather than retried until dead.
		if ev.Type == "kernel.reviewed" {
			if err := json.Unmarshal(ev.Payload, &reviewedPayload{}); err != nil {
				return outcome{}, reject("bad payload: %v", err)
			}
		}
		l, err := store.GetLane(sv.S.DB, ev.LaneID)
		if err != nil {
			return outcome{}, err
		}
		st, ch, err := sv.appOf(l).Observe(sv.runCtx(), l, app.Event{Type: ev.Type, Stored: ev})
		return sv.taken(ev, l, st, ch, err)
	case "kernel.pr_review":
		return sv.prReview(ev)
	case "kernel.pr_review_end":
		return sv.prReviewEnd(ev)
	case "kernel.decide":
		return sv.decide(ev)
	case "kernel.judged":
		return sv.judged(ev)
	}
	return outcome{}, reject("unknown kernel event %q", ev.Type)
}

// handleTimer runs the stale ladder: launch grace, then idle nudges, then
// park. Busy without hooks is only shown as an overlay in status.
func (sv *Supervisor) handleTimer(ev *store.Event) (outcome, error) {
	if ev.Type == "timer.judge_deadline" {
		return sv.judgeDeadline(ev)
	}
	r, err := store.GetRun(sv.S.DB, ev.RunID)
	if errors.Is(err, store.ErrNotFound) {
		return outcome{}, reject("no run %d", ev.RunID)
	}
	if err != nil {
		return outcome{}, err
	}
	l, err := store.GetLane(sv.S.DB, r.LaneID)
	if err != nil {
		return outcome{}, err
	}
	if r.Phase == store.PhaseExited || l.CurrentRunID != r.ID || l.State != string(lane.Running) {
		return outcome{result: "run no longer current"}, nil
	}
	a, h := sv.adapterOf(r), handleOf(r)

	switch ev.Type {
	case "timer.launch_grace":
		if r.LastHookAt > 0 {
			return outcome{result: "hooks seen"}, nil
		}
		screen, saved := sv.checkScreen(r, GraceCapture)
		path := sv.keepChecked(r, GraceCapture, screen, saved)
		if err := a.Exit(h, sv.cfg.ExitTimeout); err != nil {
			return outcome{}, err
		}
		// A trust relaunch whose own Exit kept failing ends as promised.
		if stuck, err := sv.runAudited(sv.S.DB, l, r, AuditTrustRelaunch); err != nil {
			return outcome{}, err
		} else if stuck {
			return outcome{trustStuck, func(tx *sql.Tx) error { return sv.trustRelaunch(tx, l, r, ev.ID) }}, nil
		}
		if reason, ok := loginScreen(a, screen); ok {
			return sv.loginFailed(l, r, ev.ID, reason, path), nil
		}
		cause := fmt.Sprintf("no hook within %ds of launch; %s", sv.cfg.LaunchGrace, savedTo(path))
		return outcome{cause, func(tx *sql.Tx) error { return sv.runLost(tx, l, r, ev.ID, cause, "") }}, nil

	case "timer.trust_check":
		return sv.trustCheck(ev, l, r, a, h)

	case "timer.idle_check":
		var p struct {
			HookEvent int64 `json:"hook_event"`
		}
		json.Unmarshal(ev.Payload, &p)
		if why, still := sv.idleGuard(r, p.HookEvent); why != "" {
			return outcome{why, still}, nil
		}
		screen, saved, failed, err := sv.loginCheck(ev.ID, l, r)
		if err != nil || failed != nil {
			return deref(failed), err
		}
		// With a judge, the decision takes the ladder's next step (rule 8
		// bounds how often), so nothing goes out before it settles.
		if sv.judging(l) && r.JudgeLooks < MaxJudgeLooks {
			key, err := store.TimerKey(sv.S.DB, ev.DedupKey)
			if err != nil {
				return outcome{}, err
			}
			return outcome{"idle; held for the judge", func(tx *sql.Tx) error {
				return sv.raiseDecision(tx, l, r.ID, ClassWorkerStuck, "", key)
			}}, nil
		}
		return sv.idleLadder(ev.ID, l, r, p.HookEvent, screen, saved)
	}
	return outcome{}, reject("unknown timer %q", ev.Type)
}

// trustCheck is a trust_check timer's payload: which look this is.
type trustCheck struct {
	N int `json:"n"`
}

// armTrustCheck arms look c at r's screen, unless launch grace comes first.
func (sv *Supervisor) armTrustCheck(tx *sql.Tx, r *store.Run, c trustCheck) error {
	at := r.StartedAt + int64(c.N)*sv.cfg.TrustCheck
	if at >= r.StartedAt+sv.cfg.LaunchGrace {
		return nil
	}
	return store.ArmTimer(tx, sv.now(), store.NewTimer{FireAt: at, Type: "trust_check", LaneID: r.LaneID, RunID: r.ID,
		Payload: c, DedupKey: fmt.Sprintf("trust:%d:%d", r.ID, c.N)})
}

// trustCheck looks at the screen of a launch that has sent no hook for the
// harness's trust dialog, which can show although Prepare recorded trust: a
// live worker sharing the store can save its own copy over the new entry.
// The kernel never answers the dialog. On one for the run's own worktree it
// records trust again, commits the audit row, then ends the session and
// relaunches the lane at once without spending a relaunch. A dialog the
// adapter doesn't recognise is left for launch grace, and one it refuses is
// looked at again, each with the reason in the audit once.
func (sv *Supervisor) trustCheck(ev *store.Event, l *store.Lane, r *store.Run, a adapter.Adapter, h adapter.Handle) (outcome, error) {
	tp, ok := a.(adapter.TrustPrompt)
	if !ok {
		return outcome{result: "no trust dialog to read"}, nil
	}
	// A retry after a failed Exit or commit finishes what the audit row
	// promised, without reading the screen or asking the adapter again.
	if done, err := sv.runAudited(sv.S.DB, l, r, AuditTrustRelaunch); err != nil {
		return outcome{}, err
	} else if done {
		return sv.endTrustStuck(ev, l, r, a, h, "relaunching after the trust dialog")
	}
	if r.LastHookAt > 0 {
		return outcome{result: "hooks seen"}, nil
	}
	var c trustCheck
	json.Unmarshal(ev.Payload, &c)
	again := func(tx *sql.Tx) error { return sv.armTrustCheck(tx, r, trustCheck{N: c.N + 1}) }
	dir, shown := tp.TrustDialog(a.Capture(h))
	switch {
	case !shown:
		return outcome{"no trust dialog", again}, nil
	case dir == "":
		why := "a trust dialog the kernel doesn't recognise is on screen; launch grace ends the run"
		return outcome{why, func(tx *sql.Tx) error { return sv.auditOnce(tx, l, r, ev.ID, "trust_dialog_unrecognised", why) }}, nil
	}
	if err := tp.Retrust(h, dir); err != nil {
		why := fmt.Sprintf("trust dialog left alone: %v; looking again until launch grace", err)
		return outcome{why, func(tx *sql.Tx) error {
			if err := sv.auditOnce(tx, l, r, ev.ID, "trust_dialog_refused", why); err != nil {
				return err
			}
			return again(tx)
		}}, nil
	}
	// The audit row commits before the session ends, and says what
	// trustRelaunch will do.
	n, free, err := sv.trustStuckBefore(sv.S.DB, l, r)
	if err != nil {
		return outcome{}, err
	}
	why := fmt.Sprintf("the trust dialog for %s showed although its trust was on record; recorded it again and ", dir)
	switch {
	case free:
		why += fmt.Sprintf("relaunching without spending a relaunch (free %d of %d)", n+1, maxTrustStuck)
	case l.State != string(lane.Running) || l.CurrentRunID != r.ID:
		why += "ending the run, which the lane no longer runs"
	default:
		why += fmt.Sprintf("ending the run, which spends a relaunch: the last %d in a row were free", n)
	}
	if err := sv.S.Tx(func(tx *sql.Tx) error { return sv.audit(tx, l, r.ID, ev.ID, AuditTrustRelaunch, why) }); err != nil {
		return outcome{}, err
	}
	return sv.endTrustStuck(ev, l, r, a, h, why)
}

// endTrustStuck ends a run whose trust_dialog_relaunch row is written, and
// relaunches its lane.
func (sv *Supervisor) endTrustStuck(ev *store.Event, l *store.Lane, r *store.Run, a adapter.Adapter, h adapter.Handle,
	why string) (outcome, error) {
	if err := a.Exit(h, sv.cfg.ExitTimeout); err != nil {
		return outcome{}, err
	}
	return outcome{why, func(tx *sql.Tx) error { return sv.trustRelaunch(tx, l, r, ev.ID) }}, nil
}

// runAudited reports whether r has an audit row with action.
func (sv *Supervisor) runAudited(q store.Q, l *store.Lane, r *store.Run, action string) (bool, error) {
	var seen bool
	err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM audit WHERE lane_id = ? AND run_id = ? AND action = ?)`,
		l.ID, r.ID, action).Scan(&seen)
	return seen, err
}

// auditOnce writes r's audit row for action unless it has one.
func (sv *Supervisor) auditOnce(tx *sql.Tx, l *store.Lane, r *store.Run, eventID int64, action, detail string) error {
	if seen, err := sv.runAudited(tx, l, r, action); err != nil || seen {
		return err
	}
	return sv.audit(tx, l, r.ID, eventID, action, detail)
}

// AuditTrustRelaunch is the audit action of a run the kernel ended at a
// trust dialog for its own worktree.
const AuditTrustRelaunch = "trust_dialog_relaunch"

// A run ends with trustStuck when it showed the trust dialog for its own
// worktree. Up to maxTrustStuck of them in a row requeue at once without
// spending the relaunch budget. Past that they spend it, so a store that
// keeps losing the entry still ends the lane.
const (
	trustStuck    = "stuck at the trust dialog for its own worktree"
	maxTrustStuck = 3
)

func wasTrustStuck(r *store.Run) bool { return strings.HasPrefix(r.EndCause, trustStuck) }

func (sv *Supervisor) trustRelaunch(q store.Q, l *store.Lane, r *store.Run, eventID int64) error {
	n, free, err := sv.trustStuckBefore(q, l, r)
	if err != nil {
		return err
	}
	if !free {
		return sv.runLost(q, l, r, eventID, trustStuck, "")
	}
	if err := sv.endRun(q, r, trustStuck); err != nil {
		return err
	}
	return sv.move(q, l, lane.RunLost, lane.Kernel, eventID, r.ID,
		fmt.Sprintf("%s; not a relaunch (%d of %d free)", trustStuck, n+1, maxTrustStuck))
}

// trustStuckBefore is how many of the lane's runs before r ended at the
// trust dialog in a row, and whether r's relaunch is free.
func (sv *Supervisor) trustStuckBefore(q store.Q, l *store.Lane, r *store.Run) (n int, free bool, err error) {
	runs, err := store.LaneRuns(q, l.ID)
	if err != nil {
		return 0, false, err
	}
	n = trustStuckInARow(runs, r.ID)
	return n, n < maxTrustStuck && l.State == string(lane.Running) && l.CurrentRunID == r.ID, nil
}

// trustStuckInARow counts the lane's newest runs, other than id, that ended
// at the trust dialog, skipping runs cut short.
func trustStuckInARow(runs []store.Run, id int64) int {
	n := 0
	for i := len(runs) - 1; i >= 0; i-- {
		x := &runs[i]
		if x.ID == id || wasCutShort(x) {
			continue
		}
		if !wasTrustStuck(x) {
			break
		}
		n++
	}
	return n
}

// idleGuard is the idle check's guard: why the worker no longer counts as
// idle, or "". A declared wait re-arms the check.
func (sv *Supervisor) idleGuard(r *store.Run, hookEvent int64) (string, func(tx *sql.Tx) error) {
	if r.Busy != adapter.HookIdle || r.LastHookEvent != hookEvent {
		return "worker active again", nil
	}
	if r.WaitUntil > sv.now() {
		return "declared wait", func(tx *sql.Tx) error {
			return sv.armIdle(tx, r, hookEvent, r.WaitUntil, fmt.Sprintf("wait%d", r.WaitUntil))
		}
	}
	return "", nil
}

// loginCheck looks at an idle worker's screen before anything is sent to it:
// the hooks fire even when the harness only shows a login error. Only its
// foot counts: the error and status line sit there, while a login string
// higher up may be the worker's own output. failed is set when the worker
// can't log in; its session is stopped already.
func (sv *Supervisor) loginCheck(eventID int64, l *store.Lane, r *store.Run) (screen, saved string, failed *outcome, err error) {
	a := sv.adapterOf(r)
	screen, saved = sv.checkScreen(r, ExitCapture)
	if reason, ok := loginScreen(a, ScreenTail(screen, 8)); ok {
		path := sv.keepChecked(r, ExitCapture, screen, saved)
		if err := a.Exit(handleOf(r), sv.cfg.ExitTimeout); err != nil {
			return "", "", nil, err
		}
		o := sv.loginFailed(l, r, eventID, reason, path)
		return "", "", &o, nil
	}
	return screen, saved, nil, nil
}

func deref(o *outcome) outcome {
	if o == nil {
		return outcome{}
	}
	return *o
}

// RunNudgeFactor bounds a run's nudges across idle stretches: a progress
// report resets the per-stretch count, so a worker that answers every nudge
// with one and does nothing else still parks after this many times MaxNudges.
const RunNudgeFactor = 3

// nudgesLeft reports whether the idle ladder may nudge r again, both in this
// idle stretch and in the whole run.
func (sv *Supervisor) nudgesLeft(r *store.Run) bool {
	return r.Nudges < sv.cfg.MaxNudges && r.TotalNudges < RunNudgeFactor*sv.cfg.MaxNudges
}

// idleLadder takes an idle worker one step up the stale ladder: a nudge
// while it has nudges left, then park. screen is what loginCheck captured.
func (sv *Supervisor) idleLadder(eventID int64, l *store.Lane, r *store.Run, hookEvent int64, screen, saved string) (outcome, error) {
	a, h := sv.adapterOf(r), handleOf(r)
	if sv.nudgesLeft(r) {
		if err := a.Send(h, sv.nudgeText(l)); err != nil {
			return outcome{}, err
		}
		return outcome{"nudged", func(tx *sql.Tx) error {
			r.Nudges++
			r.TotalNudges++
			if err := store.SaveRun(tx, r); err != nil {
				return err
			}
			// The nudge count restarts after a progress report, so the event
			// keeps this check's key apart from an earlier stretch's.
			suffix := fmt.Sprintf("%d.%d", r.Nudges, eventID)
			if err := sv.armIdle(tx, r, hookEvent, sv.now()+sv.cfg.IdleAfter, suffix); err != nil {
				return err
			}
			return sv.audit(tx, l, r.ID, eventID, "nudge", fmt.Sprintf("%d of %d", r.Nudges, sv.cfg.MaxNudges))
		}}, nil
	}
	path := sv.keepChecked(r, ExitCapture, screen, saved)
	if err := a.Exit(h, sv.cfg.ExitTimeout); err != nil {
		return outcome{}, err
	}
	cause := fmt.Sprintf("idle without reporting after %d nudges", r.Nudges)
	n := r.Nudges
	if r.Nudges < sv.cfg.MaxNudges {
		// The run-wide bound parked it, not this stretch's.
		n = r.TotalNudges
		cause = fmt.Sprintf("idle after %d nudges in this run, with only progress reports between them", n)
	}
	if reason, ok := stallScreen(a, ScreenTail(screen, 8), sv.stopError(hookEvent)); ok {
		cause = fmt.Sprintf("%s (idle after %d nudges)", reason, n)
	}
	return outcome{"parked: " + cause, func(tx *sql.Tx) error {
		if err := sv.endRun(tx, r, cause); err != nil {
			return err
		}
		l.OutcomeReason = cause
		return sv.move(tx, l, lane.StalePark, lane.Kernel, eventID, r.ID, cause+"; "+savedTo(path))
	}}, nil
}

// loginFailed fails a lane whose worker cannot log in: relaunching or nudging
// it would only meet the same screen.
func (sv *Supervisor) loginFailed(l *store.Lane, r *store.Run, eventID int64, reason, path string) outcome {
	return outcome{"failed: " + reason, func(tx *sql.Tx) error {
		if err := sv.endRun(tx, r, reason); err != nil {
			return err
		}
		l.OutcomeReason = reason
		return sv.move(tx, l, lane.HarnessFailed, lane.Kernel, eventID, r.ID, reason+"; "+savedTo(path))
	}}
}

// armIdle schedules an idle check tied to the idle hook event that started it,
// so any later hook makes it a no-op.
func (sv *Supervisor) armIdle(q store.Q, r *store.Run, hookEvent, at int64, suffix string) error {
	key := fmt.Sprintf("idle:%d:%d", r.ID, hookEvent)
	if suffix != "" {
		key += ":" + suffix
	}
	return store.ArmTimer(q, sv.now(), store.NewTimer{FireAt: at, Type: "idle_check", LaneID: r.LaneID, RunID: r.ID,
		Payload: map[string]int64{"hook_event": hookEvent}, DedupKey: key})
}

// hasLiveness reports whether the kernel learns when a's workers are busy or
// idle, from hooks or from the screen. Without it there is no launch grace,
// idle check or nudge, and the doorbell rings even before the first turn.
func hasLiveness(a adapter.Adapter) bool {
	if a.Caps().HookLiveness {
		return true
	}
	_, ok := a.(adapter.ScreenLiveness)
	return ok
}

// answeredDecisions is a lane's answered questions, oldest first.
func answeredDecisions(q store.Q, laneID string) ([]store.Decision, error) {
	all, err := store.Decisions(q, laneID, false)
	if err != nil {
		return nil, err
	}
	var answered []store.Decision
	for _, d := range all {
		if d.Status == "answered" {
			answered = append(answered, d)
		}
	}
	return answered, nil
}

// laneDirection is everything the captain told a lane after its task: the
// answers to its worker's questions and all its messages, acknowledged or
// not. A reviewer and a judge read it with the task, so they judge against
// what the captain asks for now. The kernel's own questions stay out: the
// review limit question quotes earlier reviewers' findings, and a reviewer
// must judge without them.
func laneDirection(q store.Q, laneID string) ([]store.Decision, []store.Message, error) {
	all, err := answeredDecisions(q, laneID)
	if err != nil {
		return nil, nil, err
	}
	var answered []store.Decision
	for _, d := range all {
		if d.Asker != store.AskerKernel {
			answered = append(answered, d)
		}
	}
	ms, err := store.Messages(q, laneID, false)
	return answered, ms, err
}
