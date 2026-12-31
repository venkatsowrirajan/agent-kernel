package bearings

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func TestEmptySnapshot(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}

	defer s.Close()
	b, err := Snapshot(s, Options{Now: 200000})
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"now":200000,"since":113600,"your_call":[],"recently_landed":[],"underway":[],"next":[]}`
	if string(got) != want {
		t.Fatalf("snapshot = %s, want %s", got, want)
	}
}

const clock = int64(200000)

func fixture(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for i, state := range []string{"queued", "running", "parked/decision", "parked/blocked", "parked/stale",
		"parked/paused", "verifying", "following", "done", "failed", "cancelled", "closed", "done", "queued", "parked/follow"} {
		st, reason, _ := strings.Cut(state, "/")
		l := &store.Lane{ID: fmt.Sprintf("l%02d", i), Pack: "dev", Title: "Task " + state,
			Repo: "/repo/app", OriginURL: "git@github.com:org/app.git", Branch: fmt.Sprintf("ak/l%02d", i),
			BaseBranch: "main", State: st, ParkedReason: reason, CreatedAt: clock - 1000,
			UpdatedAt: clock - 50, WorktreeState: "present", OutcomeReason: "reason"}
		if i == 8 {
			l.Pack, l.Delivery, l.Report = "report", "none", "findings"
		}
		if i == 6 {
			l.VerifyStep, l.ReviewLane = "review", "l-review"
		}
		if i == 7 || i == 12 {
			l.PRURL, l.ReviewedHead = fmt.Sprintf("https://github.com/org/app/pull/%d", i), "head"
			l.Review = "on"
		}
		if err := store.InsertLane(s.DB, l); err != nil {
			t.Fatal(err)
		}
		if st == "done" || st == "closed" {
			action := "complete"
			before := "verifying"
			if st == "closed" {
				action, before = "cleanup", "done"
			}
			if err := store.Audit(s.DB, store.AuditRow{LaneID: l.ID, At: clock - int64(i),
				Action: action, Before: before, After: st}); err != nil {
				t.Fatal(err)
			}
		}
		if i == 1 {
			r := &store.Run{LaneID: l.ID, Token: "token", Adapter: "copilot", AdapterVersion: "0.0.0",
				Phase: store.PhaseLive, StartedAt: clock - 600, Busy: "busy", LastActivityAt: clock - 5}
			if err := store.InsertRun(s.DB, r); err != nil {
				t.Fatal(err)
			}
			l.CurrentRunID = r.ID
			if err := store.SaveRun(s.DB, r); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveLane(s.DB, l, l.UpdatedAt); err != nil {
				t.Fatal(err)
			}
		}
		if i == 7 || i == 12 {
			result := devlane.CIPass
			if i == 12 {
				result = devlane.CIFail
			}
			mergeable := true
			st := devlane.PRStatus{State: "OPEN", Head: "head", Branch: l.Branch, Base: "main",
				Mergeable: &mergeable, RequiredKnown: true,
				Runs: []devlane.CIRun{{Name: "tests", Event: "push", Branch: l.Branch, Result: result}}}
			raw, _ := json.Marshal(st)
			if err := store.SaveForgePR(s.DB, &store.ForgePR{LaneID: l.ID, PRURL: l.PRURL, Status: string(raw),
				ReadAt: clock - 7200, LastError: "last poll failed"}); err != nil {
				t.Fatal(err)
			}
			e, err := store.EnsureEffect(s.DB, clock-100, l.ID, "push", l.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.FinishEffect(s.DB, clock-100, e.ID, "done", "head", ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := store.InsertDecision(s.DB, &store.Decision{LaneID: "l02", Question: "Which greeting?",
		Options: []string{"hello", "hi"}, Recommendation: "hello", CreatedAt: clock - 100}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"l01", "l11"} {
		e, _, err := store.InsertEvent(s.DB, clock-30, store.NewEvent{LaneID: id, Source: "kernel", Type: "test",
			DedupKey: id})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(`UPDATE events SET status = 'dead', last_error = 'broken' WHERE id = ?`, e); err != nil {
			t.Fatal(err)
		}
	}
	for i, status := range []string{memory.Active, memory.Unreviewed} {
		m := &store.Memory{Scope: memory.Repo, Repo: "github.com/org/app", Text: "Run tests first.",
			Norm: memory.Normalize("Run tests first."), Status: status, LaneID: "l08", CreatedAt: clock - int64(i)}
		if err := store.InsertMemory(s.DB, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Audit(s.DB, store.AuditRow{At: clock - 10, LaneID: "l13",
		Action: "relaunch_wait", Detail: "waiting for process 123"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BumpEpoch(s.DB, store.Leader{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE leader SET skills_epoch = 0`); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertRepo(s.DB, &store.Repo{Name: "app", Path: "/repo/app", Origin: "git@github.com:org/app.git"}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertLane(s.DB, &store.Lane{ID: "other", Repo: "/repo/other", Title: "Merged change",
		OriginURL: "https://github.com/org/other", State: "closed", FollowEnd: "merged",
		PRURL: "https://github.com/org/other/pull/42"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Audit(s.DB, store.AuditRow{LaneID: "other", At: clock - 20,
		Action: "pr_merged", Before: "following", After: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertMemory(s.DB, &store.Memory{Scope: memory.Repo, Repo: "github.com/org/other",
		Status: memory.Unreviewed, Text: "Other repo note.", LaneID: "other"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSnapshotFixture(t *testing.T) {
	s := fixture(t)
	b, err := Snapshot(s, Options{Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.YourCall) < 8 || len(b.Underway) != 5 || len(b.Next) < 4 {
		t.Fatalf("missing current state: %+v", b)
	}
	got, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile("testdata/bearings.json", got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/bearings.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("bearings differs from golden:\n%s", got)
	}
}

func TestSnapshotWindowFilterAndAge(t *testing.T) {
	s := fixture(t)
	since := clock - 10
	for _, repo := range []string{"app", "/repo/app", "github.com/org/app"} {
		b, err := Snapshot(s, Options{Now: clock, Since: &since, Repo: repo})
		if err != nil {
			t.Fatal(err)
		}
		if len(b.RecentlyLanded) != 1 || b.RecentlyLanded[0].Lane != "l08" {
			t.Fatalf("%s: wrong landed window: %+v", repo, b.RecentlyLanded)
		}
		ready, dead, duplicate := 0, 0, false
		for _, it := range b.YourCall {
			if it.Repo != "github.com/org/app" {
				t.Fatalf("%s leaked repo: %+v", repo, it)
			}
			switch it.Kind {
			case "merge_ready":
				ready++
				if it.Lane != "l07" || it.PR == nil || it.PR.AgeSeconds == nil || *it.PR.AgeSeconds != 7200 {
					t.Fatalf("missing stale read age: %+v", it)
				}
			case "dead":
				dead++
				if it.Lane == "l11" {
					t.Fatal("dead event on closed lane")
				}
			case "memory":
				duplicate = len(it.DuplicateOf) == 1 && it.DuplicateOf[0] == 1
			}
		}

		if ready != 1 || dead != 1 || !duplicate || len(b.Underway) != 5 {
			t.Fatalf("incomplete snapshot: %+v", b)
		}
		out := Format(b)
		if !strings.Contains(out, "forge read 2h0m0s ago") || !strings.Contains(out, "https://github.com/org/app/pull/7") {
			t.Fatalf("stale read not disclosed:\n%s", out)
		}
	}
}

func TestSnapshotMergeGates(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*store.Lane, *devlane.PRStatus)
	}{
		{"old approval", func(l *store.Lane, _ *devlane.PRStatus) { l.ReviewedHead = "old" }},
		{"no approval", func(l *store.Lane, _ *devlane.PRStatus) { l.ReviewedHead = "" }},
		{"judge override", func(l *store.Lane, _ *devlane.PRStatus) { l.ProceedVerdict = 123 }},
		{"red CI", func(_ *store.Lane, st *devlane.PRStatus) { st.Runs[0].Result = devlane.CIFail }},
		{"unknown checks", func(_ *store.Lane, st *devlane.PRStatus) { st.RequiredKnown = false }},
		{"unknown mergeability", func(_ *store.Lane, st *devlane.PRStatus) { st.Mergeable = nil }},
		{"closed PR", func(_ *store.Lane, st *devlane.PRStatus) { st.State = "CLOSED" }},
		{"moved head", func(_ *store.Lane, st *devlane.PRStatus) { st.Head = "other" }},
		// Cleanup or discard closed the lane, so it's past merging whatever
		// its read says.
		{"closed lane", func(l *store.Lane, _ *devlane.PRStatus) { l.State, l.WorktreeState = "closed", "removed" }},
		// Only a done or following lane gets merge advice. A failed,
		// cancelled or parked lane has something else to settle first.
		{"cancelled lane", func(l *store.Lane, _ *devlane.PRStatus) { l.State = "cancelled" }},
		{"failed lane", func(l *store.Lane, _ *devlane.PRStatus) { l.State = "failed" }},
		{"parked lane", func(l *store.Lane, _ *devlane.PRStatus) { l.State, l.ParkedReason = "parked", "follow" }},
		{"changes requested", func(_ *store.Lane, st *devlane.PRStatus) {
			st.Reviews = []devlane.PRReview{{Author: "reviewer", State: "CHANGES_REQUESTED"}}
		}},
		{"review off with changes requested", func(l *store.Lane, st *devlane.PRStatus) {
			l.Review, l.ReviewedHead = "off", ""
			st.Reviews = []devlane.PRReview{{Author: "reviewer", State: "CHANGES_REQUESTED"}}
		}},
		{"review off with judge override", func(l *store.Lane, _ *devlane.PRStatus) {
			l.Review, l.ReviewedHead, l.ProceedVerdict = "off", "", 123
		}},
		{"review off with red CI", func(l *store.Lane, st *devlane.PRStatus) {
			l.Review, l.ReviewedHead = "off", ""
			st.Runs[0].Result = devlane.CIFail
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture(t)
			l, err := store.GetLane(s.DB, "l07")
			if err != nil {
				t.Fatal(err)
			}
			f, err := store.GetForgePR(s.DB, l.ID)
			if err != nil {
				t.Fatal(err)
			}
			var st devlane.PRStatus
			if err := json.Unmarshal([]byte(f.Status), &st); err != nil {
				t.Fatal(err)
			}
			tc.edit(l, &st)
			if err := store.SaveLane(s.DB, l, l.UpdatedAt); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(st)
			f.Status = string(raw)
			if err := store.SaveForgePR(s.DB, f); err != nil {
				t.Fatal(err)
			}
			b, err := Snapshot(s, Options{Now: clock})
			if err != nil {
				t.Fatal(err)
			}
			for _, it := range b.YourCall {
				if it.Kind == "merge_ready" {
					t.Fatalf("failed gate appeared ready: %+v", it)
				}
			}
		})
	}
}

func TestSnapshotUnregisteredCheckoutTodos(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := store.InsertLane(s.DB, &store.Lane{ID: "app", Pack: "dev", State: "queued",
		Repo: "/src/app", OriginURL: "git@github.com:o/app.git", Title: "App work"}); err != nil {
		t.Fatal(err)
	}
	id, err := store.AddTodo(s.DB, "App follow-up", "github.com/o/app", "", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddTodo(s.DB, "Other work", "github.com/o/other", "", 0, 1); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"/src/app", "github.com/o/app"} {
		t.Run(repo, func(t *testing.T) {
			b, err := Snapshot(s, Options{Now: clock, Repo: repo})
			if err != nil {
				t.Fatal(err)
			}
			if len(b.Next) != 1 || b.Next[0].Lane != "app" ||
				len(b.Todos) != 1 || b.Todos[0].ID != id {
				t.Fatalf("checkout lanes and todos differ: %+v", b)
			}
		})
	}
}

// Workspace keeps only that workspace's todos.
func TestSnapshotTodoWorkspace(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	oss := &store.Workspace{Name: "oss"}
	if err := store.AddWorkspace(s.DB, t.TempDir(), oss); err != nil {
		t.Fatal(err)
	}
	for _, ws := range []int64{0, oss.ID} {
		if _, err := store.AddTodo(s.DB, "work", "", "", ws, 1); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		ws   *int64
		want int
	}{{nil, 2}, {&oss.ID, 1}} {
		b, err := Snapshot(s, Options{Now: clock, Workspace: tt.ws})
		if err != nil {
			t.Fatal(err)
		}
		if len(b.Todos) != tt.want || tt.ws != nil && b.Todos[0].Workspace != "oss" {
			t.Errorf("workspace %v: todos %+v", tt.ws, b.Todos)
		}
	}
}

func TestFormatTodoRepoLabel(t *testing.T) {
	out := Format(&Report{Todos: []store.Todo{
		{ID: 1, Text: "Cross-repo work", Ready: true},
		{ID: 2, Text: "App work", Repo: "github.com/o/app"},
		{ID: 3, Text: "Oss work", Repo: "github.com/o/oss", Workspace: "oss"},
	}})
	if !strings.Contains(out, "#1 [ready]: Cross-repo work") ||
		!strings.Contains(out, "#2 [waiting] github.com/o/app: App work") ||
		!strings.Contains(out, "#3 [waiting] workspace oss github.com/o/oss: Oss work") {
		t.Fatalf("todo repo label:\n%s", out)
	}
}

func TestSnapshotRepoWithoutLanes(t *testing.T) {
	s := fixture(t)
	if err := store.InsertRepo(s.DB, &store.Repo{Name: "notes", Path: "/repo/notes", Origin: "https://github.com/org/notes"}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertMemory(s.DB, &store.Memory{Scope: memory.Repo, Repo: "github.com/org/notes",
		Status: memory.Unreviewed, Text: "A pending note.", LaneID: "old-lane"}); err != nil {
		t.Fatal(err)
	}
	b, err := Snapshot(s, Options{Now: clock, Repo: "/repo/notes"})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.YourCall) != 1 || b.YourCall[0].RepoURL != "https://github.com/org/notes" {
		t.Fatalf("missing repo-only note: %+v", b)
	}
}

// Bearings carries the leader's heartbeat age, and leaves it out for a
// leader that recorded none rather than call that one stuck.
func TestSnapshotHeartbeat(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	epoch, err := store.BumpEpoch(s.DB, store.Leader{PID: 1})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Snapshot(s, Options{Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(b); b.Heartbeat != nil || strings.Contains(string(got), "heartbeat") ||
		strings.Contains(Format(b), "heartbeat") {
		t.Fatalf("no heartbeat recorded, got %s", got)
	}
	if err := store.SetHeartbeat(s.DB, epoch, store.Heartbeat{At: clock - 90, Event: 7, Ticked: true}); err != nil {
		t.Fatal(err)
	}
	if b, err = Snapshot(s, Options{Now: clock}); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(b.Heartbeat)
	if want := fmt.Sprintf(`{"last_tick":%d,"ticked":true,"age_seconds":90,"last_event":7,"pid":1}`, clock-90); string(got) != want {
		t.Fatalf("heartbeat = %s, want %s", got, want)
	}
	if !strings.Contains(Format(b), "Supervisor heartbeat: last tick 1m30s ago.\n") {
		t.Fatal(Format(b))
	}
}

// A memory scope over budget has no lane, and Your call still lists it: the
// user's scope on any repo filter, a repo's scope only on its own.
func TestSnapshotMemoryBudget(t *testing.T) {
	s := fixture(t)
	for i := 0; i < 8; i++ {
		if _, err := memory.Add(s.DB, clock, memory.Note{Scope: memory.User,
			Text: strings.Repeat(string(rune('a'+i)), 900)}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 15; i++ {
		if _, err := memory.Add(s.DB, clock, memory.Note{Scope: memory.Repo, Repo: "github.com/org/notes",
			Text: strings.Repeat(string(rune('a'+i)), 900)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.InsertRepo(s.DB, &store.Repo{Name: "notes", Path: "/repo/notes", Origin: "https://github.com/org/notes"}); err != nil {
		t.Fatal(err)
	}
	budgets := func(o Options) []Item {
		t.Helper()
		b, err := Snapshot(s, o)
		if err != nil {
			t.Fatal(err)
		}
		var out []Item
		for _, it := range b.YourCall {
			if it.Kind == "memory_budget" {
				out = append(out, it)
			}
		}
		return out
	}
	all := budgets(Options{Now: clock})
	if len(all) != 2 || all[0].Repo != "" || all[1].Repo != "github.com/org/notes" ||
		all[1].RepoURL != "https://github.com/org/notes" ||
		!strings.Contains(all[0].Text, "user memory is ") || !strings.Contains(all[0].Text, "over its 6000-byte budget") ||
		len(all[0].Options) != 3 || all[0].Options[0] != "revise_memory" || !strings.HasPrefix(all[0].Recommendation, "Propose") {
		t.Fatalf("memory_budget items: %+v", all)
	}
	if got := budgets(Options{Now: clock, Repo: "/repo/notes"}); len(got) != 2 {
		t.Fatalf("with the repo's filter: %+v", got)
	}
	if got := budgets(Options{Now: clock, Repo: "github.com/org/other"}); len(got) != 1 || got[0].Repo != "" {
		t.Fatalf("with another repo's filter: %+v", got)
	}
	if out := Format(&Report{YourCall: all}); !strings.Contains(out, "Memory over budget [memory_budget]") {
		t.Fatalf("format:\n%s", out)
	}
}

// A repo's batch of test notes due a docs lane has no lane, and Your call
// lists it on its repo's filter only.
func TestSnapshotMemoryDocs(t *testing.T) {
	s := fixture(t)
	var ids []int64
	for i := range memory.MoveBatch {
		res, err := memory.Add(s.DB, clock, memory.Note{Scope: memory.Repo, Repo: "github.com/org/notes",
			Text: fmt.Sprintf("TestFlaky%d flakes under load.", i), Source: memory.FromWorker, Category: memory.Tests})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.Note.ID)
	}
	if _, err := memory.Confirm(s.DB, clock, ids, ""); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertRepo(s.DB, &store.Repo{Name: "notes", Path: "/repo/notes", Origin: "https://github.com/org/notes"}); err != nil {
		t.Fatal(err)
	}
	docs := func(o Options) []Item {
		t.Helper()
		b, err := Snapshot(s, o)
		if err != nil {
			t.Fatal(err)
		}
		var out []Item
		for _, it := range b.YourCall {
			if it.Kind == "memory_docs" {
				out = append(out, it)
			}
		}
		return out
	}
	all := docs(Options{Now: clock})
	if len(all) != 1 || all[0].Repo != "github.com/org/notes" || all[0].RepoURL != "https://github.com/org/notes" ||
		!strings.Contains(all[0].Text, "5 confirmed test notes") || all[0].Options[0] != "submit_task" ||
		!strings.Contains(all[0].Recommendation, "moves_memory [") {
		t.Fatalf("memory_docs items: %+v", all)
	}
	if got := docs(Options{Now: clock, Repo: "/repo/notes"}); len(got) != 1 {
		t.Fatalf("with the repo's filter: %+v", got)
	}
	if got := docs(Options{Now: clock, Repo: "github.com/org/other"}); len(got) != 0 {
		t.Fatalf("with another repo's filter: %+v", got)
	}
	if out := Format(&Report{YourCall: all}); !strings.Contains(out, "Test notes due a docs lane [memory_docs]") {
		t.Fatalf("format:\n%s", out)
	}
}

// Workspace notes and a workspace over budget name their workspace. The same
// text in two workspaces isn't a duplicate. A repo filter keeps the notes and
// budget items of the workspace the repo is homed in (work) and of one a lane
// on it runs in (oss), and drops another workspace's (far).
func TestSnapshotWorkspaceMemory(t *testing.T) {
	s := fixture(t)
	ids := map[string]int64{}
	for _, name := range []string{"work", "oss", "far"} {
		w := &store.Workspace{Name: name, CreatedAt: 1}
		if err := store.AddWorkspace(s.DB, t.TempDir(), w); err != nil {
			t.Fatal(err)
		}
		ids[name] = w.ID
		if _, err := memory.Add(s.DB, clock, memory.Note{Scope: memory.Workspace, WorkspaceID: w.ID, Text: "Same note.",
			Source: memory.FromWorker, LaneID: "l-" + name}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"work", "far"} {
		for i := 0; i < 5; i++ {
			if _, err := memory.Add(s.DB, clock, memory.Note{Scope: memory.Workspace, WorkspaceID: ids[name],
				Text: strings.Repeat(string(rune('a'+i)), 900)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := store.InsertRepo(s.DB, &store.Repo{Name: "notes", Path: "/repo/notes", Origin: "https://github.com/org/notes",
		WorkspaceID: ids["work"]}); err != nil {
		t.Fatal(err)
	}
	// A lane on the repo that runs outside its home workspace.
	if err := store.InsertLane(s.DB, &store.Lane{ID: "l-away", Pack: "dev", Title: "Away", Repo: "/repo/notes",
		OriginURL: "https://github.com/org/notes", Branch: "ak/l-away", BaseBranch: "main", State: "running",
		CreatedAt: clock - 100, UpdatedAt: clock - 50, WorktreeState: "present", WorkspaceID: ids["oss"]}); err != nil {
		t.Fatal(err)
	}
	find := func(o Options) (notes, budget []string) {
		t.Helper()
		b, err := Snapshot(s, o)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range b.YourCall {
			switch {
			case it.Kind == "memory" && it.Workspace != "":
				if len(it.DuplicateOf) > 0 {
					t.Fatalf("workspace note flagged as a duplicate: %+v", it)
				}
				notes = append(notes, it.Workspace)
			case it.Kind == "memory_budget" && it.Workspace != "":
				if it.Repo != "" {
					t.Fatalf("workspace budget item with a repo: %+v", it)
				}
				budget = append(budget, it.Workspace)
			}
		}
		sort.Strings(notes)
		sort.Strings(budget)
		return notes, budget
	}
	notes, budget := find(Options{Now: clock})
	if strings.Join(notes, " ") != "far oss work" || strings.Join(budget, " ") != "far work" {
		t.Fatalf("notes %v, budget %v", notes, budget)
	}
	notes, budget = find(Options{Now: clock, Repo: "/repo/notes"})
	if strings.Join(notes, " ") != "oss work" || strings.Join(budget, " ") != "work" {
		t.Fatalf("filtered: notes %v, budget %v", notes, budget)
	}
	b, _ := Snapshot(s, Options{Now: clock})
	if out := Format(b); !strings.Contains(out, " workspace work Memory over budget [memory_budget]") {
		t.Fatalf("format:\n%s", out)
	}
	for _, name := range []string{"work", "far"} {
		ws := ids[name]
		notes, budget = find(Options{Now: clock, Workspace: &ws})
		if strings.Join(notes, " ") != name || strings.Join(budget, " ") != name {
			t.Fatalf("scoped to %s: notes %v, budget %v", name, notes, budget)
		}
	}
}

// A workspace-scoped snapshot lists unreviewed notes from its own lanes and
// notes with no lane, but not notes from lanes in another workspace.
func TestSnapshotMemoryWorkspace(t *testing.T) {
	s := fixture(t)
	w := &store.Workspace{Name: "oss", CreatedAt: 1}
	if err := store.AddWorkspace(s.DB, t.TempDir(), w); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE lanes SET workspace_id = ? WHERE id = 'other'`, w.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertMemory(s.DB, &store.Memory{Scope: memory.Repo, Repo: "github.com/org/app",
		Status: memory.Unreviewed, Text: "Laneless note."}); err != nil {
		t.Fatal(err)
	}
	notes := func(ws int64) map[string]bool {
		t.Helper()
		b, err := Snapshot(s, Options{Now: clock, Workspace: &ws})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, it := range b.YourCall {
			if it.Kind == "memory" {
				got[it.Text] = true
			}
		}
		return got
	}
	if got := notes(w.ID); !got["Other repo note."] || !got["Laneless note."] || got["Run tests first."] {
		t.Errorf("workspace oss notes: %v", got)
	}
	if got := notes(0); got["Other repo note."] || !got["Laneless note."] || !got["Run tests first."] {
		t.Errorf("default workspace notes: %v", got)
	}
}

// A question the kernel asked, such as the diff-size gate's, carries the
// kernel's recommendation, not the worker's.
func TestKernelQuestionIsNotWorkerAdvice(t *testing.T) {
	for _, asker := range []string{store.AskerWorker, store.AskerKernel} {
		t.Run(asker, func(t *testing.T) {
			s := fixture(t)
			if _, err := s.DB.Exec(`UPDATE decisions SET asker = ? WHERE lane_id = 'l02'`, asker); err != nil {
				t.Fatal(err)
			}
			b, err := Snapshot(s, Options{Now: clock})
			if err != nil {
				t.Fatal(err)
			}
			var it *Item
			for i := range b.YourCall {
				if b.YourCall[i].Lane == "l02" && b.YourCall[i].Decision != 0 {
					it = &b.YourCall[i]
				}
			}
			if it == nil || it.WorkerAdvice != (asker == store.AskerWorker) {
				t.Fatalf("question item %+v", it)
			}
			out := Format(b)
			worker, kernel := strings.Contains(out, `worker recommends: "hello"`), strings.Contains(out, "recommendation: hello")
			if worker != (asker == store.AskerWorker) || kernel == worker {
				t.Fatalf("recommendation labelled wrong for a %s question:\n%s", asker, out)
			}
		})
	}
}

// A todo whose blocker names another todo shows that todo's one-line summary.
func TestFormatBlockerTodo(t *testing.T) {
	out := Format(&Report{Todos: []store.Todo{{ID: 2, Text: "Announce it", Blocker: "todo #1",
		BlockerTodo: "Ship the release. Then tag it."}}})
	if !strings.Contains(out, "    blocker: todo #1 (Ship the release.)\n") {
		t.Fatalf("blocker line:\n%s", out)
	}
}

// A lane on an unverified harness says so, and names the verified version
// when it runs a newer patch of it.
func TestHarnessWarning(t *testing.T) {
	for _, c := range []struct{ adapter, ver, want string }{
		{"claude-code", "2.1.351", ""},
		{"claude-code", "2.1.358", "claude-code 2.1.358 is a newer patch of verified 2.1.351, not itself verified"},
		{"claude-code", "2.1.300", "claude-code 2.1.300 is outside this build's verified versions"},
		{"claude-code", "2.2.0", "claude-code 2.2.0 is outside this build's verified versions"},
		{"copilot", "1.0.130-9", "copilot 1.0.130-9 is a newer patch of verified 1.0.123-2, not itself verified"},
		{"copilot", "2.0.0", "copilot 2.0.0 is outside this build's verified versions"},
		{"stub", "9.9.9", ""},
	} {
		if got := harnessWarning(&store.Run{Adapter: c.adapter, AdapterVersion: c.ver}); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.adapter, c.ver, got, c.want)
		}
	}
}

// Next lists active and paused schedules, an active one with its next run
// in the schedule's own zone. Removed and done ones stay out.
func TestSnapshotSchedules(t *testing.T) {
	s := fixture(t)
	ids := map[string]int64{}
	for _, name := range []string{"digest", "paused", "removed", "done"} {
		err := s.Tx(func(tx *sql.Tx) (err error) {
			ids[name], _, err = store.AddSchedule(tx, clock, store.NewSchedule{Name: name, Spec: "daily 08:00",
				TZ: "America/New_York", Command: `{"task":"x"}`, Repo: "/repo/app"})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	err := s.Tx(func(tx *sql.Tx) error {
		for name, to := range map[string]string{"paused": store.SchedulePaused, "removed": store.ScheduleRemoved} {
			if err := store.SetScheduleState(tx, clock, ids[name], to); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`UPDATE schedules SET state = ? WHERE id = ?`, store.ScheduleDone, ids["done"])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Snapshot(s, Options{Now: clock, Repo: "/repo/app"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range b.Next {
		if it.Kind == "schedule" {
			got = append(got, fmt.Sprintf("%s %s %s: %s", it.Repo, it.Title, it.State, it.Text))
		}
	}
	// clock is 1970-01-03 03:33 UTC, Friday evening in New York.
	want := []string{
		fmt.Sprintf("github.com/org/app digest active: schedule %d, daily 08:00, next Sat 3 Jan 08:00 EST", ids["digest"]),
		fmt.Sprintf("github.com/org/app paused paused: schedule %d, daily 08:00", ids["paused"]),
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("schedules in Next:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if out := Format(b); !strings.Contains(out, "digest [schedule] active https://github.com/org/app: schedule") {
		t.Fatalf("Format leaves out the schedule:\n%s", out)
	}
	ws := int64(7)
	if b, err = Snapshot(s, Options{Now: clock, Workspace: &ws}); err != nil {
		t.Fatal(err)
	}
	for _, it := range b.Next {
		if it.Kind == "schedule" {
			t.Fatalf("workspace 7 lists another workspace's schedule: %+v", it)
		}
	}
}
