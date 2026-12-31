package dash

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// DataEvery is how often Run checks PRAGMA data_version, by default.
const DataEvery = time.Second

// StreamPing is how often /stream writes a comment line. Pages judge the
// stream by it: reconnecting after 5 seconds without one, offline after 30.
const StreamPing = 2 * time.Second

// live is what the read path last saw. Server.mu guards it.
type live struct {
	ro      *store.Store // the read-only handle, nil until ak.db opens
	ver     *sql.Conn    // one connection, since data_version is per connection
	version int64        // data_version when snap was taken
	snap    *Snapshot
	err     error         // why there is no fresh snapshot, nil when there is
	gen     uint64        // moves whenever anything a page shows changes
	changed chan struct{} // closed and replaced when gen moves
}

// Run polls until ctx ends: data_version every Config.DataEvery, and the
// leader, a missing or unreadable ak.db and the clock every
// Config.LeaderEvery. A dash write wakes it to read at once, so the page
// that acted sees its change without waiting for the poll. It reads the
// lock's owner record and never probes the flock.
func (s *Server) Run(ctx context.Context) {
	data := time.NewTicker(s.cfg.DataEvery)
	defer data.Stop()
	leader := time.NewTicker(s.cfg.LeaderEvery)
	defer leader.Stop()
	defer s.close()
	s.Poll()
	s.refresh(ctx, true)
	for {
		select {
		case <-ctx.Done():
			return
		case <-data.C:
			s.refresh(ctx, false)
		case <-s.wake:
			s.refresh(ctx, false)
		case <-leader.C:
			s.Poll()
			s.refresh(ctx, true)
		}
	}
}

// write runs f through Config.Write and wakes Run once it commits.
func (s *Server) write(f func(tx *sql.Tx) error) error {
	err := s.cfg.Write(f)
	if err == nil {
		s.wakeRun()
	}
	return err
}

// wakeRun asks Run to read ak.db now, after a dash write committed. It
// never blocks: a wake already waiting covers this one too, so a burst of
// writes costs one extra read.
func (s *Server) wakeRun() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Poll asks whether a supervisor runs.
func (s *Server) Poll() {
	up := s.cfg.Leader()
	s.mu.Lock()
	defer s.mu.Unlock()
	if up != s.leader {
		s.leader = up
		s.bump()
	}
}

// refresh takes a new snapshot when data_version moved since the last one.
// Only Run's goroutine may call it, since it reads and replaces the
// handles outside s.mu.
// slow is Run's leader-paced call. Only it opens ak.db when there is no
// handle yet, so a missing database is retried every LeaderEvery, not every
// second. And it re-collects even when nothing committed, since some of
// what a page shows comes from the clock: a busy worker that went silent
// commits nothing, and neither does a relaunch wait that grew old. That
// moves the generation only when what a page shows changed.
func (s *Server) refresh(ctx context.Context, slow bool) {
	if s.cfg.DB == "" {
		return
	}
	s.mu.Lock()
	ro, ver, have, old := s.live.ro, s.live.ver, s.live.version, s.live.snap
	fresh := old != nil && s.live.err == nil
	s.mu.Unlock()
	if ro == nil {
		if !slow {
			return
		}
		var err error
		if ro, ver, err = s.open(ctx); err != nil {
			s.setErr(err)
			return
		}
	}
	var v int64
	if err := ver.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&v); err != nil {
		s.readFailed(ctx, err)
		return
	}
	same := v == have && fresh
	if same && !slow {
		return
	}
	snap, err := Collect(ctx, ro, s.cfg.Now().Unix(), s.cfg.BusyStale)
	if err != nil {
		s.readFailed(ctx, err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.live.version, s.live.snap, s.live.err = v, snap, nil
	if !same || !sameView(old, snap) {
		s.bump()
	}
}

// sameView says whether two snapshots of unchanged data render the same
// pages. It skips what moves every second, like an idle worker's age. A
// page that starts showing more of the snapshot must compare it here.
func sameView(a, b *Snapshot) bool {
	if a.Workers != b.Workers || a.Guards != b.Guards || len(a.Items) != len(b.Items) || !sameBeat(a.Heartbeat, b.Heartbeat) {
		return false
	}
	for i := range a.Items {
		if a.Items[i].Key != b.Items[i].Key || a.Items[i].Kind != b.Items[i].Kind {
			return false
		}
	}
	return sameRuns(a, b) && reflect.DeepEqual(a.Leader, b.Leader) &&
		reflect.DeepEqual(a.Decisions, b.Decisions) && reflect.DeepEqual(a.Notes, b.Notes) && reflect.DeepEqual(a.Msg, b.Msg) &&
		reflect.DeepEqual(a.Schedules, b.Schedules)
}

// sameRuns compares what the pages show of each run that moves with the
// clock and commits nothing: its activity, with its counters left out, so
// an idle worker's seconds don't refresh every page.
func sameRuns(a, b *Snapshot) bool {
	if len(a.Lanes) != len(b.Lanes) {
		return false
	}
	for i := range a.Lanes {
		if a.Lanes[i].ID != b.Lanes[i].ID || uncounted(a.Lanes[i].Activity) != uncounted(b.Lanes[i].Activity) {
			return false
		}
	}
	return true
}

var counters = regexp.MustCompile(`[0-9]+`)

// uncounted is an activity with its numbers left out: "idle 12s, nudged 1"
// reads "idle #s, nudged #".
func uncounted(activity string) string { return counters.ReplaceAllString(activity, "#") }

// sameBeat compares what the status strip shows of two heartbeats: the
// tick's time and whether its age reads in time, late or stuck. A
// supervisor that stops writing goes late and stuck by the clock alone.
func sameBeat(a, b *supervisor.Heartbeat) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.LastTick == b.LastTick && a.Ticked == b.Ticked && tickState(a) == tickState(b)
}

// readFailed drops the handles, so the next slow refresh opens ak.db
// afresh. Collect's schema generation check lands here too, and the open
// then says which ak to use.
func (s *Server) readFailed(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return // Run is stopping
	}
	s.close()
	s.setErr(fmt.Errorf("reading ak.db: %w", err))
}

func (s *Server) open(ctx context.Context) (*store.Store, *sql.Conn, error) {
	ro, err := store.OpenReadOnly(s.cfg.DB)
	if err != nil {
		return nil, nil, err
	}
	ver, err := ro.DB.Conn(ctx)
	if err != nil {
		ro.Close()
		return nil, nil, err
	}
	s.mu.Lock()
	s.live.ro, s.live.ver = ro, ver
	s.mu.Unlock()
	return ro, ver, nil
}

// setErr records why the page can't show fresh state. The last snapshot
// stays, so the page still shows the last committed state beside the
// reason.
func (s *Server) setErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live.err == nil || s.live.err.Error() != err.Error() {
		s.live.err = err
		s.bump()
	}
}

// bump moves gen and wakes every stream. s.mu must be held.
func (s *Server) bump() {
	s.live.gen++
	if s.live.changed != nil {
		close(s.live.changed)
	}
	s.live.changed = make(chan struct{})
}

func (s *Server) snapshot() *Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live.snap
}

func (s *Server) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live.ver != nil {
		s.live.ver.Close()
	}
	if s.live.ro != nil {
		s.live.ro.Close()
	}
	s.live.ro, s.live.ver = nil, nil
}

// stream tells an open page each time what it shows changed. It writes
// the generation as a server-sent event, which dash.js reads through fetch
// so the request carries the cookie like any other. The page refetches
// when the generation differs from the one it rendered.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	ping := time.NewTicker(StreamPing)
	defer ping.Stop()
	var sent uint64
	first := true
	for {
		s.mu.Lock()
		if s.live.changed == nil {
			s.live.changed = make(chan struct{})
		}
		gen, ch := s.live.gen, s.live.changed
		s.mu.Unlock()
		if first || gen != sent {
			if _, err := fmt.Fprintf(w, "data: %d\n\n", gen); err != nil {
				return
			}
			fl.Flush()
			sent, first = gen, false
		}
		select {
		case <-r.Context().Done():
			return
		case <-ch:
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			fl.Flush()
		}
	}
}
