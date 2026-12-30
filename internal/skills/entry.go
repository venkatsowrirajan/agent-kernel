package skills

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Start contexts: what a lane's run is doing, which picks the pack skill
// its prompt tells the worker to start with. They are finer than the
// registry roles in roles.go, which pick the skills a lane loads: a dev
// lane's follow round, say, is the dev role in the dev.follow context.
// lanes.skills_start stores them, keyed by the context names proposed for
// the pack's registry (software-factory-skills PR 22).
const (
	StartDev      = "dev"        // a dev lane's run outside a follow round
	StartFollow   = "dev.follow" // a dev lane's follow or steer round, or a retry of one
	StartReview   = "review"     // the kernel's review of a lane's change
	StartPRReport = "report.pr"  // a report lane on a PR
	StartReport   = "report"     // a report lane the captain gave a skill to start with
)

// Finer keys a lane records beside the start contexts when its pack's graph
// names the skills. A lane on the built-in map has none, and takes the
// context's skill.
const (
	// startChanges is a dev lane's run after its review asked for changes,
	// before delivery: the review skill's default changes move.
	startChanges = "dev.changes"
	// startFollowCI and startFollowConflict are a follow round's CI and
	// conflict kinds. Its review kind and a steer round take dev.follow.
	startFollowCI       = "dev.follow.ci"
	startFollowConflict = "dev.follow.conflict"
)

// startTrigger is the graph entry trigger behind each start context and
// finer key that has one, in the order PackStarts checks them.
var startTrigger = []struct{ key, trigger string }{
	{StartDev, "clear_change"},
	{StartFollow, "pr_review_comments"},
	{startFollowCI, "pr_ci_failure"},
	{startFollowConflict, "pr_conflict"},
	{StartPRReport, "pr_review"},
}

// roundKey is the start key of each follow round kind.
var roundKey = map[string]string{
	devlane.RoundReview:   StartFollow,
	devlane.RoundSteer:    StartFollow,
	devlane.RoundCI:       startFollowCI,
	devlane.RoundConflict: startFollowConflict,
}

// laneContexts are the start keys a lane's runs can take, its first run's
// first.
func laneContexts(l *store.Lane) []string {
	switch l.Pack {
	case lane.KindDev:
		return []string{StartDev, startChanges, StartFollow, startFollowCI, startFollowConflict}
	case lane.KindReview:
		return []string{StartReview}
	case lane.KindReport:
		if ReportSkill(l) != "" {
			return []string{StartReport}
		}
		if l.PR > 0 {
			return []string{StartPRReport}
		}
	}
	return nil
}

// StartContext is the start context of a lane's next run, or "" when it
// has none: the lane's first context, or dev.follow in a follow or steer
// round.
func StartContext(l *store.Lane) string {
	contexts := laneContexts(l)
	switch {
	case len(contexts) == 0:
		return ""
	case l.FollowRound != "" && slices.Contains(contexts, StartFollow):
		return StartFollow
	}
	return contexts[0]
}

// PackStarts is the start key to skill map a lane takes from the pack
// cloned at dir. A pack whose registry has a skill graph the kernel reads
// names each skill by its entry trigger: each trigger in the contract's
// table must start exactly one skill, or it's an error. A review starts
// with the default done move of the dev start skill, which must go to a
// skill, and a dev run after a review asked for changes with that review
// skill's default changes move.
// graph is false for a pack with no graph, or a graph version the kernel
// doesn't read, which takes the built-in Starts.
func PackStarts(dir string) (starts map[string]string, graph bool, err error) {
	g, ok, err := ReadGraph(dir)
	if err != nil || !ok {
		return Starts, false, err
	}
	starts = map[string]string{}
	for _, t := range startTrigger {
		switch skills := g.Entered(t.trigger); len(skills) {
		case 1:
			starts[t.key] = skills[0]
		case 0:
			return nil, true, fmt.Errorf("registry.json graph: no skill's entry names the trigger %s, which starts %s runs", t.trigger, t.key)
		default:
			return nil, true, fmt.Errorf("registry.json graph: the trigger %s starts %s runs, but %d skills name it in their entry: %s",
				t.trigger, t.key, len(skills), strings.Join(skills, ", "))
		}
	}
	review := defaultMove(g, starts[StartDev], OutcomeDone)
	if review == "" {
		return nil, true, fmt.Errorf("registry.json graph: the dev start skill %s has no default %s move to a skill, "+
			"which names the skill review runs start with", starts[StartDev], OutcomeDone)
	}
	starts[StartReview] = review
	if s := defaultMove(g, review, OutcomeChanges); s != "" {
		starts[startChanges] = s
	}
	if err := checkStartRoles(dir, starts); err != nil {
		return nil, true, err
	}
	return starts, true, nil
}

// startRoles are the roles whose lanes run each start key. A PR review the
// kernel starts on a followed PR loads review.pr when the pack has it, but
// a PR report lane the captain submits loads review, so report.pr needs
// both.
var startRoles = []struct {
	key   string
	roles []string
}{
	{StartDev, []string{RoleDev}},
	{startChanges, []string{RoleDev}},
	{StartFollow, []string{RoleDev}},
	{startFollowCI, []string{RoleDev}},
	{startFollowConflict, []string{RoleDev}},
	{StartReview, []string{RoleReview}},
	{StartPRReport, []string{RolePRReview, RoleReview}},
}

// checkStartRoles says which skill in starts a role whose lanes start with
// it doesn't carry, from the pack at dir, so those lanes' plugin would lack
// it. A role the pack doesn't have is skipped: no lane loads it.
func checkStartRoles(dir string, starts map[string]string) error {
	carried := map[string][]string{}
	for _, sr := range startRoles {
		skill := starts[sr.key]
		if skill == "" {
			continue
		}
		for _, role := range sr.roles {
			names, ok := carried[role]
			if !ok {
				has, err := HasRole(dir, role)
				if err != nil {
					return err
				}
				if has {
					list, err := RoleSkills(dir, role)
					if err != nil {
						return err
					}
					names = []string{}
					for _, s := range list {
						names = append(names, s.Name)
					}
				}
				carried[role] = names
			}
			if names != nil && !slices.Contains(names, skill) {
				return fmt.Errorf("registry.json graph: %s runs start with %s, but the %s role their lanes load doesn't carry it",
					sr.key, skill, role)
			}
		}
	}
	return nil
}

// ReviewSkill is the skill the kernel's review runs in g: the default done
// move of the skill clear_change starts, or review when that names none.
// The review round caps are the loop moves out of it.
func (g Graph) ReviewSkill() string {
	if dev := g.Entered("clear_change"); len(dev) == 1 {
		if s := defaultMove(g, dev[0], OutcomeDone); s != "" {
			return s
		}
	}
	return Starts[StartReview]
}

// defaultMove is the skill the default move out of skill takes when it
// ends with outcome before delivery, or "" when that move ends at a
// terminal or there is none.
func defaultMove(g Graph, skill, outcome string) string {
	for _, m := range g.Next(skill, outcome, Undelivered) {
		if m.Default && m.To != MoveEnd && m.To != MoveUser {
			return m.To
		}
	}
	return ""
}

// Record is the start context to skill map a lane keeps, as
// lanes.skills_start: the contexts its runs can take whose skill in starts
// the built plugin in pluginDir has, and the model can invoke. It is "{}"
// when there are none, so it is never "", which marks a lane from before
// starting skills. A skill is only a hint, so one Record can't read counts
// as absent, with a warning to log: the starting-skill check never refuses
// a launch itself. LaneDir's pack validation and build run first, though,
// and can refuse a role with a SKILL.md whose frontmatter doesn't parse.
// The exception is the review role on a pin with no recorded reviewer
// presence: an invalid one loads no pack.
func Record(pluginDir string, l *store.Lane, starts map[string]string) (rec string, warnings []string) {
	m := map[string]string{}
	for _, ctx := range laneContexts(l) {
		skill := starts[ctx]
		if ctx == StartReport {
			skill = ReportSkill(l)
		}
		if skill == "" {
			continue
		}
		ok, warn := hasSkill(pluginDir, skill)
		if warn != "" {
			warnings = append(warnings, warn)
		}
		// The captain's report skill picked the lane's role, so the lane
		// keeps it, and a retry loads that role again. ReportDir refused
		// the launch already if the model can't invoke it.
		if ok || ctx == StartReport {
			m[ctx] = skill
		}
	}
	b, _ := json.Marshal(m) // a map of strings always encodes
	return string(b), warnings
}

// ReportStart is the skills_start a report lane submitted with skill
// records until its first launch, which keeps it in the lane's full map.
func ReportStart(skill string) string {
	b, _ := json.Marshal(map[string]string{StartReport: skill})
	return string(b)
}

// ReportSkill is the skill report lane l was submitted to start with, or ""
// for none: the report entry in its skills_start.
func ReportSkill(l *store.Lane) string {
	if l.Pack != lane.KindReport || l.SkillsStart == "" {
		return ""
	}
	var m map[string]string
	if json.Unmarshal([]byte(l.SkillsStart), &m) != nil {
		return ""
	}
	return m[StartReport]
}

// Start is the skill lane l, which recorded starts, runs its next run
// with, or "". A dev run after its review asked for changes takes the
// review's changes move, and a follow round its kind's skill. A round of
// several kinds takes its first kind's (review comments come first), and
// note says when another kind names a different skill. A record it can't
// parse names none, and is an error to log.
func Start(recorded string, l *store.Lane) (skill, note string, err error) {
	ctx := StartContext(l)
	if recorded == "" || ctx == "" {
		return "", "", nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(recorded), &m); err != nil {
		return "", "", fmt.Errorf("skills_start %q: %w", recorded, err)
	}
	switch ctx {
	case StartDev:
		if s := m[startChanges]; s != "" && len(l.ReviewCycle.History) > 0 {
			return s, "", nil
		}
	case StartFollow:
		kinds := strings.Split(l.FollowRound, ",")
		pick := func(kind string) string {
			if s := m[roundKey[kind]]; s != "" {
				return s
			}
			return m[StartFollow]
		}
		skill = pick(kinds[0])
		for _, kind := range kinds[1:] {
			if s := pick(kind); s != skill {
				note = fmt.Sprintf("a follow round of kinds %s starts with %s, the %s kind's skill, though the %s kind's trigger names %s",
					l.FollowRound, skill, kinds[0], kind, s)
				break
			}
		}
		return skill, note, nil
	}
	return m[ctx], "", nil
}

// hasSkill says whether the plugin has a skill named name, in the dir of
// that name as the harnesses expect, that the model can invoke. warn says
// why a skill that is there in some form counts as absent.
func hasSkill(pluginDir, name string) (ok bool, warn string) {
	return invocable(filepath.Join(pluginDir, "skills", name, "SKILL.md"), name)
}

// invocable says whether the SKILL.md at p names skill name and lets the
// model invoke it. warn says why one that is there counts as absent.
func invocable(p, name string) (ok bool, warn string) {
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, ""
	} else if err != nil {
		return false, fmt.Sprintf("skill %s counts as absent: %v", name, err)
	}
	var meta struct {
		Name    string
		NoModel bool `yaml:"disable-model-invocation"`
	}
	if err := frontmatter(b, &meta); err != nil {
		return false, fmt.Sprintf("skill %s counts as absent: %s: %v", name, p, err)
	}
	switch {
	case meta.Name != name:
		return false, fmt.Sprintf("skill %s counts as absent: %s names skill %q", name, p, meta.Name)
	case meta.NoModel:
		return false, fmt.Sprintf("skill %s counts as absent: %s sets disable-model-invocation", name, p)
	}
	return true, ""
}

// PluginName is the name in the plugin's manifest, which Claude Code puts
// before its skills' names, or the dir's name.
func PluginName(dir string) string {
	var m struct{ Name string }
	if b, err := os.ReadFile(filepath.Join(dir, ".claude-plugin", "plugin.json")); err == nil &&
		json.Unmarshal(b, &m) == nil && m.Name != "" {
		return m.Name
	}
	return filepath.Base(dir)
}
