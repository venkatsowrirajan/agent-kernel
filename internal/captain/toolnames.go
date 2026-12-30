package captain

import (
	"context"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolNames lists the captain MCP server's tools, sorted, from the server's
// own registration. ak mounts no app's tools yet, so these are the kernel's. The skills pack contract publishes them as the tools a
// captain-role skill may name.
func ToolNames() ([]string, error) {
	srv, err := NewServer(&Service{}, "contract")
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
	var out []string
	for _, t := range res.Tools {
		out = append(out, t.Name)
	}
	slices.Sort(out)
	return out, nil
}
