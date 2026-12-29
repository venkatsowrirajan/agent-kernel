package skills

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
)

// The published graph schema judges a registry as ReadGraph does: it
// accepts the pack's real registry and every graph ReadGraph reads or
// leaves unread, and refuses every graph ReadGraph refuses.
func TestContractGraphSchema(t *testing.T) {
	real, err := os.ReadFile(filepath.Join("testdata", "registry-39dfd35.json"))
	if err != nil {
		t.Fatal(err)
	}
	accept := map[string]string{
		"software-factory-skills 39dfd35": string(real),
		"fixture":                         skillstest.Registry,
		"no graph limit":                  strings.Replace(skillstest.Registry, `, "limit": 4, "on_limit": "ask_user"`, "", 1),
	}
	for name, c := range unreadGraphs {
		accept[name] = c.registry
	}
	// Edits the kernel still reads: the caps themselves, null where
	// encoding/json takes null as absent, and keys it doesn't read.
	for name, e := range map[string]struct{ old, new string }{
		"limit at the cap":               {`"limit": 4`, `"limit": 1000`},
		"move limit at the cap":          {`"loop": true}`, `"loop": true, "limit": 1000, "on_limit": "ask_user"}`},
		"version at the cap":             {`"version": 1`, `"version": 1000`},
		"null limit":                     {`"limit": 4`, `"limit": null`},
		"null on_limit":                  {`"on_limit": "ask_user"}`, `"on_limit": null}`},
		"null default on a guarded move": {`"guard": "user"`, `"guard": "user", "default": null`},
		"null on, when and loop":         {`"on": "approve"}`, `"on": null, "when": null, "loop": null}`},
		"null skill":                     {`"skills": [`, `"skills": [null, `},
		"null role skills":               {`"review": {"skills": ["review", "review-pr"]}`, `"review": {"skills": null}`},
		"unread keys":                    {`"graph":`, `"Graphs": 1, "job": "x", "Job": "y", "graph":`},
	} {
		registry := strings.Replace(skillstest.Registry, e.old, e.new, 1)
		if registry == skillstest.Registry {
			t.Fatalf("%s: %q isn't in the fixture", name, e.old)
		}
		accept[name] = registry
	}
	for name, registry := range accept {
		if _, _, err := ReadGraph(graphPack(t, registry)); err != nil {
			t.Fatalf("%s: ReadGraph refused it: %v", name, err)
		}
		if err := skillstest.ValidateJSON(GraphSchema, []byte(registry)); err != nil {
			t.Errorf("%s: the schema refused a graph ReadGraph reads: %v", name, err)
		}
	}
	for name, c := range malformedGraphs {
		registry := strings.Replace(skillstest.Registry, c.old, c.new, 1)
		if err := skillstest.ValidateJSON(GraphSchema, []byte(registry)); err == nil {
			t.Errorf("%s: the schema accepted a graph ReadGraph refuses", name)
		}
	}
}

// Each start context has an entry in the published trigger map, and the
// trigger map names no context the kernel lacks.
func TestContractStartTriggers(t *testing.T) {
	if len(StartTriggers) != len(Starts) {
		t.Fatalf("StartTriggers has %d contexts, Starts %d", len(StartTriggers), len(Starts))
	}
	for ctx := range Starts {
		if _, ok := StartTriggers[ctx]; !ok {
			t.Errorf("context %s has no triggers entry", ctx)
		}
	}
}

// The schema's on_limit values are the kernel's own list, plus the empty
// and null values that mean none.
func TestContractOnLimitValues(t *testing.T) {
	var s struct {
		Defs struct {
			OnLimit struct {
				Enum []any `json:"enum"`
			} `json:"onLimit"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(GraphSchema, &s); err != nil {
		t.Fatal(err)
	}
	want := []any{""}
	for _, v := range OnLimitValues {
		want = append(want, v)
	}
	want = append(want, nil)
	if !reflect.DeepEqual(s.Defs.OnLimit.Enum, want) {
		t.Fatalf("schema on_limit enum = %q, want %q", s.Defs.OnLimit.Enum, want)
	}
}
