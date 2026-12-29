package skills

import (
	"os"
	"path/filepath"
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
