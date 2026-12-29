package skills

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// ReportRoles are the roles a report lane's start skill can come from, in
// the order the kernel looks. Review comes first, so a skill the review role
// carries keeps the plugin report lanes load today.
var ReportRoles = []string{RoleReview, RoleDev, RoleCaptain}

// ReportRole is the role a report lane that starts with skill loads from the
// clone at dir: the first of ReportRoles that carries it. The skill must be
// an entry in the pack's graph (its registry entry has entry triggers) or a
// skill the model can invoke. The error says which check failed, for the
// captain to read.
func ReportRole(dir, skill string) (string, error) {
	if !ValidName(skill) {
		return "", fmt.Errorf("skill name %q isn't [a-z0-9-]", skill)
	}
	reg, _, err := readRegistry(dir)
	if err != nil {
		return "", err
	}
	for _, role := range ReportRoles {
		has, err := HasRole(dir, role)
		if err != nil {
			return "", err
		} else if !has {
			continue
		}
		list, err := RoleSkills(dir, role)
		var invalid invalidPluginError
		if errors.As(err, &invalid) {
			continue // a role the kernel can't build carries nothing
		} else if err != nil {
			return "", err
		}
		i := slices.IndexFunc(list, func(s Skill) bool { return s.Name == skill })
		if i < 0 {
			continue
		}
		if graphEntry(reg, skill) {
			return role, nil
		}
		ok, warn := invocable(filepath.Join(dir, list[i].Rel, "SKILL.md"), skill)
		if !ok {
			if warn == "" {
				warn = "skill " + skill + " has no SKILL.md"
			}
			return "", fmt.Errorf("%s, and it isn't an entry in the skill graph", warn)
		}
		return role, nil
	}
	if slices.ContainsFunc(reg.Skills, func(e registrySkill) bool { return e.Name == skill }) {
		return "", fmt.Errorf("skill %s is in no role the kernel builds (%s)", skill, strings.Join(ReportRoles, ", "))
	}
	return "", fmt.Errorf("the pack has no skill %s in its %s roles", skill, strings.Join(ReportRoles, ", "))
}

// graphEntry says whether the registry gives skill entry triggers: an
// "entry" with at least one "on". A shape the kernel doesn't know counts as
// none.
func graphEntry(reg registry, skill string) bool {
	for _, e := range reg.Skills {
		var entry struct {
			On []string `json:"on"`
		}
		if e.Name == skill && e.Entry != nil && json.Unmarshal(e.Entry, &entry) == nil && len(entry.On) > 0 {
			return true
		}
	}
	return false
}

// ReportDir builds the plugin a report lane that starts with skill loads
// into runDir/PackDir, from the role ReportRole picks, and returns its path.
func ReportDir(home string, p Pin, skill, runDir string) (string, error) {
	role, err := ReportRole(Dir(home, p), skill)
	if err != nil {
		return "", unavailable(p, err)
	}
	dst := filepath.Join(runDir, PackDir)
	return dst, Build(home, p, role, dst)
}
