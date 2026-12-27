package captain

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Binding is the workspace a captain session serves, and why. A session
// serves at most one workspace, and a live session holds its workspace
// against every other session (store.BindCaptainSession).
type Binding struct {
	// Workspace is the bound workspace, nil for an unbound session.
	Workspace *store.Workspace
	// From says where the binding came from, such as "AK_WORKSPACE".
	From string
	// Refused says why the binding the session asked for didn't take, or ""
	// when it took or none was asked for.
	Refused string
}

// Want is a binding asked for before any bind_workspace call: the name from
// ak mcp-captain -workspace or AK_WORKSPACE, and which of them gave it.
type Want struct {
	Name, From string
}

// WantFrom reads the binding asked for: the -workspace flag, else
// AK_WORKSPACE.
func WantFrom(flag string, getenv func(string) string) Want {
	if flag != "" {
		return Want{flag, "ak mcp-captain -workspace"}
	}
	if v := strings.TrimSpace(getenv("AK_WORKSPACE")); v != "" {
		return Want{v, "AK_WORKSPACE"}
	}
	return Want{}
}

// resolveBinding picks the workspace a session cs starts bound to: the one
// want names, else the one the same harness session was bound to before (a
// resume), else the one whose dirs hold cs.Cwd. It returns nil with no
// refusal for an unbound session, and nil with a refusal when want names no
// active workspace.
func resolveBinding(q store.Q, cs store.CaptainSession, want Want) (*store.Workspace, string, string, error) {
	switch want.Name {
	case "":
	case store.DefaultWorkspace:
		return nil, "", "", nil
	default:
		w, err := store.WorkspaceByName(q, want.Name)
		if errors.Is(err, store.ErrNotFound) || err == nil && w.Status != "active" {
			return nil, "", fmt.Sprintf("%s names workspace %s, which doesn't exist. list_workspaces shows the ones that do",
				want.From, want.Name), nil
		}
		return w, want.From, "", err
	}
	if cs.SessionID != "" {
		row, err := store.GetCaptainSession(q, cs)
		if err != nil {
			return nil, "", "", err
		}
		if row != nil && row.WorkspaceID != 0 {
			w, err := store.GetWorkspace(q, row.WorkspaceID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, "", "", err
			}
			if err == nil && w.Status == "active" {
				return w, "this session's earlier binding", "", nil
			}
		}
	}
	if cs.Cwd == "" {
		return nil, "", "", nil
	}
	w, err := store.WorkspaceForDir(q, cs.Cwd)
	if errors.Is(err, store.ErrNotFound) {
		return nil, "", "", nil
	}
	if err != nil {
		return nil, "", "", err
	}
	return w, "its directory " + cs.Cwd, "", nil
}

// HeldNote is the refusal for binding workspace name while h holds it: who
// holds it and how to free it.
func HeldNote(name string, h *store.CaptainSession, now int64) string {
	who := h.Harness
	if h.SessionID != "" {
		who += " session " + h.SessionID
	}
	return fmt.Sprintf("workspace %s is bound to another live captain session: %s, pid %d, in %s, last seen %s ago. "+
		"To free it, end that session or restart it bound elsewhere (a binding is released once its process is gone), "+
		"or bind this session to another workspace with bind_workspace",
		name, who, h.PID, h.Cwd, ago(now-h.SeenAt))
}

func (c *Service) alive() func(int, string) bool {
	if c.Alive != nil {
		return c.Alive
	}
	return proc.Alive
}

// bind binds the captain session to w (nil unbinds it) and records it in
// captain_sessions. A refusal leaves the binding as it was and returns why.
func (c *Service) bind(w *store.Workspace, from string) (string, error) {
	c.touchMu.Lock()
	defer c.touchMu.Unlock()
	id, now := int64(0), c.now()
	if w != nil {
		id = w.ID
	}
	var held *store.CaptainSession
	if err := c.S.Tx(func(tx *sql.Tx) error {
		var err error
		held, err = store.BindCaptainSession(tx, *c.Captain, id, now, c.alive())
		return err
	}); err != nil {
		return "", err
	}
	if held != nil {
		return HeldNote(w.Name, held, now), nil
	}
	c.Captain.WorkspaceID = id
	c.binding = Binding{Workspace: w, From: from}
	c.touched = now
	return "", nil
}

// BindAtStart binds the captain session as it starts, from want, an earlier
// binding of the same harness session or the session's directory, in that
// order. A binding that doesn't take leaves the session unbound and says why
// in Binding.Refused. A refused bind, or one asked for default, writes the
// session's row unbound. A session that asked for nothing and found no
// earlier binding or directory writes nothing.
func (c *Service) BindAtStart(want Want) error {
	if c.Captain == nil {
		return nil
	}
	w, from, refused, err := resolveBinding(c.S.DB, *c.Captain, want)
	if err != nil {
		return err
	}
	if w == nil {
		err := c.unbindRow() // a resumed session that was bound
		if want.Name != "" {
			// -workspace or AK_WORKSPACE named default or a workspace that
			// doesn't exist. The row says unbound from the start, so the
			// status line doesn't fall back to the session's directory.
			_, err = c.bind(nil, "")
		}
		c.setRefused(refused)
		return err
	}
	held, err := c.bind(w, from)
	if err != nil || held == "" {
		return err
	}
	// A session refused the workspace it asked for runs unbound. Its row says
	// so from the start, so the status line, which reads it before the first
	// tool call, doesn't fall back to the binding asked for, and a resumed
	// session's row no longer holds the workspace it had before.
	_, err = c.bind(nil, "")
	c.setRefused(from + " asked for workspace " + w.Name + ", but " + held)
	return err
}

// unbindRow clears the binding a resumed session's row still has from its
// earlier run, if any.
func (c *Service) unbindRow() error {
	row, err := store.GetCaptainSession(c.S.DB, *c.Captain)
	if err != nil || row == nil || row.WorkspaceID == 0 {
		return err
	}
	_, err = c.bind(nil, "")
	return err
}

func (c *Service) setRefused(why string) {
	c.touchMu.Lock()
	defer c.touchMu.Unlock()
	c.binding.Refused = why
}

// Bound is the session's binding.
func (c *Service) Bound() Binding {
	c.touchMu.Lock()
	defer c.touchMu.Unlock()
	return c.binding
}

// keepBinding checks that a bound session's row still names its workspace.
// A session whose row went stale (store.CaptainStale), say while its process
// was stopped, loses its workspace to the next session that asks. Then it
// binds again if no live session holds the workspace, and otherwise drops its
// binding and says why in Binding.Refused, so two sessions never both send
// lanes there.
func (c *Service) keepBinding() error {
	c.touchMu.Lock()
	defer c.touchMu.Unlock()
	w := c.binding.Workspace
	if w == nil {
		return nil
	}
	row, err := store.GetCaptainSession(c.S.DB, *c.Captain)
	if err != nil || row != nil && row.WorkspaceID == w.ID {
		return err
	}
	now := c.now()
	var held *store.CaptainSession
	if err := c.S.Tx(func(tx *sql.Tx) error {
		var err error
		held, err = store.BindCaptainSession(tx, *c.Captain, w.ID, now, c.alive())
		return err
	}); err != nil || held == nil {
		return err
	}
	c.Captain.WorkspaceID = 0
	c.binding = Binding{Refused: "this session served workspace " + w.Name + " until its row went stale, and now " +
		HeldNote(w.Name, held, now)}
	return nil
}

// sessionWorkspace is the workspace a submit from this session falls back
// to (supervisor.Command.SessionWorkspace), 0 for none. It checks the
// binding still holds first (keepBinding).
func (c *Service) sessionWorkspace() int64 {
	if c.Captain != nil {
		c.keepBinding() // on an error, the binding stays as it was
	}
	if b := c.Bound(); b.Workspace != nil {
		return b.Workspace.ID
	}
	return 0
}

// boundName is the bound workspace's name, "" for an unbound session.
// boundID is the bound workspace's id, 0 (default) when unbound.
func (c *Service) boundID() int64 {
	if w := c.Bound().Workspace; w != nil {
		return w.ID
	}
	return 0
}

func (c *Service) boundName() string {
	if w := c.Bound().Workspace; w != nil {
		return w.Name
	}
	return ""
}

// BindWorkspace binds the captain session to workspace name, or unbinds it
// for default. Another live session bound to name refuses it, and the
// session keeps the binding it had.
func (c *Service) BindWorkspace(name string) (string, error) {
	if c.Captain == nil {
		return "", errors.New("only a captain MCP server's session can be bound to a workspace")
	}
	var w *store.Workspace
	if name != store.DefaultWorkspace {
		var err error
		if w, err = store.WorkspaceByName(c.S.DB, name); errors.Is(err, store.ErrNotFound) || err == nil && w.Status != "active" {
			return "", fmt.Errorf("workspace %s doesn't exist. list_workspaces shows the ones that do", name)
		} else if err != nil {
			return "", err
		}
	}
	refused, err := c.bind(w, "bind_workspace")
	if err != nil {
		return "", err
	}
	if refused != "" {
		return "", fmt.Errorf("not bound: %s. %s", refused, c.boundLine(c.Bound()))
	}
	return c.Whoami()
}

// boundLine says which workspace the session serves.
func (c *Service) boundLine(b Binding) string {
	if b.Workspace == nil {
		return "This session isn't bound to a workspace, so a new lane of a repo not homed in one goes in default. " +
			"bind_workspace binds it."
	}
	return fmt.Sprintf("This session serves workspace %s (from %s), so a new lane of a repo not homed in a workspace goes in %s.",
		b.Workspace.Name, b.From, b.Workspace.Name)
}

// Whoami says which captain session this is and which workspace it serves.
func (c *Service) Whoami() (string, error) {
	if c.Captain == nil {
		return "This isn't a captain MCP server's session, so it serves no workspace.", nil
	}
	c.touchMu.Lock()
	b, cs := c.binding, *c.Captain
	c.touchMu.Unlock()
	who := "captain session: " + cs.Harness
	if cs.SessionID != "" {
		who += " " + cs.SessionID
	}
	out := fmt.Sprintf("%s in %s, pid %d.\n%s", who, cs.Cwd, cs.PID, c.boundLine(b))
	if b.Refused != "" {
		out += "\nNot bound as asked: " + b.Refused + "."
	}
	return out, nil
}

// bindInstructions is the MCP instructions' line on the binding, "" for an
// unbound session that asked for none, so its instructions read as before
// workspaces.
func (c *Service) bindInstructions() string {
	b := c.Bound()
	switch {
	case b.Workspace != nil:
		return "\n\nWorkspace: this session serves workspace " + b.Workspace.Name + " (whoami says more)."
	case b.Refused != "":
		return "\n\nWorkspace: this session isn't bound. " + b.Refused + "."
	}
	return ""
}

// SessionWorkspace is the workspace session cs's captain MCP server bound it
// to, as its stored row says, or nil when cs is nil, has no session id or
// isn't bound.
func SessionWorkspace(q store.Q, cs *store.CaptainSession) (*store.Workspace, error) {
	if cs == nil || cs.SessionID == "" {
		return nil, nil
	}
	row, err := store.GetCaptainSession(q, *cs)
	if err != nil || row == nil || row.WorkspaceID == 0 {
		return nil, err
	}
	return store.GetWorkspace(q, row.WorkspaceID)
}

// ServedWorkspace is the workspace session cs serves, read from q without
// writing. Once its captain MCP server has stored a row for it, that row
// decides, and a row with no workspace (unbound, or refused because another
// session holds the workspace) serves none. Before that, it is the one the
// server would bind it to as it starts. It is nil for an unbound session.
// Unlike BindingBanner, it doesn't ask whether another session holds the
// workspace.
func ServedWorkspace(q store.Q, cs store.CaptainSession, want Want) (*store.Workspace, error) {
	if !sessionIDPattern.MatchString(cs.SessionID) {
		cs.SessionID = ""
	}
	if cs.SessionID != "" {
		row, err := store.GetCaptainSession(q, cs)
		if err != nil {
			return nil, err
		}
		if row != nil {
			if row.WorkspaceID == 0 {
				return nil, nil
			}
			w, err := store.GetWorkspace(q, row.WorkspaceID)
			if errors.Is(err, store.ErrNotFound) || err == nil && w.Status != "active" {
				return nil, nil
			}
			return w, err
		}
	}
	w, _, _, err := resolveBinding(q, cs, want)
	return w, err
}

// BindingBanner is the SessionStart banner's sentence on the workspace the
// session cs will serve, read from q without writing, or "" when it will
// serve none. The captain MCP server makes the binding itself as it starts.
func BindingBanner(q store.Q, cs store.CaptainSession, want Want, now int64) string {
	if !sessionIDPattern.MatchString(cs.SessionID) {
		cs.SessionID = ""
	}
	w, _, refused, err := resolveBinding(q, cs, want)
	switch {
	case err != nil:
		return ""
	case refused != "":
		return " Workspace: none, since " + refused + "."
	case w == nil:
		return ""
	}
	if cs.SessionID != "" {
		if h, err := store.WorkspaceHolder(q, cs, w.ID, now, proc.Alive); err == nil && h != nil {
			return " Workspace: none, since " + w.Name + " is held by another live captain session (whoami names it)."
		}
	}
	return " Workspace: " + w.Name + "."
}
