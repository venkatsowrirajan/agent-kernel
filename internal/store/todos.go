package store

// Todo is captain work kept outside lanes until the user chooses to act.
// Ready is derived from the current stored blocker state, never a forge call.
type Todo struct {
	ID                  int64  `json:"id"`
	Text                string `json:"text"`
	Repo                string `json:"repo,omitempty"`
	Blocker             string `json:"blocker,omitempty"`
	CreatedAt           int64  `json:"created_at"`
	DoneAt              int64  `json:"done_at,omitempty"`
	Ready               bool   `json:"ready"`
	EndedWithoutLanding bool   `json:"ended_without_landing,omitempty"`
}

func AddTodo(q Q, text, repo, blocker string, now int64) (int64, error) {
	repo, err := MemoryRepo(q, repo)
	if err != nil {
		return 0, err
	}
	blocker, err = CanonicalPRURL(q, blocker)
	if err != nil {
		return 0, err
	}
	r, err := q.Exec(`INSERT INTO captain_todos (text, repo, blocker, created_at) VALUES (?,?,?,?)`,
		text, repo, blocker, now)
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

// ListTodos returns oldest first, optionally including completed work.
func ListTodos(q Q, repo string, all bool) ([]Todo, error) {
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
		SELECT t.id, t.text, t.repo, t.blocker, t.created_at, t.done_at,
		(t.blocker = '' OR t.lane_landed OR EXISTS (
			SELECT 1 FROM forge_prs f WHERE f.pr_url = COALESCE(p.pr_url, t.blocker_url) AND f.read_at > 0
				AND CASE WHEN json_valid(f.status) THEN json_extract(f.status, '$.state') = 'MERGED' ELSE 0 END)),
		COALESCE(t.lane_state = 'closed' AND NOT t.lane_landed, 0)
		FROM blockers t LEFT JOIN pr_url_aliases p ON p.old_url = t.blocker_url
		WHERE (? = '' OR t.repo = ?) AND (? OR t.done_at = 0)
		ORDER BY t.created_at, t.id`, repo, repo, all)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Todo{}
	for rows.Next() {
		var t Todo
		if err := rows.Scan(&t.ID, &t.Text, &t.Repo, &t.Blocker, &t.CreatedAt, &t.DoneAt, &t.Ready,
			&t.EndedWithoutLanding); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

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
