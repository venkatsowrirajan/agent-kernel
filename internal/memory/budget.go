package memory

import (
	"fmt"
	"os"
	"sort"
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
}

// DefaultBudgets apply when nothing sets a budget. The user's and repo's
// are both in every brief, so their maximums bound MaxSection.
var DefaultBudgets = Budgets{User: 6000, Repo: 12000, Unreviewed: 4000}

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
	case scope == User:
		return b.User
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
func budgetOf(q store.Q, scope, repo, status string) (int, error) {
	if scope == User {
		repo = ""
	}
	b, err := BudgetsFor(q, repo)
	return b.Of(scope, status), err
}

// Overage is a scope whose confirmed notes are over its budget. The kernel
// keeps them all and asks the captain to propose merges.
type Overage struct {
	Scope, Repo  string
	Size, Budget int
	// IDs are the scope's live confirmed notes, in Order.
	IDs []int64
}

// Over is how many bytes the scope is over its budget.
func (o Overage) Over() int { return o.Size - o.Budget }

// Name is the scope as the user knows it.
func (o Overage) Name() string { return scopeName(o.Scope, o.Repo) }

// overage measures a scope's confirmed notes against its budget, or nil
// when they fit. Notes whose time is up don't count: the next Curate
// archives them.
func overage(q store.Q, now int64, scope, repo string) (*Overage, error) {
	ms, err := store.ListMemory(q, store.MemoryFilter{Scope: scope, Repo: repo, Statuses: []string{Active}})
	if err != nil {
		return nil, err
	}
	var keep []store.Memory
	for i := range ms {
		Clean(&ms[i])
		if Expired(&ms[i], now) == "" {
			keep = append(keep, ms[i])
		}
	}
	budget, err := budgetOf(q, scope, repo, Active)
	if err != nil {
		return nil, err
	}
	n := Size(keep)
	if n <= budget {
		return nil, nil
	}
	Order(keep)
	o := &Overage{Scope: scope, Repo: repo, Size: n, Budget: budget}
	for _, m := range keep {
		o.IDs = append(o.IDs, m.ID)
	}
	return o, nil
}

// Overages lists every scope whose confirmed notes are over its budget, the
// user's first, then repos by key. It only reads.
func Overages(q store.Q, now int64) ([]Overage, error) {
	ms, err := store.ListMemory(q, store.MemoryFilter{Statuses: []string{Active}})
	if err != nil {
		return nil, err
	}
	user, repos := false, map[string]bool{}
	var keys []string
	for _, m := range ms {
		switch {
		case m.Scope == User:
			user = true
		case !repos[m.Repo]:
			repos[m.Repo] = true
			keys = append(keys, m.Repo)
		}
	}
	var out []Overage
	if user {
		o, err := overage(q, now, User, "")
		if err != nil {
			return nil, err
		}
		if o != nil {
			out = append(out, *o)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		o, err := overage(q, now, Repo, k)
		if err != nil {
			return nil, err
		}
		if o != nil {
			out = append(out, *o)
		}
	}
	return out, nil
}
