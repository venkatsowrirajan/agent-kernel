package supervisor

import (
	"fmt"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Budget is what waits on the user in one workspace, against the caps the
// user set for it. It counts and reads only: nothing holds work on it yet.
type Budget struct {
	WorkspaceID int64
	Workspace   string // its name
	Questions   int    // open questions, a worker's or the kernel's
	Blocking    int    // items blocking a lane, questions included
	Ready       int    // items ready for the user
	OpenPRs     int    // PRs not merged or closed, of lanes that are done or follow them
	// Oldest is when the oldest blocking or ready item started waiting, 0
	// with none.
	Oldest int64
	Now    int64
	// MaxOpenPRs and MaxWait (seconds) are the workspace's caps, 0 for none.
	MaxOpenPRs int
	MaxWait    int64
}

// Wait is how long the oldest blocking or ready item has waited, in seconds.
func (b Budget) Wait() int64 {
	if b.Oldest == 0 {
		return 0
	}
	return max(0, b.Now-b.Oldest)
}

// Line says the budget in kernel words, with n/cap where a cap is set:
// "attention budget, workspace default: 1 question, 2 blocking, 3 ready, 4/15
// open PRs, oldest wait 5h/24h".
func (b Budget) Line() string {
	prs := fmt.Sprint(b.OpenPRs)
	if b.MaxOpenPRs > 0 {
		prs += fmt.Sprintf("/%d", b.MaxOpenPRs)
	}
	wait := "none"
	if b.Oldest != 0 {
		wait = age(b.Wait())
	}
	if b.MaxWait > 0 {
		wait += "/" + age(b.MaxWait)
	}
	return fmt.Sprintf("attention budget, workspace %s: %s, %d blocking, %d ready, %s open PRs, oldest wait %s",
		b.Workspace, plural(b.Questions, "question"), b.Blocking, b.Ready, prs, wait)
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// age writes seconds as 3h12m, 45m, 30s or 0s.
func age(sec int64) string {
	d := time.Duration(sec) * time.Second
	if d >= time.Minute {
		d = d.Round(time.Minute)
	}
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// budgetNews are Ready items that only report what happened. They neither count
// as ready nor age the budget.
var budgetNews = map[string]bool{AttnMerged: true, AttnPRClosed: true, AttnCleanupRefused: true}

// Budgets is the budget of workspace ws, or of every workspace not removed
// for AnyWorkspace, from ranked attention items (each item's Since set, as
// AttentionFrom does) and the open PRs on record. Items count toward their
// own workspace (AttentionItem.Workspace), whatever scope listed them.
// Housekeeping never counts, and a review item yields to its lane's
// merge_ready item, as on the dashboard.
func Budgets(q store.Q, items []AttentionItem, ws, now int64) ([]Budget, error) {
	all, err := store.ListWorkspaces(q)
	if err != nil {
		return nil, err
	}
	prs, err := store.OpenPRCounts(q)
	if err != nil {
		return nil, err
	}
	var out []Budget
	at := map[int64]int{}
	for _, w := range all {
		if w.Status == "removed" || ws != AnyWorkspace && w.ID != ws {
			continue
		}
		at[w.ID] = len(out)
		out = append(out, Budget{WorkspaceID: w.ID, Workspace: w.Name, OpenPRs: prs[w.ID], Now: now,
			MaxOpenPRs: w.MaxOpenPRs, MaxWait: w.MaxWait})
	}
	merging := map[string]bool{}
	for _, it := range items {
		if it.Kind == AttnMergeReady && it.Lane != nil {
			merging[it.Lane.ID] = true
		}
	}
	for _, it := range items {
		i, ok := at[it.Workspace()]
		if !ok || budgetNews[it.Kind] || it.Kind == AttnReview && it.Lane != nil && merging[it.Lane.ID] {
			continue
		}
		b := &out[i]
		switch GroupOf(it) {
		case GroupBlocking:
			b.Blocking++
		case GroupReady:
			b.Ready++
		default:
			continue
		}
		if it.Kind == AttnQuestion {
			b.Questions++
		}
		if it.Since != 0 && (b.Oldest == 0 || it.Since < b.Oldest) {
			b.Oldest = it.Since
		}
	}
	return out, nil
}
