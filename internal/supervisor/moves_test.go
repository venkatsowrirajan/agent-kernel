package supervisor

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// movesItems is the memory_docs items open now.
func (e *env) movesItems() []AttentionItem {
	e.t.Helper()
	items, _, err := Attention(e.sv.S, e.clk.Now(), 0)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []AttentionItem
	for _, it := range items {
		if it.Kind == AttnMoves {
			out = append(out, it)
		}
	}
	return out
}

// A repo's confirmed test notes raise one memory_docs item for the batch,
// which a docs lane takes with moves_memory. When its PR merges, the kernel
// archives every note it took as moved to docs, and restore brings one back.
func TestMovesMemoryLane(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	key, err := memory.RepoKey(e.repo)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, text := range []string{"TestA flakes under load.", "TestB flakes under load.", "TestC flakes under load.",
		"TestD flakes under load.", "Run the dash tests with AK_TEST_CHROME set."} {
		res, err := memory.Add(e.sv.S.DB, e.clk.Now(), memory.Note{Scope: memory.Repo, Repo: key, Text: text,
			Source: memory.FromWorker, Category: memory.Tests})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.Note.ID)
		if len(ids) < memory.MoveBatch {
			if _, err := memory.Confirm(e.sv.S.DB, e.clk.Now(), ids[len(ids)-1:], ""); err != nil {
				t.Fatal(err)
			}
			if got := e.movesItems(); len(got) != 0 {
				t.Fatalf("%d notes raised %d items", len(ids), len(got))
			}
		}
	}
	if _, err := memory.Confirm(e.sv.S.DB, e.clk.Now(), ids[len(ids)-1:], ""); err != nil {
		t.Fatal(err)
	}
	got := e.movesItems()
	if len(got) != 1 || len(got[0].Moves.IDs) != memory.MoveBatch || got[0].Moves.Repo != key {
		t.Fatalf("items %+v", got)
	}
	next := MovesNext(got[0].Moves)
	if !strings.Contains(next, "one docs lane") || !strings.Contains(next, "moves_memory [1, 2, 3, 4, 5]") {
		t.Fatalf("next %q", next)
	}
	if text := got[0].Note().Text; !strings.Contains(text, "5 confirmed test notes on "+key) ||
		!strings.Contains(text, `#1 "TestA flakes under load."`) {
		t.Fatalf("text %q", text)
	}
	e.tick()
	var n int
	if err := e.sv.S.DB.QueryRow(`SELECT COUNT(*) FROM attention WHERE kind = ?`, AttnMoves).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d memory_docs items recorded %v", n, err)
	}

	// Only a dev lane that delivers a PR may take them.
	_, ev, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "Move the notes", Repo: e.repo, Kind: "report",
		MovesMemory: ids})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	if event, _ := store.GetEvent(e.sv.S.DB, ev); !strings.Contains(event.Result, "moves_memory needs a dev lane") {
		t.Fatalf("report lane took notes: %+v", event)
	}

	id, _, err := Submit(e.sv.S, e.clk.Now(), "", Command{Task: "Move the test notes into docs", Repo: e.repo,
		MovesMemory: ids})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	if got := e.movesItems(); len(got) != 0 {
		t.Fatalf("a taken batch is still open: %+v", got)
	}
	r := e.launches(1)
	if strings.Contains(r.Spec.Prompt, "flakes under load") {
		t.Fatalf("a brief shows notes pending a docs move:\n%s", r.Spec.Prompt)
	}
	e.hook(r, adapter.HookBusy)
	e.commit(r, "hello.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "moved"})
	e.tick()
	l := e.want(id, "following")
	head := git(t, l.Worktree, "rev-parse", "HEAD")
	e.waitForge()
	e.tickOnce()
	if _, err := e.sv.S.DB.Exec(`DELETE FROM forge_prs`); err != nil {
		t.Fatal(err)
	}
	ff.set(l.PRURL, green(l, head))
	e.forgeTick()
	st := green(l, head)
	st.State = "MERGED"
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.tick()
	if v := e.lane(id); v.FollowEnd != "merged" {
		t.Fatalf("lane %s %s %q", v.State, v.FollowEnd, v.OutcomeReason)
	}
	for _, nid := range ids {
		m, err := store.GetMemory(e.sv.S.DB, nid)
		if err != nil || m.Status != memory.Archived || m.ArchiveReason != "by the kernel: moved to docs by lane "+id+", whose PR merged" {
			t.Fatalf("#%d after the merge: %+v %v", nid, m, err)
		}
	}
	res, err := memory.Restore(e.sv.S.DB, e.clk.Now(), ids[0])
	if err != nil || res.Note.Text != "TestA flakes under load." || res.Note.Status != memory.Unreviewed {
		t.Fatalf("restore %+v %v", res.Note, err)
	}
}

// testNotes saves and confirms a batch of the repo's test notes.
func (e *env) testNotes() []int64 {
	e.t.Helper()
	key, err := memory.RepoKey(e.repo)
	if err != nil {
		e.t.Fatal(err)
	}
	var ids []int64
	for i := range memory.MoveBatch {
		res, err := memory.Add(e.sv.S.DB, e.clk.Now(), memory.Note{Scope: memory.Repo, Repo: key,
			Text: "TestFlaky" + string(rune('A'+i)) + " flakes under load.", Source: memory.FromWorker, Category: memory.Tests})
		if err != nil {
			e.t.Fatal(err)
		}
		ids = append(ids, res.Note.ID)
	}
	if _, err := memory.Confirm(e.sv.S.DB, e.clk.Now(), ids, ""); err != nil {
		e.t.Fatal(err)
	}
	return ids
}

// submitMoves submits a docs lane for ids and returns its submit event's
// result.
func (e *env) submitMoves(c Command) (string, string) {
	e.t.Helper()
	c.Task, c.Repo = "Move the test notes into docs", e.repo
	id, ev, err := Submit(e.sv.S, e.clk.Now(), "", c)
	if err != nil {
		e.t.Fatal(err)
	}
	e.tick()
	event, err := store.GetEvent(e.sv.S.DB, ev)
	if err != nil {
		e.t.Fatal(err)
	}
	return id, event.Result
}

// A docs lane must follow its PR, since the kernel archives its notes only
// when it sees the merge: follow off is refused, and so is a repo that
// doesn't follow, unless the lane turns following on.
func TestMovesMemoryNeedsFollow(t *testing.T) {
	parallelForgeTest(t)
	e, _ := newFollowEnv(t)
	ids := e.testNotes()
	if _, res := e.submitMoves(Command{MovesMemory: ids, Follow: devlane.FollowOff}); !strings.Contains(res,
		"moves_memory needs a lane that follows its PR") {
		t.Fatalf("follow off: %q", res)
	}
	e.repoChecks(devlane.RepoConfig{NoFollow: true})
	if _, res := e.submitMoves(Command{MovesMemory: ids}); !strings.Contains(res, "moves_memory needs a lane that follows its PR") {
		t.Fatalf("repo not followed: %q", res)
	}
	if got := e.movesItems(); len(got) != 1 {
		t.Fatalf("a refused lane took the batch: %+v", got)
	}
	id, _ := e.submitMoves(Command{MovesMemory: ids, Follow: devlane.FollowOn})
	if l := e.lane(id); l.Follow != devlane.FollowOn {
		t.Fatalf("lane follow %q", l.Follow)
	}
	if got := e.movesItems(); len(got) != 0 {
		t.Fatalf("the batch is still open: %+v", got)
	}
}

// movesFollowing submits a docs lane for ids and takes it to following its
// open, green PR. It returns the lane's id, the lane and its head.
func (e *env) movesFollowing(ff *followForge, ids []int64) (string, *store.Lane, string) {
	e.t.Helper()
	id, _ := e.submitMoves(Command{MovesMemory: ids})
	r := e.launches(1)
	e.hook(r, adapter.HookBusy)
	e.commit(r, "hello.txt")
	e.declare(r, worker.Declaration{Kind: worker.Complete, Note: "moved"})
	e.tick()
	l := e.want(id, "following")
	head := git(e.t, l.Worktree, "rev-parse", "HEAD")
	e.waitForge()
	e.tickOnce()
	if _, err := e.sv.S.DB.Exec(`DELETE FROM forge_prs`); err != nil {
		e.t.Fatal(err)
	}
	ff.set(l.PRURL, green(l, head))
	e.forgeTick()
	return id, l, head
}

// A docs lane discarded or cleaned up while it follows an open PR closes
// without a merge, so its notes go back into the batch.
func TestMovesMemoryLaneClosedOpenPR(t *testing.T) {
	for _, cmd := range []string{CmdDiscard, CmdCleanup} {
		t.Run(cmd, func(t *testing.T) {
			parallelForgeTest(t)
			e, ff := newFollowEnv(t)
			ids := e.testNotes()
			id, _, _ := e.movesFollowing(ff, ids)
			if got := e.movesItems(); len(got) != 0 {
				t.Fatalf("the batch is open while its PR is: %+v", got)
			}
			res := e.send(cmd, id, Command{})
			if v := e.lane(id); v.State != "closed" || v.FollowEnd != "" {
				t.Fatalf("%s: lane %s %q, result %q", cmd, v.State, v.FollowEnd, res)
			}
			if got := e.movesItems(); len(got) != 1 || len(got[0].Moves.IDs) != memory.MoveBatch {
				t.Fatalf("a %s lane kept the batch: %+v", cmd, got)
			}
		})
	}
}

// A docs lane holds its notes while its PR is open: unfollow is refused.
// When the PR closes unmerged the batch is offered again, and when the
// unmerged cleanup finds it merged after all, the notes are archived.
func TestMovesMemoryClosedThenMerged(t *testing.T) {
	parallelForgeTest(t)
	e, ff := newFollowEnv(t)
	ids := e.testNotes()
	id, l, head := e.movesFollowing(ff, ids)
	if got := e.movesItems(); len(got) != 0 {
		t.Fatalf("the batch is open while its PR is: %+v", got)
	}
	if res := e.send(CmdFollow, id, Command{Follow: devlane.FollowOff}); !strings.Contains(res,
		"moves memory notes #1 #2 #3 #4 #5") {
		t.Fatalf("unfollow: %q", res)
	}
	e.want(id, "following")

	e.clk.Add(30 * testDay)
	st := green(l, head)
	st.State = "CLOSED"
	ff.set(l.PRURL, st)
	e.clk.Add(e.sv.cfg.FollowEvery)
	e.forgeTick()
	e.tick()
	if v := e.want(id, "done"); v.FollowEnd != "closed" {
		t.Fatalf("lane %+v", v)
	}
	if got := e.movesItems(); len(got) != 1 || len(got[0].Moves.IDs) != memory.MoveBatch {
		t.Fatalf("a closed PR kept the batch: %+v", got)
	}

	st.State = "MERGED"
	ff.set(l.PRURL, st)
	e.clk.Add(7*testDay + UnmergedEvery)
	e.tick()
	e.tick()
	if v := e.want(id, "closed"); v.FollowEnd != "merged" {
		t.Fatalf("lane %+v", v)
	}
	for _, nid := range ids {
		m, err := store.GetMemory(e.sv.S.DB, nid)
		if err != nil || m.Status != memory.Archived || !strings.Contains(m.ArchiveReason, "moved to docs by lane "+id) {
			t.Fatalf("#%d after the late merge: %+v %v", nid, m, err)
		}
	}
	if got := e.movesItems(); len(got) != 0 {
		t.Fatalf("archived notes are still due: %+v", got)
	}
}
