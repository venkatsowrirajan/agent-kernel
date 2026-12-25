package captain

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// submitSkills checks only the setup's adapter here. The supervisor checks
// every adapter at launch, including a reviewer pack that needs cloning again.
func (c *Service) submitSkills(kind, harness string) (bool, error) {
	if skills.KindRole(kind) == "" || harness != "" && (c.Setup == nil || harness != c.Setup.Harness.Name()) {
		return false, nil
	}
	if kind == lane.KindDev {
		return true, nil
	}
	p, pinned, err := skills.Current(c.S.DB)
	if err != nil || !pinned {
		return false, err
	}
	switch p.Reviewer {
	case skills.ReviewerAbsent:
		return false, nil
	case skills.ReviewerPresent:
		return true, nil
	}
	role, err := skills.LaneRole(c.Home, p, kind, false)
	return role != "", err
}

// PinSkills pins tag of the skills pack in repo ("" is the default repo), so
// lanes that launch from now on load that version. With no tag it reports the
// pin.
func (c *Service) PinSkills(tag, repo string) (string, error) {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		if repo != "" {
			return "", fmt.Errorf("repo needs a tag to pin")
		}
		return c.SkillsText()
	}
	p, err := skills.Fetch(c.Home, strings.TrimSpace(repo), tag)
	if err != nil {
		return "", err
	}
	if err := c.S.Tx(func(tx *sql.Tx) error {
		if l, err := store.CurrentLeader(tx); err == nil {
			if proc.Alive(l.PID, l.PIDStart) && (!l.Skills || p.Reviewer == skills.ReviewerPresent && !l.ReviewerSkills) {
				return fmt.Errorf("the running supervisor (pid %d) was started by an older ak, which cannot load "+
					"the requested worker or reviewer skills pack. Ask the user before restarting it with this ak, then pin again", l.PID)
			}
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		return skills.Save(tx, p)
	}); err != nil {
		return "", err
	}
	return fmt.Sprintf("skills: pinned %s from %s.\nNew dev lanes load the dev role's skills. Report and review lanes load "+
		"the review role's skills when present. Judge lanes load no pack. "+
		"Lanes already launched keep the version they started with.\n",
		skills.Short(p.Version()), p.Repo), nil
}

// UnpinSkills clears the pin, so lanes that launch from now on load no pack.
func (c *Service) UnpinSkills() (string, error) {
	p, ok, err := skills.Unpin(c.S.DB)
	if err != nil {
		return "", err
	}
	if !ok {
		return "skills: none pinned, so there was nothing to unpin.\n", nil
	}
	return fmt.Sprintf("skills: unpinned %s.\nLanes that launch from now on load no skills pack. "+
		"Lanes already launched keep the version they started with.\n", skills.Short(p.Version())), nil
}

// SkillsText reports the pin.
func (c *Service) SkillsText() (string, error) {
	p, ok, err := skills.Current(c.S.DB)
	if err != nil {
		return "", err
	}
	if !ok {
		return fmt.Sprintf("skills: none pinned. New workers launch with no skills pack.\n"+
			"next: pin_skills TAG pins a tag of %s.\n", skills.DefaultRepo), nil
	}
	return fmt.Sprintf("skills: %s from %s\nclone: %s\n", skills.Short(p.Version()), p.Repo, skills.Dir(c.Home, p)), nil
}
