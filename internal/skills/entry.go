package skills

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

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

// Starts maps each start context to the skill a run in it starts with, in the plugin
// the lane loads. A report lane that is not on a PR has none. It is the map
// the supervisor passes Record unless its config names another. Lanes record
// their map at their first launch with a pack, so a change here reaches only
// new lanes.
var Starts = map[string]string{
	StartDev:      "implement",
	StartFollow:   "pr-fix",
	StartReview:   "review",
	StartPRReport: "review-pr",
}

// laneContexts are the start contexts a lane's runs can take, its first
// run's first.
func laneContexts(l *store.Lane) []string {
	switch l.Pack {
	case lane.KindDev:
		return []string{StartDev, StartFollow}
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

// Start is the skill a lane that recorded starts runs in context ctx with,
// or "". A record it can't parse names none, and is an error to log.
func Start(recorded, ctx string) (string, error) {
	if recorded == "" || ctx == "" {
		return "", nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(recorded), &m); err != nil {
		return "", fmt.Errorf("skills_start %q: %w", recorded, err)
	}
	return m[ctx], nil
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
