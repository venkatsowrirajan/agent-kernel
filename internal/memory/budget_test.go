package memory

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func TestDefaultBudgets(t *testing.T) {
	if got := EnvBudgets(); got != (Budgets{User: 6000, Repo: 12000, Unreviewed: 16000, Workspace: 4000, WorkspaceUnreviewed: 2000}) {
		t.Fatalf("defaults %+v", got)
	}
	// The brief has room for the largest user, workspace and repo budgets.
	if MaxSection < MaxUserBudget+MaxWorkspaceBudget+MaxRepoBudget+1024 || DefaultBudgets.Workspace > MaxWorkspaceBudget {
		t.Fatalf("MaxSection %d leaves no room for headings", MaxSection)
	}
}

// The environment sets the kernel-wide budgets, clamped to the bounds; a
// value that isn't a number is ignored.
func TestEnvBudgets(t *testing.T) {
	t.Setenv(EnvUserBudget, "8000")
	t.Setenv(EnvRepoBudget, "99999")
	t.Setenv(EnvUnreviewedBudget, "lots")
	if got := EnvBudgets(); got != (Budgets{User: 8000, Repo: MaxRepoBudget, Unreviewed: 16000, Workspace: 4000, WorkspaceUnreviewed: 2000}) {
		t.Fatalf("env %+v", got)
	}
	t.Setenv(EnvRepoBudget, "10")
	if got := EnvBudgets().Repo; got != MinBudget {
		t.Fatalf("repo budget %d, want it clamped to %d", got, MinBudget)
	}
}

// A repo's own settings win over the environment's for its notes, every
// registered checkout of it counts with the largest setting winning, and the
// user's budget stays kernel-wide.
func TestBudgetsForRepoSettings(t *testing.T) {
	t.Setenv(EnvRepoBudget, "9000")
	t.Setenv(EnvUserBudget, "7000")
	s := open(t)
	for _, r := range []store.Repo{
		{Name: "r", Path: "/src/r", Origin: "git@github.com:o/r.git", Config: `{"memory_budget":15000}`},
		{Name: "r2", Path: "/src/r2", Origin: "https://github.com/o/r", Config: `{"memory_budget":14000,"memory_unreviewed_budget":3000}`},
		{Name: "other", Path: "/src/other", Origin: "https://github.com/o/other", Config: `{"memory_budget":2000}`},
	} {
		if err := store.InsertRepo(s.DB, &r); err != nil {
			t.Fatal(err)
		}
	}
	b, err := BudgetsFor(s.DB, repo)
	if err != nil || b != (Budgets{User: 7000, Repo: 15000, Unreviewed: 3000, Workspace: 4000, WorkspaceUnreviewed: 2000}) {
		t.Fatalf("budgets for %s: %+v %v", repo, b, err)
	}
	if b, err := BudgetsFor(s.DB, "github.com/o/none"); err != nil || b != (Budgets{User: 7000, Repo: 9000, Unreviewed: 16000, Workspace: 4000, WorkspaceUnreviewed: 2000}) {
		t.Fatalf("budgets for an unregistered repo: %+v %v", b, err)
	}
	// The repo's budget is what Add measures against.
	big := strings.Repeat("a", 900)
	var r Result
	for i := 0; i < 16; i++ {
		r = add(t, s, int64(i), Note{Scope: Repo, Repo: repo, Text: big + string(rune('a'+i))})
	}
	if r.Over != nil {
		t.Fatalf("16 notes are within a 15000-byte budget? over %+v", r.Over)
	}
	r = add(t, s, 20, Note{Scope: Repo, Repo: repo, Text: big + "!"})
	if r.Over == nil || r.Over.Budget != 15000 {
		t.Fatalf("over %+v", r.Over)
	}
}
