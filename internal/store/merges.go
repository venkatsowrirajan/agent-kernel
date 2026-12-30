package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// Merge grant modes. Shadow records what the kernel would merge without
// making the call.
const (
	MergeOff    = "off"
	MergeShadow = "shadow"
	MergeOn     = "on"
)

// MergePauseMeta holds when ak merge pause held every repo's merges, until
// ak merge resume clears it.
const MergePauseMeta = "merge_pause"

// MergeGrant is one row of a repo's grant history.
type MergeGrant struct {
	ID     int64  `json:"id"`
	Repo   string `json:"repo"`   // the registry name
	Origin string `json:"origin"` // MemoryOriginKey of the repo
	Mode   string `json:"mode"`
	Method string `json:"method"`
	SetBy  string `json:"set_by"`
	Note   string `json:"note,omitempty"`
	At     int64  `json:"at"`
	// Audited is whether the merge_grant audit row AddGrant writes with the
	// grant is there and matches it. A row written any other way, or changed
	// after, isn't, and reads as off.
	Audited bool `json:"audited"`
	// Current is whether the repo registered under Repo now has the grant's
	// Origin and was registered before the grant. A grant for a repo since
	// removed, renamed away, re-added, or replaced by another checkout under
	// the same name isn't, and reads as off.
	Current bool `json:"current"`
}

// Effective is the mode the kernel acts on: off unless the grant is audited
// and current.
func (g MergeGrant) Effective() string {
	if !g.Audited || !g.Current {
		return MergeOff
	}
	return g.Mode
}

// RepoKey is the key a grant and merge records name r by, as PRRepoKey
// gives it for r's lanes.
func RepoKey(r *Repo) string {
	if r.Origin == "" {
		return r.Path
	}
	return MemoryOriginKey(r.Origin, r.Path)
}

// ValidMergeMode reports whether mode is off, shadow or on.
func ValidMergeMode(mode string) bool {
	return mode == MergeOff || mode == MergeShadow || mode == MergeOn
}

// grantAudit is the detail of a grant's merge_grant audit row. It names
// every field the kernel acts on, so a grant changed after it was written no
// longer matches its audit row.
func grantAudit(g *MergeGrant) string {
	return fmt.Sprintf("grant %d: %s (%s) %s, %s, from %s", g.ID, g.Repo, g.Origin, g.Mode, g.Method, g.SetBy)
}

// AddGrant appends g to its repo's grant history, with its merge_grant
// audit row. Run it in a transaction, so neither is written alone.
func AddGrant(q Q, g *MergeGrant) error {
	if !ValidMergeMode(g.Mode) {
		return fmt.Errorf("merge mode %q: want off, shadow or on", g.Mode)
	}
	if g.Method == "" {
		g.Method = "squash"
	}
	prev, found, err := LatestGrant(q, g.Repo)
	if err != nil {
		return err
	}
	before := ""
	if found {
		before = prev.Effective()
	}
	res, err := q.Exec(`INSERT INTO merge_grants (repo, origin, mode, method, set_by, note, at) VALUES (?,?,?,?,?,?,?)`,
		g.Repo, g.Origin, g.Mode, g.Method, g.SetBy, g.Note, g.At)
	if err != nil {
		return err
	}
	if g.ID, err = res.LastInsertId(); err != nil {
		return err
	}
	g.Audited = true
	return Audit(q, AuditRow{At: g.At, Actor: g.SetBy, Action: "merge_grant", Before: before, After: g.Mode,
		Detail: grantAudit(g)})
}

const grantCols = `id, repo, origin, mode, method, set_by, note, at`

// grants reads the grant rows query picks, then checks each one's audit row
// and the repo now registered under its name.
func grants(q Q, query string, args ...any) ([]MergeGrant, error) {
	rows, err := q.Query(`SELECT `+grantCols+` FROM merge_grants `+query, args...)
	if err != nil {
		return nil, err
	}
	var out []MergeGrant
	for rows.Next() {
		var g MergeGrant
		if err := rows.Scan(&g.ID, &g.Repo, &g.Origin, &g.Mode, &g.Method, &g.SetBy, &g.Note, &g.At); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		g := &out[i]
		err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM audit WHERE action = 'merge_grant' AND at = ? AND detail = ?)`,
			g.At, grantAudit(g)).Scan(&g.Audited)
		if err != nil {
			return nil, err
		}
		r, err := GetRepo(q, g.Repo)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		g.Current = r != nil && RepoKey(r) == g.Origin && r.CreatedAt <= g.At
	}
	return out, nil
}

// LatestGrant is repo's grant, its newest row; found is false when it has
// none, which reads as off.
func LatestGrant(q Q, repo string) (g MergeGrant, found bool, err error) {
	gs, err := grants(q, `WHERE repo = ? ORDER BY id DESC LIMIT 1`, repo)
	if err != nil || len(gs) == 0 {
		return MergeGrant{}, false, err
	}
	return gs[0], true, nil
}

// GrantHoldPaths is grant id's hold paths: a PR that changes one waits for
// the user's merge.
func GrantHoldPaths(q Q, id int64) ([]string, error) {
	var raw string
	if err := q.QueryRow(`SELECT hold_paths FROM merge_grants WHERE id = ?`, id).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var paths []string
	if err := json.Unmarshal([]byte(raw), &paths); err != nil {
		return nil, fmt.Errorf("grant %d hold paths: %w", id, err)
	}
	return paths, nil
}

// LatestGrants is each repo's grant, by repo name.
func LatestGrants(q Q) ([]MergeGrant, error) {
	return grants(q, `WHERE id IN (SELECT MAX(id) FROM merge_grants GROUP BY repo) ORDER BY repo`)
}

// GrantHistory lists repo's grant rows, or every repo's when repo is empty,
// newest first.
func GrantHistory(q Q, repo string) ([]MergeGrant, error) {
	return grants(q, `WHERE ? = '' OR repo = ? ORDER BY id DESC`, repo, repo)
}

// PauseMerges holds every repo's merges from at until ResumeMerges, and
// audits it. A pause while paused keeps the first one's time.
func PauseMerges(q Q, at int64, actor string) error {
	if _, paused, err := MergesPaused(q); err != nil || paused {
		return err
	}
	if err := SetMeta(q, MergePauseMeta, strconv.FormatInt(at, 10)); err != nil {
		return err
	}
	return Audit(q, AuditRow{At: at, Actor: actor, Action: "merge_pause", Before: "running", After: "paused"})
}

// ResumeMerges ends a pause and audits it. It does nothing when not paused.
func ResumeMerges(q Q, at int64, actor string) error {
	if _, paused, err := MergesPaused(q); err != nil || !paused {
		return err
	}
	if err := ClearMeta(q, MergePauseMeta); err != nil {
		return err
	}
	return Audit(q, AuditRow{At: at, Actor: actor, Action: "merge_resume", Before: "paused", After: "running"})
}

// MergesPaused reports whether ak merge pause holds every merge, and since
// when.
func MergesPaused(q Q) (since int64, paused bool, err error) {
	v, ok, err := MetaValue(q, MergePauseMeta)
	if err != nil || !ok {
		return 0, false, err
	}
	since, _ = strconv.ParseInt(v, 10, 64)
	return since, true, nil
}

// Merge is the kernel's record of one merge of a followed PR at one head.
type Merge struct {
	ID         int64  `json:"id"`
	LaneID     string `json:"lane_id"`
	Repo       string `json:"repo"` // PRRepoKey
	PR         int    `json:"pr"`
	PRURL      string `json:"pr_url"`
	Head       string `json:"head"`
	BaseBranch string `json:"base_branch"`
	BaseSHA    string `json:"base_sha,omitempty"`
	MergeSHA   string `json:"merge_sha,omitempty"`
	Method     string `json:"method"`
	GrantID    int64  `json:"grant_id"`
	State      string `json:"state"` // intent, merged, held, shadow or failed
	Gate       string `json:"gate,omitempty"`
	Gates      string `json:"gates"` // JSON
	Detail     string `json:"detail,omitempty"`
	CreatedAt  int64  `json:"created_at"`
	EndedAt    int64  `json:"ended_at,omitempty"`
}

// ErrMergeExists is InsertMerge's refusal of a second record for a lane's
// head.
var ErrMergeExists = errors.New("the kernel already has a merge record for this lane and head")

// InsertMerge records m and sets its ID. A lane has at most one record per
// head: a second is refused with ErrMergeExists.
func InsertMerge(q Q, m *Merge) error {
	var dup bool
	if err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM merges WHERE lane_id = ? AND head = ?)`, m.LaneID,
		m.Head).Scan(&dup); err != nil {
		return err
	}
	if dup {
		return ErrMergeExists
	}
	if m.Gates == "" {
		m.Gates = "[]"
	}
	res, err := q.Exec(`INSERT INTO merges (lane_id, repo, pr, pr_url, head, base_branch, base_sha, merge_sha, method,
		grant_id, state, gate, gates, detail, created_at, ended_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.LaneID, m.Repo, m.PR, m.PRURL, m.Head, m.BaseBranch, m.BaseSHA, m.MergeSHA, m.Method, m.GrantID, m.State,
		m.Gate, m.Gates, m.Detail, m.CreatedAt, m.EndedAt)
	if err != nil {
		return err
	}
	m.ID, err = res.LastInsertId()
	return err
}

const mergeCols = `id, lane_id, repo, pr, pr_url, head, base_branch, base_sha, merge_sha, method, grant_id, state, gate,
	gates, detail, created_at, ended_at`

func scanMerge(sc interface{ Scan(...any) error }) (Merge, error) {
	var m Merge
	err := sc.Scan(&m.ID, &m.LaneID, &m.Repo, &m.PR, &m.PRURL, &m.Head, &m.BaseBranch, &m.BaseSHA, &m.MergeSHA,
		&m.Method, &m.GrantID, &m.State, &m.Gate, &m.Gates, &m.Detail, &m.CreatedAt, &m.EndedAt)
	return m, err
}

// ListMerges lists the merge records of repo (a PRRepoKey), or of every
// repo when it's empty, newest first, at most limit.
func ListMerges(q Q, repo string, limit int) ([]Merge, error) {
	rows, err := q.Query(`SELECT `+mergeCols+` FROM merges WHERE ? = '' OR repo = ? ORDER BY id DESC LIMIT ?`,
		repo, repo, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Merge
	for rows.Next() {
		m, err := scanMerge(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MergeByID returns merge record id, or ErrNotFound.
func MergeByID(q Q, id int64) (Merge, error) {
	m, err := scanMerge(q.QueryRow(`SELECT `+mergeCols+` FROM merges WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}
