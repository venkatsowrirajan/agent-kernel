package captain

import (
	"fmt"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// Adopt enrolls PR pr of repo. reviewOnly follows it, a fork's too, only to
// review each new head, and never pushes to it.
func (c *Service) Adopt(repo string, pr int, reviewOnly bool) (string, error) {
	cmd := supervisor.Command{Repo: repo, PR: pr, ReviewOnly: reviewOnly, SessionWorkspace: c.sessionWorkspace()}
	gh := ""
	if c.Setup != nil {
		gh = c.Setup.GH
	}
	if err := supervisor.CheckAccount(c.S.DB, gh, cmd); err != nil {
		return "", err
	}
	note := c.ensureNote()
	cursor, err := store.MaxAttention(c.S.DB)
	if err != nil {
		return "", err
	}
	adopt := c.adopt
	if adopt == nil {
		adopt = supervisor.Adopt
	}
	id, ev, err := adopt(c.S, c.now(), cmd)
	if err != nil {
		return "", err
	}
	res, _, err := c.verdict(ev)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s\n%s\nlane %s. Watch as below for new questions and follow-up outcomes.\n%s", note, res, id, c.watchLine(cursor, false, c.boundName())), nil
}
