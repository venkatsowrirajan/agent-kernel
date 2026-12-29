package worker

import (
	"slices"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
)

// The published verdict schema judges every block in ParsePRVerdict's tests
// as the parser does. What the schema can't see stays the parser's: the
// fences around the block, whether head_sha is the head the kernel fetched,
// and whether a finding's line range ends before it starts.
func TestContractPRVerdictSchema(t *testing.T) {
	for name, body := range map[string]string{
		"request_changes with ask_user":    goodVerdict("request_changes", askFindings),
		"clean approve":                    goodApprove,
		"request_changes with no findings": goodVerdict("request_changes", "[]"),
	} {
		if v, err := ParsePRVerdict(verdictBlock(body), vHead); v == nil || err != nil {
			t.Fatalf("%s: the parser refused it: %v", name, err)
		}
		if err := skillstest.ValidateJSON(PRVerdictJSONSchema, []byte(body)); err != nil {
			t.Errorf("%s: the schema refused a block the parser accepts: %v", name, err)
		}
	}
	for _, where := range goodWheres {
		body := goodVerdict("request_changes", `[{"severity":"nit","where":"`+where+`","text":"x","confidence":90}]`)
		if err := skillstest.ValidateJSON(PRVerdictJSONSchema, []byte(body)); err != nil {
			t.Errorf("where %q: the schema refused a block the parser accepts: %v", where, err)
		}
	}
	var fences []string
	for name, c := range badVerdicts {
		blocks, err := verdictBlocks(c.report)
		if err != nil || len(blocks) != 1 {
			fences = append(fences, name)
			continue
		}
		_, perr := ParsePRVerdict(c.report, c.head)
		serr := skillstest.ValidateJSON(PRVerdictJSONSchema, []byte(blocks[0]))
		parserOnly := strings.Contains(perr.Error(), "but the lane reviewed") || strings.Contains(perr.Error(), "no recorded head") ||
			strings.Contains(perr.Error(), "ends before it starts")
		switch {
		case parserOnly && serr != nil:
			t.Errorf("%s: the block is well formed, but the schema refused it: %v", name, serr)
		case !parserOnly && serr == nil:
			t.Errorf("%s: the schema accepted a block the parser refuses (%v)", name, perr)
		}
	}
	slices.Sort(fences)
	if want := []string{"four-tick close", "space before close", "two blocks", "unclosed fence"}; !slices.Equal(fences, want) {
		t.Errorf("cases refused for their fences = %q, want %q", fences, want)
	}
}

// The contract's tool list is what the worker server registers for each
// lane kind: a dev lane can make rulings, a review lane gives verdicts in
// place of complete, and its severities form takes typed findings.
func TestContractLaneTools(t *testing.T) {
	tools, err := LaneTools()
	if err != nil {
		t.Fatal(err)
	}
	names := func(kind string) string {
		var out []string
		for _, tl := range tools[kind] {
			out = append(out, tl.Name)
		}
		return strings.Join(out, ",")
	}
	for kind, want := range map[string]string{
		"dev":            "blocked,complete,fail,needs_decision,progress,read_messages,remember,ruling",
		"report":         "blocked,complete,fail,needs_decision,progress,read_messages,remember",
		"review":         "approve,blocked,progress,request_changes",
		ReviewSeverities: "approve,blocked,progress,request_changes",
	} {
		if got := names(kind); got != want {
			t.Errorf("%s tools = %s, want %s", kind, got, want)
		}
	}
	field := func(kind, tool, name string) ToolField {
		for _, tl := range tools[kind] {
			for _, f := range tl.Fields {
				if tl.Name == tool && f.Name == name {
					return f
				}
			}
		}
		return ToolField{}
	}
	for _, c := range []struct {
		kind, tool string
		want       ToolField
	}{
		{"dev", "complete", ToolField{Name: "summary", Type: "string", Required: true}},
		{"dev", "complete", ToolField{Name: "no_change", Type: "boolean"}},
		{"dev", "complete", ToolField{Name: "pr_body", Type: "string"}},
		{"dev", "progress", ToolField{Name: "wait_minutes", Type: "integer"}},
		{"review", "request_changes", ToolField{Name: "findings", Type: "string", Required: true}},
		{ReviewSeverities, "request_changes", ToolField{Name: "findings", Type: "array", Required: true}},
	} {
		if got := field(c.kind, c.tool, c.want.Name); got != c.want {
			t.Errorf("%s %s field %s = %+v, want %+v", c.kind, c.tool, c.want.Name, got, c.want)
		}
	}
}
