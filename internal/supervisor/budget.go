package supervisor

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Budget is what waits on the user in one workspace, against the caps the
// user set for it. At or over a cap, the launch pass holds the workspace's
// new work (see budgetHolds).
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

// BudgetWait starts the wait of a lane held on its workspace's attention
// budget.
const BudgetWait = "attention budget: "

// Over says which caps the workspace is at or over, with the numbers, such as
// "15/15 open PRs in workspace default", or "" when it is under every cap.
func (b Budget) Over() string {
	var over []string
	if b.MaxOpenPRs > 0 && b.OpenPRs >= b.MaxOpenPRs {
		over = append(over, fmt.Sprintf("%d/%d open PRs", b.OpenPRs, b.MaxOpenPRs))
	}
	if b.MaxWait > 0 && b.Oldest != 0 && b.Wait() >= b.MaxWait {
		over = append(over, fmt.Sprintf("oldest wait %s/%s", age(b.Wait()), age(b.MaxWait)))
	}
	if len(over) == 0 {
		return ""
	}
	return strings.Join(over, " and ") + " in workspace " + b.Workspace
}

// BudgetEpisode is a workspace over its attention budget, as the launch pass
// recorded it when the workspace went over.
type BudgetEpisode struct {
	WorkspaceID int64
	Since       int64  // when it went over
	Why         string // Budget.Over then
}

// Text is the attention_budget item's text, all kernel words.
func (e *BudgetEpisode) Text() string {
	return BudgetWait + e.Why + ". The kernel holds new dev lanes and reports there before their first run " +
		"until the workspace is under every cap."
}

// BudgetNext is what the captain does about an attention_budget item.
const BudgetNext = "tell the user new work in the workspace is held. Merge or close PRs and clear what waits on the " +
	"user, or ask the user whether to raise the cap (ak workspace set). Held lanes start by themselves once it is " +
	"under every cap, and the item clears then."

// budgetEpisodes reads each workspace's last attention budget episode from
// meta, by workspace id. An episode with no Why has ended.
func budgetEpisodes(q store.Q) (map[int64]BudgetEpisode, error) {
	keys, err := store.MetaKeys(q, store.BudgetMetaPrefix)
	if err != nil {
		return nil, err
	}
	eps := map[int64]BudgetEpisode{}
	for _, k := range keys {
		ws, err := strconv.ParseInt(strings.TrimPrefix(k, store.BudgetMetaPrefix), 10, 64)
		if err != nil {
			continue
		}
		v, ok, err := store.MetaValue(q, k)
		if err != nil {
			return nil, err
		}
		at, why, _ := strings.Cut(v, ":")
		if since, err := strconv.ParseInt(at, 10, 64); ok && err == nil {
			eps[ws] = BudgetEpisode{WorkspaceID: ws, Since: since, Why: why}
		}
	}
	return eps, nil
}

// budgetItems are the workspaces over their attention budget. The key has
// the time it went over, so going over again is news again, and a restart
// while over is not.
func budgetItems(q store.Q) ([]AttentionItem, error) {
	eps, err := budgetEpisodes(q)
	if err != nil {
		return nil, err
	}
	var items []AttentionItem
	for _, e := range eps {
		if e.Why != "" {
			items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%d:%d", AttnBudget, e.WorkspaceID, e.Since),
				Kind: AttnBudget, Budget: &e})
		}
	}
	slices.SortFunc(items, func(a, b AttentionItem) int { return int(a.Budget.WorkspaceID - b.Budget.WorkspaceID) })
	return items, nil
}

// overBudget says what is over in each workspace at or over a cap (see
// Budget.Over), by workspace id. With no cap set it reads no budget.
func overBudget(s *store.Store, now, busyStale int64) (map[int64]string, error) {
	all, err := store.ListWorkspaces(s.DB)
	if err != nil {
		return nil, err
	}
	over := map[int64]string{}
	if !slices.ContainsFunc(all, func(w store.Workspace) bool { return w.MaxOpenPRs > 0 || w.MaxWait > 0 }) {
		return over, nil
	}
	items, _, err := Attention(s, now, busyStale)
	if err != nil {
		return nil, err
	}
	bs, err := Budgets(s.DB, items, AnyWorkspace, now)
	if err != nil {
		return nil, err
	}
	for _, b := range bs {
		if why := b.Over(); why != "" {
			over[b.WorkspaceID] = why
		}
	}
	return over, nil
}

// budgetHolds returns why new work waits in each workspace at or over a
// cap. It keeps each workspace's episode in meta, so the attention_budget
// item outlives a restart: one starts when the workspace goes over and ends
// once it is under every cap or its caps are gone. While it is open, its
// text follows what is over now. An ended episode keeps its
// time, so the next one starts at least a second later and is a new item.
func (sv *Supervisor) budgetHolds() (map[int64]string, error) {
	q := sv.S.DB
	over, err := overBudget(sv.S, sv.now(), sv.cfg.BusyStale)
	if err != nil {
		return nil, err
	}
	eps, err := budgetEpisodes(q)
	if err != nil {
		return nil, err
	}
	for ws, e := range eps {
		if e.Why != "" && over[ws] == "" {
			if err := store.SetMeta(q, store.BudgetMeta(ws), fmt.Sprintf("%d:", e.Since)); err != nil {
				return nil, err
			}
		}
	}
	holds := map[int64]string{}
	for ws, why := range over {
		holds[ws] = BudgetWait + why
		e, ok := eps[ws]
		if e.Why == why {
			continue
		}
		// An open episode keeps its time, and so its item's key, while what
		// is over changes.
		since := e.Since
		if e.Why == "" {
			since = sv.now()
			if ok {
				since = max(since, e.Since+1)
			}
			sv.logf("workspace %d is over its attention budget: %s", ws, why)
		}
		if err := store.SetMeta(q, store.BudgetMeta(ws), fmt.Sprintf("%d:%s", since, why)); err != nil {
			return nil, err
		}
	}
	return holds, nil
}

// BudgetHold is why queued lane l waits on its workspace's attention budget,
// or "" when it doesn't: it isn't new work, it already ran, or the
// workspace is under every cap. It reads what the launch pass reads, for a
// caller with no supervisor. The factory is the only app outside tests, so
// its profile says whether l is new work.
func BudgetHold(s *store.Store, l *store.Lane, now, busyStale int64) (string, error) {
	if l.State != string(lane.Queued) || l.CurrentRunID != 0 || !(&factory{}).Profile(l).Intake {
		return "", nil
	}
	over, err := overBudget(s, now, busyStale)
	if err != nil || over[l.WorkspaceID] == "" {
		return "", err
	}
	return BudgetWait + over[l.WorkspaceID], nil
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
