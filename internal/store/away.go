package store

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// AwayAction is an action taken under the away mandate of the workspace
// whose window AwayID is.
type AwayAction struct {
	ID        int64 `json:"id"`
	Workspace int64 `json:"workspace,omitempty"`
	// WorkspaceName is set when a brief across workspaces labels it.
	WorkspaceName string `json:"workspace_name,omitempty"`
	AwayID        int64  `json:"away_id"`
	MandateID     int64  `json:"mandate_id"`
	At            int64  `json:"at"`
	Action        string `json:"action"`
	Mandate       string `json:"mandate"`
	LaneID        string `json:"lane,omitempty"`
	EventID       int64  `json:"event,omitempty"`
	Session       string `json:"session,omitempty"`
	// Question and Reason make the action a judgement call under the decide
	// preset: what was asked and the one-line reason for the answer.
	Question string `json:"question,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// Kind is the kernel command the action attributes, such as answer or
	// steer, or "" for an action recorded after the fact. It isn't stored.
	Kind   string `json:"-"`
	Status string `json:"status"`
	Result string `json:"result,omitempty"`
}

// RecordAwayAction records a under workspace a.Workspace's mandate. It must
// share a transaction with the command it attributes.
func RecordAwayAction(q Q, now int64, a AwayAction) error {
	p, err := GetPresence(q, a.Workspace)
	if err != nil {
		return err
	}
	if p.Mode != Away {
		return errors.New("mandate is for away mode only; nothing was recorded")
	}
	if !validMandateQuote(MandateWords(p.Preset, p.Instructions), a.Mandate) {
		return errors.New("mandate must quote a whole line or at least 8 characters from the current away mandate; " +
			"if the user is back, call set_mode present first; nothing was recorded")
	}
	if !validMandateQuote(p.Instructions, a.Mandate) && !presetCovers(p.Preset, a) {
		return errors.New("a preset's merge sentence covers only a merge recorded with record_away_action, and decide's " +
			"sentence only an answer or a recorded call with its question and reason; quote the user's own words " +
			"for anything else, or it waits; nothing was recorded")
	}
	if strings.TrimSpace(a.Action) == "" {
		return errors.New("action is required; describe what happened and its outcome")
	}
	if err := checkJudgement(p, a); err != nil {
		return err
	}
	if err := StartAway(q, &p); err != nil {
		return err
	}
	if err := SetPresence(q, p); err != nil {
		return err
	}
	_, err = q.Exec(`INSERT INTO away_actions (away_id, mandate_id, at, action, mandate, lane_id, event_id, session,
		question, reason) VALUES (?,(SELECT MAX(id) FROM away_mandates WHERE away_id = ?),?,?,?,?,?,?,?,?)`,
		p.AwayID, p.AwayID, now, a.Action, a.Mandate, a.LaneID, a.EventID, a.Session, a.Question, a.Reason)
	return err
}

// presetCovers says whether a's quote, taken from preset's words, covers
// it: only the sentence that grants what a does. The merge sentence covers a
// merge, which happens outside the kernel and so arrives as a recorded action
// with no kind. Under decide, the decide sentence covers an answer, or a
// recorded ask_user call with its question and reason. The hold sentence
// covers nothing.
func presetCovers(preset string, a AwayAction) bool {
	if a.Kind == "" && validMandateQuote(presetMerge, a.Mandate) {
		return true
	}
	if preset != PresetDecide || !validMandateQuote(presetDecide, a.Mandate) {
		return false
	}
	return a.Kind == "answer" || a.Kind == "" && strings.TrimSpace(a.Question) != "" && strings.TrimSpace(a.Reason) != ""
}

// checkJudgement allows a judgement call only under the decide preset, and
// then only with its question and a one-line reason, so the delegation the
// user gave is always explicit in the log.
func checkJudgement(p Presence, a AwayAction) error {
	question, reason := strings.TrimSpace(a.Question), strings.TrimSpace(a.Reason)
	if question == "" && reason == "" {
		return nil
	}
	switch {
	case p.Preset != PresetDecide:
		return errors.New("a judgement call (question and reason) needs the decide preset, which the user didn't give; " +
			"it waits for the user; nothing was recorded")
	case question == "" || reason == "":
		return errors.New("a judgement call needs both the question and a one-line reason; nothing was recorded")
	case strings.ContainsAny(reason, "\r\n"):
		return errors.New("reason must be one line; nothing was recorded")
	}
	return nil
}

func validMandateQuote(words, quote string) bool {
	text := strings.TrimSpace(quote)
	if text == "" || !strings.Contains(words, quote) {
		return false
	}
	if utf8.RuneCountInString(text) >= 8 {
		return true
	}
	for line := range strings.SplitSeq(words, "\n") {
		if strings.TrimSpace(line) == text {
			return true
		}
	}
	return false
}

// AwayActions lists the actions in workspace ws's away windows (every
// workspace's for a negative ws) that overlap since to now, and in windows
// includeWindow, oldest first.
func AwayActions(q Q, ws, since, now int64, includeWindow ...int64) ([]AwayAction, error) {
	filter, args := awayWindows(ws, since, now, includeWindow)
	rows, err := q.Query(`SELECT a.id, w.workspace_id, a.away_id, a.mandate_id, a.at, a.action, a.mandate, a.lane_id,
		a.event_id, a.session, a.question, a.reason, COALESCE(e.status, 'recorded'),
		CASE WHEN e.last_error != '' AND e.status != 'done' THEN e.last_error ELSE COALESCE(e.result, '') END
		FROM away_actions a JOIN away_windows w ON w.id = a.away_id LEFT JOIN events e ON e.id = a.event_id
		WHERE `+filter+` AND a.at <= ? ORDER BY a.at, a.id`, append(args, now)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AwayAction{}
	for rows.Next() {
		var a AwayAction
		if err := rows.Scan(&a.ID, &a.Workspace, &a.AwayID, &a.MandateID, &a.At, &a.Action, &a.Mandate, &a.LaneID,
			&a.EventID, &a.Session, &a.Question, &a.Reason, &a.Status, &a.Result); err != nil {
			return nil, err
		}
		if a.Status == "done" && strings.HasPrefix(a.Result, "rejected: ") {
			a.Status = "rejected"
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// awayWindows is the filter on away_windows w for AwayActions and
// AwayMandates, and its arguments.
func awayWindows(ws, since, now int64, includeWindow []int64) (string, []any) {
	filter := `w.entered_at <= ? AND (w.ended_at = 0 OR w.ended_at > ?`
	args := []any{now, since}
	for _, id := range includeWindow {
		filter += ` OR w.id = ?`
		args = append(args, id)
	}
	filter += `)`
	if ws >= 0 {
		filter += ` AND w.workspace_id = ?`
		args = append(args, ws)
	}
	return filter, args
}

// Away presets: named mandates the user picks instead of retyping the same
// words. Their words are the kernel's, so a logged action can quote them.
const (
	PresetMergeApproved = "merge-approved"
	PresetDecide        = "decide"
)

const presetMerge = "Merge a PR only when the factory-reviewer verdict on its exact head is a clean merge " +
	"(0 blocking, 0 should_fix) and every merge gate holds."

const presetDecide = "Answer worker questions and ask_user findings with your best judgement, " +
	"logging each with the question, the answer and a one-line reason for the user to review or reverse."

// Presets maps each preset to its mandate words.
var Presets = map[string]string{
	PresetMergeApproved: presetMerge + " Hold every worker question, ask_user finding and ambiguous case for the user.",
	PresetDecide: presetMerge + " " + presetDecide + " This includes the kernel's own gate questions (diff size, " +
		"no checks, review limit), but no answer authorizes a merge: a PR merges only on a merge verdict.",
}

// MandateWords is everything a logged action may quote: the preset's words,
// then the user's own.
func MandateWords(preset, words string) string {
	if p := Presets[preset]; p != "" {
		return p + "\n" + words
	}
	return words
}

// AwayMandate is one verbatim version of the user's mandate in a workspace.
type AwayMandate struct {
	ID             int64  `json:"id"`
	Workspace      int64  `json:"workspace,omitempty"`
	AwayID         int64  `json:"away_id"`
	At             int64  `json:"at"`
	Words          string `json:"words"`
	Preset         string `json:"preset,omitempty"`
	ExpectedReturn string `json:"expected_return,omitempty"`
	Session        string `json:"session"`
	// Workspaces names the workspaces that had these words, when a brief
	// across workspaces merges their copies of one mandate.
	Workspaces []string `json:"workspaces,omitempty"`
}

// StartAway also upgrades an away record written by an older kernel.
func StartAway(q Q, p *Presence) error {
	if p.AwayID != 0 {
		return nil
	}
	r, err := q.Exec(`INSERT INTO away_windows (entered_at, workspace_id) VALUES (?,?)`, p.Since, p.Workspace)
	if err != nil {
		return err
	}
	if p.AwayID, err = r.LastInsertId(); err != nil {
		return err
	}
	return SaveMandate(q, *p, p.Since)
}

func SaveMandate(q Q, p Presence, at int64) error {
	_, err := q.Exec(`INSERT INTO away_mandates (away_id, at, words, preset, expected_return, session) VALUES (?,?,?,?,?,?)`,
		p.AwayID, at, p.Instructions, p.Preset, p.ExpectedReturn, p.Session)
	return err
}

func EndAway(q Q, id, now int64) error {
	_, err := q.Exec(`UPDATE away_windows SET ended_at = ? WHERE id = ?`, now, id)
	return err
}

// AwayMandates includes every version in each of workspace ws's away windows
// (every workspace's for a negative ws) that overlaps the brief, or is one of
// includeWindow, even when the words were replaced before its start.
func AwayMandates(q Q, ws, since, now int64, includeWindow ...int64) ([]AwayMandate, error) {
	filter, args := awayWindows(ws, since, now, includeWindow)
	rows, err := q.Query(`SELECT m.id, w.workspace_id, m.away_id, m.at, m.words, m.preset, m.expected_return, m.session
		FROM away_mandates m JOIN away_windows w ON w.id = m.away_id
		WHERE `+filter+` ORDER BY m.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AwayMandate{}
	for rows.Next() {
		var m AwayMandate
		if err := rows.Scan(&m.ID, &m.Workspace, &m.AwayID, &m.At, &m.Words, &m.Preset, &m.ExpectedReturn, &m.Session); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
