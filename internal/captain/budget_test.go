package captain

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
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

// A submit into a workspace at its open PR cap still queues the lane, and the
// reply says it waits on the attention budget and why. Its next: line names
// the cap and the numbers.
func TestBudgetSubmit(t *testing.T) {
	home, repo, s := kernel(t)
	svc := &Service{S: s, Home: home, Wait: 10 * time.Second, Poll: 20 * time.Millisecond}
	url := "https://github.com/o/r/pull/1"
	if err := store.InsertLane(s.DB, &store.Lane{ID: "lpr0001", Pack: lane.KindDev, Title: "pr", Repo: repo,
		State: string(lane.Done), PRURL: url, CreatedAt: 1, UpdatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveForgePR(s.DB, &store.ForgePR{LaneID: "lpr0001", PRURL: url}); err != nil {
		t.Fatal(err)
	}
	w, err := store.GetWorkspace(s.DB, 0)
	if err != nil {
		t.Fatal(err)
	}
	w.MaxOpenPRs = 1
	if err := store.SetWorkspaceConfig(s.DB, w); err != nil {
		t.Fatal(err)
	}
	const why = "attention budget: 1/1 open PRs in workspace default"
	c := connect(t, svc)
	out := c.ok("submit_task", map[string]any{"repo": repo, "task": "HANG please"},
		"\nthe lane waits on the "+why+". It stays queued and starts by itself once the workspace is under every cap.")
	id := laneID(t, out)
	if l, err := store.GetLane(s.DB, id); err != nil || l.State != string(lane.Queued) {
		t.Fatalf("lane %+v: %v, want queued", l, err)
	}
	v := supervisor.LaneView{Lane: store.Lane{State: string(lane.Queued)}, LaunchKnown: true,
		LaunchHold: supervisor.LaunchHold{Waits: map[string]string{"l9": why}}.LaneText("l9")}
	if got := svc.nextStep(v, true); !strings.HasPrefix(got, why+". New work there waits until the workspace "+
		"is under every cap, then starts by itself.") {
		t.Fatalf("next: %q", got)
	}
}
