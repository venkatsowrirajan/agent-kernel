package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// packContract is the skills pack contract, docs/pack-contract.md, as data.
// Every part comes from the code that enforces it.
type packContract struct {
	Contract     int                      `json:"contract"`
	Supports     []int                    `json:"supports"`
	Layout       contractLayout           `json:"layout"`
	Roles        []contractRole           `json:"roles"`
	Starts       []contractStart          `json:"starts"`
	Graph        contractGraph            `json:"graph"`
	WorkerTools  map[string][]worker.Tool `json:"worker_tools"`
	CaptainTools []string                 `json:"captain_tools"`
	Verdict      contractVerdict          `json:"verdict"`
	RunDir       contractRunDir           `json:"run_dir"`
	CLI          []string                 `json:"cli"`
}

type contractLayout struct {
	Registry       string            `json:"registry"`
	RegistrySchema int               `json:"registry_schema"`
	Skill          string            `json:"skill"`
	Frontmatter    []string          `json:"frontmatter"`
	LegacySkill    string            `json:"legacy_skill"`
	LegacyPlugins  map[string]string `json:"legacy_plugins"`
	PluginName     string            `json:"plugin_name"`
}

type contractRole struct {
	Role  string   `json:"role"`
	Lanes []string `json:"lanes,omitempty"`
	Note  string   `json:"note,omitempty"`
}

type contractStart struct {
	Context  string   `json:"context"`
	Lane     string   `json:"lane"`
	Triggers []string `json:"triggers"`
	// Skill is the context's skill in the built-in map, for a pack with no
	// graph the kernel reads.
	Skill string `json:"skill"`
}

type contractGraph struct {
	Version    int             `json:"version"`
	Schema     json.RawMessage `json:"schema"`
	Outcomes   []contractWord  `json:"outcomes"`
	OnLimit    []string        `json:"on_limit"`
	LaneStates []string        `json:"lane_states"`
	Guards     []string        `json:"guards"`
	Terminals  []string        `json:"terminals"`
}

type contractWord struct {
	Word string `json:"word"`
	When string `json:"when"`
}

type contractVerdict struct {
	Schema     int             `json:"schema"`
	Fence      string          `json:"fence"`
	JSONSchema json.RawMessage `json:"json_schema"`
	Rules      []string        `json:"rules"`
}

type contractRunDir struct {
	Dir   string         `json:"dir"`
	Files []contractFile `json:"files"`
}

type contractFile struct {
	Path string `json:"path"`
	What string `json:"what"`
}

// contractCLI is the ak CLI pack tooling may call: each command with the
// flags the contract keeps stable.
var contractCLI = []string{
	"ak skills contract [-json]",
	"ak skills pin [-repo URL] TAG",
	"ak skills show",
	"ak skills next SKILL [OUTCOME]",
	"ak scorecard [-json] [-failures] [-since T]",
	"ak supervise [-max-live N]",
	"ak submit -repo PATH -deliver local [-harness H] TASK",
	"ak status [-json]",
	"ak answer LANE TEXT",
}

func buildContract() (packContract, error) {
	workerTools, err := worker.LaneTools()
	if err != nil {
		return packContract{}, fmt.Errorf("worker tools: %w", err)
	}
	captainTools, err := captain.ToolNames()
	if err != nil {
		return packContract{}, fmt.Errorf("captain tools: %w", err)
	}
	c := packContract{
		Contract: skills.ContractVersion,
		Supports: skills.ContractSupports,
		Layout: contractLayout{
			Registry:       "registry.json",
			RegistrySchema: skills.RegistrySchema,
			Skill:          "skills/<name>/SKILL.md",
			Frontmatter:    []string{"name", "description"},
			LegacySkill:    "plugins/<plugin>/skills/<name>/SKILL.md",
			LegacyPlugins:  skills.LegacyPlugins(),
			PluginName:     skills.PackName,
		},
		Starts: []contractStart{},
		Graph: contractGraph{
			Version: skills.GraphVersion,
			Schema:  skills.GraphSchema,
			Outcomes: []contractWord{
				{skills.OutcomeDone, "a skill ends with no other outcome; a move with no on takes it"},
				{worker.VerdictApprove, "a review lane approves the change (the approve tool)"},
				{worker.VerdictChanges, "a review lane asks for changes (the request_changes tool)"},
			},
			OnLimit:    skills.OnLimitValues,
			LaneStates: []string{string(skills.Delivered), string(skills.Undelivered)},
			Guards:     []string{skills.GuardUser},
			Terminals:  []string{"end", "user"},
		},
		WorkerTools:  workerTools,
		CaptainTools: captainTools,
		Verdict: contractVerdict{
			Schema:     worker.PRVerdictSchema,
			Fence:      worker.PRVerdictFence,
			JSONSchema: worker.PRVerdictJSONSchema,
			Rules: []string{
				"A report holds exactly one block: a line of exactly ```" + worker.PRVerdictFence +
					", the JSON, and a line of exactly ```. Other fenced blocks are never verdicts.",
				"The block is one JSON object with unique keys, and every number is an integer literal.",
				"head_sha is the PR head the kernel fetched for the review.",
				"coverage always holds both lists, reviewed and unreviewed, even when one is empty ([]).",
			},
		},
		RunDir: contractRunDir{
			Dir: "$AK_RUN_DIR, which is $AK_HOME/runs/<lane>/<run>. Read-only and best effort: a file may be missing.",
			Files: []contractFile{
				{"prompt.md", "the run's brief, or a pointer to brief.md"},
				{"brief.md", "a brief too long for the command line"},
				{skills.PackDir + "/skills/<name>/SKILL.md", "the skills of the role the run loaded"},
				{devlane.CheckLog, "output of the checks run on the run's work"},
				{devlane.PRPackDir + "/" + devlane.PRPackView, "a PR report lane's PR, from gh pr view"},
				{devlane.PRPackDir + "/" + devlane.PRPackDiff, "a PR report lane's PR diff"},
				{devlane.PRPackDir + "/" + devlane.PRPackComments, "a PR report lane's review comments, one per line"},
				{devlane.PRPackDir + "/" + devlane.PRPackErrors, "what the PR pack could not read"},
			},
		},
		CLI: contractCLI,
	}
	// Roles by the lane kinds that load them.
	for _, role := range []string{skills.RoleDev, skills.RoleReview} {
		r := contractRole{Role: role}
		for _, kind := range []string{lane.KindDev, lane.KindReport, lane.KindReview, lane.KindJudge} {
			if skills.KindRole(kind) == role {
				r.Lanes = append(r.Lanes, kind)
			}
		}
		c.Roles = append(c.Roles, r)
	}
	c.Roles = append(c.Roles,
		contractRole{Role: skills.RolePRReview, Note: "a report lane the kernel starts on a followed PR's new head loads it when the pack has it, else review"},
		contractRole{Role: skills.RoleCaptain, Note: "the captain's skills; the kernel builds no lane plugin from it"})
	for _, ctx := range slices.Sorted(maps.Keys(skills.Starts)) {
		kind, _, _ := strings.Cut(ctx, ".") // dev.follow is a dev lane's context
		c.Starts = append(c.Starts, contractStart{Context: ctx, Lane: kind,
			Triggers: skills.StartTriggers[ctx], Skill: skills.Starts[ctx]})
	}
	return c, nil
}

// skillsContract prints the contract: JSON with asJSON, else a summary
// that points at the doc.
func skillsContract(w io.Writer, asJSON bool) error {
	c, err := buildContract()
	if err != nil {
		return err
	}
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		return enc.Encode(c)
	}
	fmt.Fprintf(w, "skills pack contract %d (supports %s). docs/pack-contract.md says what each part means.\n",
		c.Contract, joinInts(c.Supports))
	fmt.Fprintf(w, "layout: %s schema %d, %s (legacy %s), plugin %s\n",
		c.Layout.Registry, c.Layout.RegistrySchema, c.Layout.Skill, c.Layout.LegacySkill, c.Layout.PluginName)
	for _, r := range c.Roles {
		if len(r.Lanes) > 0 {
			fmt.Fprintf(w, "role %s: %s lanes\n", r.Role, strings.Join(r.Lanes, ", "))
		} else {
			fmt.Fprintf(w, "role %s: %s\n", r.Role, r.Note)
		}
	}
	for _, s := range c.Starts {
		trig := strings.Join(s.Triggers, ", ")
		if trig == "" {
			trig = "the dev start skill's default done move"
		}
		fmt.Fprintf(w, "start %s: %s (with no graph: %s)\n", s.Context, trig, s.Skill)
	}
	fmt.Fprintf(w, "graph: version %d, on_limit %s\n", c.Graph.Version, strings.Join(c.Graph.OnLimit, ", "))
	for _, kind := range slices.Sorted(maps.Keys(c.WorkerTools)) {
		var names []string
		for _, t := range c.WorkerTools[kind] {
			names = append(names, t.Name)
		}
		fmt.Fprintf(w, "worker tools, %s: %s\n", kind, strings.Join(names, ", "))
	}
	fmt.Fprintf(w, "captain tools: %d\n", len(c.CaptainTools))
	fmt.Fprintf(w, "verdict: schema %d in a ```%s block\n", c.Verdict.Schema, c.Verdict.Fence)
	fmt.Fprintf(w, "ak skills contract -json prints all of it, with the JSON Schemas.\n")
	return nil
}

func joinInts(xs []int) string {
	var s []string
	for _, x := range xs {
		s = append(s, fmt.Sprint(x))
	}
	return strings.Join(s, ", ")
}
