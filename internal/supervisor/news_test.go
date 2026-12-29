package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// A handled dashboard action is news on the captain's feed of its lane's
// workspace: recorded, never sent to the notify command, held in away and
// quiet mode, and gone once a captain read shows it. The captain's own
// commands and old ones are no news.
func TestDashActionNews(t *testing.T) {
	out := filepath.Join(t.TempDir(), "notes")
	e := newEnv(t, hooked, func(c *Config) { c.NotifyCmd = "cat >> " + out })
	db, now := e.sv.S.DB, e.clk.Now()
	for _, l := range []store.Lane{{ID: "l0", State: "done"}, {ID: "l5", State: "done", WorkspaceID: 5}} {
		if err := store.InsertLane(db, &l); err != nil {
			t.Fatal(err)
		}
	}
	add := func(at int64, source, typ, laneID, key string, payload any, done bool) {
		t.Helper()
		ne := store.NewEvent{Source: source, Type: typ, LaneID: laneID, DedupKey: key, Payload: payload}
		var err error
		if done {
			_, err = store.InsertDoneEvent(db, at, ne, "rejected: the lane moved")
		} else {
			_, _, err = store.InsertEvent(db, at, ne)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	add(now, SourceDash, "captain."+CmdRetry, "l0", "a", Command{}, true)
	add(now, SourceDash, "captain."+CmdRetry, "l5", "b", Command{}, true)
	add(now, SourceDash, DashMemoryType, "", "c", DashMemory{Verb: "forget", Note: 9, Text: "old fact"}, true)
	add(now, "captain", "captain."+CmdRetry, "l0", "d", Command{}, true)
	add(now-NewsWindow-1, SourceDash, "captain."+CmdPause, "l0", "e", Command{}, true)
	e.tick()

	feed := func(ws int64) string {
		t.Helper()
		items, _, err := NewAttention(e.sv.S, now, DefaultBusyStale, 0, ws)
		if err != nil {
			t.Fatal(err)
		}
		return kinds(items)
	}
	l0 := "dash_action:From the dashboard, on lane l0: you retried the lane. The kernel refused it: the lane moved"
	l5 := strings.Replace(l0, "l0", "l5", 1)
	mem := `dash_action:From the dashboard: you forgot memory note 9 ("old fact"). The kernel refused it: the lane moved`
	if got, want := feed(0), l0+","+mem; got != want {
		t.Fatalf("workspace 0's feed:\n%s\nwant:\n%s", got, want)
	}
	if got, want := feed(5), l5+","+mem; got != want {
		t.Fatalf("workspace 5's feed:\n%s\nwant:\n%s", got, want)
	}
	items, _, err := AttentionIn(e.sv.S, now, DefaultBusyStale, AnyWorkspace)
	if err != nil || strings.Contains(kinds(items), AttnDashAction) {
		t.Fatalf("news counts as attention: %s %v", kinds(items), err)
	}
	for _, mode := range []string{store.Away, store.Quiet} {
		if it := (AttentionItem{Kind: AttnDashAction}); !it.Held(mode) {
			t.Fatalf("news isn't held in %s mode", mode)
		}
	}
	// The notify command runs in the background, so give it time to.
	time.Sleep(200 * time.Millisecond)
	if b, _ := os.ReadFile(out); strings.Contains(string(b), AttnDashAction) {
		t.Fatalf("news reached the notify command:\n%s", b)
	}

	// Workspace 0's read shows its news and the laneless one, and only
	// workspace 5's own news stays open.
	shown, _, err := FeedIn(e.sv.S, now, DefaultBusyStale, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := MarkShown(e.sv.S, shown); err != nil {
		t.Fatal(err)
	}
	if got := feed(0); got != "" {
		t.Fatalf("shown news is still open: %s", got)
	}
	if got := feed(5); got != l5 {
		t.Fatalf("workspace 5's feed after workspace 0's read: %s", got)
	}
}
