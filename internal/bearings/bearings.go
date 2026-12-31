// Package bearings projects the kernel's stored state for chat, the CLI and
// dashboards. A snapshot never probes processes, runs commands or reads a forge.
package bearings

import (
	"errors"
	"fmt"
	"sort"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

const Lookback = 24 * 60 * 60

type Options struct {
	Now   int64
	Since *int64 // nil selects the last 24 hours
	Repo  string
	// Workspace keeps only lanes in that workspace, as
	// supervisor.InWorkspace reads it. nil keeps every workspace's.
	Workspace *int64
}

type Report struct {
	Now            int64        `json:"now"`
	Since          int64        `json:"since"`
	YourCall       []Item       `json:"your_call"`
	RecentlyLanded []Item       `json:"recently_landed"`
	Underway       []Item       `json:"underway"`
	Next           []Item       `json:"next"`
	Todos          []store.Todo `json:"todos,omitempty"`
	Captain        *Captain     `json:"captain_session,omitempty"`
	// Heartbeat is the recorded leader's last finished tick, nil when it
	// recorded none (a supervisor built before heartbeats). It is stored
	// state: a stopped supervisor's heartbeat just keeps aging.
	Heartbeat *supervisor.Heartbeat `json:"supervisor_heartbeat,omitempty"`
}

type Item struct {
	Lane string `json:"lane"`
	Repo string `json:"repo"`
	// Workspace names the workspace a workspace note or memory_budget item
	// is about. Its Repo is "".
	Workspace      string   `json:"workspace,omitempty"`
	Title          string   `json:"title"`
	PRURL          string   `json:"pr_url,omitempty"`
	RepoURL        string   `json:"repo_url,omitempty"`
	Kind           string   `json:"kind"`
	State          string   `json:"state,omitempty"`
	Text           string   `json:"text"`
	At             int64    `json:"at,omitempty"`
	RunAgeSeconds  *int64   `json:"run_age_seconds,omitempty"`
	PR             *PRRead  `json:"pr,omitempty"`
	Options        []string `json:"options,omitempty"`
	Recommendation string   `json:"recommendation,omitempty"`
	WorkerWords    bool     `json:"worker_words,omitempty"`
	WorkerAdvice   bool     `json:"worker_advice,omitempty"`
	Decision       int64    `json:"decision,omitempty"`
	Event          int64    `json:"event,omitempty"`
	Note           int64    `json:"note,omitempty"`
	DuplicateOf    []int64  `json:"duplicate_of,omitempty"`
	Blocker        string   `json:"blocker,omitempty"`
	BlockerLane    string   `json:"blocker_lane,omitempty"`
	// Verdict is the typed verdict a PR report lane's report ended in.
	Verdict *Verdict `json:"verdict,omitempty"`
}

type PRRead struct {
	State      string `json:"state"`
	Head       string `json:"head,omitempty"`
	CI         string `json:"ci"`
	Review     string `json:"review"`
	ReadAt     int64  `json:"read_at"`
	AgeSeconds *int64 `json:"age_seconds,omitempty"`
	LastError  string `json:"last_error,omitempty"`
	// Verdict is the newest typed review verdict on the PR's head as read.
	// It is advice for the user: the kernel never merges.
	Verdict *Verdict `json:"verdict,omitempty"`
	// NoVerdict says a review ran on the PR's head and recorded no typed
	// verdict, which holds the merge, or is "" when that isn't so.
	NoVerdict string `json:"no_verdict,omitempty"`
	// MergedCheck is the latest merged-tree check of the PR's head as read,
	// run after its base branch moved past the one its review saw.
	MergedCheck *MergedCheck `json:"merged_check,omitempty"`
}

// MergedCheck is a stored merged-tree check: Head merged onto Base, the tip
// of Branch, and how the repo's checks went there. Status is running,
// passed, failed, conflict or error.
type MergedCheck struct {
	Status string `json:"status"`
	Head   string `json:"head"`
	Branch string `json:"branch"`
	Base   string `json:"base"`
	Log    string `json:"log"`
	Text   string `json:"text"`
	At     int64  `json:"at,omitempty"`
}

// Verdict is a stored typed review verdict. Clean is an approve with no
// blocking, should_fix or ask_user finding.
type Verdict struct {
	Lane      string `json:"lane"`
	Head      string `json:"head"`
	Verdict   string `json:"verdict"`
	Risk      string `json:"risk"`
	Clean     bool   `json:"clean"`
	Blocking  int    `json:"blocking"`
	ShouldFix int    `json:"should_fix"`
	AskUser   int    `json:"ask_user"`
	Nit       int    `json:"nit"`
}

func verdictOf(v *store.StoredPRVerdict) *Verdict {
	if v == nil {
		return nil
	}
	p := &v.Verdict
	return &Verdict{Lane: v.Lane, Head: v.Head, Verdict: p.Verdict, Risk: p.RiskLevel(), Clean: p.Clean(),
		Blocking: p.Count("blocking"), ShouldFix: p.Count("should_fix"), AskUser: p.Count("ask_user"), Nit: p.Count("nit")}
}

// Snapshot captures all four sections and open todos in one short read transaction. Options
// carry the clock, so the same stored state and options give identical JSON.
// It deliberately keeps no last-seen mark and is reusable by ak dash.
func Snapshot(s *store.Store, o Options) (*Report, error) {
	since := o.Now - Lookback
	if o.Since != nil {
		since = *o.Since
	}
	if since > o.Now {
		return nil, fmt.Errorf("bearings: since is in the future")
	}
	b := &Report{Now: o.Now, Since: since, YourCall: []Item{}, RecentlyLanded: []Item{},
		Underway: []Item{}, Next: []Item{}}
	err := s.Read(func(q store.Q) error {
		repoPaths := map[string]bool{}
		// scope is the workspace notes a repo filter keeps: those of the
		// workspaces the repo is homed in or its lanes run in.
		scope := memoryScope{names: map[int64]string{}, keep: map[int64]bool{}, ws: o.Workspace}
		wss, err := store.ListWorkspaces(q)
		if err != nil {
			return err
		}
		for _, w := range wss {
			scope.names[w.ID] = w.Name
		}
		if o.Repo != "" {
			repos, err := store.ListRepos(q)
			if err != nil {
				return err
			}
			for _, r := range repos {
				if o.Repo == r.Name || o.Repo == r.Path {
					o.Repo = repoKey(&store.Lane{Repo: r.Path, OriginURL: r.Origin})
					break
				}
			}
			for _, r := range repos {
				if repoKey(&store.Lane{Repo: r.Path, OriginURL: r.Origin}) == o.Repo {
					repoPaths[r.Path] = true
					scope.keep[r.WorkspaceID] = true
				}
			}
		}
		views, err := supervisor.ReadStatus(q, o.Now, supervisor.DefaultBusyStale)
		if err != nil {
			return err
		}
		byID := map[string]*store.Lane{}
		selected := make([]supervisor.LaneView, 0, len(views))
		ready := map[string]bool{}
		todoRepo := o.Repo
		for i := range views {
			v := &views[i]
			l := &v.Lane
			if o.Repo != "" && o.Repo != l.Repo && o.Repo != repoKey(l) && !repoPaths[l.Repo] {
				continue
			}
			if o.Workspace != nil && !supervisor.InWorkspace(l, *o.Workspace) {
				continue
			}
			if o.Repo != "" && o.Repo == l.Repo {
				todoRepo = repoKey(l)
			}
			byID[l.ID] = l
			scope.keep[l.WorkspaceID] = true
			selected = append(selected, *v)
			if ready[l.ID], err = projectLane(q, b, v, views); err != nil {
				return err
			}
		}
		if err := projectCalls(q, b, selected, ready, o.Repo, scope); err != nil {
			return err
		}
		if err := projectMemory(q, b, byID, o.Repo, scope); err != nil {
			return err
		}
		if err := projectLanded(q, b, byID); err != nil {
			return err
		}
		if err := projectSchedules(q, b, o, repoPaths); err != nil {
			return err
		}
		todoWorkspace := supervisor.AnyWorkspace
		if o.Workspace != nil {
			todoWorkspace = *o.Workspace
		}
		b.Todos, err = store.ListTodos(q, todoRepo, todoWorkspace, false)
		if err != nil {
			return err
		}
		if b.Captain, err = LatestCaptain(q); err != nil {
			return err
		}
		if b.Heartbeat, err = supervisor.ReadHeartbeat(q, o.Now); err != nil {
			return err
		}
		leader, err := store.CurrentLeader(q)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil
		case err != nil:
			return err
		case !leader.Kinds || !leader.Verify || !leader.Judge || !leader.Follow || !leader.Accounts || !leader.Skills:
			b.Next = append(b.Next, Item{Kind: "warning", Title: "Older supervisor build",
				Text: "The recorded supervisor predates current kernel features; restart it to use this build."})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("bearings: %w", err)
	}
	sort.SliceStable(b.YourCall, func(i, j int) bool {
		a, z := b.YourCall[i], b.YourCall[j]
		if callOrder(a.Kind) != callOrder(z.Kind) {
			return callOrder(a.Kind) < callOrder(z.Kind)
		}
		if (a.Kind == "memory" || a.Kind == supervisor.AttnMemory || a.Kind == supervisor.AttnMoves) && a.Repo != z.Repo {
			return a.Repo < z.Repo
		}
		if a.Lane != z.Lane {
			return a.Lane < z.Lane
		}
		return a.At < z.At
	})
	sort.Slice(b.RecentlyLanded, func(i, j int) bool {
		a, z := b.RecentlyLanded[i], b.RecentlyLanded[j]
		if a.At != z.At {
			return a.At > z.At
		}
		return a.Lane < z.Lane
	})
	return b, nil
}

// projectSchedules adds each active and paused schedule to Next, with its
// next run in the schedule's own zone. Removed and done ones stay out.
func projectSchedules(q store.Q, b *Report, o Options, repoPaths map[string]bool) error {
	ss, err := store.ListSchedules(q)
	if err != nil {
		return err
	}
	if len(ss) == 0 {
		return nil
	}
	repos, err := store.ListRepos(q)
	if err != nil {
		return err
	}
	origins := map[string]string{}
	for _, r := range repos {
		origins[r.Path] = r.Origin
	}
	for _, s := range ss {
		key := repoKey(&store.Lane{Repo: s.Repo, OriginURL: origins[s.Repo]})
		if !s.Live() || o.Repo != "" && o.Repo != s.Repo && o.Repo != key && !repoPaths[s.Repo] ||
			o.Workspace != nil && *o.Workspace != supervisor.AnyWorkspace && s.WorkspaceID != *o.Workspace {
			continue
		}
		it := Item{Kind: "schedule", Repo: key, RepoURL: repoURL(key), Title: s.Name, State: s.State,
			Text: fmt.Sprintf("schedule %d, %s", s.ID, s.Spec)}
		if it.Title == "" {
			it.Title = fmt.Sprintf("schedule %d", s.ID)
		}
		if s.State == store.ScheduleActive {
			it.Text += ", " + s.Upcoming()
		}
		b.Next = append(b.Next, it)
	}
	return nil
}

func callOrder(kind string) int {
	order := []string{"question", "failed", "blocked", "stale", "dead", "merge_ready", "memory", supervisor.AttnMemory,
		supervisor.AttnMoves, "report"}
	for i, k := range order {
		if kind == k {
			return i
		}
	}
	return len(order)
}

func projectLane(q store.Q, b *Report, v *supervisor.LaneView, views []supervisor.LaneView) (bool, error) {
	l := &v.Lane
	it := baseItem(l)
	var ready bool
	var err error
	if it.PR, ready, err = prRead(q, l, b.Now); err != nil {
		return false, err
	}
	ready = ready && supervisor.MergeAdvisable(l)
	r := v.Run
	if r != nil {
		age := max(int64(0), b.Now-r.StartedAt)
		it.RunAgeSeconds = &age
	}
	it.At, it.Text = l.UpdatedAt, l.State
	switch lane.State(l.State) {
	case lane.Running:
		it.Text = v.Activity
		if it.Text == "" {
			it.Text = "running; no current activity recorded"
		}
		it.WorkerWords = r != nil && r.WaitReason != "" && r.WaitUntil > b.Now
	case lane.Verifying:
		it.Text = v.Activity
		n := it
		n.Kind = "queued"
		switch l.VerifyStep {
		case supervisor.StepReview:
			if l.ReviewLane != "" {
				n.Blocker, n.BlockerLane = "lane", l.ReviewLane
				b.Next = append(b.Next, n)
			}
		case supervisor.StepJudge:
			n.Blocker = "judge"
			if n.BlockerLane, err = reviewJudge(l, views); err != nil {
				return false, err
			}
			if n.BlockerLane != "" {
				n.Blocker = "lane"
				n.Text = "waiting on judge lane " + n.BlockerLane + " about lane " + l.ReviewLane + "'s review"
			}
			b.Next = append(b.Next, n)
		}
	case lane.Queued:
		it.Blocker, it.Text, err = queuedBlocker(q, l, b.Now)
		if err != nil {
			return false, err
		}
		it.WorkerWords = it.Blocker == "process"
		n := it
		n.Kind = "queued"
		b.Next = append(b.Next, n)
	case lane.Following:
		it.Text = "following the PR for reviews, CI and merge"
	}
	if l.State == "running" || l.State == "verifying" || l.State == "queued" || l.State == "following" {
		it.Kind = "underway"
		b.Underway = append(b.Underway, it)
		if warning := harnessWarning(r); warning != "" {
			n := baseItem(l)
			n.Kind, n.Text = "warning", warning
			b.Next = append(b.Next, n)
		}
	}
	if l.ReviewOf != "" || l.JudgeOf != "" {
		return false, nil
	}
	if ready {
		n := it
		n.Kind, n.Text = "merge_ready", "PR ready to merge at the last forge read"
		n.Options = []string{"merge", "wait"}
		n.Recommendation = "Review the cached read's age and confirm the exact head before deciding to merge."
		// Merge advice needs a clean typed PR review of the exact head, as on
		// the dashboard's merge card.
		hold, err := supervisor.ReviewHold(q, l, b.Now)
		if err != nil {
			return false, err
		}
		if hold != "" {
			n.Text = hold + " at the last forge read"
			n.Options = []string{"review the PR's head", "wait"}
			n.Recommendation = "Get a clean PR review of this exact head before deciding to merge."
		}
		b.YourCall = append(b.YourCall, n)
	}
	// Cancellation is the user's own action, so it is not an attention-feed
	// notification. The full snapshot still includes work they can restart.
	if lane.State(l.State) == lane.Cancelled {
		it.Kind, it.Text = "cancelled", "cancelled; the work was kept"
		it.Options = []string{"retry_lane", "leave cancelled"}
		it.Recommendation = "Retry only if you want to restart this cancelled work."
		b.YourCall = append(b.YourCall, it)
	}
	return ready, nil
}
