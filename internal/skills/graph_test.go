package skills

import (
	"slices"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
)

func graphPack(t *testing.T, registry string) string {
	t.Helper()
	dir := t.TempDir()
	skillstest.WritePack(t, dir, registry)
	return dir
}

func moveNames(ms []Move) []string {
	var out []string
	for _, m := range ms {
		s := m.To
		if m.Default {
			s += " (default)"
		}
		if m.Guard != "" {
			s += " [" + m.Guard + "]"
		}
		out = append(out, s)
	}
	return out
}

func TestGraphNext(t *testing.T) {
	g, ok, err := ReadGraph(graphPack(t, skillstest.Registry))
	if err != nil || !ok || g.Version != 1 {
		t.Fatalf("ReadGraph = %+v, %v, %v", g, ok, err)
	}
	for _, c := range []struct {
		skill, outcome string
		st             LaneState
		want           []string
	}{
		{"review", "changes", Undelivered, []string{"implement (default)", "plan [user]"}},
		{"review", "changes", Delivered, []string{"pr-fix (default)", "plan [user]"}},
		{"review", "changes", "", []string{"implement (default)", "pr-fix (default)", "plan [user]"}},
		{"review", "approve", Delivered, []string{"end"}},
		{"plan", "done", "", []string{"implement (default)"}},
		{"plan", "split", "", []string{"to-tickets"}},
		{"plan", "gap", "", nil},
		{"clarify", "done", "", nil},
	} {
		if got := moveNames(g.Next(c.skill, c.outcome, c.st)); !slices.Equal(got, c.want) {
			t.Errorf("Next(%s, %s, %q) = %q, want %q", c.skill, c.outcome, c.st, got, c.want)
		}
	}
	if m := g.Next("review", "changes", Delivered)[0]; !m.Loop {
		t.Errorf("review's changes move lost loop: %+v", m)
	}
	if limit, onLimit, ok := g.Cap(); limit != 4 || onLimit != OnLimitAskUser || !ok {
		t.Errorf("Cap() = %d, %q, %v, want 4, ask_user, true", limit, onLimit, ok)
	}
}

// unreadGraphs are registries whose graph ReadGraph leaves unread, with no
// error, and the graph version it reports.
var unreadGraphs = map[string]struct {
	registry string
	version  int
}{
	"no graph":   {strings.Replace(skillstest.Registry, `"graph": {"version": 1, "limit": 4, "on_limit": "ask_user"},`, "", 1), 0},
	"null graph": {strings.Replace(skillstest.Registry, `{"version": 1, "limit": 4, "on_limit": "ask_user"}`, "null", 1), 0},
	// A later version may change the moves' shape too.
	"version 2": {strings.NewReplacer(`"version": 1`, `"version": 2`, `"default": true`, `"default": "yes"`).Replace(skillstest.Registry), 2},
	"version 2 with a new graph shape": {strings.Replace(skillstest.Registry, `{"version": 1, "limit": 4, "on_limit": "ask_user"}`,
		`{"version": 2, "limit": {"review": 4}, "on_limit": ["ask_user"]}`, 1), 2},
}

// A graph the kernel can't read leaves the kernel's own behaviour: no graph,
// or a version it doesn't know, is ok false and no error.
func TestGraphAbsentOrUnknown(t *testing.T) {
	for name, c := range unreadGraphs {
		t.Run(name, func(t *testing.T) {
			dir := graphPack(t, c.registry)
			g, ok, err := ReadGraph(dir)
			if err != nil || ok || g.Version != c.version {
				t.Fatalf("ReadGraph = %+v, %v, %v, want version %d, false, nil", g, ok, err, c.version)
			}
			if _, _, ok := g.Cap(); ok {
				t.Error("an unread graph has a cap")
			}
			if err := validate(dir, "v"); err != nil {
				t.Errorf("pinning refused it: %v", err)
			}
		})
	}
	g, ok, err := ReadGraph(t.TempDir())
	if err != nil || ok || g.Version != 0 {
		t.Fatalf("no registry: %+v, %v, %v", g, ok, err)
	}
}

func TestGraphNoCap(t *testing.T) {
	g, ok, err := ReadGraph(graphPack(t, strings.Replace(skillstest.Registry, `, "limit": 4, "on_limit": "ask_user"`, "", 1)))
	if err != nil || !ok {
		t.Fatalf("ReadGraph = %v, %v", ok, err)
	}
	if limit, _, ok := g.Cap(); ok {
		t.Fatalf("a graph with no limit has cap %d", limit)
	}
}

// malformedGraphs are edits to skillstest.Registry that make its version 1
// graph one ReadGraph refuses: old is replaced by new, and the error holds
// want.
var malformedGraphs = map[string]struct{ old, new, want string }{
	"graph not an object": {`{"version": 1, "limit": 4, "on_limit": "ask_user"}`, `[1]`, "graph"},
	"no version":          {`"version": 1, `, ``, "version must be a positive integer"},
	"version a string":    {`"version": 1`, `"version": "1"`, "graph"},
	"negative limit":      {`"limit": 4`, `"limit": -1`, "limit must not be negative"},
	"limit an object":     {`"limit": 4`, `"limit": {"review": 4}`, "graph"},
	"unknown on_limit":    {`"on_limit": "ask_user"}`, `"on_limit": "stop"}`, `on_limit "stop" isn't one of: ask_user`},
	"move on_limit ship":  {`"loop": true}`, `"loop": true, "on_limit": "ship"}`, `on_limit "ship" isn't one of: ask_user`},
	"next not a list":     {`"next": [{"to": "end", "default": true}]},`, `"next": {"to": "end"}},`, "skill pr-fix next"},
	"move with no to":     {`{"to": "end", "on": "approve"}`, `{"on": "approve"}`, "skill review next[0]: a move needs to"},
	"unknown when":        {`"when": "delivered"`, `"when": "merged"`, `when "merged"`},
	"unknown guard":       {`"guard": "user"`, `"guard": "captain"`, `guard "captain"`},
	"guarded default":     {`"guard": "user"`, `"guard": "user", "default": true`, "a guarded move can't be a default"},
	"negative move limit": {`"loop": true}`, `"loop": true, "limit": -2}`, "limit must not be negative"},
	// encoding/json matches keys ignoring case, so a case variant would be
	// read. The kernel refuses it, as the published schema does.
	"Graph":                   {`"graph":`, `"Graph":`, `key "Graph" must be spelled "graph"`},
	"SKILLS":                  {`"skills": [`, `"SKILLS": [`, `key "SKILLS" must be spelled "skills"`},
	"Kelvin sign skills":      {`"skills": [`, "\"s\u212aills\": [", `must be spelled "skills"`},
	"Roles":                   {`"roles":`, `"Roles":`, `key "Roles" must be spelled "roles"`},
	"role Skills":             {`"dev": {"skills"`, `"dev": {"Skills"`, `roles: dev: key "Skills" must be spelled "skills"`},
	"Name":                    {`{"name": "implement"`, `{"Name": "implement"`, `skills[0]: key "Name" must be spelled "name"`},
	"Plugin":                  {`"plugin": "factory-worker"`, `"Plugin": "factory-worker"`, `key "Plugin" must be spelled "plugin"`},
	"Next":                    {`"next": [{"to": "end", "default": true}]},`, `"Next": [{"to": "end", "default": true}]},`, `key "Next" must be spelled "next"`},
	"Version":                 {`"version": 1`, `"Version": 1`, `graph: key "Version" must be spelled "version"`},
	"long s version":          {`"version": 1`, "\"ver\u017fion\": 1", `must be spelled "version"`},
	"Limit":                   {`"limit": 4`, `"Limit": 4`, `key "Limit" must be spelled "limit"`},
	"On_Limit":                {`"on_limit": "ask_user"}`, `"On_Limit": "ask_user"}`, `key "On_Limit" must be spelled "on_limit"`},
	"To":                      {`{"to": "end", "on": "approve"}`, `{"To": "end", "on": "approve"}`, `next: [0]: key "To" must be spelled "to"`},
	"On":                      {`{"to": "end", "on": "approve"}`, `{"to": "end", "On": "approve"}`, `key "On" must be spelled "on"`},
	"When":                    {`"when": "delivered"`, `"When": "delivered"`, `key "When" must be spelled "when"`},
	"Guard":                   {`"guard": "user"`, `"Guard": "user"`, `key "Guard" must be spelled "guard"`},
	"Default":                 {`"default": true`, `"Default": true`, `key "Default" must be spelled "default"`},
	"Loop":                    {`"loop": true}`, `"Loop": true}`, `key "Loop" must be spelled "loop"`},
	"move Limit":              {`"loop": true}`, `"loop": true, "Limit": 2}`, `key "Limit" must be spelled "limit"`},
	"move ON_LIMIT":           {`"loop": true}`, `"loop": true, "ON_LIMIT": "ask_user"}`, `key "ON_LIMIT" must be spelled "on_limit"`},
	"limit twice":             {`"limit": 4`, `"limit": 4, "limit": 5`, `key "limit" appears twice`},
	"skill not an object":     {`"skills": [`, `"skills": [1, `, "registry.json"},
	"name not a string":       {`{"name": "implement"`, `{"name": 7`, "registry.json"},
	"role not an object":      {`"dev": {"skills": ["implement", "pr-fix"]}`, `"dev": ["implement"]`, "registry.json"},
	"role skills a string":    {`"review": {"skills": ["review", "review-pr"]}`, `"review": {"skills": "review"}`, "registry.json"},
	"limit over the cap":      {`"limit": 4`, `"limit": 1001`, "limit must be at most 1000"},
	"limit past int64":        {`"limit": 4`, `"limit": 99999999999999999999`, "graph"},
	"move limit over the cap": {`"loop": true}`, `"loop": true, "limit": 1001}`, "limit must be at most 1000"},
	"version over the cap":    {`"version": 1`, `"version": 1001`, "version must be at most 1000"},
	"version past int64":      {`"version": 1`, `"version": 99999999999999999999`, "graph"},
}

// A malformed graph of a known version is an error, and pinning refuses it.
func TestGraphMalformed(t *testing.T) {
	for name, c := range malformedGraphs {
		t.Run(name, func(t *testing.T) {
			registry := strings.Replace(skillstest.Registry, c.old, c.new, 1)
			if registry == skillstest.Registry {
				t.Fatalf("%q isn't in the fixture", c.old)
			}
			dir := graphPack(t, registry)
			if _, ok, err := ReadGraph(dir); err == nil || ok || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("ReadGraph = %v, %v, want an error with %q", ok, err, c.want)
			}
			if err := validate(dir, "v7"); err == nil || !strings.Contains(err.Error(), "tag v7: registry.json") {
				t.Fatalf("pinning accepted it: %v", err)
			}
		})
	}
}

// LoopCap is the cap of the loop move a skill takes on an outcome in a lane
// state: the move's own limit, else the graph's.
func TestGraphLoopCap(t *testing.T) {
	registry := strings.Replace(skillstest.Registry, `"when": "undelivered", "default": true, "loop": true}`,
		`"when": "undelivered", "default": true, "loop": true, "limit": 2}`, 1)
	g, ok, err := ReadGraph(graphPack(t, registry))
	if err != nil || !ok {
		t.Fatalf("ReadGraph = %v, %v", ok, err)
	}
	for _, c := range []struct {
		skill, outcome string
		st             LaneState
		want           int
		wantOK         bool
	}{
		{"review", "changes", Undelivered, 2, true},
		{"review", "changes", Delivered, 4, true},
		{"review", "approve", Delivered, 4, true},
		{"plan", "done", "", 4, true},
	} {
		limit, onLimit, ok := g.LoopCap(c.skill, c.outcome, c.st)
		if limit != c.want || ok != c.wantOK || onLimit != OnLimitAskUser {
			t.Errorf("LoopCap(%s, %s, %q) = %d, %q, %v, want %d, ask_user, %v", c.skill, c.outcome, c.st, limit, onLimit, ok, c.want, c.wantOK)
		}
	}
	noGraphCap, ok, err := ReadGraph(graphPack(t, strings.Replace(registry, `, "limit": 4, "on_limit": "ask_user"`, "", 1)))
	if err != nil || !ok {
		t.Fatalf("ReadGraph = %v, %v", ok, err)
	}
	if limit, _, ok := noGraphCap.LoopCap("review", "changes", Undelivered); limit != 2 || !ok {
		t.Errorf("move cap with no graph cap = %d, %v, want 2, true", limit, ok)
	}
	if limit, _, ok := noGraphCap.LoopCap("review", "changes", Delivered); ok {
		t.Errorf("a move with no limit in a graph with none has cap %d", limit)
	}
}
