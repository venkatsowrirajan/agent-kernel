package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// pluginApp is a fake app that runs dev lanes as the factory does, but loads
// a plugin dir of its own and starts with its skill, with no pack pinned.
type pluginApp struct{ *factory }

func (p pluginApp) Kinds() []string { return []string{lane.KindDev} }

// The factory after it already runs these.
func (p pluginApp) Sources() []app.Source       { return nil }
func (p pluginApp) Policies() []app.JudgePolicy { return nil }
func (p pluginApp) Close()                      {}

func (p pluginApp) Launch(_ context.Context, l *store.Lane, r app.Run) (app.LaunchPlan, error) {
	dir := filepath.Join(r.Dir, "plugin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return app.LaunchPlan{}, err
	}
	return app.LaunchPlan{Brief: "Start with the greet skill: " + r.SkillCall("demo", "greet") + ".", Skills: dir}, nil
}

func pluginEnv(t *testing.T, caps adapter.Caps) *env {
	e := newEnv(t, caps, nil)
	e.sv.testApps = []app.App{pluginApp{&factory{sv: e.sv, k: kernel{e.sv}}}}
	return e
}

// An app's plugin dir and starting skill reach the run: the harness loads
// the dir, and the brief names the skill as the harness calls it.
func TestAppPluginDirLoads(t *testing.T) {
	t.Parallel()
	caps := skilled
	caps.SkillTool, caps.SkillNamespaced = "Skill", true
	e := pluginEnv(t, caps)
	id := e.submit("task")
	e.tick()
	r := e.launches(1)
	if want := filepath.Join(r.Spec.RunDir, "plugin"); r.Spec.Skills != want {
		t.Fatalf("spec skills %q, want %q", r.Spec.Skills, want)
	}
	if want := `call the Skill tool with skill "demo:greet"`; !strings.Contains(r.Spec.Prompt, want) {
		t.Fatalf("prompt %q lacks %q", r.Spec.Prompt, want)
	}
	if l := e.lane(id); l.Skills != "" {
		t.Fatalf("lane recorded pack %q with no pin", l.Skills)
	}
}

// A plan whose plugin dir the harness can't load is refused.
func TestAppPluginDirRefused(t *testing.T) {
	t.Parallel()
	caps := skilled
	caps.LoadSkills = false
	e := pluginEnv(t, caps)
	id := e.submit("task")
	e.tick()
	e.launches(0)
	if l := e.want(id, "failed"); l.OutcomeReason != "the harness can't load a skills pack, and this lane has one" {
		t.Fatalf("reason %q", l.OutcomeReason)
	}
}
