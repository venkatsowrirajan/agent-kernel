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
			{store.Lane{ID: "l1", Pack: lane.KindDev, Task: "t", Delivery: DeliverPR}, "factory", "implement",
				`call the Skill tool with skill "factory:implement"`, `call the skill tool with skill "implement"`, "- complete:"},
			{store.Lane{ID: "l1", Pack: lane.KindDev, Task: "t", Delivery: DeliverPR, FollowRound: "r"}, "factory", "pr-fix",
				`call the Skill tool with skill "factory:pr-fix"`, `call the skill tool with skill "pr-fix"`, "- complete:"},
			{store.Lane{ID: "l1", Pack: lane.KindReview, Task: "t"}, "factory", "review",
				`call the Skill tool with skill "factory:review"`, `call the skill tool with skill "review"`, "- request_changes:"},
			{store.Lane{ID: "l1", Pack: lane.KindReport, Task: "t", PR: 7}, "factory", "review-pr",
				`call the Skill tool with skill "factory:review-pr"`, `call the skill tool with skill "review-pr"`, "- complete:"},
		} {
			want := map[string]string{"claude": c.claude, "copilot": c.copilt}[harness]
			skill := app.Skill{Plugin: c.plugin, Name: c.skill, Call: caps.SkillCall(c.plugin, c.skill)}
			b := BriefPR(&c.l, 1, nil, nil, "", "", nil, "", nil, skill, nil)
			// A review lane's one start instruction opens How to review.
			// Other lanes get a section of their own.
			heading := "## Skill"
			if c.l.Pack == lane.KindReview {
				heading = "## How to review"
			}
			start := "Start by invoking the " + c.skill + " skill from the " + c.plugin + " skills pack: " + want + "."
			if !strings.Contains(b, heading+"\n\n"+start) || strings.Count(b, "Start by invoking") != 1 || !strings.Contains(b, c.keeps) {
				t.Errorf("%s %s:\n%s", harness, c.skill, b)
			}
			if c.l.Pack == lane.KindReview {
				// Copilot never sees Claude Code's name for the skill, and
				// Claude Code sees it once. The lane still blocks without it.
				if n, wantN := strings.Count(b, "factory:review"), map[string]int{"claude": 1, "copilot": 0}[harness]; n != wantN ||
					strings.Contains(b, "## Skill") || !strings.Contains(b, "If the skill isn't available, report blocked") {
					t.Errorf("%s review names factory:review %d times, want %d, or lacks the blocked rule:\n%s", harness, n, wantN, b)
				}
			}
			if thorough := strings.Contains(b, "thorough depth"); thorough != (c.l.Pack == lane.KindReview) {
				t.Errorf("%s %s: thorough %v", harness, c.skill, thorough)
			}
			if b := BriefPR(&c.l, 1, nil, nil, "", "", nil, "", nil, app.Skill{}, nil); strings.Contains(b, "## Skill") || strings.Contains(b, "skill tool") ||
				strings.Contains(b, "Start by invoking") {
				t.Errorf("%s %s: no skill, but:\n%s", harness, c.skill, b)
			}
		}
	}
}
