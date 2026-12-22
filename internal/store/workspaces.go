package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultWorkspace names workspace 0, whose root is $AK_HOME itself, so its
// paths are the ones the kernel used before workspaces.
const DefaultWorkspace = "default"

// Workspace is one row of workspaces. See docs/design/workspaces.md.
type Workspace struct {
	ID int64
	// Name is unique among workspaces that aren't removed.
	Name string
	// Root is '' for default, relative to $AK_HOME when under it, else
	// absolute and Adopted. Dir turns it into a path.
	Root      string
	Adopted   bool
	Scope     string
	Status    string // active | archived | removed
	MovingTo  string
	MoveToken string
	Repair    bool
	MovedFrom string
	DiskBytes int64
	DiskAt    int64
	CreatedAt int64
	// ArchivedAt and RemovedAt are 0 until it is archived or removed.
	ArchivedAt int64
	RemovedAt  int64
}

const workspaceCols = `id, name, root, adopted, scope, status, moving_to, move_token, repair, moved_from,
	disk_bytes, disk_at, created_at, archived_at, removed_at`

// Dir is the workspace's root as an absolute path, for $AK_HOME at akHome.
func (w *Workspace) Dir(akHome string) string {
	if w.Root == "" {
		return akHome
	}
	if filepath.IsAbs(w.Root) {
		return w.Root
	}
	return filepath.Join(akHome, w.Root)
}

var ErrWorkspaceExists = errors.New("workspace already exists")

// ValidWorkspaceName reports whether name can name a new workspace: the repo
// name rule, and not default.
func ValidWorkspaceName(name string) bool {
	return ValidRepoName(name) && name != DefaultWorkspace
}

// AddWorkspace checks w's name and root and inserts it, setting its ID. w.Root
// is the root the user picked, or empty for $AK_HOME/workspaces/<name>, and is
// replaced by the form that's stored. Call it in a transaction, so the root
// checks hold when the row lands.
func AddWorkspace(q Q, akHome string, w *Workspace) error {
	if !ValidWorkspaceName(w.Name) {
		return fmt.Errorf("bad workspace name %q: use letters, digits, '.', '_' and '-', starting with a letter or digit, "+
			"and not %q", w.Name, DefaultWorkspace)
	}
	if _, err := WorkspaceByName(q, w.Name); err == nil {
		return fmt.Errorf("%s: %w", w.Name, ErrWorkspaceExists)
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	root, adopted, err := CheckRoot(q, akHome, 0, w.Name, w.Root)
	if err != nil {
		return err
	}
	w.Root, w.Adopted, w.Status = root, adopted, "active"
	res, err := q.Exec(`INSERT INTO workspaces (name, root, adopted, scope, status, created_at) VALUES (?,?,?,?,?,?)
		ON CONFLICT DO NOTHING`, w.Name, w.Root, w.Adopted, w.Scope, w.Status, w.CreatedAt)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%s: %w", w.Name, ErrWorkspaceExists)
	}
	w.ID, err = res.LastInsertId()
	return err
}

func scanWorkspace(row interface{ Scan(...any) error }) (*Workspace, error) {
	var w Workspace
	err := row.Scan(&w.ID, &w.Name, &w.Root, &w.Adopted, &w.Scope, &w.Status, &w.MovingTo, &w.MoveToken, &w.Repair,
		&w.MovedFrom, &w.DiskBytes, &w.DiskAt, &w.CreatedAt, &w.ArchivedAt, &w.RemovedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &w, err
}

// GetWorkspace returns workspace id, removed or not, or ErrNotFound.
func GetWorkspace(q Q, id int64) (*Workspace, error) {
	return scanWorkspace(q.QueryRow(`SELECT `+workspaceCols+` FROM workspaces WHERE id = ?`, id))
}

// WorkspaceByName returns the workspace named name that isn't removed, or
// ErrNotFound.
func WorkspaceByName(q Q, name string) (*Workspace, error) {
	return scanWorkspace(q.QueryRow(`SELECT `+workspaceCols+` FROM workspaces WHERE name = ? AND status != 'removed'`,
		name))
}

// ListWorkspaces returns every workspace by id, removed ones included.
func ListWorkspaces(q Q) ([]Workspace, error) {
	rows, err := q.Query(`SELECT ` + workspaceCols + ` FROM workspaces ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Workspace
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *w)
	}
	return out, rows.Err()
}

// CheckRoot checks root as the new root of workspace id (0 for one not added
// yet) named name, and returns the form to store: relative under akHome, else
// absolute with adopted set. an empty root is $AK_HOME/workspaces/<name>. The root
// must be absent or empty. Resolved through symlinks, it can't be inside or
// contain $AK_HOME (but for that layout), another workspace's root or move
// target, a registered repo or a lane's worktree.
func CheckRoot(q Q, akHome string, id int64, name, root string) (stored string, adopted bool, err error) {
	layout := filepath.Join("workspaces", name)
	if root == "" {
		root = filepath.Join(akHome, layout)
	}
	if !filepath.IsAbs(root) {
		return "", false, fmt.Errorf("workspace root %s is not an absolute path", root)
	}
	real, err := resolvePath(root)
	if err != nil {
		return "", false, fmt.Errorf("workspace root %s is a broken symlink or can't be resolved (%v): pick a real directory",
			root, err)
	}
	home, _ := resolvePath(akHome)
	if ents, err := os.ReadDir(real); err == nil && len(ents) > 0 {
		return "", false, fmt.Errorf("workspace root %s is not empty: pick a new or empty directory", root)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", false, fmt.Errorf("workspace root %s: %w; pick a new or empty directory", root, err)
	}
	stored, adopted = real, true
	if real == filepath.Join(home, layout) {
		stored, adopted = layout, false
	} else if within(real, home) || within(home, real) {
		return "", false, fmt.Errorf("workspace root %s overlaps AK_HOME %s: leave -root out to use %s, "+
			"or pick a root outside AK_HOME", root, akHome, filepath.Join(akHome, layout))
	}
	taken, err := takenPaths(q, akHome, id)
	if err != nil {
		return "", false, err
	}
	for _, t := range taken {
		if p, _ := resolvePath(t.path); within(real, p) || within(p, real) {
			return "", false, fmt.Errorf("workspace root %s overlaps %s %s: pick a root outside it", root, t.what, t.path)
		}
	}
	return stored, adopted, nil
}

type takenPath struct{ what, path string }

// takenPaths lists the paths a workspace root can't overlap besides
// $AK_HOME: other workspaces' roots and move targets, registered repos and
// lanes' worktrees that aren't removed.
func takenPaths(q Q, akHome string, id int64) ([]takenPath, error) {
	ws, err := ListWorkspaces(q)
	if err != nil {
		return nil, err
	}
	var out []takenPath
	for _, w := range ws {
		if w.ID == 0 || w.ID == id || w.Status == "removed" {
			continue // default's root is $AK_HOME, checked on its own
		}
		out = append(out, takenPath{"the root of workspace " + w.Name, w.Dir(akHome)})
		if w.MovingTo != "" {
			out = append(out, takenPath{"the move target of workspace " + w.Name, w.MovingTo})
		}
	}
	rows, err := q.Query(`SELECT 'repo ' || name, path FROM repos
		UNION ALL SELECT 'the worktree of lane ' || id, worktree FROM lanes WHERE worktree != '' AND worktree_state != 'removed'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t takenPath
		if err := rows.Scan(&t.what, &t.path); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// resolvePath is p absolute with symlinks resolved, through its deepest
// existing ancestor when p itself doesn't exist yet. It errs when a path
// component exists but won't resolve, such as a broken symlink, since where
// that leads can't be checked, and then returns p unresolved.
func resolvePath(p string) (string, error) {
	p = realPath(p)
	var rest []string
	for dir := p; ; dir = filepath.Dir(dir) {
		r, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return filepath.Join(append([]string{r}, rest...)...), nil
		}
		if _, lerr := os.Lstat(dir); lerr == nil {
			return p, err
		}
		if filepath.Dir(dir) == dir {
			return p, nil
		}
		rest = append([]string{filepath.Base(dir)}, rest...)
	}
}

// within reports whether p is dir or under it.
func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}

// RootWork lists what keeps the root at root from being archived, moved or
// removed, in any workspace: lanes that aren't closed whose repo or worktree
// is root or under it, and pending, claimed or dead submits whose repo is.
// It matches paths by prefix, as RepoWork does for submits.
func RootWork(q Q, root string) (lanes []Lane, submits []int64, err error) {
	root = filepath.Clean(root)
	under := func(col string) string {
		return fmt.Sprintf(`(%[1]s = ?1 OR substr(%[1]s, 1, length(?1) + 1) = ?1 || '/')`, col)
	}
	rows, err := q.Query(`SELECT `+laneCols+` FROM lanes WHERE state != 'closed' AND (`+under("repo")+` OR `+
		under("worktree")+`) ORDER BY created_at, id`, root)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		l, err := scanLane(rows)
		if err != nil {
			return nil, nil, err
		}
		lanes = append(lanes, *l)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	rows, err = q.Query(`SELECT id FROM events WHERE type = 'captain.submit' AND status IN ('pending', 'claimed', 'dead')
		AND `+under("json_extract(payload, '$.repo')")+` ORDER BY id`, root)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, nil, err
		}
		submits = append(submits, id)
	}
	return lanes, submits, rows.Err()
}
