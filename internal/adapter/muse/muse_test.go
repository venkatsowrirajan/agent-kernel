package muse

import (
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/claude"
)

func TestMuseHarness(t *testing.T) {
	a := New(nil, nil, "", nil)
	if a.Name() != "muse" {
		t.Errorf("Name = %q, want muse", a.Name())
	}
	if a.Binary() != "muse-cli" {
		t.Errorf("Binary = %q, want muse-cli", a.Binary())
	}
	if !a.Verified("0.1.0") || a.Verified("2.1.332") {
		t.Error("Verified should accept muse-cli 0.1.0 only")
	}
	if v := claude.ParseVersion([]byte("0.1.0 (Meta Muse)\n")); v != "0.1.0" {
		t.Errorf("ParseVersion = %q, want 0.1.0", v)
	}
	caps := a.Caps()
	if !caps.HookLiveness || caps.CanResume || caps.PickModel || caps.LoadSkills || caps.NeedsTrustPrep {
		t.Errorf("Caps = %+v, want hook liveness only", caps)
	}
}
