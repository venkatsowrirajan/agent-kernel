package devlane

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/claude"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/copilot"
	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Each kind of lane names its entry skill as its harness invokes it, keeps
// its own reporting, and names none without one.
func TestBriefEntrySkill(t *testing.T) {
	for harness, caps := range map[string]adapter.Caps{"claude": (&claude.Adapter{}).Caps(), "copilot": (&copilot.Adapter{}).Caps()} {
		for _, c := range []struct {
			l              store.Lane
			plugin, skill  string
			claude, copilt string
			keeps          string
		}{
			{store.Lane{ID: "l1", Pack: lane.KindDev, Task: "t", Delivery: DeliverPR}, "factory-worker", "implement",
				`call the Skill tool with skill "factory-worker:implement"`, `call the skill tool with skill "implement"`, "- complete:"},
			{store.Lane{ID: "l1", Pack: lane.KindDev, Task: "t", Delivery: DeliverPR, FollowRound: "r"}, "factory-worker", "pr-fix",
				`call the Skill tool with skill "factory-worker:pr-fix"`, `call the skill tool with skill "pr-fix"`, "- complete:"},
			{store.Lane{ID: "l1", Pack: lane.KindReview, Task: "t"}, "factory-reviewer", "review",
				`call the Skill tool with skill "factory-reviewer:review"`, `call the skill tool with skill "review"`, "- request_changes:"},
			{store.Lane{ID: "l1", Pack: lane.KindReport, Task: "t", PR: 7}, "factory-reviewer", "review-pr",
				`call the Skill tool with skill "factory-reviewer:review-pr"`, `call the skill tool with skill "review-pr"`, "- complete:"},
		} {
			want := map[string]string{"claude": c.claude, "copilot": c.copilt}[harness]
			skill := app.Skill{Plugin: c.plugin, Name: c.skill, Call: caps.SkillCall(c.plugin, c.skill)}
			b := BriefPR(&c.l, 1, nil, nil, "", "", nil, nil, skill)
			if !strings.Contains(b, "## Skill\n\nStart by invoking the "+c.skill+" skill from the "+c.plugin+" skills pack: "+want+".") ||
				!strings.Contains(b, c.keeps) {
				t.Errorf("%s %s:\n%s", harness, c.skill, b)
			}
			if thorough := strings.Contains(b, "thorough depth"); thorough != (c.l.Pack == lane.KindReview) {
				t.Errorf("%s %s: thorough %v", harness, c.skill, thorough)
			}
			if b := BriefPR(&c.l, 1, nil, nil, "", "", nil, nil, app.Skill{}); strings.Contains(b, "## Skill") || strings.Contains(b, "skill tool") {
				t.Errorf("%s %s: no skill, but:\n%s", harness, c.skill, b)
			}
		}
	}
}
