package skills

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Starting skill roles: what a lane's run is doing, which picks the pack
// skill its prompt tells the worker to start with.
const (
	RoleDev      = "dev"       // a dev lane's first round, or a retry
	RoleFollow   = "follow"    // a dev lane's round fixing its PR's comments, checks or conflicts
	RoleReview   = "review"    // the kernel's review of a lane's change
	RolePRReport = "pr-report" // a report lane on a PR
)

// Starts maps each role to the skill a run in it starts with, in the plugin
// the lane loads. A report lane that is not on a PR has none. Lanes record
// their map at their first launch with a pack (see Record), so a change here
// reaches only new lanes. Tests swap it.
var Starts = map[string]string{
	RoleDev:      "implement",
	RoleFollow:   "pr-fix",
	RoleReview:   "review",
	RolePRReport: "review-pr",
}

// laneRoles are the roles a lane's runs can take.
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

// Role is the role of a lane's next run, or "" when it has none.
func Role(l *store.Lane) string {
	switch l.Pack {
	case lane.KindDev:
		if l.FollowRound != "" {
			return RoleFollow
		}
		return RoleDev
	case lane.KindReview:
		return RoleReview
	case lane.KindReport:
		if l.PR > 0 {
			return RolePRReport
		}
	}
	return ""
}

// Record is the role to skill map a lane keeps, as lanes.skills_start: the
// roles its runs can take whose skill in Starts the plugin in pluginDir has,
// and the model can invoke. It is "{}" when there are none, so it is never
// "", which marks a lane from before starting skills.
func Record(pluginDir string, l *store.Lane) (string, error) {
	m := map[string]string{}
	for _, role := range laneRoles(l) {
		skill := Starts[role]
		if skill == "" {
			continue
		}
		ok, err := hasSkill(pluginDir, skill)
		if err != nil {
			return "", err
		}
		if ok {
			m[role] = skill
		}
	}
	b, err := json.Marshal(m)
	return string(b), err
}

// Start is the skill a lane that recorded starts runs in role with, or "".
func Start(recorded, role string) string {
	var m map[string]string
	if recorded == "" || role == "" || json.Unmarshal([]byte(recorded), &m) != nil {
		return ""
	}
	return m[role]
}

// hasSkill says whether the plugin has a skill named name, in the dir of
// that name as the harnesses expect, that the model can invoke.
func hasSkill(pluginDir, name string) (bool, error) {
	b, err := os.ReadFile(filepath.Join(pluginDir, "skills", name, "SKILL.md"))
	if os.IsNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	rest, ok := bytes.CutPrefix(b, []byte("---\n"))
	fm, _, closed := bytes.Cut(rest, []byte("\n---\n"))
	var meta struct {
		Name    string
		NoModel bool `yaml:"disable-model-invocation"`
	}
	if !ok || !closed || yaml.Unmarshal(fm, &meta) != nil {
		return false, nil
	}
	return meta.Name == name && !meta.NoModel, nil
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
