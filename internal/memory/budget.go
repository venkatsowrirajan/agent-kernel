package memory

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Budgets are bytes of notes per scope, measured by Size. A repo's
// unreviewed notes have their own budget, so workers can't crowd out what
// the user approved. Only unreviewed notes are ever archived for a budget:
// over the user or repo budget, the notes stay and the captain gets an
// attention item proposing merges (Overages).
type Budgets struct {
	User       int
	Repo       int
	Unreviewed int
	// Workspace and WorkspaceUnreviewed are a workspace's, which nothing
	// sets but these defaults.
	Workspace           int
	WorkspaceUnreviewed int
}

// DefaultBudgets apply when nothing sets a budget. The user's, workspace's
// and repo's are all in a brief, so their maximums bound MaxSection.
var DefaultBudgets = Budgets{User: 6000, Repo: 12000, Unreviewed: 16000, Workspace: 4000, WorkspaceUnreviewed: 2000}

// MinBudget and the maximums bound a budget set in the environment or a
// repo's settings. MinBudget is MaxText: one note's text.
const (
	MinBudget           = MaxText
	MaxUserBudget       = 10000
	MaxRepoBudget       = 20000
	MaxUnreviewedBudget = 20000
)

// The environment variables that set the kernel-wide budgets.
const (
	EnvUserBudget       = "AK_MEMORY_USER_BUDGET"
	EnvRepoBudget       = "AK_MEMORY_REPO_BUDGET"
	EnvUnreviewedBudget = "AK_MEMORY_UNREVIEWED_BUDGET"
)

// EnvBudgets is DefaultBudgets with the environment's budgets applied. A
// value that isn't a whole number is ignored; one outside the bounds is
// clamped to them.
func EnvBudgets() Budgets {
	b := DefaultBudgets
	b.User = envBudget(EnvUserBudget, b.User, MaxUserBudget)
	b.Repo = envBudget(EnvRepoBudget, b.Repo, MaxRepoBudget)
	b.Unreviewed = envBudget(EnvUnreviewedBudget, b.Unreviewed, MaxUnreviewedBudget)
	return b
}

func envBudget(name string, def, most int) int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name)))
	if err != nil || n <= 0 {
		return def
	}
	return min(max(n, MinBudget), most)
}

// CheckRepoBudget refuses a repo setting outside the bounds; 0 restores
// the default.
func CheckRepoBudget(name string, n, most int) error {
	if n != 0 && (n < MinBudget || n > most) {
		return fmt.Errorf("%s must be from %d to %d bytes (0 restores the default)", name, MinBudget, most)
	}
	return nil
}

// Of is the budget of a scope's notes in status.
func (b Budgets) Of(scope, status string) int {
	switch {
	case scope == User && status == Unreviewed:
		// Only stow notes: the unreviewed budget, as a repo's.
		return b.Unreviewed
	case scope == User:
		return b.User
	case scope == Workspace && status == Unreviewed:
		return b.WorkspaceUnreviewed
	case scope == Workspace:
		return b.Workspace
	case status == Unreviewed:
		return b.Unreviewed
	}
	return b.Repo
}

// BudgetsFor is the budgets of a repo's notes: EnvBudgets, with the repo's
// own settings (repo_checks memory_budget and memory_unreviewed_budget) in
// place of the environment's. Registered checkouts of one repo share its
// notes, so when they disagree the largest setting wins. An empty repo gets
// EnvBudgets.
func BudgetsFor(q store.Q, repo string) (Budgets, error) {
	b := EnvBudgets()
	if repo == "" {
		return b, nil
	}
	rs, err := store.ListRepos(q)
	if err != nil {
		return b, err
	}
	var own Budgets
	for i := range rs {
		r := &rs[i]
		if r.Origin == "" {
			continue
		}
		key, err := store.MemoryRepo(q, OriginKey(r.Origin, r.Path))
		if err != nil {
			return b, err
		}
		if key != repo {
			continue
		}
		rc, err := devlane.ParseRepoConfig(r)
		if err != nil {
			continue // a bad entry is reported where its settings are read
		}
		own.Repo = max(own.Repo, min(rc.MemoryBudget, MaxRepoBudget))
		own.Unreviewed = max(own.Unreviewed, min(rc.MemoryUnreviewedBudget, MaxUnreviewedBudget))
	}
	if own.Repo >= MinBudget {
		b.Repo = own.Repo
	}
	if own.Unreviewed >= MinBudget {
		b.Unreviewed = own.Unreviewed
	}
	return b, nil
}

// budgetOf is the budget of a scope's notes in status.
func budgetOf(q store.Q, k key, status string) (int, error) {
	repo := k.repo
	if k.scope != Repo {
		repo = ""
	}
	b, err := BudgetsFor(q, repo)
	return b.Of(k.scope, status), err
}

// Overage is a scope whose confirmed notes are over its budget. The kernel
// keeps them all and asks the captain to propose merges.
type Overage struct {
	Scope, Repo string
	// WorkspaceID and Workspace (its name) are set for a workspace's notes.
	WorkspaceID  int64
	Workspace    string
	Size, Budget int
	// IDs are the scope's live confirmed notes, in Order, and Summaries
	// their one-line summaries.
	IDs       []int64
	Summaries []string
	// Compact says compaction is on for the scope (CompactOn), so merges and
	// shortenings that keep every fact need no user step. Locked are the
	// notes it may not change (Locked), which only the user can.
	Compact bool
	Locked  []int64
}

// List names each of the scope's notes by id with its one-line summary, so
// the user can choose which to merge or drop without looking one up.
func (o Overage) List() string {
	s := make([]string, len(o.IDs))
	for i, id := range o.IDs {
		s[i] = fmt.Sprintf("#%d", id)
		if i < len(o.Summaries) {
			s[i] += ` "` + o.Summaries[i] + `"`
		}
	}
	return strings.Join(s, "; ")
}

// Compactable says compaction is on for the scope and some of its notes
// aren't Locked, so it can bring the scope in with no user step.
func (o Overage) Compactable() bool { return o.Compact && len(o.Locked) < len(o.IDs) }

// Over is how many bytes the scope is over its budget.
func (o Overage) Over() int { return o.Size - o.Budget }

// Name is the scope as the user knows it.
func (o Overage) Name() string {
	if o.Scope == Workspace {
		return "memory for workspace " + o.Workspace
	}
	return scopeName(o.Scope, o.Repo)
}

// overage measures a scope's confirmed notes against its budget, or nil
// when they fit. Notes whose time is up don't count: the next Curate
// archives them.
func overage(q store.Q, now int64, k key) (*Overage, error) {
	ms, err := store.ListMemory(q, k.filter(Active))
	if err != nil {
		return nil, err
	}
	clock, err := NewClock(q, now, ms)
	if err != nil {
		return nil, err
	}
	var keep []store.Memory
	for i := range ms {
		Clean(&ms[i])
		if clock.Expired(&ms[i]) == "" {
			keep = append(keep, ms[i])
		}
	}
	budget, err := budgetOf(q, k, Active)
	if err != nil {
		return nil, err
	}
	n := Size(keep)
	if n <= budget {
		return nil, nil
	}
	Order(keep)
	o := &Overage{Scope: k.scope, Repo: k.repo, WorkspaceID: k.ws, Size: n, Budget: budget}
	if k.scope == Workspace {
		w, err := store.GetWorkspace(q, k.ws)
		if err != nil {
			return nil, err
		}
		o.Workspace = w.Name
	}
	if o.Compact, err = CompactOn(q, k); err != nil {
		return nil, err
	}
	for _, m := range keep {
		o.IDs = append(o.IDs, m.ID)
		o.Summaries = append(o.Summaries, Summary(m.Text))
		if o.Compact && Locked(&m) != "" {
			o.Locked = append(o.Locked, m.ID)
		}
	}
	return o, nil
}

// Overages lists every scope whose confirmed notes are over its budget, the
// user's first, then workspaces by id, then repos by key. It only reads.
func Overages(q store.Q, now int64) ([]Overage, error) {
	ms, err := store.ListMemory(q, store.MemoryFilter{Statuses: []string{Active}})
	if err != nil {
		return nil, err
	}
	user, scopes := false, map[key]bool{}
	for i := range ms {
		if ms[i].Scope == User {
			user = true
		} else {
			scopes[keyOf(&ms[i])] = true
		}
	}
	keys := sortedKeys(scopes)
	if user {
		keys = append([]key{{scope: User}}, keys...)
	}
	var out []Overage
	for _, k := range keys {
		o, err := overage(q, now, k)
		if err != nil {
			return nil, err
		}
		if o != nil {
			out = append(out, *o)
		}
	}
	return out, nil
}
