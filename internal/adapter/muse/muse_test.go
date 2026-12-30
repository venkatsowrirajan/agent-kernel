package muse

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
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
	if !caps.HookLiveness || caps.CanResume || caps.CanInterrupt || caps.PickModel || caps.LoadSkills || caps.NeedsTrustPrep {
		t.Errorf("Caps = %+v, want hook liveness only", caps)
	}
}

// Bridge Prepare writes the run files and skips the trust store: no
// profile is read and no trust is recorded for the worktree.
func TestMusePrepareSkipsTrust(t *testing.T) {
	a := New(nil, nil, "", nil)
	run := t.TempDir()
	home := t.TempDir()
	spec := adapter.LaunchSpec{LaneID: "ltest", RunDir: run, AKHome: home,
		Worktree: t.TempDir(), Prompt: "task", AKBin: "/bin/ak"}
	if err := a.Prepare(spec); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	for _, name := range []string{"settings.json", "mcp.json", "launch.sh"} {
		if _, err := os.Stat(filepath.Join(run, name)); err != nil {
			t.Errorf("Prepare did not write %s: %v", name, err)
		}
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("bridge Prepare touched AK_HOME: %v", entries)
	}
}
