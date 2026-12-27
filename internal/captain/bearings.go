package captain

import "github.com/venkatsowrirajan/agent-kernel/internal/bearings"

// Bearings reads the whole current state without starting a supervisor,
// contacting the forge or advancing the catch-up mark. It covers workspace,
// as scope reads it.
func (c *Service) Bearings(repo, since, workspace string) (*bearings.Report, error) {
	sc, err := c.scope(workspace)
	if err != nil {
		return nil, err
	}
	o := bearings.Options{Now: c.now(), Repo: repo}
	if !sc.all() {
		o.Workspace = &sc.id
	}
	if since != "" {
		at, err := ParseSince(since, o.Now)
		if err != nil {
			return nil, err
		}
		o.Since = &at
	}
	return bearings.Snapshot(c.S, o)
}
