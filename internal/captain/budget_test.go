package captain

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// needs_attention shows the attention budget of every workspace in scope,
// with n/cap where a cap is set, under its mode line.
func TestAttentionBudgetLine(t *testing.T) {
	home := t.TempDir()
	s, err := store.Open(filepath.Join(home, "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := store.AddWorkspace(s.DB, home, &store.Workspace{Name: "oss", CreatedAt: 1, MaxOpenPRs: 15,
		MaxWait: 86400}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{S: s, Home: home, Clock: func() int64 { return 1_000_000 }}
	c := connect(t, svc)
	const def = "attention budget, workspace default: 0 questions, 0 blocking, 0 ready, 0 open PRs, oldest wait none\n"
	const oss = "attention budget, workspace oss: 0 questions, 0 blocking, 0 ready, 0/15 open PRs, oldest wait none/24h\n"
	c.ok("needs_attention", map[string]any{"workspace": "all"}, def, oss)
	if out := c.ok("needs_attention", map[string]any{"workspace": "oss"}, oss); strings.Contains(out, def) {
		t.Fatalf("oss's scope shows default's budget:\n%s", out)
	}
}
