package memory

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Tests is the category a worker gives a note about a test flake or a test
// gotcha, such as how to run the tests. That kind of fact belongs in the
// repo's docs, so once the user confirms it, it waits as Moving for a docs
// lane instead of joining the repo's briefs and budget.
const Tests = "test"

// CheckCategory refuses a category other than "" or Tests.
func CheckCategory(c string) (string, error) {
	c = strings.TrimSpace(c)
	if c != "" && c != Tests {
		return "", refuse("category must be %s or left out, not %q", Tests, c)
	}
	return c, nil
}

// When a repo's notes pending a docs move are due a docs lane: once there are
// MoveBatch of them no lane has taken, or the oldest was confirmed
// MoveLaneDays lane-days ago.
const (
	MoveBatch    = 5
	MoveLaneDays = 3
)

// Moves is a repo's notes pending a docs move that no live lane has taken,
// due one docs lane.
type Moves struct {
	Repo string
	// IDs are the notes, oldest first, and Summaries their one-line
	// summaries.
	IDs       []int64
	Summaries []string
	// Ended names the lanes that took any of them and ended without moving
	// them, sorted and comma-separated, "" for none.
	Ended string
}

// List names each note by id with its one-line summary.
func (m Moves) List() string { return listNotes(m.IDs, m.Summaries) }

func listNotes(ids []int64, sums []string) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = fmt.Sprintf("#%d", id)
		if i < len(sums) {
			s[i] += ` "` + sums[i] + `"`
		}
	}
	return strings.Join(s, "; ")
}

// PendingMoves lists, by repo key, the repos whose notes pending a docs move
// are due a docs lane. It only reads.
func PendingMoves(q store.Q, now int64) ([]Moves, error) {
	ms, err := store.ListMemory(q, store.MemoryFilter{Scope: Repo, Statuses: []string{Moving}})
	if err != nil {
		return nil, err
	}
	by := map[string][]store.Memory{}
	for _, m := range ms {
		taken, err := taken(q, &m, "")
		if err != nil {
			return nil, err
		}
		if !taken {
			// The clock runs from the user's confirmation.
			m.ReinforcedAt = m.ConfirmedAt
			by[m.Repo] = append(by[m.Repo], m)
		}
	}
	var out []Moves
	for repo, ms := range by {
		clock, err := NewClock(q, now, ms)
		if err != nil {
			return nil, err
		}
		sort.Slice(ms, func(i, j int) bool { return ms[i].ID < ms[j].ID })
		due := len(ms) >= MoveBatch
		for i := range ms {
			due = due || clock.LaneDays(&ms[i]) >= MoveLaneDays
		}
		if !due {
			continue
		}
		mv := Moves{Repo: repo}
		var ended []string
		for _, m := range ms {
			mv.IDs = append(mv.IDs, m.ID)
			mv.Summaries = append(mv.Summaries, Summary(m.Text))
			if m.MoveLane != "" && !slices.Contains(ended, m.MoveLane) {
				ended = append(ended, m.MoveLane)
			}
		}
		slices.Sort(ended)
		mv.Ended = strings.Join(ended, ",")
		out = append(out, mv)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Repo < out[j].Repo })
	return out, nil
}

// taken says whether a lane other than except has taken moving note m and
// may still move it. A lane gives its notes back once it fails, is
// cancelled, is closed (discarded or cleaned up) without its PR merging,
// ends without a PR, or its PR closes without merging. A lane whose PR
// merged has archived them already.
func taken(q store.Q, m *store.Memory, except string) (bool, error) {
	if m.MoveLane == "" || m.MoveLane == except {
		return false, nil
	}
	l, err := store.GetLane(q, m.MoveLane)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch lane.State(l.State) {
	case lane.Failed, lane.Cancelled, lane.Closed:
		return false, nil
	case lane.Done:
		return l.PRURL != "" && l.FollowEnd != "closed", nil
	}
	return true, nil
}

// Holding lists the notes pending a docs move that lane laneID took.
func Holding(q store.Q, laneID string) ([]int64, error) {
	ms, err := store.ListMemory(q, store.MemoryFilter{Scope: Repo, Statuses: []string{Moving}})
	var ids []int64
	for _, m := range ms {
		if m.MoveLane == laneID {
			ids = append(ids, m.ID)
		}
	}
	return ids, err
}

// TakeMoves records that lane laneID, on repo key repo, moves these notes
// into the repo's docs, so when its PR merges, Moved archives them. It
// refuses as CheckMoves does and then changes nothing.
func TakeMoves(q store.Q, laneID, repo string, ids []int64) error {
	ms, err := movable(q, laneID, repo, ids)
	if err != nil {
		return err
	}
	for i := range ms {
		ms[i].MoveLane = laneID
		if err := store.SaveMemory(q, &ms[i]); err != nil {
			return err
		}
	}
	return nil
}

// CheckMoves refuses notes lane laneID, on repo key repo, can't take: each
// must be pending a docs move on that repo, and not taken by another live
// lane.
func CheckMoves(q store.Q, laneID, repo string, ids []int64) error {
	_, err := movable(q, laneID, repo, ids)
	return err
}

// movable returns the notes CheckMoves checks, or none and why not.
func movable(q store.Q, laneID, repo string, ids []int64) ([]store.Memory, error) {
	ids, err := canonicalIDs(q, ids)
	if err != nil {
		return nil, err
	}
	var out []store.Memory
	for _, id := range uniq(ids) {
		m, err := store.GetMemory(q, id)
		if errors.Is(err, store.ErrNotFound) {
			return nil, refuse("there is no note #%d", id)
		}
		if err != nil {
			return nil, err
		}
		if m.Status != Moving || m.Scope != Repo || m.Repo != repo {
			return nil, refuse("note #%d isn't pending a docs move on %s, so this lane can't move it", id, repo)
		}
		if t, err := taken(q, m, laneID); err != nil {
			return nil, err
		} else if t {
			return nil, refuse("lane %s already moves note #%d", m.MoveLane, id)
		}
		out = append(out, *m)
	}
	return out, nil
}

// movedReason is why Moved archives a note.
const movedReason = byKernel + "moved to docs by lane %s, whose PR merged"

// Moved archives the notes pending a docs move that lane laneID took, since
// its PR merged and the repo's docs now hold them. It is idempotent.
func Moved(q store.Q, now int64, laneID string) ([]store.Memory, error) {
	ms, err := store.ListMemory(q, store.MemoryFilter{Scope: Repo, Statuses: []string{Moving}})
	if err != nil {
		return nil, err
	}
	var out []store.Memory
	for i := range ms {
		if m := &ms[i]; m.MoveLane == laneID {
			if err := archive(q, now, m, fmt.Sprintf(movedReason, laneID), 0); err != nil {
				return nil, err
			}
			out = append(out, *m)
		}
	}
	return out, nil
}
