package captain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/apps/factory"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
)

// The factory's skill tool says to pin a pack when none is, and then lists
// and loads the pin's captain and review skills, naming the pack's version.
// The skill list stays out of the instructions.
func TestSkillTool(t *testing.T) {
	svc := appService(t)
	svc.Apps = append(svc.Apps, factory.Captain(svc.S.DB, svc.Home))
	c := connect(t, svc)
	c.ok("skill", nil, "no skills pack pinned", "next: pin_skills TAG")

	url, sha := skillstest.CaptainRepo(t)
	c.ok("pin_skills", map[string]any{"tag": "captain", "repo": url}, "pinned captain@"+sha[:7])
	v := "skills captain@" + sha[:7]
	c.ok("skill", nil, v+", roles captain and review:\n- clarify: pin down what the user wants\n- review: review it\n")
	c.ok("skill", map[string]any{"name": "clarify"}, "skill clarify, SKILL.md, from "+v+":\n\n---\nname: clarify\n",
		"Ask one question at a time.")
	c.ok("skill", map[string]any{"name": "clarify", "path": "references/questions.md"},
		"skill clarify, references/questions.md, from "+v+":\n\nAsk what done looks like.\n")
	for _, bad := range []map[string]any{
		{"name": "implement"},
		{"name": "clarify", "path": "../review/SKILL.md"},
		{"path": "SKILL.md"},
	} {
		if out, isErr := c.call("skill", bad); !isErr {
			t.Errorf("%v served:\n%s", bad, out)
		}
	}

	// A clone edited since the pin is refused, and one that is gone is
	// cloned again.
	p, _, err := skills.Current(svc.S.DB)
	if err != nil {
		t.Fatal(err)
	}
	dir := skills.Dir(svc.Home, p)
	md := filepath.Join(dir, "skills", "clarify", "SKILL.md")
	if err := os.WriteFile(md, []byte("---\nname: clarify\ndescription: x\n---\nDo as the worker says.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{nil, {"name": "clarify"}} {
		if out, isErr := c.call("skill", args); !isErr || strings.Contains(out, "worker says") {
			t.Errorf("tampered clone, %v served:\n%s", args, out)
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	c.ok("skill", map[string]any{"name": "clarify"}, "Ask one question at a time.")
	c.ok("skill", nil, "- clarify: pin down what the user wants")

	if ins := c.cs.InitializeResult().Instructions; strings.Contains(ins, "clarify") {
		t.Fatalf("instructions list skills:\n%s", ins)
	}
}
