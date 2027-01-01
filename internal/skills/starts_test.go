package skills

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A pack with a graph names every start skill by its entry trigger, and the
// review and changes runs by the default moves. Without a graph, or with a
// graph version the kernel doesn't read, the built-in map applies.
func TestPackStarts(t *testing.T) {
	renamed := map[string]string{
		StartDev: "build", startChanges: "build", StartFollow: "fix-pr", startFollowCI: "fix-pr",
		startFollowConflict: "fix-pr", StartReview: "check", StartPRReport: "pr-review",
	}
	fixture := map[string]string{
		StartDev: "implement", startChanges: "implement", StartFollow: "pr-fix", startFollowCI: "pr-fix",
		startFollowConflict: "pr-fix", StartReview: "review", StartPRReport: "review-pr",
	}
	for name, c := range map[string]struct {
		registry string
		want     map[string]string
		graph    bool
	}{
		"renamed":   {skillstest.Renamed, renamed, true},
		"fixture":   {skillstest.Registry, fixture, true},
		"no graph":  {strings.Replace(skillstest.Renamed, `"graph": {"version": 1, "limit": 4},`, "", 1), Starts, false},
		"version 2": {strings.Replace(skillstest.Renamed, `"version": 1`, `"version": 2`, 1), Starts, false},
	} {
		got, graph, err := PackStarts(graphPack(t, c.registry))
		if err != nil || graph != c.graph || !maps.Equal(got, c.want) {
			t.Errorf("%s: PackStarts = %v, %v, %v, want %v, %v", name, got, graph, err, c.want, c.graph)
		}
	}
	// A review skill whose changes move ends names no changes skill.
	got, _, err := PackStarts(graphPack(t, strings.Replace(skillstest.Renamed,
		`{"to": "build", "on": "changes", "when": "undelivered", "default": true, "loop": true},`, ``, 1)))
	if err != nil || got[StartReview] != "check" || got[startChanges] != "" {
		t.Fatalf("a review with no changes move: %v, %v", got, err)
	}
	// A roles pack with no graph takes the built-in map.
	home, p := rolesPack(t)
	if got, graph, err := PackStarts(Dir(home, p)); err != nil || graph || !maps.Equal(got, Starts) {
		t.Fatalf("pack with no graph: %v, %v, %v", got, graph, err)
	}
}

// Pinning refuses a pack written for a contract the kernel doesn't
// support, naming both versions, and a graph whose start triggers don't
// each name exactly one skill.
func TestPinRefusesStartsAndContract(t *testing.T) {
	for name, c := range map[string]struct{ old, new, want string }{
		"contract 3": {`{"contract": 1,`, `{"contract": 3,`,
			"registry.json is written for contract 3, and this kernel supports contract 1"},
		"contract 0": {`{"contract": 1,`, `{"contract": 0,`, "written for contract 0"},
		"no pr_review": {`"entry": {"on": ["pr_review"]}, `, ``,
			"no skill's entry names the trigger pr_review, which starts report.pr runs"},
		"no clear_change": {`"entry": {"on": ["clear_change"]}, `, ``, "the trigger clear_change"},
		"two skills on pr_ci_failure": {`"entry": {"on": ["pr_review"]}`, `"entry": {"on": ["pr_review", "pr_ci_failure"]}`,
			"the trigger pr_ci_failure starts dev.follow.ci runs, but 2 skills name it in their entry: fix-pr, pr-review"},
		"dev skill done move ends": {`"next": [{"to": "check", "default": true}, {"to": "end"}]},
    {"name": "fix-pr"`, `"next": [{"to": "end", "default": true}, {"to": "check"}]},
    {"name": "fix-pr"`, "the dev start skill build has no default done move to a skill"},
		"dev skill has no done move": {`"next": [{"to": "check", "default": true}, {"to": "end"}]},
    {"name": "fix-pr"`, `"next": [{"to": "check", "on": "split", "default": true}]},
    {"name": "fix-pr"`, "the dev start skill build has no default done move to a skill"},
		"review skill outside the review role": {`"next": [{"to": "check", "default": true}, {"to": "end"}]},
    {"name": "fix-pr"`, `"next": [{"to": "fix-pr", "default": true}, {"to": "end"}]},
    {"name": "fix-pr"`, "review runs start with fix-pr, but the review role their lanes load doesn't carry it"},
		"dev skill outside the dev role": {`"dev": {"skills": ["build", "fix-pr"]}`, `"dev": {"skills": ["fix-pr"]}`,
			"dev runs start with build, but the dev role their lanes load doesn't carry it"},
		"pr review outside review.pr": {`"roles": {`, `"roles": {"review.pr": {"skills": ["check"]}, `,
			"report.pr runs start with pr-review, but the review.pr role their lanes load doesn't carry it"},
		// A PR report lane the captain submits loads review, not review.pr.
		"pr review only in review.pr": {`"review": {"skills": ["check", "pr-review"]}}`,
			`"review": {"skills": ["check"]}, "review.pr": {"skills": ["pr-review"]}}`,
			"report.pr runs start with pr-review, but the review role their lanes load doesn't carry it"},
		"pr review in neither role": {`"review": {"skills": ["check", "pr-review"]}}`, `"review": {"skills": ["check"]}}`,
			"report.pr runs start with pr-review, but the review role their lanes load doesn't carry it"},
		"entry not an object": {`"entry": {"on": ["pr_review"]}`, `"entry": ["pr_review"]`, "skill pr-review entry"},
		"Entry":               {`"entry": {"on": ["pr_review"]}`, `"Entry": {"on": ["pr_review"]}`, `key "Entry" must be spelled "entry"`},
		"entry On":            {`"entry": {"on": ["pr_review"]}`, `"entry": {"On": ["pr_review"]}`, `key "On" must be spelled "on"`},
		"Contract":            {`{"contract": 1,`, `{"Contract": 1,`, `key "Contract" must be spelled "contract"`},
		"contract a string":   {`{"contract": 1,`, `{"contract": "1",`, "registry.json"},
	} {
		t.Run(name, func(t *testing.T) {
			registry := strings.Replace(skillstest.Renamed, c.old, c.new, 1)
			if registry == skillstest.Renamed {
				t.Fatalf("%q isn't in the fixture", c.old)
			}
			if err := validate(graphPack(t, registry), "v7"); err == nil || !strings.Contains(err.Error(), c.want) ||
				!strings.HasPrefix(err.Error(), "tag v7: ") {
				t.Fatalf("validate = %v, want an error with %q", err, c.want)
			}
		})
	}
	// No contract reads as 1. No registry at all is a pack from before roles.
	for name, dir := range map[string]string{
		"no contract": graphPack(t, strings.Replace(skillstest.Renamed, `"contract": 1,`, "", 1)),
		"contract 1":  graphPack(t, skillstest.Renamed),
	} {
		if v, err := ReadContract(dir); v != 1 || err != nil {
			t.Errorf("%s: ReadContract = %d, %v", name, v, err)
		}
	}
	if v, err := ReadContract(graphPack(t, strings.Replace(skillstest.Renamed, `"contract": 1,`, `"contract": 2,`, 1))); v != 2 || err != nil {
		t.Errorf("contract 2: ReadContract = %d, %v", v, err)
	}
	if _, err := ReadContract(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no roles") {
		t.Errorf("no registry: ReadContract = %v", err)
	}
	if err := validate(graphPack(t, strings.Replace(skillstest.Renamed, `"contract": 1,`, "", 1)), "v7"); err != nil {
		t.Fatalf("a pack with no contract: %v", err)
	}
}

// A lane's run takes the skill for its context from the map it recorded: a
// dev run after its review asked for changes takes the changes move, and a
// follow round its first kind's skill, with a note when another kind names
// a different one. A lane on the built-in map has no finer keys and takes
// its context's skill.
func TestStartByRound(t *testing.T) {
	graph := `{"dev":"build","dev.changes":"rework","dev.follow":"fix-pr","dev.follow.ci":"fix-ci","dev.follow.conflict":"fix-pr"}`
	legacy := `{"dev":"implement","dev.follow":"pr-fix"}`
	reviewed := store.ReviewCycle{History: []store.ReviewRound{{}}}
	for _, c := range []struct {
		name, rec string
		l         store.Lane
		want      string
		note      string
	}{
		{"first run", graph, store.Lane{Pack: lane.KindDev}, "build", ""},
		{"after review", graph, store.Lane{Pack: lane.KindDev, ReviewCycle: reviewed}, "rework", ""},
		{"review round", graph, store.Lane{Pack: lane.KindDev, FollowRound: "review"}, "fix-pr", ""},
		{"ci round", graph, store.Lane{Pack: lane.KindDev, FollowRound: "ci"}, "fix-ci", ""},
		{"steer round", graph, store.Lane{Pack: lane.KindDev, FollowRound: "steer"}, "fix-pr", ""},
		{"review and ci", graph, store.Lane{Pack: lane.KindDev, FollowRound: "review,ci"}, "fix-pr",
			"a follow round of kinds review,ci starts with fix-pr, the review kind's skill, though the ci kind's trigger names fix-ci"},
		{"review and conflict agree", graph, store.Lane{Pack: lane.KindDev, FollowRound: "review,conflict"}, "fix-pr", ""},
		{"legacy after review", legacy, store.Lane{Pack: lane.KindDev, ReviewCycle: reviewed}, "implement", ""},
		{"legacy ci round", legacy, store.Lane{Pack: lane.KindDev, FollowRound: "ci,conflict"}, "pr-fix", ""},
	} {
		got, note, err := Start(c.rec, &c.l)
		if err != nil || got != c.want || note != c.note {
			t.Errorf("%s: Start = %q, %q, %v, want %q, %q", c.name, got, note, err, c.want, c.note)
		}
	}
}

// A dev lane on a graph pack records its finer keys, and a lane on the
// built-in map records today's map.
func TestRecordGraphStarts(t *testing.T) {
	dir := pluginDir(t, map[string]string{"build": doc("build", ""), "fix-pr": doc("fix-pr", "")})
	starts, _, err := PackStarts(graphPack(t, skillstest.Renamed))
	if err != nil {
		t.Fatal(err)
	}
	rec, warnings := Record(dir, &store.Lane{Pack: lane.KindDev}, starts)
	want := `{"dev":"build","dev.changes":"build","dev.follow":"fix-pr","dev.follow.ci":"fix-pr","dev.follow.conflict":"fix-pr"}`
	if rec != want || len(warnings) > 0 {
		t.Fatalf("record %s, %q, want %s", rec, warnings, want)
	}
	worker := pluginDir(t, map[string]string{"implement": doc("implement", ""), "pr-fix": doc("pr-fix", "")})
	if rec, _ := Record(worker, &store.Lane{Pack: lane.KindDev}, Starts); rec != `{"dev":"implement","dev.follow":"pr-fix"}` {
		t.Fatalf("built-in map record %s", rec)
	}
}

// The schema's contract values are the versions the kernel supports, plus
// null for none.
func TestContractSchemaVersions(t *testing.T) {
	var s struct {
		Properties struct {
			Contract struct {
				Enum []any `json:"enum"`
			} `json:"contract"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(GraphSchema, &s); err != nil {
		t.Fatal(err)
	}
	var want []any
	for _, v := range ContractSupports {
		want = append(want, float64(v))
	}
	want = append(want, nil)
	if !reflect.DeepEqual(s.Properties.Contract.Enum, want) {
		t.Fatalf("schema contract enum = %v, want %v", s.Properties.Contract.Enum, want)
	}
}

// The published schema reads contract and entry as the kernel does: it
// accepts the renamed pack and null for absent, and refuses each shape the
// kernel refuses. Trigger counts are a pin rule it can't say.
func TestContractSchemaEntry(t *testing.T) {
	for name, registry := range map[string]string{
		"renamed":       skillstest.Renamed,
		"null contract": strings.Replace(skillstest.Renamed, `"contract": 1`, `"contract": null`, 1),
		"contract 2":    strings.Replace(skillstest.Renamed, `"contract": 1`, `"contract": 2`, 1),
		"null entry":    strings.Replace(skillstest.Renamed, `"entry": {"on": ["pr_review"]}`, `"entry": null`, 1),
		"null on":       strings.Replace(skillstest.Renamed, `"entry": {"on": ["pr_review"]}`, `"entry": {"on": null}, "Ent": 1`, 1),
	} {
		if _, _, err := ReadGraph(graphPack(t, registry)); err != nil {
			t.Fatalf("%s: ReadGraph refused it: %v", name, err)
		}
		if err := skillstest.ValidateJSON(GraphSchema, []byte(registry)); err != nil {
			t.Errorf("%s: the schema refused it: %v", name, err)
		}
	}
	for name, c := range map[string]struct{ old, new string }{
		"contract 3":          {`"contract": 1`, `"contract": 3`},
		"no roles":            {`"roles":`, `"Xroles":`},
		"null roles":          {`"roles": {`, `"roles": null, "x": {`},
		"contract a string":   {`"contract": 1`, `"contract": "1"`},
		"Contract":            {`"contract": 1`, `"Contract": 1`},
		"entry not an object": {`"entry": {"on": ["pr_review"]}`, `"entry": ["pr_review"]`},
		"Entry":               {`"entry": {"on": ["pr_review"]}`, `"Entry": {"on": ["pr_review"]}`},
		"entry On":            {`"entry": {"on": ["pr_review"]}`, `"entry": {"On": ["pr_review"]}`},
		"on a string":         {`"entry": {"on": ["pr_review"]}`, `"entry": {"on": "pr_review"}`},
		"on item a number":    {`"entry": {"on": ["pr_review"]}`, `"entry": {"on": [7]}`},
	} {
		registry := strings.Replace(skillstest.Renamed, c.old, c.new, 1)
		dir := graphPack(t, registry)
		_, _, gerr := ReadGraph(dir)
		_, cerr := ReadContract(dir)
		if gerr == nil && cerr == nil {
			t.Errorf("%s: the kernel read it", name)
		}
		if err := skillstest.ValidateJSON(GraphSchema, []byte(registry)); err == nil {
			t.Errorf("%s: the schema accepted it", name)
		}
	}
}

// The triggers PackStarts checks are the published ones, each under its
// context.
func TestStartTriggersPublished(t *testing.T) {
	n := 0
	for ctx, triggers := range StartTriggers {
		for _, tr := range triggers {
			n++
			found := false
			for _, st := range startTrigger {
				if st.trigger == tr && (st.key == ctx || strings.HasPrefix(st.key, ctx+".")) {
					found = true
				}
			}
			if !found {
				t.Errorf("published trigger %s of %s isn't checked", tr, ctx)
			}
		}
	}
	if n != len(startTrigger) {
		t.Errorf("%d published triggers, %d checked", n, len(startTrigger))
	}
}
