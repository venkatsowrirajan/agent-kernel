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
	if got := (Caps{SkillTool: "skill", ServeSkills: true}).SkillCall("p", "s"); got != `call the skill tool with skill "s", or run "$AK_BIN" worker skill s` {
		t.Error(got)
	}
	if got := (Caps{}).SkillCall("p", "s"); got != "" {
		t.Error(got)
	}
	if got := (Caps{SkillTool: "skill"}).SkillCall("p", ""); got != "" {
		t.Error(got)
	}
}

// Only a newer patch of the newest verified major.minor counts. Older,
// equal, in-between, newer-minor and newer-major versions don't.
func TestNewerPatch(t *testing.T) {
	claude := []string{"2.1.332", "2.1.349", "2.1.351"}
	copilot := []string{"1.0.123-2"}
	for _, c := range []struct {
		v        string
		verified []string
		want     string
	}{
		{"2.1.300", claude, ""},
		{"2.1.340", claude, ""},
		{"2.1.351", claude, ""},
		{"2.1.358", claude, "2.1.351"},
		{"2.2.0", claude, ""},
		{"3.1.358", claude, ""},
		{"2.0.999", claude, ""},
		{"1.0.123-1", copilot, ""},
		{"1.0.123-2", copilot, ""},
		{"1.0.123-3", copilot, "1.0.123-2"},
		{"1.0.130-9", copilot, "1.0.123-2"},
		{"1.1.0-1", copilot, ""},
		{"2.0.0-1", copilot, ""},
		{"2.1.358-beta", claude, ""},
		{"2.1", claude, ""},
		{"", claude, ""},
		{"2.1.358", nil, ""},
	} {
		got, ok := NewerPatch(c.v, c.verified)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("NewerPatch(%q, %v) = %q, %v, want %q", c.v, c.verified, got, ok, c.want)
		}
	}
}
