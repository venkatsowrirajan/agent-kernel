package store

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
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
	// Status is TodoOpen, or TodoProposed for one a stow saved that the
	// user hasn't kept yet, or TodoDropped or TodoExpired for a proposed one
	// closed without being kept.
	Status string `json:"status"`
	// CaptainSession and LaneID are the captain_sessions row and stow lane
	// a proposed todo came from, 0 and "" for any other todo.
	CaptainSession int64  `json:"captain_session,omitempty"`
	LaneID         string `json:"lane_id,omitempty"`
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
// completed work. A negative workspace lists every workspace's. A proposed
// todo isn't work, so it is left out until the user keeps it or marks it
// done, and one dropped or expired never shows; ListProposedTodos lists the
// proposed ones.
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
		SELECT t.id, t.text, t.repo, t.blocker, t.workspace_id, t.status, t.captain_session, t.lane_id,
		CASE WHEN t.workspace_id = 0 THEN '' ELSE COALESCE(w.name, '') END, t.created_at, t.done_at,
		(t.blocker = '' OR t.lane_landed OR EXISTS (
			SELECT 1 FROM forge_prs f WHERE f.pr_url = COALESCE(p.pr_url, t.blocker_url) AND f.read_at > 0
				AND CASE WHEN json_valid(f.status) THEN json_extract(f.status, '$.state') = 'MERGED' ELSE 0 END)),
		COALESCE(t.lane_state = 'closed' AND NOT t.lane_landed, 0)
		FROM blockers t LEFT JOIN pr_url_aliases p ON p.old_url = t.blocker_url
		LEFT JOIN workspaces w ON w.id = t.workspace_id
		WHERE (? = '' OR t.repo = ?) AND (? < 0 OR t.workspace_id = ?) AND (? OR t.done_at = 0)
			AND t.status = 'open'
		ORDER BY t.created_at, t.id`, repo, repo, workspace, workspace, all)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Todo{}
	for rows.Next() {
		var t Todo
		if err := rows.Scan(&t.ID, &t.Text, &t.Repo, &t.Blocker, &t.WorkspaceID, &t.Status, &t.CaptainSession,
			&t.LaneID, &t.Workspace, &t.CreatedAt, &t.DoneAt, &t.Ready, &t.EndedWithoutLanding); err != nil {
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

// DoneTodo keeps the first completion time on retries. A proposed todo
// marked done counts as kept, then done.
func DoneTodo(q Q, id, now int64) error {
	r, err := q.Exec(`UPDATE captain_todos SET done_at = CASE WHEN done_at = 0 THEN ? ELSE done_at END,
		status = CASE WHEN status = 'proposed' AND done_at = 0 THEN 'open' ELSE status END WHERE id = ?`, now, id)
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

// Todo statuses. Only an open todo that isn't done is work.
const (
	TodoOpen     = "open"
	TodoProposed = "proposed"
	TodoDropped  = "dropped"
	TodoExpired  = "expired"
)

// MaxStowItems is how many notes and todos one stow may save.
const MaxStowItems = 8

// ProposedDays is how many calendar days a proposed todo waits for the user
// before ExpireProposedTodos closes it. A todo has no scope to count
// lane-days in, unlike a stow note, which ages on memory.UnreviewedLaneDays
// lane-days.
const ProposedDays = 14

// ErrStowFull refuses a stow's item past MaxStowItems.
var ErrStowFull = fmt.Errorf("one stow saves at most %d items", MaxStowItems)

// ErrNotProposed refuses keeping or dropping a todo that isn't proposed.
var ErrNotProposed = errors.New("the todo isn't a proposed one")

// StowItems counts the notes and todos stow lane laneID saved, whatever
// became of them since.
func StowItems(q Q, laneID string) (int, error) {
	var n int
	err := q.QueryRow(`SELECT (SELECT COUNT(*) FROM memory WHERE source = 'stow' AND lane_id = ?)
		+ (SELECT COUNT(*) FROM captain_todos WHERE lane_id = ?)`, laneID, laneID).Scan(&n)
	return n, err
}

// ProposedTodo is a todo a stow saves for the user to keep or drop.
type ProposedTodo struct {
	Text, Repo  string
	WorkspaceID int64
	// CaptainSession is the captain_sessions row the stow ran for, and
	// LaneID the stow lane. Both are required.
	CaptainSession int64
	LaneID         string
}

// AddProposedTodo saves t as a proposed todo and returns its id. When its
// text matches an open or proposed todo of its workspace, ignoring case and
// spacing, it saves nothing and returns that todo's id with existing set. It
// refuses with ErrStowFull once t's stow saved MaxStowItems items. It doesn't
// check the text: memory.ProposeTodo does, for text from a model.
func AddProposedTodo(q Q, t ProposedTodo, now int64) (id int64, existing bool, err error) {
	if t.CaptainSession == 0 || t.LaneID == "" {
		return 0, false, errors.New("a proposed todo needs its captain session and stow lane")
	}
	if t.Repo, err = MemoryRepo(q, t.Repo); err != nil {
		return 0, false, err
	}
	rows, err := q.Query(`SELECT id, text FROM captain_todos WHERE workspace_id = ? AND done_at = 0
		AND status IN ('open', 'proposed') ORDER BY id`, t.WorkspaceID)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	want := sameText(t.Text)
	for rows.Next() {
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			return 0, false, err
		}
		if sameText(text) == want {
			return id, true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	rows.Close()
	n, err := StowItems(q, t.LaneID)
	if err != nil {
		return 0, false, err
	}
	if n >= MaxStowItems {
		return 0, false, ErrStowFull
	}
	r, err := q.Exec(`INSERT INTO captain_todos (text, repo, workspace_id, created_at, status, captain_session, lane_id)
		VALUES (?,?,?,?,'proposed',?,?)`, t.Text, t.Repo, t.WorkspaceID, now, t.CaptainSession, t.LaneID)
	if err != nil {
		return 0, false, err
	}
	id, err = r.LastInsertId()
	return id, false, err
}

func sameText(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// ListProposedTodos returns the proposed todos not yet kept, dropped or done,
// oldest first: captain session session's, or every session's for 0, in
// workspace, or every workspace's for a negative one.
func ListProposedTodos(q Q, session, workspace int64) ([]Todo, error) {
	rows, err := q.Query(`SELECT t.id, t.text, t.repo, t.workspace_id,
		CASE WHEN t.workspace_id = 0 THEN '' ELSE COALESCE(w.name, '') END, t.created_at, t.captain_session, t.lane_id
		FROM captain_todos t LEFT JOIN workspaces w ON w.id = t.workspace_id
		WHERE t.status = 'proposed' AND t.done_at = 0 AND (? = 0 OR t.captain_session = ?)
			AND (? < 0 OR t.workspace_id = ?)
		ORDER BY t.created_at, t.id`, session, session, workspace, workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Todo{}
	for rows.Next() {
		t := Todo{Status: TodoProposed}
		if err := rows.Scan(&t.ID, &t.Text, &t.Repo, &t.WorkspaceID, &t.Workspace, &t.CreatedAt, &t.CaptainSession,
			&t.LaneID); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// KeepTodo makes proposed todo id an ordinary open one.
func KeepTodo(q Q, id int64) error {
	return closeProposed(q, id, `status = 'open'`)
}

// DropTodo closes proposed todo id at now without keeping it.
func DropTodo(q Q, id, now int64) error {
	return closeProposed(q, id, `status = 'dropped', done_at = ?`, now)
}

// closeProposed applies set to proposed todo id, which must be one not yet
// done.
func closeProposed(q Q, id int64, set string, args ...any) error {
	r, err := q.Exec(`UPDATE captain_todos SET `+set+` WHERE id = ? AND status = 'proposed' AND done_at = 0`,
		append(args, id)...)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 1 {
		return err
	}
	if _, _, err := GetTodo(q, id); err != nil {
		return err
	}
	return ErrNotProposed
}

// ExpireProposedTodos closes, as expired, every proposed todo still waiting
// ProposedDays after it was saved, and returns how many it closed.
func ExpireProposedTodos(q Q, now int64) (int64, error) {
	r, err := q.Exec(`UPDATE captain_todos SET status = 'expired', done_at = ?
		WHERE status = 'proposed' AND done_at = 0 AND created_at <= ?`, now, now-ProposedDays*86400)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}
