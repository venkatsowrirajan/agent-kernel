package store

import (
	"database/sql"
	"errors"
	"regexp"
	"strconv"
)

// Todo is captain work kept outside lanes until the user chooses to act.
// Ready is derived from the current stored blocker state, never a forge call.
type Todo struct {
	ID      int64  `json:"id"`
	Text    string `json:"text"`
	Repo    string `json:"repo,omitempty"`
	Blocker string `json:"blocker,omitempty"`
	// BlockerTodo is the text of the todo Blocker names, such as "todo #60",
	// so a listing can say what that todo is. It is "" for any other blocker.
	BlockerTodo string `json:"blocker_todo,omitempty"`
	// WorkspaceID is the workspace the todo was added in, 0 for default.
	// Workspace is its name, "" for default.
	WorkspaceID         int64  `json:"workspace_id,omitempty"`
	Workspace           string `json:"workspace,omitempty"`
	CreatedAt           int64  `json:"created_at"`
	DoneAt              int64  `json:"done_at,omitempty"`
	Ready               bool   `json:"ready"`
	EndedWithoutLanding bool   `json:"ended_without_landing,omitempty"`
}

// AddTodo saves a todo in workspace, 0 for default.
func AddTodo(q Q, text, repo, blocker string, workspace, now int64) (int64, error) {
	repo, err := MemoryRepo(q, repo)
	if err != nil {
		return 0, err
	}
	blocker, err = CanonicalPRURL(q, blocker)
	if err != nil {
		return 0, err
	}
	r, err := q.Exec(`INSERT INTO captain_todos (text, repo, blocker, workspace_id, created_at) VALUES (?,?,?,?,?)`,
		text, repo, blocker, workspace, now)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

// HasTodoRepo reports whether any todo, open or done, is keyed to repo.
func HasTodoRepo(q Q, repo string) (bool, error) {
	var found bool
	err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM captain_todos WHERE repo = ?)`, repo).Scan(&found)
	return found, err
}

// ListTodos returns workspace's todos oldest first, optionally including
// completed work. A negative workspace lists every workspace's.
func ListTodos(q Q, repo string, workspace int64, all bool) ([]Todo, error) {
	repo, err := MemoryRepo(q, repo)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(`WITH blockers AS (
		SELECT t.*, l.state AS lane_state,
			CASE WHEN substr(t.blocker, 1, 7) = 'http://' THEN 'https://' || substr(t.blocker, 8)
				ELSE t.blocker END AS blocker_url,
			CASE WHEN l.follow_end = 'merged' THEN 1
			WHEN EXISTS (SELECT 1 FROM forge_prs f WHERE f.lane_id = l.id AND f.pr_url = l.pr_url
				AND f.read_at > 0 AND CASE WHEN json_valid(f.status)
					THEN json_extract(f.status, '$.state') = 'MERGED' ELSE 0 END) THEN 1
			WHEN l.state = 'closed' AND l.delivery != 'pr' AND EXISTS (
				SELECT 1 FROM audit a WHERE a.lane_id = l.id AND a.action = 'cleanup'
					AND a.before = 'done' AND a.after = 'closed') THEN 1
			ELSE 0 END AS lane_landed
		FROM captain_todos t LEFT JOIN lanes l ON l.id = t.blocker)
		SELECT t.id, t.text, t.repo, t.blocker, t.workspace_id,
		CASE WHEN t.workspace_id = 0 THEN '' ELSE COALESCE(w.name, '') END, t.created_at, t.done_at,
		(t.blocker = '' OR t.lane_landed OR EXISTS (
			SELECT 1 FROM forge_prs f WHERE f.pr_url = COALESCE(p.pr_url, t.blocker_url) AND f.read_at > 0
				AND CASE WHEN json_valid(f.status) THEN json_extract(f.status, '$.state') = 'MERGED' ELSE 0 END)),
		COALESCE(t.lane_state = 'closed' AND NOT t.lane_landed, 0)
		FROM blockers t LEFT JOIN pr_url_aliases p ON p.old_url = t.blocker_url
		LEFT JOIN workspaces w ON w.id = t.workspace_id
		WHERE (? = '' OR t.repo = ?) AND (? < 0 OR t.workspace_id = ?) AND (? OR t.done_at = 0)
		ORDER BY t.created_at, t.id`, repo, repo, workspace, workspace, all)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Todo{}
	for rows.Next() {
		var t Todo
		if err := rows.Scan(&t.ID, &t.Text, &t.Repo, &t.Blocker, &t.WorkspaceID, &t.Workspace, &t.CreatedAt, &t.DoneAt, &t.Ready,
			&t.EndedWithoutLanding); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i := range out {
		m := todoRef.FindStringSubmatch(out[i].Blocker)
		if m == nil {
			continue
		}
		id, _ := strconv.ParseInt(m[1], 10, 64)
		err := q.QueryRow(`SELECT text FROM captain_todos WHERE id = ?`, id).Scan(&out[i].BlockerTodo)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return out, nil
}

// todoRef matches a blocker that names another todo: "todo 60", "todo #60",
// "captain todo 60" or "captain todo #60". A bare "#60" could as well be an
// issue or PR, so it names no todo.
var todoRef = regexp.MustCompile(`^(?i:(?:captain )?todo #?)([1-9][0-9]*)$`)

// DoneTodo keeps the first completion time on retries.
func DoneTodo(q Q, id, now int64) error {
	r, err := q.Exec(`UPDATE captain_todos SET done_at = CASE WHEN done_at = 0 THEN ? ELSE done_at END WHERE id = ?`,
		now, id)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// GetTodo is the workspace todo id was added in, and its text.
func GetTodo(q Q, id int64) (int64, string, error) {
	var ws int64
	var text string
	err := q.QueryRow(`SELECT workspace_id, text FROM captain_todos WHERE id = ?`, id).Scan(&ws, &text)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", ErrNotFound
	}
	return ws, text, err
}
