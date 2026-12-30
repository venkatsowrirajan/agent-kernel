package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// builtPack writes a run's built plugin with the given skills.
func builtPack(t *testing.T, names ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "pack")
	for _, n := range names {
		p := filepath.Join(dir, "skills", n, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("---\nname: "+n+"\ndescription: the "+n+" skill\n---\nDo "+n+".\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// dirPack serves the plugin at dir plainly. The skills package's reads hold
// it to the role build's rules, and cmd/ak tests them through the command.
func dirPack(dir string) Pack {
	return Pack{
		Dir: dir,
		List: func() ([]SkillInfo, error) {
			entries, err := os.ReadDir(filepath.Join(dir, "skills"))
			var out []SkillInfo
			for _, e := range entries {
				out = append(out, SkillInfo{Name: e.Name(), Description: "the " + e.Name() + " skill"})
			}
			return out, err
		},
		File: func(skill, path string) ([]byte, error) {
			if path == "" {
				path = "SKILL.md"
			}
			return os.ReadFile(filepath.Join(dir, "skills", skill, path))
		},
	}
}

// agyOnly serves skills to runs on agy, as the supervisor does.
func agyOnly(h string) bool { return h == "agy" }

// The kernel serves a run its skills only when its lane recorded a pack and
// the harness that started the run can't load one, so a Claude Code or
// Copilot CLI run keeps its tools. It goes by the run's adapter, not the
// lane's harness: a lane on the default harness ("") keeps the adapter its
// run started on when a supervisor restarts with another default.
func TestRoleSkills(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for i, c := range []struct {
		l       store.Lane
		adapter string
		want    Role
	}{
		{store.Lane{Pack: "dev", Harness: "agy", Skills: "v1@abc"}, "agy", Role{Dev: true, Skills: true}},
		{store.Lane{Pack: "review", Harness: "agy", Skills: "v1@abc"}, "agy", Role{Review: true, Skills: true}},
		{store.Lane{Pack: "report", Harness: "agy", Skills: "v1@abc"}, "agy", Role{Skills: true}},
		{store.Lane{Pack: "dev", Harness: "agy"}, "agy", Role{Dev: true}},
		{store.Lane{Pack: "dev", Harness: "claude", Skills: "v1@abc"}, "claude", Role{Dev: true}},
		{store.Lane{Pack: "dev", Skills: "v1@abc"}, "claude", Role{Dev: true}},
		{store.Lane{Pack: "dev", Skills: "v1@abc"}, "agy", Role{Dev: true, Skills: true}},
	} {
		l := c.l
		l.ID, l.State = "l"+string(rune('a'+i)), "running"
		if err := store.InsertLane(s.DB, &l); err != nil {
			t.Fatal(err)
		}
		r := newRun(t, s, &l, i+1)
		if _, err := s.DB.Exec(`UPDATE runs SET adapter = ? WHERE id = ?`, c.adapter, r.ID); err != nil {
			t.Fatal(err)
		}
		got, err := Local{S: s, Token: r.Token, ServesSkills: agyOnly}.Role()
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v on %s: %+v, %v", c.l, c.adapter, got, err)
		}
		if got, _ := (Local{S: s, Token: r.Token}).Role(); got.Skills {
			t.Errorf("%+v: served with no ServesSkills", c.l)
		}
	}
}

// The skill tool lists the run's skills and serves their files from its
// built plugin, and a relayed role carries Skills.
func TestSkillTool(t *testing.T) {
	s, l, r := setup(t)
	if _, err := s.DB.Exec(`UPDATE lanes SET harness = 'agy', skills = 'v1@abc' WHERE id = ?`, l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE runs SET adapter = 'agy' WHERE id = ?`, r.ID); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	b, err := Listen(dir, Local{S: s, Token: r.Token, ServesSkills: agyOnly})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	if role, err := (Relay{RunDir: dir, Token: r.Token}).Role(); err != nil || !role.Skills {
		t.Fatalf("relayed role %+v, %v", role, err)
	}
	pack := builtPack(t, "implement", "pr-fix")
	ref := filepath.Join(pack, "skills", "implement", "references", "tdd.md")
	os.MkdirAll(filepath.Dir(ref), 0o700)
	if err := os.WriteFile(ref, []byte("red, green"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(Local{S: s, Token: r.Token, ServesSkills: agyOnly}, "test", dirPack(pack))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range list.Tools {
		names = append(names, tl.Name)
	}
	sort.Strings(names)
	if got := strings.Join(names, ","); got != "blocked,complete,fail,needs_decision,progress,read_messages,remember,ruling,skill" {
		t.Fatalf("tools %s", got)
	}
	call := func(args map[string]any) (SkillOut, *mcp.CallToolResult) {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: Skill, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		var out SkillOut
		if !res.IsError {
			b, _ := json.Marshal(res.StructuredContent)
			json.Unmarshal(b, &out)
		}
		return out, res
	}
	if out, res := call(nil); res.IsError || len(out.Skills) != 2 || out.Skills[0].Name != "implement" ||
		out.Skills[1].Description != "the pr-fix skill" {
		t.Fatalf("list: %+v %+v", out, res)
	}
	if out, res := call(map[string]any{"skill": "implement"}); res.IsError || !strings.Contains(out.Text, "Do implement.") ||
		out.Dir != filepath.Join(pack, "skills", "implement") {
		t.Fatalf("implement: %+v %+v", out, res)
	}
	if out, res := call(map[string]any{"skill": "implement", "path": "references/tdd.md"}); res.IsError || out.Text != "red, green" {
		t.Fatalf("reference: %+v %+v", out, res)
	}
	if out, res := call(map[string]any{"path": "references/tdd.md"}); !res.IsError || len(out.Skills) != 0 ||
		!strings.Contains(fmt.Sprint(res.Content[0]), "needs a skill") {
		t.Fatalf("a path with no skill: %+v %+v", out, res)
	}
	if _, res := call(map[string]any{"skill": "review"}); !res.IsError {
		t.Error("a skill the pack lacks was served")
	}
	if _, err := ServeSkill(Pack{}, SkillIn{}); err == nil {
		t.Error("served a run with no pack")
	}
}

// A run whose harness loads its own pack gets no skill tool.
func TestNoSkillToolForLoadedPacks(t *testing.T) {
	s, l, r := setup(t)
	if _, err := s.DB.Exec(`UPDATE lanes SET harness = 'claude', skills = 'v1@abc' WHERE id = ?`, l.ID); err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(Local{S: s, Token: r.Token, ServesSkills: agyOnly}, "test", dirPack(builtPack(t, "implement")))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: Skill}); err == nil && !res.IsError {
		t.Fatal("skill tool on a claude run")
	}
}
