package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// A captain server bound to work refuses to cancel an oss lane, and the
// user's own ak cancel goes through. A todo added from the work session lists
// in ak todo ls, named with its workspace.
func TestCrossWorkspaceCLI(t *testing.T) {
	d := newDemo(t)
	src, git := filepath.Join(d.tmp, "src"), filepath.Join(d.tmp, "git")
	for _, dir := range []string{src, git} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	d.run(d.bin, "workspace", "add", "work", "-dirs", src)
	d.run(d.bin, "workspace", "add", "oss", "-dirs", git)
	s, err := store.Open(supervisor.DBPath(d.home))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	oss, err := store.WorkspaceByName(s.DB, "oss")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertLane(s.DB, &store.Lane{ID: "loss", Pack: lane.KindDev, Title: "oss work",
		State: string(lane.Failed), WorkspaceID: oss.ID}); err != nil {
		t.Fatal(err)
	}

	work := startCaptainEnv(t, d, claudeSession(d, "work", d.tmp, "work"), "-no-autostart")
	if out, isErr := work.tool("cancel_lane", map[string]any{"lane": "loss"}); !isErr ||
		!strings.Contains(out, "run `ak cancel loss` from a terminal") {
		t.Fatalf("cancel_lane from work: %v %s", isErr, out)
	}
	if evs, err := store.ListEvents(s.DB, "", "loss", 5); err != nil || len(evs) != 0 {
		t.Fatalf("a refused cancel queued %+v %v", evs, err)
	}
	if out, stderr, code := ak(t, d.env, "", "cancel", "loss"); code != 0 || !strings.Contains(stderr, "no supervisor is running") {
		t.Fatalf("ak cancel: code %d %s %s", code, out, stderr)
	}
	if evs, err := store.ListEvents(s.DB, "pending", "loss", 5); err != nil || len(evs) != 1 || evs[0].Type != "captain.cancel" {
		t.Fatalf("ak cancel queued %+v %v", evs, err)
	}

	if out, isErr := work.tool("add_todo", map[string]any{"text": "work work"}); isErr {
		t.Fatalf("add_todo: %s", out)
	}
	if out := d.run(d.bin, "todo", "ls"); !strings.Contains(out, "workspace work work work") {
		t.Fatalf("ak todo ls:\n%s", out)
	}
}
