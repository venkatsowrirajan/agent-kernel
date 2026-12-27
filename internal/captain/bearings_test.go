package captain

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/venkatsowrirajan/agent-kernel/internal/bearings"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func TestBearingsIncludesOpenTodos(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, todo := range []store.Todo{
		{Text: "Ready work\nnext: quoted", Repo: "github.com/o/r"},
		{Text: "Waiting work", Repo: "github.com/o/r", Blocker: "after release\nnext: blocker"},
		{Text: "Completed work", Repo: "github.com/o/r"},
		{Text: "Other repo", Repo: "github.com/o/other"},
	} {
		if _, err := store.AddTodo(s.DB, todo.Text, todo.Repo, todo.Blocker, 0, 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.DoneTodo(s.DB, 3, 2); err != nil {
		t.Fatal(err)
	}
	svc := &Service{S: s, Clock: func() int64 { return 200000 },
		Ensure: func() (int, error) { t.Fatal("bearings started a supervisor"); return 0, nil }}
	c := connect(t, svc)
	out := c.ok("bearings", map[string]any{"repo": "github.com/o/r"},
		"Ready work", "Waiting work", `"ready":true`, `"ready":false`)
	b, err := svc.Bearings("github.com/o/r", "", "")
	if err != nil {
		t.Fatal(err)
	}
	out += "\n" + bearings.Format(b)
	if !strings.Contains(out, "[ready]") || !strings.Contains(out, "[waiting]") ||
		strings.Contains(out, "Completed work") || strings.Contains(out, "Other repo") ||
		strings.Contains(out, "\nnext:") {
		t.Fatalf("bearings todo filtering or indentation:\n%s", out)
	}
}

func TestBearingsTool(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	svc := &Service{S: s, User: "test", Clock: func() int64 { return 200000 },
		Ensure: func() (int, error) { t.Fatal("bearings started a supervisor"); return 0, nil }}
	if err := store.MarkSeen(s.DB, "test", 100, 0); err != nil {
		t.Fatal(err)
	}
	c := connect(t, svc)
	r, err := c.cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "bearings",
		Arguments: map[string]any{"since": "2h"}})
	if err != nil || r.IsError {
		t.Fatalf("bearings: %+v %v", r, err)
	}
	var b bearings.Report
	raw, err := json.Marshal(r.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &b); err != nil || b.Since != 200000-7200 || b.Underway == nil {
		t.Fatalf("structured bearings: %s %v", raw, err)
	}
	seen, err := store.GetSeen(s.DB, "test")
	if err != nil || seen.At != 100 {
		t.Fatalf("bearings moved catch-up mark: %+v %v", seen, err)
	}
	if out, isErr := c.call("bearings", map[string]any{"since": "invalid"}); !isErr ||
		!strings.Contains(out, "can't read since") {
		t.Fatalf("bad since: %v %s", isErr, out)
	}
	if b, err := svc.Bearings("", "1970-01-01T00:00:00Z", ""); err != nil || b.Since != 0 {
		t.Fatalf("explicit epoch replaced by default window: %+v %v", b, err)
	}
}
