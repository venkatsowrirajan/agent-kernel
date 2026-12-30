package supervisor

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A followed PR's CI job that failed for its runner, not its code, gets one
// rerun of that job without a worker or a captain item. A read finds the
// loss in the run's jobs, and the transaction that saves the read records an
// intent row for each lost job and marks the run's failure seen, so no fix
// round starts for it. The next read, due at once, makes the call. An intent
// is marked sent before its call, so a call a supervisor kill cut short is
// never made again: the read after the restart counts it done if the run
// moved to a new attempt, and otherwise hands the failure back to the lane's
// usual handling. A job is rerun once per head: losing its runner again is
// a failure like any other.

// AuditCIRerun is the audit action for the kernel rerunning, or trying to
// rerun, a followed PR's CI job whose runner was lost.
const AuditCIRerun = "ci_rerun"

// maxJobReads bounds the runs a follow read reads the jobs of.
const maxJobReads = 4

// jobRerun is a rerun effect's detail.
type jobRerun struct {
	Head     string `json:"head"`
	Run      int64  `json:"run"`
	Attempt  int    `json:"attempt"`
	Job      int64  `json:"job"`
	Workflow string `json:"workflow"`
	Name     string `json:"name"`
	Why      string `json:"why"`
	// Pending: the run reads as pending, not failed (cancelled, or failed
	// only for jobs no runner took), so no fix round would report it.
	Pending bool `json:"pending,omitempty"`
}

// rerunCall is a rerun the next follow read makes. orphan: a supervisor
// that marked it sent died before it recorded the call's outcome.
type rerunCall struct {
	e      store.Effect
	p      jobRerun
	orphan bool
}

// rerunResult is what came of a rerunCall.
type rerunResult struct {
	c      rerunCall
	status string // done, failed, unknown or skipped
	note   string
}

// ownRun reports whether r is the lane's own CI: a push run of its branch,
// or a pull_request run for its PR.
func ownRun(r devlane.CIRun, l *store.Lane) bool {
	if r.Event == "push" {
		return r.Branch == l.Branch
	}
	_, _, n, _ := devlane.ParsePRURL(l.PRURL)
	return r.Event == "pull_request" && slices.Contains(r.PRs, devlane.RunPR{Number: n, Base: l.BaseBranch})
}

// runKey names run r on head, as newFails names its failure.
func runKey(head string, r devlane.CIRun) string {
	return fmt.Sprintf("%s:run:%d:%d", head, r.ID, r.Attempt)
}

func rerunKey(l *store.Lane, head, workflow, job string) string {
	return fmt.Sprintf("rerun:%s:%s:%s:%s", l.ID, head, workflow, job)
}

// loadReruns hands fj the reruns l owes, marking each sent before the read
// that calls it starts.
func (sv *Supervisor) loadReruns(l *store.Lane, fj *followJob) error {
	if l.State != string(lane.Following) {
		return nil
	}
	effs, err := store.LaneEffects(sv.S.DB, l.ID)
	if err != nil {
		return err
	}
	for _, e := range effs {
		if e.Kind != "rerun" || e.Status != "intent" && e.Status != "sent" {
			continue
		}
		c := rerunCall{e: e, orphan: e.Status == "sent"}
		if err := json.Unmarshal([]byte(e.Detail), &c.p); err != nil {
			return fmt.Errorf("read rerun %d: %w", e.ID, err)
		}
		if !c.orphan {
			if err := store.FinishEffect(sv.S.DB, sv.now(), e.ID, "sent", "", e.Detail); err != nil {
				return err
			}
		}
		fj.reruns = append(fj.reruns, c)
	}
	return nil
}

// rerunJobs makes the reruns fj owes, then reads the jobs of the lane's own
// runs on its delivered head that failed or were cancelled and that it
// hasn't read, for a lost runner.
func (fj *followJob) rerunJobs(ctx context.Context, jr devlane.JobRerunner, dir, prURL string, st *devlane.PRStatus) {
	for _, c := range fj.reruns {
		res := rerunResult{c: c}
		i := slices.IndexFunc(st.Runs, func(r devlane.CIRun) bool { return r.ID == c.p.Run })
		switch {
		case st.State != "OPEN" || st.Head != c.p.Head:
			res.status = "skipped"
		case i >= 0 && st.Runs[i].Attempt > c.p.Attempt:
			res.status = "done"
		case c.orphan:
			res.status, res.note = "unknown", "a supervisor restart cut the rerun call short, and the run shows no new attempt"
		default:
			res.status = "done"
			if err := jr.RerunJob(ctx, dir, prURL, c.p.Run, c.p.Job); err != nil {
				res.status, res.note = "failed", err.Error()
			}
		}
		fj.rerunOut = append(fj.rerunOut, res)
	}
	if st.State != "OPEN" || st.Head != fj.head {
		return
	}
	for _, r := range st.Runs {
		if len(fj.jobs) == maxJobReads {
			break
		}
		key := runKey(fj.head, r)
		if !ownRun(r, &fj.lane) || r.Result != devlane.CIFail && r.Result != devlane.CIOther ||
			slices.Contains(fj.seen.Fails, key) || slices.Contains(fj.seen.Checked, key) {
			continue
		}
		jobs, err := jr.RunJobs(ctx, dir, prURL, r.ID)
		if err != nil {
			fj.notes = append(fj.notes, fmt.Sprintf("reading run %d's jobs: %v", r.ID, err))
			continue
		}
		fj.jobs[r.ID] = jobs
	}
}

// unsentReruns puts back at intent each rerun fj marked sent but never
// called, as when its read failed.
func (sv *Supervisor) unsentReruns(q store.Q, fj *followJob) error {
	if fj == nil {
		return nil
	}
	for _, c := range fj.reruns {
		if c.orphan || slices.ContainsFunc(fj.rerunOut, func(r rerunResult) bool { return r.c.e.ID == c.e.ID }) {
			continue
		}
		if err := store.FinishEffect(q, sv.now(), c.e.ID, "intent", "", c.e.Detail); err != nil {
			return err
		}
	}
	return nil
}

// finishReruns records what came of the reruns a read of l's PR made. A
// rerun that failed, or whose outcome is unknown, hands the run's failure
// back to the lane's usual handling.
func (sv *Supervisor) finishReruns(tx *sql.Tx, l *store.Lane, fj *followJob) error {
	if fj == nil {
		return nil
	}
	if err := sv.unsentReruns(tx, fj); err != nil {
		return err
	}
	seen := devlane.DecodeFollowSeen(l.FollowSeen)
	handBack := false
	for _, res := range fj.rerunOut {
		if err := store.FinishEffect(tx, sv.now(), res.c.e.ID, res.status, "", res.c.e.Detail); err != nil {
			return err
		}
		p := res.c.p
		what := fmt.Sprintf("job %q of workflow run %d (%q) on %s", p.Name, p.Run, p.Workflow, short(p.Head))
		var detail string
		switch {
		case res.status == "skipped":
			continue
		case res.status == "done":
			detail = fmt.Sprintf("reran %s once, because %s", what, p.Why)
		case p.Pending:
			// No fix round reports a run that never failed, so there is
			// nothing to hand back.
			detail = fmt.Sprintf("tried to rerun %s, because %s, but %s; the run stays pending, and the kernel "+
				"doesn't act on it again", what, p.Why, clipLine(res.note, 300))
		default:
			detail = fmt.Sprintf("tried to rerun %s, because %s, but %s; the lane handles the failure as usual",
				what, p.Why, clipLine(res.note, 300))
			key := runKey(p.Head, devlane.CIRun{ID: p.Run, Attempt: p.Attempt})
			seen.Fails = slices.DeleteFunc(seen.Fails, func(k string) bool { return k == key })
			handBack = true
		}
		sv.logf("lane %s: %s", l.ID, detail)
		if err := sv.audit(tx, l, 0, 0, AuditCIRerun, detail); err != nil {
			return err
		}
	}
	if !handBack {
		return nil
	}
	l.FollowSeen = seen.Encode()
	return store.SaveLane(tx, l, sv.now())
}

// lostJobs is the jobs of a run at attempt that lost their runner, or nil
// when any other job failed or the jobs read is of another attempt.
func lostJobs(jobs []devlane.CIJob, attempt int) []devlane.CIJob {
	var lost []devlane.CIJob
	for _, j := range jobs {
		switch {
		case j.Attempt != attempt:
			return nil // read across a new attempt: the next read has it
		case j.RunnerLost():
			lost = append(lost, j)
		case !j.Passed():
			return nil
		}
	}
	return lost
}

// planReruns acts on the jobs a read of l's PR found, for head, the
// delivered one: a run whose only failed jobs lost their runner gets an
// intent row for each and its failure marked seen. It returns the failure
// keys of runs whose lost jobs the kernel already reran on head, and
// whether it recorded a rerun to make.
func (sv *Supervisor) planReruns(tx *sql.Tx, l *store.Lane, seen *devlane.FollowSeen, st *devlane.PRStatus,
	head string, fj *followJob) (map[string]bool, bool, error) {
	seen.Checked = slices.DeleteFunc(seen.Checked, func(k string) bool { return !strings.HasPrefix(k, head+":") })
	if fj == nil || len(fj.jobs) == 0 {
		return nil, false, nil
	}
	effs, err := store.LaneEffects(tx, l.ID)
	if err != nil {
		return nil, false, err
	}
	tried := map[string]bool{}
	for _, e := range effs {
		if e.Kind == "rerun" {
			tried[e.IdemKey] = true
		}
	}
	spent, queued := map[string]bool{}, false
	for _, id := range slices.Sorted(maps.Keys(fj.jobs)) {
		i := slices.IndexFunc(st.Runs, func(r devlane.CIRun) bool { return r.ID == id })
		if i < 0 {
			continue
		}
		r := st.Runs[i]
		key := runKey(head, r)
		if slices.Contains(seen.Checked, key) {
			continue
		}
		seen.Checked = append(seen.Checked, key)
		lost := lostJobs(fj.jobs[id], r.Attempt)
		if len(lost) == 0 {
			continue
		}
		again := slices.ContainsFunc(lost, func(j devlane.CIJob) bool {
			return tried[rerunKey(l, head, r.Name, j.Name)]
		})
		if again {
			spent[key] = true
			if r.Result != devlane.CIFail || r.NotRun {
				// No fix round reports a cancelled or not-run run, so the
				// audit says it.
				detail := fmt.Sprintf("workflow run %d (%q) on %s lost its runner again after the kernel's rerun; the "+
					"kernel doesn't rerun it a second time", r.ID, r.Name, short(head))
				if err := sv.audit(tx, l, 0, 0, AuditCIRerun, detail); err != nil {
					return nil, false, err
				}
			}
			continue
		}
		for _, j := range lost {
			why := "it was cancelled before any step ran"
			if j.Conclusion == "failure" || len(j.Notes) > 0 {
				why = "GitHub says its runner was lost"
			}
			b, err := json.Marshal(jobRerun{Head: head, Run: r.ID, Attempt: r.Attempt, Job: j.ID, Workflow: r.Name,
				Name: j.Name, Why: why, Pending: r.Result != devlane.CIFail || r.NotRun})
			if err != nil {
				return nil, false, err
			}
			e, err := store.EnsureEffect(tx, sv.now(), l.ID, "rerun", rerunKey(l, head, r.Name, j.Name))
			if err != nil {
				return nil, false, err
			}
			if err := store.FinishEffect(tx, sv.now(), e.ID, "intent", "", string(b)); err != nil {
				return nil, false, err
			}
		}
		if !slices.Contains(seen.Fails, key) {
			seen.Fails = append(seen.Fails, key)
		}
		queued = true
	}
	return spent, queued, nil
}
