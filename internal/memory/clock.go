package memory

import (
	"fmt"
	"sort"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// The clocks, each counted from the last time the user confirmed a note or
// a worker used it (ReinforcedAt). An aging note is archived after
// AgingLaneDays lane-days and an unreviewed one after UnreviewedLaneDays. A
// lane-day is a UTC day on which a lane of the note's scope ran: any lane for
// a user note, one in its workspace for a workspace note, one on its repo for
// a repo note. So a note doesn't age while nobody works where it applies. A
// perishable note is archived after PerishableDays calendar days, since its
// until names a point in time. A pinned note is never archived, and it is due
// a review after PinnedReviewDays calendar days.
const (
	AgingLaneDays      = 30
	UnreviewedLaneDays = 14
	PerishableDays     = 7
	PinnedReviewDays   = 90
	day                = 86400
)

// Clock says how long notes have gone without confirmation or use, at now.
// It reads the days lanes ran on once, so a sweep over many notes costs one
// query, and it changes nothing.
type Clock struct {
	now int64
	// The sorted UTC days (Unix time / day) on which a lane ran: any lane,
	// one in each workspace, and one on each repo by its key.
	any  []int64
	ws   map[int64][]int64
	repo map[string][]int64
}

// NewClock reads the lane-days the clocks of ms need, back to the oldest
// time one of them was confirmed or used.
func NewClock(q store.Q, now int64, ms []store.Memory) (*Clock, error) {
	c := &Clock{now: now, ws: map[int64][]int64{}, repo: map[string][]int64{}}
	since, need := now, false
	for i := range ms {
		if countsLaneDays(&ms[i]) || ms[i].Status == Moving {
			since, need = min(since, ms[i].ReinforcedAt), true
		}
	}
	if !need {
		return c, nil
	}
	return c, c.load(q, since)
}

// countsLaneDays says whether m's clock runs in lane-days.
func countsLaneDays(m *store.Memory) bool {
	return m.Status == Unreviewed && m.Tier != Pinned || m.Status == Active && m.Tier == Aging
}

// load reads every run that was live between since and now. A run counts
// on each day from its start to its end. One still live counts to now, and
// one that exited without an end time to its last activity. A run with no
// start time failed to launch or is still launching, so it never counts. A lane's repo
// is the key bound to it at a verified rename, else its origin's. A lane
// with neither, from before lanes kept their origin, counts only for user
// notes and its workspace's.
func (c *Clock) load(q store.Q, since int64) error {
	rows, err := q.Query(`SELECT l.workspace_id, l.repo, l.origin_url, COALESCE(b.repo, ''), r.started_at,
		CASE WHEN r.ended_at != 0 THEN r.ended_at WHEN r.phase != 'exited' THEN ? ELSE MAX(r.started_at, r.last_activity_at) END
		FROM runs r JOIN lanes l ON l.id = r.lane_id LEFT JOIN memory_lane_repos b ON b.lane_id = l.id
		WHERE r.started_at != 0 AND r.started_at <= ? AND (r.ended_at = 0 OR r.ended_at >= ?)`, c.now, c.now, since)
	if err != nil {
		return err
	}
	type span struct {
		ws                int64
		key, origin, path string
		start, end        int64
	}
	var spans []span
	for rows.Next() {
		var s span
		if err := rows.Scan(&s.ws, &s.path, &s.origin, &s.key, &s.start, &s.end); err != nil {
			rows.Close()
			return err
		}
		spans = append(spans, s)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	keys := map[[2]string]string{} // repo keys by origin and path
	anySet, wsSet, repoSet := map[int64]bool{}, map[int64]map[int64]bool{}, map[string]map[int64]bool{}
	for _, s := range spans {
		if s.key == "" && s.origin != "" {
			k, ok := keys[[2]string{s.origin, s.path}]
			if !ok {
				if k, err = store.MemoryRepo(q, OriginKey(s.origin, s.path)); err != nil {
					return err
				}
				keys[[2]string{s.origin, s.path}] = k
			}
			s.key = k
		}
		if wsSet[s.ws] == nil {
			wsSet[s.ws] = map[int64]bool{}
		}
		if s.key != "" && repoSet[s.key] == nil {
			repoSet[s.key] = map[int64]bool{}
		}
		for d := max(s.start, since) / day; d <= min(s.end, c.now)/day; d++ {
			anySet[d], wsSet[s.ws][d] = true, true
			if s.key != "" {
				repoSet[s.key][d] = true
			}
		}
	}
	c.any = sortedDays(anySet)
	for ws, set := range wsSet {
		c.ws[ws] = sortedDays(set)
	}
	for k, set := range repoSet {
		c.repo[k] = sortedDays(set)
	}
	return nil
}

func sortedDays(set map[int64]bool) []int64 {
	out := make([]int64, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// LaneDays is how many lane-days of m's scope have passed since it was last
// confirmed or used: days after that one, up to and including today, on
// which a lane of its scope ran.
func (c *Clock) LaneDays(m *store.Memory) int {
	days := c.any
	switch m.Scope {
	case Workspace:
		days = c.ws[m.WorkspaceID]
	case Repo:
		days = c.repo[m.Repo]
	}
	from := sort.Search(len(days), func(i int) bool { return days[i] > m.ReinforcedAt/day })
	to := sort.Search(len(days), func(i int) bool { return days[i] > c.now/day })
	return max(to-from, 0)
}

// Expired says why the kernel should archive live note m now, or "".
func (c *Clock) Expired(m *store.Memory) string {
	if why := c.expired(m); why != "" {
		return byKernel + why
	}
	return ""
}

func (c *Clock) expired(m *store.Memory) string {
	switch {
	case m.Status != Active && m.Status != Unreviewed:
		return ""
	case strings.TrimSpace(m.Text) == "":
		// Saved before invisible characters were dropped, it held only those.
		return "holds no visible text"
	case HasSecret(m.Text) || HasSecret(m.Until):
		// Saved before the check knew its format. Pinned or not, it would
		// go into every brief.
		return "holds a secret (a token or private key)"
	case m.Tier == Perishable && c.now-m.ReinforcedAt >= PerishableDays*day:
		return fmt.Sprintf("perishable, not reinforced in %d days", PerishableDays)
	case !countsLaneDays(m):
		return ""
	case m.Status == Unreviewed && c.LaneDays(m) >= UnreviewedLaneDays:
		return fmt.Sprintf("unreviewed for %d lane-days", UnreviewedLaneDays)
	case m.Status == Active && c.LaneDays(m) >= AgingLaneDays:
		return fmt.Sprintf("not confirmed or used in %d lane-days", AgingLaneDays)
	}
	return ""
}

// Expired says why the kernel should archive live note m at now, or "".
func Expired(q store.Q, m *store.Memory, now int64) (string, error) {
	c, err := NewClock(q, now, []store.Memory{*m})
	if err != nil {
		return "", err
	}
	return c.Expired(m), nil
}

// Review says whether pinned note m is due the user's review at now: not
// confirmed or used in PinnedReviewDays. The kernel never archives it.
func Review(m *store.Memory, now int64) bool {
	return m.Status == Active && m.Tier == Pinned && now-m.ReinforcedAt >= PinnedReviewDays*day
}
