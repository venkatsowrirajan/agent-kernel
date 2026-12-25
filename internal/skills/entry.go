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

// Starting skill roles: what a lane's run is doing, which picks the pack
// skill its prompt tells the worker to start with. lanes.skills_start
// stores them. They match the context names of the role registry proposed
// for the skills pack (software-factory-skills PR 22), which no pack
// release has yet.
const (
	RoleDev      = "dev"        // a dev lane's run outside a follow round
	RoleFollow   = "dev.follow" // a dev lane's follow or steer round, or a retry of one
	RoleReview   = "review"     // the kernel's review of a lane's change
	RolePRReport = "report.pr"  // a report lane on a PR
)

// Starts maps each role to the skill a run in it starts with, in the plugin
// the lane loads. A report lane that is not on a PR has none. It is the map
// the supervisor passes Record unless its config names another. Lanes record
// their map at their first launch with a pack, so a change here reaches only
// new lanes.
var Starts = map[string]string{
	RoleDev:      "implement",
	RoleFollow:   "pr-fix",
	RoleReview:   "review",
	RolePRReport: "review-pr",
}

// laneRoles are the roles a lane's runs can take, its first run's first.
func laneRoles(l *store.Lane) []string {
	switch l.Pack {
	case lane.KindDev:
		return []string{RoleDev, RoleFollow}
	case lane.KindReview:
		return []string{RoleReview}
	case lane.KindReport:
		if l.PR > 0 {
			return []string{RolePRReport}
		}
	}
	return nil
}

// Role is the role of a lane's next run, or "" when it has none: the
// lane's first role, or its follow role in a follow or steer round.
func Role(l *store.Lane) string {
	roles := laneRoles(l)
	switch {
	case len(roles) == 0:
		return ""
	case l.FollowRound != "" && slices.Contains(roles, RoleFollow):
		return RoleFollow
	}
	return roles[0]
}

// Record is the role to skill map a lane keeps, as lanes.skills_start: the
// roles its runs can take whose skill in starts the plugin in pluginDir has,
// and the model can invoke. It is "{}" when there are none, so it is never
// "", which marks a lane from before starting skills. A skill is only a
// hint, so one Record can't read counts as absent, with a warning to log:
// the starting-skill check never refuses a launch itself. LaneDir's pack
// validation runs first, though, and can refuse a plugin with a SKILL.md
// whose frontmatter doesn't parse. The exception is a reviewer plugin on a
// pin with no recorded reviewer presence: an invalid one loads no pack.
func Record(pluginDir string, l *store.Lane, starts map[string]string) (rec string, warnings []string) {
	m := map[string]string{}
	for _, role := range laneRoles(l) {
		skill := starts[role]
		if skill == "" {
			continue
		}
		ok, warn := hasSkill(pluginDir, skill)
		if warn != "" {
			warnings = append(warnings, warn)
		}
		if ok {
			m[role] = skill
		}
	}
	b, _ := json.Marshal(m) // a map of strings always encodes
	return string(b), warnings
}

// Start is the skill a lane that recorded starts runs in role with, or "".
// A record it can't parse names none, and is an error to log.
func Start(recorded, role string) (string, error) {
	if recorded == "" || role == "" {
		return "", nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(recorded), &m); err != nil {
		return "", fmt.Errorf("skills_start %q: %w", recorded, err)
	}
	return m[role], nil
}

// hasSkill says whether the plugin has a skill named name, in the dir of
// that name as the harnesses expect, that the model can invoke. warn says
// why a skill that is there in some form counts as absent.
func hasSkill(pluginDir, name string) (ok bool, warn string) {
	p := filepath.Join(pluginDir, "skills", name, "SKILL.md")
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
