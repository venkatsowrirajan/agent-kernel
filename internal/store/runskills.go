package store

import "database/sql"

// Run skill sources.
const (
	// SkillsFromTranscript rows come from the usage harvest.
	SkillsFromTranscript = "transcript"
	// SkillsFromHook rows come from the harness's PostToolUse hook.
	SkillsFromHook = "hook"
)

// RunSkill is a run_skills row: one use of a skill in a run. See the table
// in schema.sql.
type RunSkill struct {
	RunID  int64
	Source string
	Seq    int
	Skill  string
	Plugin string
	How    string
	OK     *bool
	At     int64
}

// SaveRunSkills stores rows, keyed by run, source and seq. A row already
// there is kept, so saving the same rows again adds nothing.
func SaveRunSkills(q Q, rows []RunSkill) error {
	for _, r := range rows {
		var ok sql.NullBool
		if r.OK != nil {
			ok = sql.NullBool{Bool: *r.OK, Valid: true}
		}
		if _, err := q.Exec(`INSERT INTO run_skills (run_id, source, seq, skill, plugin, how, ok, at)
			VALUES (?,?,?,?,?,?,?,?) ON CONFLICT(run_id, source, seq) DO NOTHING`,
			r.RunID, r.Source, r.Seq, r.Skill, r.Plugin, r.How, ok, r.At); err != nil {
			return err
		}
	}
	return nil
}

// RunSkills is run id's rows, by source and seq.
func RunSkills(q Q, id int64) ([]RunSkill, error) {
	rows, err := q.Query(`SELECT run_id, source, seq, skill, plugin, how, ok, at FROM run_skills
		WHERE run_id = ? ORDER BY source, seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunSkill
	for rows.Next() {
		var r RunSkill
		var ok sql.NullBool
		if err := rows.Scan(&r.RunID, &r.Source, &r.Seq, &r.Skill, &r.Plugin, &r.How, &ok, &r.At); err != nil {
			return nil, err
		}
		if ok.Valid {
			r.OK = &ok.Bool
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
