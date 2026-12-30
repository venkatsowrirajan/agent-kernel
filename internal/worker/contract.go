package worker

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
)

// ToolField is one input field of a worker tool.
type ToolField struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required,omitempty"`
}

// Tool is a worker tool and its input fields, sorted by name.
type Tool struct {
	Name   string      `json:"name"`
	Fields []ToolField `json:"fields"`
}

// ReviewSeverities names the review lanes whose reviewer gives each finding
// a severity, in LaneTools.
const ReviewSeverities = lane.KindReview + ".severities"

// LaneTools lists the tools the worker MCP server offers a run on each lane
// kind that loads a skills pack, sorted by name. It reads them from the
// server's own registration, so a tool added there shows up here. A review
// lane with severities gets its own entry, since its request_changes takes
// typed findings.
func LaneTools() (map[string][]Tool, error) {
	out := map[string][]Tool{}
	for name, role := range map[string]Role{
		lane.KindDev:     kindRole(lane.KindDev, false),
		lane.KindReport:  kindRole(lane.KindReport, false),
		lane.KindReview:  kindRole(lane.KindReview, false),
		ReviewSeverities: kindRole(lane.KindReview, true),
	} {
		tools, err := serverTools(roleKernel{role})
		if err != nil {
			return nil, err
		}
		out[name] = tools
	}
	return out, nil
}

func serverTools(k Kernel) ([]Tool, error) {
	srv, err := NewServer(k, "contract", Pack{})
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		return nil, err
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "contract"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		return nil, err
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		return nil, err
	}
	var out []Tool
	for _, t := range res.Tools {
		b, err := json.Marshal(t.InputSchema)
		if err != nil {
			return nil, err
		}
		var in struct {
			Properties map[string]struct {
				Type any `json:"type"`
			} `json:"properties"`
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(b, &in); err != nil {
			return nil, err
		}
		tool := Tool{Name: t.Name, Fields: []ToolField{}}
		for name, p := range in.Properties {
			tool.Fields = append(tool.Fields, ToolField{Name: name, Type: jsonType(p.Type), Required: slices.Contains(in.Required, name)})
		}
		slices.SortFunc(tool.Fields, func(a, b ToolField) int { return strings.Compare(a.Name, b.Name) })
		out = append(out, tool)
	}
	slices.SortFunc(out, func(a, b Tool) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// jsonType is a field's JSON Schema type, less the null an optional
// pointer or slice adds.
func jsonType(t any) string {
	switch t := t.(type) {
	case string:
		return t
	case []any:
		var types []string
		for _, x := range t {
			if s, ok := x.(string); ok && s != "null" {
				types = append(types, s)
			}
		}
		return strings.Join(types, "|")
	}
	return ""
}

// roleKernel is a Kernel that only knows its role: enough to build a
// server and list its tools.
type roleKernel struct{ role Role }

var errListOnly = errors.New("this server only lists its tools")

func (k roleKernel) Role() (Role, error)                 { return k.role, nil }
func (roleKernel) Declare(Declaration) (int64, error)    { return 0, errListOnly }
func (roleKernel) Propose(Learning) (int64, error)       { return 0, errListOnly }
func (roleKernel) Rule(Ruling) (int64, error)            { return 0, errListOnly }
func (roleKernel) ReadMessages() ([]Message, error)      { return nil, errListOnly }
func (roleKernel) Hook(kind, event, detail string) error { return errListOnly }
