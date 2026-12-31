package captain

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// WorkspaceChange adds a workspace or changes one. A nil field keeps the
// workspace's setting, and an empty default clears it.
type WorkspaceChange struct {
	Name  string
	Scope *string
	// Dirs replaces the checkout dirs when not nil; an empty list clears them.
	Dirs []string
	// Accounts are host=login entries that set the login for a host;
	// host=none drops the host.
	Accounts []string
	MaxLive  *int
	// MaxOpenPRs and MaxWait set the attention budget's caps. MaxWait is a
	// duration such as 24h. 0, or an empty MaxWait, clears a cap.
	MaxOpenPRs *int
	MaxWait    *string

	Harness, Model, ReasoningEffort                   *string
	ReviewHarness, ReviewModel, ReviewReasoningEffort *string
}

var hostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]+)?$`)

// apply puts ch on w, checking each value but the dirs, which the store
// checks against the other workspaces.
func (ch WorkspaceChange) apply(w *store.Workspace) error {
	if ch.Scope != nil {
		w.Scope = strings.TrimSpace(*ch.Scope)
	}
	if ch.Dirs != nil {
		w.Dirs = nil
		for _, d := range ch.Dirs {
			if d = strings.TrimSpace(d); d != "" {
				w.Dirs = append(w.Dirs, expandHome(d))
			}
		}
	}
	for _, a := range ch.Accounts {
		host, login, ok := strings.Cut(strings.TrimSpace(a), "=")
		switch {
		case !ok || !hostRe.MatchString(host):
			return fmt.Errorf("bad account %q: give HOST=LOGIN, such as github.com=octocat, or HOST=none to drop it", a)
		case login == "none":
			delete(w.Accounts, host)
		case !devlane.ValidAccount(login):
			return fmt.Errorf("bad account %q: %s is not a GitHub login", a, login)
		default:
			if w.Accounts == nil {
				w.Accounts = map[string]string{}
			}
			w.Accounts[host] = login
		}
	}
	if ch.MaxLive != nil {
		w.MaxLive = *ch.MaxLive
	}
	if ch.MaxOpenPRs != nil {
		w.MaxOpenPRs = *ch.MaxOpenPRs
	}
	if ch.MaxWait != nil {
		wait, err := parseMaxWait(*ch.MaxWait)
		if err != nil {
			return err
		}
		w.MaxWait = wait
	}
	d := &w.Defaults
	for _, f := range []struct{ to, from *string }{{&d.Harness, ch.Harness}, {&d.Model, ch.Model},
		{&d.ReasoningEffort, ch.ReasoningEffort}, {&d.ReviewHarness, ch.ReviewHarness}, {&d.ReviewModel, ch.ReviewModel},
		{&d.ReviewReasoningEffort, ch.ReviewReasoningEffort}} {
		if f.from != nil {
			*f.to = strings.TrimSpace(*f.from)
		}
	}
	if err := supervisor.ValidateReviewHarness(d.ReviewHarness); err != nil {
		return err
	}
	for _, hm := range [][3]string{{d.Harness, d.Model, d.ReasoningEffort},
		{d.ReviewHarness, d.ReviewModel, d.ReviewReasoningEffort}} {
		if err := supervisor.ValidateHarnessModel(hm[0], hm[1]); err != nil {
			return err
		}
		if err := supervisor.ValidateHarnessEffort(hm[0], hm[2]); err != nil {
			return err
		}
	}
	return nil
}

// expandHome turns a leading ~ into the user's home, as a shell would for
// -dirs ~/src, since a tool call's dirs see no shell.
func expandHome(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(h, strings.TrimPrefix(p, "~"))
}

// AddWorkspace adds a named workspace, with its root at
// $AK_HOME/workspaces/<name>.
func (c *Service) AddWorkspace(ch WorkspaceChange) (string, error) {
	w := &store.Workspace{Name: ch.Name, CreatedAt: c.now()}
	if err := ch.apply(w); err != nil {
		return "", err
	}
	if err := c.S.Tx(func(tx *sql.Tx) error { return store.AddWorkspace(tx, c.Home, w) }); err != nil {
		return "", err
	}
	return c.workspaceDone("added", w.Name)
}

// SetWorkspace changes a named workspace's settings.
func (c *Service) SetWorkspace(ch WorkspaceChange) (string, error) {
	err := c.S.Tx(func(tx *sql.Tx) error {
		w, err := namedWorkspace(tx, ch.Name)
		if err != nil {
			return err
		}
		if err := ch.apply(w); err != nil {
			return err
		}
		return store.SetWorkspaceConfig(tx, w)
	})
	if err != nil {
		return "", err
	}
	return c.workspaceDone("updated", ch.Name)
}

// namedWorkspace is the active workspace called name, other than default,
// which has no settings of its own.
func namedWorkspace(q store.Q, name string) (*store.Workspace, error) {
	if name == store.DefaultWorkspace {
		return nil, fmt.Errorf("workspace %s holds every repo not homed elsewhere and has no settings: "+
			"add_workspace makes a named one", name)
	}
	w, err := store.WorkspaceByName(q, name)
	if errors.Is(err, store.ErrNotFound) || err == nil && w.Status != "active" {
		return nil, fmt.Errorf("workspace %s doesn't exist. list_workspaces shows the ones that do", name)
	}
	return w, err
}

func (c *Service) workspaceDone(verb, name string) (string, error) {
	out, err := c.ShowWorkspace(name)
	if err != nil {
		return "", err
	}
	return verb + " " + out + "\nRepos under its dirs are homed in it when add_repo registers them, and add_repo " +
		"-origin with this workspace clones under its first dir. The kernel's GitHub calls for a repo homed in it " +
		"run as its account for the origin's host, unless the repo has its own. Its defaults and max_live apply " +
		"to its lanes.", nil
}

// ListWorkspaces lists the workspaces that aren't removed.
func (c *Service) ListWorkspaces() (string, error) {
	ws, err := store.ListWorkspaces(c.S.DB)
	if err != nil {
		return "", err
	}
	repos, err := store.ListRepos(c.S.DB)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for i := range ws {
		if ws[i].Status != "removed" {
			c.writeWorkspace(&b, &ws[i], repos)
		}
	}
	if len(ws) == 1 {
		b.WriteString("no named workspaces. add_workspace makes one, with the checkout dirs its repos live in.\n")
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// ShowWorkspace describes one workspace.
func (c *Service) ShowWorkspace(name string) (string, error) {
	w, err := store.WorkspaceByName(c.S.DB, name)
	if errors.Is(err, store.ErrNotFound) {
		return "", fmt.Errorf("workspace %s doesn't exist. list_workspaces shows the ones that do", name)
	} else if err != nil {
		return "", err
	}
	repos, err := store.ListRepos(c.S.DB)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	c.writeWorkspace(&b, w, repos)
	return strings.TrimRight(b.String(), "\n"), nil
}

func (c *Service) writeWorkspace(b *strings.Builder, w *store.Workspace, repos []store.Repo) {
	fmt.Fprintf(b, "workspace %s", w.Name)
	if w.Status != "active" {
		fmt.Fprintf(b, " (%s)", w.Status)
	}
	b.WriteString("\n")
	if w.ID == 0 {
		b.WriteString("  every repo not homed in a named workspace\n")
	} else {
		fmt.Fprintf(b, "  root: %s\n", w.Dir(c.Home))
	}
	if w.Scope != "" {
		fmt.Fprintf(b, "  scope: %s\n", w.Scope)
	}
	if len(w.Dirs) > 0 {
		fmt.Fprintf(b, "  dirs: %s\n", strings.Join(w.Dirs, ", "))
	}
	if len(w.Accounts) > 0 {
		var hosts []string
		for h, l := range w.Accounts {
			hosts = append(hosts, h+"="+l)
		}
		sort.Strings(hosts)
		fmt.Fprintf(b, "  github accounts: %s\n", strings.Join(hosts, ", "))
	}
	d := w.Defaults
	if d != (store.WorkspaceDefaults{}) {
		fmt.Fprintf(b, "  defaults: harness: %s, model: %s, reasoning effort: %s\n", firstOf(d.Harness, "unset"),
			firstOf(d.Model, "unset"), firstOf(d.ReasoningEffort, "unset"))
		fmt.Fprintf(b, "  review defaults: harness: %s, model: %s, reasoning effort: %s\n",
			firstOf(d.ReviewHarness, "unset"), firstOf(d.ReviewModel, "unset"), firstOf(d.ReviewReasoningEffort, "unset"))
	}
	if w.MaxLive > 0 {
		fmt.Fprintf(b, "  max live lanes: %d\n", w.MaxLive)
	}
	if w.MaxOpenPRs > 0 {
		fmt.Fprintf(b, "  max open PRs: %d\n", w.MaxOpenPRs)
	}
	if w.MaxWait > 0 {
		fmt.Fprintf(b, "  max wait: %s\n", shortDuration(time.Duration(w.MaxWait)*time.Second))
	}
	var names []string
	for _, r := range repos {
		if r.WorkspaceID == w.ID {
			names = append(names, r.Name)
		}
	}
	if len(names) > 0 {
		fmt.Fprintf(b, "  repos: %s\n", strings.Join(names, ", "))
	} else {
		b.WriteString("  repos: none\n")
	}
}

// AdoptWorkspace homes every registered repo under the dirs of the named
// workspace in it, and moves those repos' open lanes and queued submits
// there. It moves no files: lanes keep their worktrees and deliver from
// them. It's refused while a supervisor from before workspaces leads.
func (c *Service) AdoptWorkspace(name string) (string, error) {
	if err := supervisor.WorkspaceLeader(c.S.DB); err != nil {
		return "", fmt.Errorf("nothing adopted: %w", err)
	}
	var b strings.Builder
	err := c.S.Tx(func(tx *sql.Tx) error {
		w, err := namedWorkspace(tx, name)
		if err != nil {
			return err
		}
		if len(w.Dirs) == 0 {
			return fmt.Errorf("workspace %s has no dirs, so no repo is under them: ak workspace set %s -dirs D,D "+
				"names them", name, name)
		}
		repos, err := store.ListRepos(tx)
		if err != nil {
			return err
		}
		var names []string
		var lanes, submits int64
		for _, r := range repos {
			at, err := store.WorkspaceForDir(tx, r.Path)
			if errors.Is(err, store.ErrNotFound) || err == nil && at.ID != w.ID {
				continue
			} else if err != nil {
				return err
			}
			if err := store.SetRepoWorkspace(tx, r.Name, w.ID); err != nil {
				return err
			}
			l, s, err := store.MoveRepoWork(tx, w.ID, r.Path)
			if err != nil {
				return err
			}
			names, lanes, submits = append(names, r.Name), lanes+l, submits+s
		}
		if len(names) == 0 {
			fmt.Fprintf(&b, "no registered repo is under the dirs of workspace %s (%s); nothing changed.", name,
				strings.Join(w.Dirs, ", "))
			return nil
		}
		fmt.Fprintf(&b, "workspace %s adopted repos %s, with %d open lanes and %d queued submits. No files moved: "+
			"lanes keep their worktrees and deliver from them.", name, strings.Join(names, ", "), lanes, submits)
		return nil
	})
	return b.String(), err
}

// parseMaxWait reads a max_wait cap, such as 24h, as seconds. 0 or "" is no cap.
func parseMaxWait(s string) (int64, error) {
	if s = strings.TrimSpace(s); s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 || d > 0 && d < time.Second {
		return 0, fmt.Errorf("bad max_wait %q: give a duration of a second or more, such as 24h, or 0 for no cap", s)
	}
	return int64(d / time.Second), nil
}
