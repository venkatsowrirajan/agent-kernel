package captain

import (
	"os"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func TestPinSkills(t *testing.T) {
	home, _, s := kernel(t)
	c := connect(t, &Service{S: s, Home: home})
	c.ok("pin_skills", nil, "skills: none pinned", "workers launch with no skills pack")
	url, sha := skillstest.Repo(t)
	contract := "contract: this kernel publishes skills pack contract 2 (ak skills contract)"
	c.ok("pin_skills", map[string]any{"tag": "good", "repo": url}, "skills: pinned good@"+sha[:7], url,
		"Lanes already launched keep the version they started with", contract)
	c.ok("pin_skills", nil, "skills: good@"+sha[:7], url, skills.Dir(home, skills.Pin{Tag: "good", SHA: sha}), contract)
	if out, isErr := c.call("pin_skills", map[string]any{"tag": "bare", "repo": url}); !isErr {
		t.Fatalf("pinned a tag with no pack: %s", out)
	}
	if p, _, _ := skills.Current(s.DB); p.Tag != "good" {
		t.Fatalf("pin %+v after a refused pin", p)
	}

	// A lane shows the version it launched with, not the pin.
	for _, l := range []store.Lane{
		{ID: "l1"},
		{ID: "l2", Pack: "dev", Skills: "good@" + sha},
		{ID: "l3", Pack: "report", Skills: "good@" + sha},
		{ID: "l4", Pack: "review", Skills: "good@" + sha},
	} {
		l.Title, l.State = "t", "running"
		if err := store.InsertLane(s.DB, &l); err != nil {
			t.Fatal(err)
		}
	}
	c.ok("show_lane", map[string]any{"lane": "l1"}, "skills: none\n")
	for _, id := range []string{"l2", "l3", "l4"} {
		c.ok("show_lane", map[string]any{"lane": id}, "skills: good@"+sha[:7]+"\n")
	}

	c.ok("pin_skills", map[string]any{"unpin": true}, "skills: unpinned good@"+sha[:7],
		"Lanes that launch from now on load no skills pack", "Lanes already launched keep the version they started with")
	if _, ok, _ := skills.Current(s.DB); ok {
		t.Fatal("still pinned")
	}
	c.ok("show_lane", map[string]any{"lane": "l2"}, "skills: good@"+sha[:7]+"\n")
	c.ok("pin_skills", map[string]any{"unpin": true}, "skills: none pinned, so there was nothing to unpin")
	if out, isErr := c.call("pin_skills", map[string]any{"unpin": true, "tag": "good"}); !isErr {
		t.Fatalf("unpin with a tag: %s", out)
	}
}

// A pin isn't set while a supervisor too old to load it runs: it would go on
// launching workers without the pack.
func TestPinSkillsOldLeader(t *testing.T) {
	home, _, s := kernel(t)
	c := connect(t, &Service{S: s, Home: home})
	if _, err := store.BumpEpoch(s.DB, store.Leader{PID: os.Getpid(), PIDStart: proc.StartTime(os.Getpid())}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE leader SET skills_epoch = 0`); err != nil {
		t.Fatal(err)
	}
	url, sha := skillstest.Repo(t)
	if out, isErr := c.call("pin_skills", map[string]any{"tag": "good", "repo": url}); !isErr ||
		!strings.Contains(out, "older ak") || !strings.Contains(out, "restarting it with this ak") {
		t.Fatalf("%v %s", isErr, out)
	}
	if _, ok, _ := skills.Current(s.DB); ok {
		t.Fatal("pinned against an old supervisor")
	}
	if _, err := s.DB.Exec(`UPDATE leader SET skills_epoch = epoch`); err != nil {
		t.Fatal(err)
	}
	c.ok("pin_skills", map[string]any{"tag": "good", "repo": url}, "skills: pinned good@"+sha[:7])
}

func TestPinReviewerSkillsDevOnlyLeader(t *testing.T) {
	home, _, s := kernel(t)
	c := connect(t, &Service{S: s, Home: home})
	if _, err := store.BumpEpoch(s.DB, store.Leader{PID: os.Getpid(), PIDStart: proc.StartTime(os.Getpid())}); err != nil {
		t.Fatal(err)
	}
	// A dev-only supervisor advances the original capability, but no newer ones.
	if _, err := s.DB.Exec(`UPDATE leader SET epoch = epoch + 1, skills_epoch = epoch + 1`); err != nil {
		t.Fatal(err)
	}
	url, _ := skillstest.ReviewerRepo(t)
	c.ok("pin_skills", map[string]any{"tag": "good", "repo": url}, "skills: pinned good@")
	first, _, err := skills.Current(s.DB)
	if err != nil {
		t.Fatal(err)
	}
	out, isErr := c.call("pin_skills", map[string]any{"tag": "reviewer", "repo": url})
	if !isErr || !strings.Contains(out, "reviewer") || !strings.Contains(out, "restarting") {
		t.Fatalf("dev-only leader accepted reviewer pin: %v %s", isErr, out)
	}
	if got, _, _ := skills.Current(s.DB); got != first {
		t.Fatalf("refused pin changed from %+v to %+v", first, got)
	}
}

// skills next lists the moves the pinned pack's graph takes after a skill
// and outcome: defaults first, a guarded move marked, a loop with its cap.
func TestSkillsNext(t *testing.T) {
	home, _, s := kernel(t)
	c := connect(t, &Service{S: s, Home: home})
	c.ok("pin_skills", map[string]any{"next": "plan"}, "skills: no skills pack pinned")
	url, sha := skillstest.GraphRepo(t, skillstest.Registry)
	if _, err := skills.PinTag(s.DB, home, url, "graph"); err != nil {
		t.Fatal(err)
	}
	v := "graph@" + sha[:7]
	c.ok("pin_skills", map[string]any{"next": "plan"}, "skills "+v+": after plan done\n  implement (default)\n")
	c.ok("pin_skills", map[string]any{"next": "plan", "outcome": "split"}, "after plan split\n  to-tickets\n")
	c.ok("pin_skills", map[string]any{"next": "diagnostic-reasoning", "outcome": "done"},
		"after diagnostic-reasoning done\n  user (default)\n  implement [needs user]\n")
	c.ok("pin_skills", map[string]any{"next": "review", "outcome": "changes"},
		"  implement (default) [when undelivered] [loop: cap 4, then ask_user]\n"+
			"  pr-fix (default) [when delivered] [loop: cap 4, then ask_user]\n  plan [needs user]\n")
	c.ok("pin_skills", map[string]any{"next": "plan", "outcome": "gap"}, "the skill graph has no move after plan gap")
	for _, in := range []map[string]any{{"next": "plan", "tag": "graph"}, {"next": "plan", "unpin": true}, {"outcome": "done"}} {
		if out, isErr := c.call("pin_skills", in); !isErr {
			t.Errorf("pin_skills %v = %s, want an error", in, out)
		}
	}
	if p, _, _ := skills.Current(s.DB); p.Tag != "graph" {
		t.Fatalf("pin %+v after skills next", p)
	}
}

// show_lane prints next skill: for a dev lane after a review, from the graph in
// the lane's own pack: end after approve, and the loop's target with the
// rounds used since the cycle last reset after changes.
func TestShowLaneNext(t *testing.T) {
	home, _, s := kernel(t)
	c := connect(t, &Service{S: s, Home: home})
	url, sha := skillstest.GraphRepo(t, skillstest.Registry)
	if _, err := skills.PinTag(s.DB, home, url, "graph"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := skills.Unpin(s.DB); err != nil { // the lane's own pin counts, not the current one
		t.Fatal(err)
	}
	round := func(verdict string) store.ReviewRound { return store.ReviewRound{Lane: "r", Verdict: verdict} }
	for _, l := range []store.Lane{
		{ID: "approved", ReviewCycle: store.ReviewCycle{History: []store.ReviewRound{round("changes"), round("approve")}}},
		{ID: "changes", ReviewCycle: store.ReviewCycle{History: []store.ReviewRound{round("changes")}}},
		{ID: "delivered", PRURL: "https://example.invalid/pull/1",
			ReviewCycle: store.ReviewCycle{History: []store.ReviewRound{round("changes"), round("changes"), round("changes")}, Since: 1, Extra: 2}},
		{ID: "unreviewed"},
	} {
		l.Title, l.State, l.Pack, l.Skills = "t", "running", "dev", "graph@"+sha
		if err := store.InsertLane(s.DB, &l); err != nil {
			t.Fatal(err)
		}
	}
	c.ok("show_lane", map[string]any{"lane": "approved"}, "\nnext skill: end\n")
	c.ok("show_lane", map[string]any{"lane": "changes"}, "\nnext skill: implement (default) [review round 1 of 4], plan [needs user]\n")
	c.ok("show_lane", map[string]any{"lane": "delivered"}, "\nnext skill: pr-fix (default) [review round 2 of 6], plan [needs user]\n")
	if out := c.ok("show_lane", map[string]any{"lane": "unreviewed"}); strings.Contains(out, "next skill:") {
		t.Fatalf("a lane with no review shows a next skill:\n%s", out)
	}
}

// A pack whose review changes move before delivery sets its own limit caps
// a lane with no lane, repo or env setting at that limit, and after
// delivery the graph's limit still holds.
func TestShowLaneMoveCap(t *testing.T) {
	home, _, s := kernel(t)
	c := connect(t, &Service{S: s, Home: home})
	url, sha := skillstest.GraphRepo(t, strings.Replace(skillstest.Registry, `"when": "undelivered", "default": true, "loop": true}`,
		`"when": "undelivered", "default": true, "loop": true, "limit": 2}`, 1))
	if _, err := skills.PinTag(s.DB, home, url, "graph"); err != nil {
		t.Fatal(err)
	}
	for _, l := range []store.Lane{{ID: "before"}, {ID: "after", PRURL: "https://example.invalid/pull/1"}} {
		l.Title, l.State, l.Pack, l.Skills = "t", "running", "dev", "graph@"+sha
		l.ReviewCycle.History = []store.ReviewRound{{Lane: "r", Verdict: "changes"}}
		if err := store.InsertLane(s.DB, &l); err != nil {
			t.Fatal(err)
		}
	}
	c.ok("show_lane", map[string]any{"lane": "before"}, "\nnext skill: implement (default) [review round 1 of 2], plan [needs user]\n")
	c.ok("show_lane", map[string]any{"lane": "after"}, "\nnext skill: pr-fix (default) [review round 1 of 4], plan [needs user]\n")
	c.ok("pin_skills", map[string]any{"next": "review", "outcome": "changes"},
		"  implement (default) [when undelivered] [loop: cap 2, then ask_user]\n"+
			"  pr-fix (default) [when delivered] [loop: cap 4, then ask_user]\n")
}

// A pack whose review skill isn't named review shows the next skill from
// the moves out of its own review skill, the dev start skill's default
// done move.
func TestShowLaneNextRenamed(t *testing.T) {
	home, _, s := kernel(t)
	c := connect(t, &Service{S: s, Home: home})
	url, sha := skillstest.GraphRepo(t, skillstest.Renamed)
	if _, err := skills.PinTag(s.DB, home, url, "graph"); err != nil {
		t.Fatal(err)
	}
	for _, l := range []store.Lane{{ID: "before"}, {ID: "after", PRURL: "https://example.invalid/pull/1"}} {
		l.Title, l.State, l.Pack, l.Skills = "t", "running", "dev", "graph@"+sha
		l.ReviewCycle.History = []store.ReviewRound{{Lane: "r", Verdict: "changes"}}
		if err := store.InsertLane(s.DB, &l); err != nil {
			t.Fatal(err)
		}
	}
	c.ok("show_lane", map[string]any{"lane": "before"}, "\nnext skill: build (default) [review round 1 of 4]\n")
	c.ok("show_lane", map[string]any{"lane": "after"}, "\nnext skill: fix-pr (default) [review round 1 of 4]\n")
}

// pin_skills takes the pack's dir in the repo, show prints it, and a bad
// path is refused with the pin left as it was.
func TestPinSkillsPath(t *testing.T) {
	home, _, s := kernel(t)
	c := connect(t, &Service{S: s, Home: home})
	url, sha := skillstest.SubdirRepo(t)
	if out, isErr := c.call("pin_skills", map[string]any{"tag": "sub", "repo": url}); !isErr {
		t.Fatalf("pinned the repo's root, which holds no pack: %s", out)
	}
	if out, isErr := c.call("pin_skills", map[string]any{"tag": "sub", "repo": url, "path": "../up"}); !isErr ||
		!strings.Contains(out, "isn't a plain relative path") {
		t.Fatalf("%v %s", isErr, out)
	}
	if out, isErr := c.call("pin_skills", map[string]any{"tag": "sub", "repo": url, "path": "link"}); !isErr ||
		!strings.Contains(out, "symlink") {
		t.Fatalf("%v %s", isErr, out)
	}
	if _, ok, _ := skills.Current(s.DB); ok {
		t.Fatal("a refused path pinned")
	}
	c.ok("pin_skills", map[string]any{"tag": "sub", "repo": url, "path": "apps/factory"},
		"skills: pinned sub@"+sha[:7]+" from "+url+", dir apps/factory.")
	p, _, _ := skills.Current(s.DB)
	c.ok("pin_skills", nil, "skills: sub@"+sha[:7]+" from "+url+", dir apps/factory\n", "clone: "+skills.PackRoot(home, p)+"\n")
	for _, args := range []map[string]any{{"path": "apps/factory"}, {"unpin": true, "path": "x"}, {"next": "plan", "path": "x"}} {
		if out, isErr := c.call("pin_skills", args); !isErr {
			t.Fatalf("%v: %s", args, out)
		}
	}
}

// A pin with a path isn't set while a supervisor that predates paths runs:
// it would load the repo's root.
func TestPinSkillsPathOldLeader(t *testing.T) {
	home, _, s := kernel(t)
	c := connect(t, &Service{S: s, Home: home})
	if _, err := store.BumpEpoch(s.DB, store.Leader{PID: os.Getpid(), PIDStart: proc.StartTime(os.Getpid())}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE leader SET skills_path_epoch = 0`); err != nil {
		t.Fatal(err)
	}
	url, _ := skillstest.SubdirRepo(t)
	if out, isErr := c.call("pin_skills", map[string]any{"tag": "sub", "repo": url, "path": "apps/factory"}); !isErr ||
		!strings.Contains(out, "from a dir of its repo") {
		t.Fatalf("%v %s", isErr, out)
	}
	if _, ok, _ := skills.Current(s.DB); ok {
		t.Fatal("pinned a path against an old supervisor")
	}
	root, _ := skillstest.Repo(t)
	c.ok("pin_skills", map[string]any{"tag": "good", "repo": root}, "skills: pinned good@")
}
