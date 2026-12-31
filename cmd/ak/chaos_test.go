package main

import (
	"fmt"
	"syscall"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// TestChaosSupervisorKill is T1.4 of the test plan: it SIGKILLs `ak
// supervise` at seeded random points while lanes run, queue, wait on a
// question and deliver, restarts it each time, and checks that the lanes
// still end where they should with every effect made once. The kill points
// mix plain delays, the moment after a lane changes state and the moment a
// delivery has written its intent.
//
// AK_CHAOS_SEED replays a run's schedule (the timing of the processes still
// varies). AK_CHAOS_LANES and AK_CHAOS_KILLS size it; AK_SOAK=1 makes the
// defaults larger.
func TestChaosSupervisorKill(t *testing.T) {
	if testing.Short() {
		t.Skip("kills and restarts the real binary")
	}
	rng := seed(t, "AK_CHAOS_SEED")
	nLanes, kills := knob(t, "AK_CHAOS_LANES", 10, 30), knob(t, "AK_CHAOS_KILLS", 6, 40)
	f := newFleet(t)
	began := time.Now()
	svArgs := []string{"-max-live", "3"}
	f.start(svArgs...)

	// The captain answers each question once, whichever supervisor is up,
	// and redrives each dead event. A delivery cut short by 5 kills goes
	// dead by design, since the kernel can't tell a kill from an event that
	// crashes it (docs/internals.md).
	stopCaptain := make(chan struct{})
	captainDone := make(chan struct{})
	redrives := 0
	go func() {
		defer close(captainDone)
		seen := map[int64]bool{}
		for {
			select {
			case <-stopCaptain:
				return
			case <-time.After(200 * time.Millisecond):
			}
			// No supervisor may be up; a command then waits for the next.
			for _, d := range openDecisions(f.s) {
				if !seen[d.ID] {
					seen[d.ID] = true
					f.ak("answer", "-wait", "20s", d.LaneID, "hi")
				}
			}
			for _, id := range deadEvents(f.s) {
				if _, err := f.ak("redrive", "-wait", "20s", fmt.Sprint(id)); err == nil {
					redrives++
				}
			}
		}
	}()

	// Lanes arrive between kills, so the kills find them in every state. Most
	// deliver a PR after some work, some ask a question first, some push with
	// no PR.
	wants := map[string]want{}
	var ids []string
	submit := func(i int) {
		task, deliver := fmt.Sprintf("FAKE DELAY %.1f: add a greeting file (%d)", rng.Float64()*3, i), "pr"
		args := []string{}
		switch r := rng.IntN(10); {
		case r < 2:
			task = "ASK FIRST: " + task
		case r < 3:
			deliver = "push"
			args = append(args, "-deliver", "push")
		}
		// With no supervisor up, the submit waits for the next one.
		id := f.submit(append(args, "-wait", "30s", task)...)
		ids = append(ids, id)
		wants[id] = want{states: []string{"done", "following", "parked"}, deliver: deliver}
	}
	// Schedules too: each every 30m one has its next slot a few seconds
	// apart during the kills, so slots come due with a supervisor up, down
	// or just restarted.
	slots := f.schedules(kills)
	for k := 1; k <= kills; k++ {
		for len(ids) < (nLanes*k+kills-1)/kills {
			submit(len(ids))
		}
		mode, waited := f.killPoint(rng)
		before := census(f.lanes())
		f.stop(syscall.SIGKILL)
		down := time.Duration(rng.IntN(1500)) * time.Millisecond
		t.Logf("kill %d/%d: %s after %v (%s), down %v", k, kills, mode, waited.Round(time.Millisecond), before, down)
		time.Sleep(down)
		f.start(svArgs...)
	}
	ids = append(ids, f.scheduleLanes(slots, wants)...)
	ls := f.settle(ids, time.Duration(60+5*nLanes)*time.Second)
	close(stopCaptain)
	<-captainDone
	f.stop(syscall.SIGTERM)

	relaunches := 0
	for _, l := range ls {
		relaunches += l.Relaunches
	}
	t.Logf("chaos: %d lanes, %d kills, %v; %s; %d relaunches, %d redrives; %d starts lost to TestExitKillsLateSession's bug",
		nLanes, kills, time.Since(began).Round(time.Second), census(ls), relaunches, redrives, f.lateKills)
	f.checkInvariants(wants)
	f.report()
}

// killPoint waits for a seeded kind of moment to kill the supervisor at and
// names it.
func (f *fleet) killPoint(rng interface {
	IntN(int) int
}) (string, time.Duration) {
	start := time.Now()
	switch rng.IntN(3) {
	case 0:
		time.Sleep(time.Duration(100+rng.IntN(2400)) * time.Millisecond)
		return "delay", time.Since(start)
	case 1:
		// Just after any lane changes state, plus up to 150ms.
		before := f.lanes()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if changed(before, f.lanes()) {
				time.Sleep(time.Duration(rng.IntN(150)) * time.Millisecond)
				return "transition", time.Since(start)
			}
		}
		return "transition (none in 5s)", time.Since(start)
	default:
		// Soon after this supervisor starts a delivery.
		n := f.delivering()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if f.delivering() > n {
				time.Sleep(time.Duration(rng.IntN(300)) * time.Millisecond)
				return "delivery", time.Since(start)
			}
		}
		return "delivery (none in 5s)", time.Since(start)
	}
}

func openDecisions(s *store.Store) []store.Decision {
	var out []store.Decision
	rows, err := s.DB.Query(`SELECT id, lane_id FROM decisions WHERE status = 'open'`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var d store.Decision
		rows.Scan(&d.ID, &d.LaneID)
		out = append(out, d)
	}
	return out
}

func deadEvents(s *store.Store) []int64 {
	var out []int64
	rows, err := s.DB.Query(`SELECT id FROM events WHERE status = 'dead'`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		out = append(out, id)
	}
	return out
}

func changed(a, b map[string]store.Lane) bool {
	if len(a) != len(b) {
		return true
	}
	for id, l := range a {
		if stateOf(b[id]) != stateOf(l) || b[id].Relaunches != l.Relaunches {
			return true
		}
	}
	return false
}

// schedules makes n every 30m schedules whose next slots fall 2s apart from
// a few seconds on, and returns each one's slot.
func (f *fleet) schedules(n int) map[int64]int64 {
	f.t.Helper()
	slots := map[int64]int64{}
	now := time.Now().Unix()
	for i := range n {
		// Made 30m before its slot, so its first slot is that one.
		slot := now + 3 + 2*int64(i)
		id, _, err := supervisor.AddSchedule(f.s, slot-1800, "", supervisor.Command{Repo: f.repo, Delivery: "push",
			Task: fmt.Sprintf("FAKE DELAY 0.5: add a greeting file (schedule %d)", i)},
			store.NewSchedule{Spec: "every 30m", TZ: "UTC"})
		if err != nil {
			f.t.Fatal(err)
		}
		slots[id] = slot
	}
	return slots
}

// scheduleLanes waits, with a supervisor up, for every schedule's slot to
// come due and its lane to be submitted, checks each slot opened exactly one
// lane, and returns those lanes, wanted as push lanes.
func (f *fleet) scheduleLanes(slots map[int64]int64, wants map[string]want) []string {
	f.t.Helper()
	var ids []string
	for id, slot := range slots {
		key := store.ScheduleTimerKey(id, slot)
		var laneID string
		for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			err := f.s.DB.QueryRow(`SELECT lane_id FROM events WHERE dedup_key = ? AND status = 'done'`, key).Scan(&laneID)
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				f.violate("schedule %d: slot %d opened no lane", id, slot)
				break
			}
		}
		var fired, submits int
		f.s.DB.QueryRow(`SELECT COUNT(*) FROM audit WHERE action = ? AND before = ?`, supervisor.AuditScheduleFired,
			fmt.Sprint(id)).Scan(&fired)
		f.s.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE dedup_key LIKE ?`, fmt.Sprintf("schedule:%d:%%", id)).Scan(&submits)
		if fired != 1 || submits != 1 {
			f.violate("schedule %d: fired %d times, %d submits, want 1", id, fired, submits)
		}
		if laneID != "" {
			ids = append(ids, laneID)
			wants[laneID] = want{states: []string{"done"}, deliver: "push"}
		}
	}
	return ids
}
