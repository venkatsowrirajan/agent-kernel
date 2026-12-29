package supervisor

import (
	"log"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// A dev lane's run after review asks for changes starts with Starts' skill,
// and a pack graph whose default move there differs is logged once per
// pack, as is a graph version the kernel ignores.
func TestGraphStart(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ registry, want string }{
		"graph agrees": {skillstest.Registry, ""},
		"graph differs": {strings.Replace(skillstest.Registry, `{"to": "implement", "on": "changes", "when": "undelivered"`,
			`{"to": "pr-fix", "on": "changes", "when": "undelivered"`, 1),
			"the skill graph's default move for review changes when undelivered is pr-fix, but the kernel starts the run with implement"},
		"unknown version": {strings.Replace(skillstest.Registry, `"version": 1`, `"version": 2`, 1),
			"ignoring skill graph version 2: this kernel reads version 1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, hooked, nil)
			e.ad.Capability.LoadSkills = true
			var logs syncBuffer
			e.sv.cfg.Log = log.New(&logs, "", 0)
			url, _ := skillstest.GraphRepo(t, c.registry)
			if _, err := skills.PinTag(e.sv.S.DB, e.cfg.Home, url, "graph"); err != nil {
				t.Fatal(err)
			}
			id := e.submitReviewed("task")
			e.tick()
			r := e.launches(1)
			for i, file := range []string{"a.txt", "b.txt"} {
				_, rr := e.finish(id, r, file)
				e.declare(rr, worker.Declaration{Kind: worker.Complete, Verdict: worker.VerdictChanges, Note: "fix " + file})
				e.tick()
				e.tick()
				r = e.launches(3 + 2*i)
				if r.Spec.LaneID != id {
					t.Fatalf("launch %d is lane %s's", 3+2*i, r.Spec.LaneID)
				}
			}
			if l := e.lane(id); !strings.Contains(l.SkillsStart, `"dev":"implement"`) {
				t.Fatalf("lane starts %s", l.SkillsStart)
			}
			got := logs.String()
			if c.want == "" {
				if strings.Contains(got, "skill graph") {
					t.Fatalf("logged a note on a graph that agrees:\n%s", got)
				}
			} else if n := strings.Count(got, c.want); n != 1 {
				t.Fatalf("logged %q %d times, want once:\n%s", c.want, n, got)
			}
		})
	}
}

// ReviewLoopCap is the limit on review's changes move for a lane state,
// else graph.limit: the undelivered move caps rounds before the PR, and the
// delivered one caps findings rounds on it.
func TestReviewLoopCap(t *testing.T) {
	registry := strings.NewReplacer(
		`"when": "undelivered", "default": true, "loop": true}`, `"when": "undelivered", "default": true, "loop": true, "limit": 2}`,
		`"when": "delivered", "default": true, "loop": true}`, `"when": "delivered", "default": true, "loop": true, "limit": 7}`,
	).Replace(skillstest.Registry)
	dir := t.TempDir()
	skillstest.WritePack(t, dir, registry)
	g, ok, err := skills.ReadGraph(dir)
	if err != nil || !ok {
		t.Fatalf("ReadGraph = %v, %v", ok, err)
	}
	if n := ReviewLoopCap(g, skills.Undelivered); n != 2 {
		t.Errorf("undelivered cap %d, want 2", n)
	}
	if n := ReviewLoopCap(g, skills.Delivered); n != 7 {
		t.Errorf("delivered cap %d, want 7", n)
	}
	if n := ReviewLoopCap(g, ReviewState(&store.Lane{PRURL: "https://example.invalid/pull/1"})); n != 7 {
		t.Errorf("a lane with a PR has cap %d, want 7", n)
	}
	dir = t.TempDir()
	skillstest.WritePack(t, dir, skillstest.Registry)
	if g, _, _ = skills.ReadGraph(dir); ReviewLoopCap(g, skills.Delivered) != 4 {
		t.Errorf("with no move limit, cap %d, want graph.limit 4", ReviewLoopCap(g, skills.Delivered))
	}
}
