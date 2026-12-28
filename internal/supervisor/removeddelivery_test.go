package supervisor

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// gone is a delivery an older ak had and this one doesn't.
const gone = "no-mistakes"

// A submit naming the removed delivery, or to a repo saved with it, is
// refused with the deliveries there are, never run another way.
func TestRemovedDeliverySubmit(t *testing.T) {
	e := newEnv(t, hooked, nil)
	c := Command{Task: "x", Repo: e.repo, Delivery: gone, NoChecks: true}
	if _, _, err := Submit(e.sv.S, e.clk.Now(), "", c); err == nil || !strings.Contains(err.Error(), "use pr, push or local") {
		t.Fatalf("submit: %v", err)
	}
	if err := e.reregister(&store.Repo{Name: "app", Path: e.repo, Delivery: gone}); err != nil {
		t.Fatal(err)
	}
	c.Delivery = ""
	_, _, err := Submit(e.sv.S, e.clk.Now(), "", c)
	if err == nil || !strings.Contains(err.Error(), "use pr, push or local") || !strings.Contains(err.Error(), "add_repo") {
		t.Fatalf("submit to the repo: %v", err)
	}
	// A report lane delivers nothing, so the repo's delivery doesn't matter.
	if _, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "x", Repo: e.repo, Kind: "report"}); err != nil {
		t.Fatalf("report: %v", err)
	}
}

// A lane an older ak saved with the removed delivery isn't pushed to origin
// or given a PR when its worker finishes: its delivery goes dead, naming the
// branch, for the captain to see.
func TestRemovedDeliveryLane(t *testing.T) {
	e := newEnv(t, hooked, func(c *Config) { c.MaxAttempts = 2 })
	id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "x", Repo: e.repo, NoChecks: true})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	r := e.launches(1)
	if _, err := e.sv.S.DB.Exec(`UPDATE lanes SET delivery = ? WHERE id = ?`, gone, id); err != nil {
		t.Fatal(err)
	}
	e.commit(r, "a.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "added a"})
	e.tick()
	e.clk.Add(10)
	e.tick()
	l, err := store.GetLane(e.sv.S.DB, id)
	if err != nil {
		t.Fatal(err)
	}
	if l.State == "done" || l.PRURL != "" || e.fg.creates != 0 {
		t.Fatalf("delivered: %+v", l)
	}
	if out := git(t, e.origin, "branch", "--list", l.Branch); out != "" {
		t.Fatalf("pushed to origin: %q", out)
	}
	dead, _ := store.ListEvents(e.sv.S.DB, "dead", id, 10)
	if len(dead) != 1 || !strings.Contains(dead[0].LastError, "delivery "+gone+", which this ak doesn't have") ||
		!strings.Contains(dead[0].LastError, l.Branch) {
		t.Fatalf("dead %+v", dead)
	}
}
