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
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// submitSkills checks only the setup's adapter here. The supervisor checks
// every adapter at launch, including a reviewer pack that needs cloning again.
// A report submitted with a skill loads the pack whenever one is pinned.
func (c *Service) submitSkills(kind, harness, skill string) (bool, error) {
	if skills.KindRole(kind) == "" || harness != "" && (c.Setup == nil || harness != c.Setup.Harness.Name()) {
		return false, nil
	}
	if kind == lane.KindDev {
		return true, nil
	}
	p, pinned, err := skills.Current(c.S.DB)
	if err != nil || !pinned || skill != "" {
		return pinned, err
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

// PinSkills pins tag of the skills pack at path in repo ("" is the default
// repo, and its root), so lanes that launch from now on load that version.
// With no tag it reports the pin.
func (c *Service) PinSkills(tag, repo, path string) (string, error) {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		if repo != "" || path != "" {
			return "", fmt.Errorf("repo and path need a tag to pin")
		}
		return c.SkillsText()
	}
	p, err := skills.Fetch(c.Home, strings.TrimSpace(repo), strings.TrimSpace(path), tag)
	if err != nil {
		return "", err
	}
	if err := c.S.Tx(func(tx *sql.Tx) error {
		if l, err := store.CurrentLeader(tx); err == nil {
			if proc.Alive(l.PID, l.PIDStart) && (!l.Skills || p.Reviewer == skills.ReviewerPresent && !l.ReviewerSkills) {
				return fmt.Errorf("the running supervisor (pid %d) was started by an older ak, which cannot load "+
					"the requested worker or reviewer skills pack. Ask the user before restarting it with this ak, then pin again", l.PID)
			}
			if proc.Alive(l.PID, l.PIDStart) && p.Path != "" && !l.SkillsPath {
				return fmt.Errorf("the running supervisor (pid %d) was started by an older ak, which can't load a skills pack "+
					"from a dir of its repo. Ask the user before restarting it with this ak, then pin again", l.PID)
			}
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		return skills.Save(tx, p)
	}); err != nil {
		return "", err
	}
	return fmt.Sprintf("skills: pinned %s from %s.\nNew dev lanes load the dev role's skills. Report and review lanes load "+
		"the review role's skills when present, and a report submitted with a skill loads the role that carries it. Judge lanes load no pack. "+
		"Lanes already launched keep the version they started with.\n%s",
		skills.Short(p.Version()), pinSource(p), contractLine()), nil
}

// pinSource is where p's pack comes from: its repo, and its dir there when
// it isn't the root.
func pinSource(p skills.Pin) string {
	if p.Path == "" {
		return p.Repo
	}
	return p.Repo + ", dir " + p.Path
}

// contractLine names the skills pack contract this kernel publishes.
func contractLine() string {
	return fmt.Sprintf("contract: this kernel publishes skills pack contract %d (ak skills contract)\n", skills.ContractVersion)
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
	return fmt.Sprintf("skills: %s from %s\nclone: %s\n%s", skills.Short(p.Version()), pinSource(p), skills.PackRoot(c.Home, p), contractLine()), nil
}

// SkillsNext reports the moves the pinned pack's skill graph takes after
// skill ends with outcome ("" is done): defaults first, each with the lane
// state it needs, whether it needs the user's yes, and a loop's cap.
func (c *Service) SkillsNext(skill, outcome string) (string, error) {
	skill, outcome = strings.TrimSpace(skill), strings.TrimSpace(outcome)
	if skill == "" {
		return "", fmt.Errorf("skills next needs a skill")
	}
	if outcome == "" {
		outcome = skills.OutcomeDone
	}
	p, ok, err := skills.Current(c.S.DB)
	if err != nil {
		return "", err
	}
	if !ok {
		return "skills: no skills pack pinned, so there is no skill graph to read.\n", nil
	}
	v := skills.Short(p.Version())
	g, ok, err := skills.ReadGraph(skills.PackRoot(c.Home, p))
	switch {
	case err != nil:
		return "", fmt.Errorf("skills %s: %w", v, err)
	case !ok && g.Version != 0:
		return fmt.Sprintf("skills %s: its skill graph is version %d, and this kernel reads version %d.\n", v, g.Version, skills.GraphVersion), nil
	case !ok:
		return fmt.Sprintf("skills %s: the pack has no skill graph.\n", v), nil
	}
	moves := g.Next(skill, outcome, "")
	if len(moves) == 0 {
		return fmt.Sprintf("skills %s: the skill graph has no move after %s %s.\n", v, skill, outcome), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "skills %s: after %s %s\n", v, skill, outcome)
	for _, m := range moves {
		var notes []string
		if m.When != "" {
			notes = append(notes, "when "+string(m.When))
		}
		if m.Loop {
			limit, onLimit, ok := g.Cap()
			if m.Limit > 0 {
				limit, ok = m.Limit, true
			}
			if ok {
				notes = append(notes, fmt.Sprintf("loop: cap %d, then %s", limit, firstOf(m.OnLimit, firstOf(onLimit, skills.OnLimitAskUser))))
			}
		}
		fmt.Fprintf(&b, "  %s\n", moveText(m, notes...))
	}
	return b.String(), nil
}

// moveText is a move as the captain reads it: its target, whether it's the
// default, whether it needs the user's yes, then notes in brackets.
func moveText(m skills.Move, notes ...string) string {
	s := m.To
	if m.Default {
		s += " (default)"
	}
	if m.Guard == skills.GuardUser {
		notes = append([]string{"needs user"}, notes...)
	}
	for _, n := range notes {
		s += " [" + n + "]"
	}
	return s
}

// NextMoves lists the moves after dev lane l's last review: the moves the
// graph in l's own pack takes from that review's verdict, in l's delivery
// state, with the review rounds used of l's cap on a loop: those since
// the cycle last reset, as the supervisor counts them. It is "" before
// a review, or when l's pack has no graph the kernel reads (the supervisor
// logs why).
func NextMoves(q store.Q, home string, l *store.Lane) (string, error) {
	h := l.ReviewCycle.History
	if l.Pack != lane.KindDev || len(h) == 0 {
		return "", nil
	}
	g, ok, err := supervisor.LaneGraph(home, l)
	if err != nil || !ok {
		return "", nil
	}
	st := supervisor.ReviewState(l)
	var parts []string
	limit := 0
	for _, m := range g.Next(g.ReviewSkill(), h[len(h)-1].Verdict, st) {
		var notes []string
		if m.Loop {
			if limit == 0 {
				if limit, err = supervisor.ReviewRoundCap(q, home, l); err != nil {
					return "", err
				}
			}
			notes = append(notes, fmt.Sprintf("review round %d of %d", len(h)-l.ReviewCycle.Since, limit))
		}
		parts = append(parts, moveText(m, notes...))
	}
	return strings.Join(parts, ", "), nil
}
