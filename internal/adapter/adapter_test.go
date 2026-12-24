package adapter

import "testing"

// An adapter refuses a run that asks for a model or a launch without
// built-in tools it can't give.
func TestCapsRefuses(t *testing.T) {
	judge := LaunchSpec{Model: "m", NoTools: true}
	for _, c := range []struct {
		spec LaunchSpec
		have Caps
		ok   bool
	}{
		{LaunchSpec{}, Caps{}, true},
		{judge, Caps{PickModel: true, NoBuiltinTools: true}, true},
		{judge, Caps{NoBuiltinTools: true}, false},
		{judge, Caps{PickModel: true}, false},
		{LaunchSpec{NoTools: true}, Caps{NoBuiltinTools: true}, true},
	} {
		if got := c.have.Refuses(c.spec); (got == "") != c.ok {
			t.Errorf("%+v %+v: %q", c.have, c.spec, got)
		}
	}
}

func TestSkillCall(t *testing.T) {
	if got := (Caps{SkillTool: "Skill", SkillNamespaced: true}).SkillCall("p", "s"); got != `call the Skill tool with skill "p:s"` {
		t.Error(got)
	}
	if got := (Caps{SkillTool: "skill"}).SkillCall("p", "s"); got != `call the skill tool with skill "s"` {
		t.Error(got)
	}
	if got := (Caps{}).SkillCall("p", "s"); got != "" {
		t.Error(got)
	}
	if got := (Caps{SkillTool: "skill"}).SkillCall("p", ""); got != "" {
		t.Error(got)
	}
}
