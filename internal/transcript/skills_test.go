package transcript

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
)

func yes() *bool { b := true; return &b }
func no() *bool  { b := false; return &b }

// TestSkillsClaude reads the Skill calls and review-core reads of a Claude
// Code session resumed across two runs.
func TestSkillsClaude(t *testing.T) {
	path := filepath.Join("testdata", "claude-skills.jsonl")
	first := ReadUsage(context.Background(), path, Claude, 0, endFirst)
	// The failed call is ok false. The rg and git show outputs name the
	// SKILL.md but aren't a read of it. The tool_use written again on a
	// later line counts once, and a failed result that holds the
	// frontmatter isn't a read.
	want := []SkillUse{
		{Skill: "implement", Plugin: "factory", How: SkillInvoked, OK: yes(), At: 1798538401},
		{Skill: "nope", Plugin: "factory", How: SkillInvoked, OK: no(), At: 1798538403},
		{Skill: "review-core", How: SkillRead, OK: yes(), At: 1798538405},
	}
	if !reflect.DeepEqual(first.Skills, want) {
		t.Errorf("first run:\n got %s\nwant %s", skillsText(first.Skills), skillsText(want))
	}
	// A Read result has line numbers, and a tool_use on a second line of a
	// message already counted for tokens still counts. A call with no result
	// yet has no ok.
	second := ReadUsage(context.Background(), path, Claude, endFirst, endSecond)
	want = []SkillUse{
		{Skill: "review-core", How: SkillRead, OK: yes(), At: 1798539602},
		{Skill: "write-like-me", How: SkillInvoked, At: 1798539604},
	}
	if !reflect.DeepEqual(second.Skills, want) {
		t.Errorf("second run:\n got %s\nwant %s", skillsText(second.Skills), skillsText(want))
	}
}

// TestSkillsCopilot checks that Copilot's tool.execution_start and
// skill.invoked for one call, in either order, give one row.
func TestSkillsCopilot(t *testing.T) {
	path := filepath.Join("testdata", "copilot-skills.jsonl")
	u := ReadUsage(context.Background(), path, Copilot, 0, endFirst)
	want := []SkillUse{
		{Skill: "review", Plugin: "factory", How: SkillInvoked, OK: yes(), At: 1798538401},
		{Skill: "review-core", How: SkillRead, OK: yes(), At: 1798538402},
		{Skill: "pr-fix", Plugin: "factory", How: SkillInvoked, OK: no(), At: 1798538406},
	}
	if !reflect.DeepEqual(u.Skills, want) {
		t.Errorf("got %s\nwant %s", skillsText(u.Skills), skillsText(want))
	}
	if u := ReadUsage(context.Background(), path, Copilot, endFirst, endSecond); len(u.Skills) != 0 {
		t.Errorf("a window with no calls: %s", skillsText(u.Skills))
	}
}

func TestReadsSkill(t *testing.T) {
	for text, want := range map[string]bool{
		"---\nname: review-core\n":                  true,
		"     1\t---\n     2\tname: review-core\n":  true,
		"1→---\n2→name: review-core":                true,
		"name: review-core-notes\n":                 false,
		"x.md:2:name: review-core":                  false,
		"+name: review-core":                        false,
		"see ../review-core/SKILL.md for the steps": false,
	} {
		if got := readsReviewCore(text); got != want {
			t.Errorf("readsReviewCore(%q) = %v, want %v", text, got, want)
		}
	}
}

func skillsText(s []SkillUse) string {
	out := "["
	for _, u := range s {
		ok := "nil"
		if u.OK != nil {
			ok = map[bool]string{true: "true", false: "false"}[*u.OK]
		}
		out += "{" + u.Plugin + ":" + u.Skill + " " + u.How + " ok=" + ok + "} "
	}
	return out + "]"
}
