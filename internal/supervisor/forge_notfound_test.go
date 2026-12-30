package supervisor

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

var errNotFound = fmt.Errorf("%w: gh: Not Found (HTTP 404)", devlane.ErrPRNotFound)

// notFoundLane is a delivered lane whose PR was last read well at the
// clock's now.
func notFoundLane(t *testing.T) (*env, *store.Lane) {
	e, l, _ := notFoundLaneForge(t)
	return e, l
}

// notFoundLaneForge is notFoundLane with the forge that reads its PR.
func notFoundLaneForge(t *testing.T) (*env, *store.Lane, *prForge) {
	e, pf := newForgeEnv(t)
	e.forgeOn(true)
	l, _ := e.delivered()
	now := e.clk.Now()
	if err := store.SaveForgePR(e.sv.S.DB, &store.ForgePR{LaneID: l.ID, PRURL: l.PRURL, Status: `{"state":"OPEN"}`,
		ReadAt: now, PolledAt: now}); err != nil {
		t.Fatal(err)
	}
	return e, l, pf
}

func (e *env) failRead(l *store.Lane, err error) *store.ForgePR {
	e.t.Helper()
	if err := e.sv.forgeRead(l.ID, &forgeJob{prURL: l.PRURL, err: err}); err != nil {
		e.t.Fatal(err)
	}
	f, err := store.GetForgePR(e.sv.S.DB, l.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return f
}

func notFoundAudits(t *testing.T, e *env, id string) int {
	t.Helper()
	rows, err := store.AuditLog(e.sv.S.DB, id, 1000)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, a := range rows {
		if a.Action == AuditPRNotFound {
			n++
		}
	}
	return n
}

func notFoundItemsOf(e *env) []AttentionItem {
	var out []AttentionItem
	for _, it := range e.forgeItems() {
		if it.Kind == AttnPRNotFound {
			out = append(out, it)
		}
	}
	return out
}

// The poller stops at the forgeNotFoundReads-th not-found read in a row, not
// one before.
func TestForgeNotFoundReads(t *testing.T) {
	e, l := notFoundLane(t)
	e.clk.Add(forgeNotFoundAge)
	for i := 1; i < forgeNotFoundReads; i++ {
		if f := e.failRead(l, errNotFound); f.Finished || f.NotFound != i {
			t.Fatalf("read %d: %+v", i, f)
		}
	}
	if n := notFoundAudits(t, e, l.ID); n != 0 || len(notFoundItemsOf(e)) != 0 {
		t.Fatalf("stopped early: %d audits, items %q", n, itemText(notFoundItemsOf(e)))
	}
	if f := e.failRead(l, errNotFound); !f.Finished || f.NotFound != forgeNotFoundReads {
		t.Fatalf("read %d: %+v", forgeNotFoundReads, f)
	}
	items := notFoundItemsOf(e)
	if n := notFoundAudits(t, e, l.ID); n != 1 || len(items) != 1 {
		t.Fatalf("%d audits, items %q", n, itemText(items))
	}
	text := items[0].Note().Text
	for _, want := range []string{l.PRURL, "not found or not visible to this account", "follow_lane"} {
		if !strings.Contains(text, want) {
			t.Errorf("item %q lacks %q", text, want)
		}
	}
	if !e.audited(l.ID, AuditPRNotFound, l.PRURL) || !e.audited(l.ID, AuditPRNotFound, "follow_lane") {
		t.Errorf("audit lacks the PR or how to resume")
	}

	// Later ticks neither read it, nor audit or raise it again.
	pf := e.sv.cfg.Forge.(*prForge)
	reads := pf.count()
	key := items[0].Key
	e.tick()
	for range 3 {
		e.clk.Add(forgeMaxBackoff)
		e.forgeTick()
	}
	items = notFoundItemsOf(e)
	if pf.count() != reads || notFoundAudits(t, e, l.ID) != 1 || len(items) != 1 || items[0].Key != key {
		t.Fatalf("reads %d->%d, %d audits, items %q", reads, pf.count(), notFoundAudits(t, e, l.ID), itemText(items))
	}
	var n int
	if err := e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM attention WHERE kind = ?`, AttnPRNotFound).Scan(&n); err != nil ||
		n != 1 {
		t.Fatalf("%d attention rows %v", n, err)
	}

	// Following the lane again reads it again from a clean count, and the
	// item goes.
	if err := store.ReopenForgePR(e.sv.S.DB, l.ID); err != nil {
		t.Fatal(err)
	}
	if len(notFoundItemsOf(e)) != 0 {
		t.Fatalf("items %q", itemText(notFoundItemsOf(e)))
	}
	pf.err = errNotFound
	e.forgeTick()
	f, _ := store.GetForgePR(e.sv.S.DB, l.ID)
	if pf.count() != reads+1 || f.Finished || f.NotFound != 1 || f.Failures != 1 {
		t.Fatalf("reads %d row %+v", pf.count(), f)
	}
}

// Enough not-found reads stop nothing until forgeNotFoundAge has passed
// since the last good read.
func TestForgeNotFoundAge(t *testing.T) {
	e, l := notFoundLane(t)
	for i := 0; i < forgeNotFoundReads+5; i++ {
		if f := e.failRead(l, errNotFound); f.Finished {
			t.Fatalf("read %d stopped after %ds", i+1, e.clk.Now()-f.ReadAt)
		}
	}
	e.clk.Add(forgeNotFoundAge - 1)
	if f := e.failRead(l, errNotFound); f.Finished {
		t.Fatalf("stopped 1s early: %+v", f)
	}
	e.clk.Add(1)
	if f := e.failRead(l, errNotFound); !f.Finished {
		t.Fatalf("not stopped at %ds: %+v", forgeNotFoundAge, f)
	}
}

// A PR never read well counts its age from the first not-found read, so a
// PR GitHub has yet to show isn't dropped.
func TestForgeNotFoundNeverRead(t *testing.T) {
	e, _ := newForgeEnv(t)
	e.forgeOn(true)
	l, _ := e.delivered()
	for i := 0; i < forgeNotFoundReads; i++ {
		e.failRead(l, errNotFound)
	}
	e.clk.Add(forgeNotFoundAge - 1)
	if f := e.failRead(l, errNotFound); f.Finished {
		t.Fatalf("stopped early: %+v", f)
	}
	e.clk.Add(1)
	if f := e.failRead(l, errNotFound); !f.Finished {
		t.Fatalf("not stopped: %+v", f)
	}
}

// Only not-found reads count. Any other failure never stops the reads, and
// breaks a run of not-found ones.
func TestForgeNotFoundOnly(t *testing.T) {
	for _, err := range []error{
		errors.New("gh: Bad credentials (HTTP 401)"),
		fmt.Errorf("%w: gh: API rate limit exceeded (HTTP 403)", devlane.ErrRateLimited),
		errors.New("error connecting to api.github.com: dial tcp: i/o timeout"),
		errors.New("gh: Server Error (HTTP 502)"),
		errors.New("gh: Not Found (HTTP 404)"), // a 404 from a list under the PR, not the PR
	} {
		t.Run(err.Error(), func(t *testing.T) {
			e, l := notFoundLane(t)
			e.clk.Add(forgeNotFoundAge)
			for i := 0; i < forgeNotFoundReads-1; i++ {
				e.failRead(l, errNotFound)
			}
			for i := 0; i < 2*forgeNotFoundReads; i++ {
				if f := e.failRead(l, err); f.Finished || errors.Is(err, devlane.ErrRateLimited) == (f.NotFound == 0) {
					t.Fatalf("read %d: %+v", i+1, f)
				}
			}
			if f := e.failRead(l, errNotFound); f.Finished != errors.Is(err, devlane.ErrRateLimited) {
				t.Fatalf("after: %+v", f)
			}
		})
	}
}

// A good read clears the not-found count.
func TestForgeNotFoundGoodRead(t *testing.T) {
	e, l := notFoundLane(t)
	for i := 0; i < forgeNotFoundReads-1; i++ {
		e.failRead(l, errNotFound)
	}
	e.clk.Add(forgeNotFoundAge)
	if err := e.sv.forgeRead(l.ID, &forgeJob{prURL: l.PRURL, st: &devlane.PRStatus{State: "OPEN"}}); err != nil {
		t.Fatal(err)
	}
	e.clk.Add(forgeNotFoundAge)
	if f := e.failRead(l, errNotFound); f.Finished || f.NotFound != 1 || f.NotFoundSince != e.clk.Now() {
		t.Fatalf("%+v", f)
	}
}

// A closed lane's PR record ends once nothing reads it: its repo has the
// poller off. With the poller on, it's read until the PR merges or closes.
func TestForgeClosedLaneFinished(t *testing.T) {
	e, l := notFoundLane(t)
	if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET state = 'closed' WHERE id = ?`, l.ID); err != nil {
		t.Fatal(err)
	}
	pf := e.sv.cfg.Forge.(*prForge)
	pf.set(l.PRURL, devlane.PRStatus{State: "OPEN"})
	e.clk.Add(e.sv.cfg.ForgeEvery)
	e.forgeTick()
	if f, _ := store.GetForgePR(e.sv.S.DB, l.ID); f.Finished || pf.count() != 1 {
		t.Fatalf("poller on: reads %d row %+v", pf.count(), f)
	}
	e.forgeOn(false)
	for range 2 { // the second tick changes nothing
		e.clk.Add(e.sv.cfg.ForgeEvery)
		e.forgeTick()
		if f, _ := store.GetForgePR(e.sv.S.DB, l.ID); !f.Finished || pf.count() != 1 {
			t.Fatalf("poller off: reads %d row %+v", pf.count(), f)
		}
	}
	open, err := store.OpenForgePRs(e.sv.S.DB)
	if err != nil || len(open) != 0 {
		t.Fatalf("open %+v %v", open, err)
	}
}

// stopNotFound runs lane l's PR reads into the not-found stop.
func (e *env) stopNotFound(l *store.Lane) {
	e.t.Helper()
	e.clk.Add(forgeNotFoundAge)
	for i := 0; i < forgeNotFoundReads; i++ {
		e.failRead(l, errNotFound)
	}
	if f, _ := store.GetForgePR(e.sv.S.DB, l.ID); !notFoundStop(f, l) || len(notFoundItemsOf(e)) != 1 {
		e.t.Fatalf("not stopped: %+v, items %q", f, itemText(notFoundItemsOf(e)))
	}
}

// follow_lane, the step the item names, reads a PR stopped as not found
// again on any lane the item shows on, with a fresh count. Its reply says
// whether the poller reads the PR now: not for a lane it doesn't poll, nor
// for a done or closed lane in a repo whose poller is off.
func TestFollowResumesNotFound(t *testing.T) {
	for _, c := range []struct {
		name, state, reason string
		off                 bool
		want                string // after the PR's URL
	}{
		{"following", "following", "", false, " again"},
		{"closed", "closed", "", false, " again"},
		{"failed", "failed", "", false, " again"},
		{"done", "done", "", false, " again"},
		{"parked", "parked", "decision", false, " as not found, and reads it again once lane %s is done or follows its PR"},
		{"parked off", "parked", "decision", true,
			" as not found, and reads it again once lane %s follows its PR, or is done with the repo's PR poller on"},
		{"failed off", "failed", "", true, " as not found, and reads it again once the repo's PR poller is on"},
		{"done off", "done", "", true, " as not found, and reads it again once the repo's PR poller is on"},
		{"closed off", "closed", "", true, " as not found, but doesn't read it, since lane %s is closed and its repo's PR poller is off"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, l := notFoundLane(t)
			if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET state = ?, parked_reason = ? WHERE id = ?`, c.state, c.reason,
				l.ID); err != nil {
				t.Fatal(err)
			}
			l = e.lane(l.ID)
			e.stopNotFound(l)
			if c.off {
				e.forgeOn(false)
			}
			res := e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOn})
			want := "the kernel reads " + l.PRURL + c.want
			if c.want != " again" {
				want = "the kernel stops counting " + l.PRURL + strings.ReplaceAll(c.want, "%s", l.ID)
			}
			f, err := store.GetForgePR(e.sv.S.DB, l.ID)
			if res != want || err != nil || f.NotFound > 1 || notFoundStop(f, l) || len(notFoundItemsOf(e)) != 0 {
				t.Fatalf("follow: %q, row %+v %v, items %q", res, f, err, itemText(notFoundItemsOf(e)))
			}
			if !e.audited(l.ID, AuditPRResumed, want) {
				t.Errorf("no %s audit", AuditPRResumed)
			}
			if got := e.lane(l.ID); got.State != c.state {
				t.Errorf("state %s, want %s", got.State, c.state)
			}
		})
	}
}

// A closed lane's record ends only on settings that say the poller is off,
// not on settings that don't load.
func TestForgeClosedLaneBadSettings(t *testing.T) {
	e, l := notFoundLane(t)
	if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET state = 'closed' WHERE id = ?`, l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.sv.S.DB.Exec(`UPDATE repos SET config = '{'`); err != nil {
		t.Fatal(err)
	}
	e.clk.Add(e.sv.cfg.ForgeEvery)
	e.forgeTick()
	if f, _ := store.GetForgePR(e.sv.S.DB, l.ID); f.Finished {
		t.Fatalf("finished on bad settings: %+v", f)
	}
}

// On a forge that follows PRs: a followed lane whose PR went missing reads
// it again and keeps following, and a done lane starts following, which
// reads it again too.
func TestFollowResumesNotFoundFollowed(t *testing.T) {
	e, ff := newFollowEnv(t)
	l, _, _ := e.following(ff)
	e.stopNotFound(l)
	if res := e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOn}); res != "the kernel reads "+l.PRURL+" again" {
		t.Fatalf("following: %q", res)
	}
	f, _ := store.GetForgePR(e.sv.S.DB, l.ID)
	if notFoundStop(f, l) || f.NotFound > 1 || len(notFoundItemsOf(e)) != 0 || e.lane(l.ID).State != "following" {
		t.Fatalf("following: row %+v, lane %s", f, e.lane(l.ID).State)
	}

	if res := e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOff}); !strings.Contains(res, "won't follow") {
		t.Fatalf("unfollow: %q", res)
	}
	l = e.want(l.ID, "done")
	e.stopNotFound(l)
	if res := e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOn}); res != "the kernel follows "+l.PRURL {
		t.Fatalf("done: %q", res)
	}
	f, _ = store.GetForgePR(e.sv.S.DB, l.ID)
	if notFoundStop(f, l) || f.NotFound > 1 || len(notFoundItemsOf(e)) != 0 {
		t.Fatalf("done: row %+v", f)
	}
}

// follow_lane with a note on a following lane whose reads stopped isn't the
// resume, which would drop the note: it's refused, with the way to resume.
func TestFollowNoteNotFound(t *testing.T) {
	e, l := notFoundLane(t)
	if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET state = 'following' WHERE id = ?`, l.ID); err != nil {
		t.Fatal(err)
	}
	l = e.lane(l.ID)
	e.stopNotFound(l)
	res := e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOn, Text: "look again"})
	if !strings.Contains(res, "following its PR already") || !strings.Contains(res, "follow_lane with no note reads it again") {
		t.Fatalf("follow with a note: %q", res)
	}
	if f, _ := store.GetForgePR(e.sv.S.DB, l.ID); !notFoundStop(f, l) {
		t.Fatalf("reads resumed: %+v", f)
	}
}

// A stop counts only for the PR it stopped on: a lane whose PR changed since
// isn't stopped.
func TestNotFoundStopPRURL(t *testing.T) {
	e, l := notFoundLane(t)
	e.stopNotFound(l)
	f, err := store.GetForgePR(e.sv.S.DB, l.ID)
	if err != nil {
		t.Fatal(err)
	}
	moved := *l
	moved.PRURL += "0"
	if notFoundStop(f, &moved) {
		t.Fatalf("stopped on %s for a lane now on %s", f.PRURL, moved.PRURL)
	}
}

// With the repo's poller off, a parked lane's resume doesn't promise a read
// once the lane is done, since the poller doesn't read a done lane's PR then.
func TestFollowResumesNotFoundPollerOff(t *testing.T) {
	e, l, pf := notFoundLaneForge(t)
	if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET state = 'parked', parked_reason = 'decision' WHERE id = ?`,
		l.ID); err != nil {
		t.Fatal(err)
	}
	l = e.lane(l.ID)
	e.stopNotFound(l)
	e.forgeOn(false)
	res := e.send(CmdFollow, l.ID, Command{Follow: devlane.FollowOn})
	if strings.Contains(res, "done or follows") {
		t.Fatalf("reply promises a read once the lane is done: %q", res)
	}
	if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET state = 'done', parked_reason = '' WHERE id = ?`, l.ID); err != nil {
		t.Fatal(err)
	}
	n := pf.count()
	e.clk.Add(e.sv.cfg.ForgeEvery)
	e.forgeTick()
	if got := pf.count(); got != n {
		t.Fatalf("%d reads of the done lane's PR with the poller off", got-n)
	}
}
