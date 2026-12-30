package dash

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// workspaces adds workspaces work and oss and moves the demo's lanes into
// them by repo: data-pipelines' to work, the rest to oss. The memory
// note's lane isn't in the snapshot, so its card belongs to no workspace.
func (f *fixture) workspaces() {
	f.t.Helper()
	home := f.t.TempDir()
	for _, name := range []string{"work", "oss"} {
		w := &store.Workspace{Name: name, CreatedAt: now}
		if err := store.AddWorkspace(f.s.DB, home, w); err != nil {
			f.t.Fatal(err)
		}
		where := `repo != '/src/data-pipelines'`
		if name == "work" {
			where = `repo = '/src/data-pipelines'`
		}
		f.exec(`UPDATE lanes SET workspace_id = ? WHERE `+where, w.ID)
	}
}

// workspaceRig serves the demo store's snapshot, with the board's lanes and
// the demo's lanes split between work and oss.
func workspaceRig(t *testing.T, more ...func(*fixture)) *rig {
	t.Helper()
	f := newFixture(t)
	f.demo()
	f.board()
	f.workspaces()
	for _, m := range more {
		m(f)
	}
	r := newRig(t)
	r.leader.Store(true)
	r.srv.Poll()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	return r
}

var (
	laneCardFace = regexp.MustCompile(`(?s)<article class="card [^"]*" id="(l[0-9a-f]+)">\s*<details><summary>(.*?)</summary>`)
	pillText     = regexp.MustCompile(`<span class="ws">([^<]*)</span>`)
)

// laneFaces maps each lane card on the Lanes page to the workspace its
// face's pill names, "" for none.
func laneFaces(body string) map[string]string {
	out := map[string]string{}
	for _, m := range laneCardFace.FindAllStringSubmatch(body, -1) {
		ws := ""
		if p := pillText.FindStringSubmatch(m[2]); p != nil {
			ws = p[1]
		}
		out[m[1]] = ws
	}
	return out
}

// With named workspaces, every lane card names its workspace, and
// ?workspace=work keeps only work's lanes on the board, with the filter's
// chips marking work and the other filters' links keeping it.
func TestWorkspaceLanes(t *testing.T) {
	r := workspaceRig(t)
	all := laneFaces(r.page("/lanes"))
	if all["l532ed4"] != "work" || all["l2bfefd"] != "oss" || all["l8be401"] != "oss" {
		t.Fatalf("pills on the whole board: %v", all)
	}
	for id, ws := range all {
		if ws == "" {
			t.Errorf("lane %s's card names no workspace", id)
		}
	}

	body := r.page("/lanes?workspace=work")
	work := laneFaces(body)
	if len(work) == 0 || len(work) >= len(all) {
		t.Fatalf("work's board has %d of %d cards: %v", len(work), len(all), work)
	}
	for id, ws := range work {
		if ws != "work" {
			t.Errorf("work's board shows %s from %q", id, ws)
		}
	}
	for _, want := range []string{
		`<summary class="btn calm">work · All repos · All agents</summary>`,
		`<a class="chip" href="/lanes">All</a>`,
		`<a class="chip" href="/lanes?workspace=work" aria-current="true">work</a>`,
		`<a class="chip" href="/lanes?workspace=oss">oss</a>`,
		`<a class="chip" href="/lanes?workspace=default">default</a>`,
		`<a class="chip" href="?repo=%2fsrc%2fdata-pipelines&amp;agent=&amp;workspace=work">`,
		`<a href="/?workspace=work">Decisions`,
		`<dt>Workspace</dt><dd>work</dd>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("work's board lacks %s", want)
		}
	}
	if strings.Contains(body, "/src/agent-kernel") {
		t.Error("work's board offers an oss repo")
	}

	// A name no workspace has shows the whole board, with All marked.
	nope := r.page("/lanes?workspace=nope")
	if got := laneFaces(nope); len(got) != len(all) || !strings.Contains(nope, `href="/lanes" aria-current="true">All</a>`) {
		t.Errorf("an unknown workspace shows %d of %d cards", len(got), len(all))
	}
}

// ?workspace=work keeps work's decision cards and those with no lane, names
// the workspace on each lane's card, and counts only those in the tab.
func TestWorkspaceDecisions(t *testing.T) {
	r := workspaceRig(t)
	all := r.page("/")
	work := r.page("/?workspace=work")
	for _, c := range []struct {
		body, card string
		want       bool
	}{
		{all, `id="question:`, true},
		{all, `id="lane:l2bfefd"`, true},
		{work, `id="question:`, true},
		{work, `id="failed:l2d6e7f`, true},
		{work, `id="lane:l2bfefd"`, false},
		{work, `id="merge_ready:`, false},
		{work, `id="review:l6b2d18`, false},
	} {
		if got := strings.Contains(c.body, c.card); got != c.want {
			t.Errorf("card %s on the page: %v, want %v", c.card, got, c.want)
		}
	}
	if !strings.Contains(work, `<a class="chip" href="/?workspace=work" aria-current="true">work</a>`) {
		t.Error("the filter doesn't mark work")
	}
	if n := strings.Count(work, `<span class="ws">work</span>`); n != 3 {
		t.Errorf("%d work pills on work's cards, want 3 (its question, its failed lane and its live lane in Running now)", n)
	}
	if strings.Contains(work, `<span class="ws">oss</span>`) {
		t.Error("work's page names oss")
	}
	tab := regexp.MustCompile(`<a href="/\?workspace=work" aria-current="page">Decisions (.*?)</a>`).FindStringSubmatch(work)
	if tab == nil || !strings.Contains(tab[1], `<span class="count">1<`) {
		t.Errorf("work's Decisions tab: %v", tab)
	}
}

// ?workspace=work shows work's numbers on the Metrics tab, and the window
// and workspace chips each keep the other's parameter.
func TestWorkspaceMetrics(t *testing.T) {
	r, f := metricsRig(t, (*fixture).workspaces)
	ids := map[string]int64{}
	ws, err := store.ListWorkspaces(f.s.DB)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range ws {
		ids[w.Name] = w.ID
	}
	for _, name := range []string{"", "work", "oss"} {
		path, id := "/metrics?since=30d", int64(-1)
		if name != "" {
			path, id = path+"&workspace="+name, ids[name]
		}
		m, err := store.LaneMetricsIn(f.s.DB, now, now-30*day, "", id)
		if err != nil {
			t.Fatal(err)
		}
		v := m.Groups[0].Velocity
		body := r.page(path)
		for _, want := range []string{
			fmt.Sprintf(`<p class="stat"><b>%d</b><span>PRs opened</span>`, v.PRs),
			fmt.Sprintf(` the factory merged <b>%s</b>`, plural(v.Merged, "PR", "PRs")),
		} {
			if v.Merged == 0 && strings.Contains(want, "merged") {
				want = ` the factory merged <b>no PRs</b>`
			}
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %s", path, want)
			}
		}
		if name == "oss" && v.Merged != 4 || name == "work" && v.Merged != 0 {
			t.Errorf("%s: %d merged, want metricsDemo's 4 in oss only", path, v.Merged)
		}
	}
	body := r.page("/metrics?since=30d&workspace=work")
	for _, want := range []string{
		`<a class="chip" href="/metrics?since=24h&amp;workspace=work">Today</a>`,
		`<a class="chip" href="/metrics?since=30d&amp;workspace=work" aria-current="true">This month</a>`,
		`<a class="chip" href="/metrics?since=30d">All</a>`,
		`<a class="chip" href="/metrics?since=30d&amp;workspace=work" aria-current="true">work</a>`,
		`<a class="chip" href="/metrics?since=30d&amp;workspace=oss">oss</a>`,
		`<a href="/metrics?workspace=work" aria-current="page">Summary</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("work's metrics lack %s", want)
		}
	}
}

// A removed workspace stays as a tombstone that can share a live one's
// name. ?workspace=work shows the live work's numbers, never the tombstone's.
func TestWorkspaceMetricsSkipsRemoved(t *testing.T) {
	var tomb int64
	r, f := metricsRig(t, func(f *fixture) {
		w := &store.Workspace{Name: "work", CreatedAt: now}
		if err := store.AddWorkspace(f.s.DB, f.t.TempDir(), w); err != nil {
			f.t.Fatal(err)
		}
		f.exec(`UPDATE workspaces SET status = 'removed' WHERE id = ?`, w.ID)
		tomb = w.ID
		f.workspaces()
		f.exec(`UPDATE lanes SET workspace_id = ? WHERE id LIKE 'lm%'`, tomb) // metricsDemo's merged lanes
	})
	var live int64
	ws, err := store.ListWorkspaces(f.s.DB)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range ws {
		if w.Name == "work" && w.Status != "removed" {
			live = w.ID
		}
	}
	if live == 0 || live == tomb {
		t.Fatalf("live work %d, tombstone %d", live, tomb)
	}
	m, err := store.LaneMetricsIn(f.s.DB, now, now-7*day, "", live)
	if err != nil {
		t.Fatal(err)
	}
	v := m.Groups[0].Velocity
	if v.Merged != 0 {
		t.Fatalf("live work merged %d, want 0 with metricsDemo's lanes in the tombstone", v.Merged)
	}
	head := fmt.Sprintf(`<p class="stat"><b>%d</b><span>PRs opened</span>`, v.PRs)
	if body := r.page("/metrics?workspace=work"); !strings.Contains(body, head) {
		t.Errorf("?workspace=work lacks the live work's %s", head)
	}
}

// With default the only workspace, no page shows a workspace.
func TestWorkspaceHiddenWithoutNamed(t *testing.T) {
	r, _ := demoRig(t, true)
	for _, path := range []string{"/", "/lanes", "/lanes?workspace=default", "/metrics", "/memory"} {
		body := r.page(path)
		if strings.Contains(body, `class="ws"`) || strings.Contains(body, `id="f-ws"`) ||
			strings.Contains(body, "workspace=") || strings.Contains(body, "Workspace") {
			t.Errorf("%s shows a workspace", path)
		}
	}
}

// In leaves the snapshot it cuts from as it was.
func TestWorkspaceInKeepsSnapshot(t *testing.T) {
	r := workspaceRig(t)
	snap := r.srv.live.snap
	lanes, items, ds := len(snap.Lanes), len(snap.Items), len(snap.Decisions)
	in, ok := snap.In("work")
	if !ok || len(in.Lanes) == 0 || len(in.Lanes) >= lanes || len(in.Decisions) >= ds {
		t.Fatalf("work's cut: ok %v, %d lanes, %d cards", ok, len(in.Lanes), len(in.Decisions))
	}
	if len(snap.Lanes) != lanes || len(snap.Items) != items || len(snap.Decisions) != ds {
		t.Fatal("In changed the snapshot it cut from")
	}
	if _, ok := snap.In(store.AllWorkspaces); ok {
		t.Fatal("In found a workspace named all")
	}
}

// workspaceDriver opens the Lanes filters and taps the work chip. On the
// page that loads, it reports each visible card with its pill, each folded
// row's pill, the marked chip, the most lines a face takes and any
// sideways scroll.
const workspaceDriver = `
if (!location.search) {
  document.querySelector("#filters > summary").click();
  var chip = Array.from(document.querySelectorAll("#filters a.chip")).find(function (a) { return a.textContent === "work"; });
  if (!chip || !chip.checkVisibility()) throw new Error("no work chip to tap");
  chip.click(); // loads the filtered page, which runs this again
} else {
  await document.fonts.ready; // the fallback font is wider, so measure in the real one
  function pill(el) { var p = el.querySelector(".ws"); return p && p.checkVisibility() ? p.textContent : ""; }
  function lines(el) {
    return Math.round(el.getBoundingClientRect().height / parseFloat(getComputedStyle(el).lineHeight));
  }
  var cards = Array.from(document.querySelectorAll("main article.card")).filter(function (c) { return c.checkVisibility(); });
  var faces = 0;
  cards.forEach(function (c) { var s = c.querySelector("summary"); faces = Math.max(faces, lines(s.querySelector(".t")) + lines(s.querySelector(".s"))); });
  document.querySelector("#folded").open = true;
  done({ search: location.search, faces: faces,
    cards: cards.map(function (c) { return c.id + " " + pill(c); }),
    rows: Array.from(document.querySelectorAll("#folded li")).map(pill),
    current: Array.from(document.querySelectorAll('#filters a.chip[aria-current]')).map(function (a) { return a.textContent; }),
    over: document.documentElement.scrollWidth - innerWidth });
}
`

// Tapping the work chip on the Lanes board, on a desktop and on a phone,
// leaves only work's lanes, each naming work on its face, with work marked
// and no sideways scroll.
func TestWorkspaceFilterInBrowser(t *testing.T) {
	chrome(t)
	for _, w := range []int{1280, 320} {
		t.Run(fmt.Sprint(w), func(t *testing.T) {
			srv, ln := demoServer(t, (*fixture).board, (*fixture).workspaces, (*fixture).closedLanes)
			res, console := browse(t, srv, ln, visit{path: "/lanes", drive: workspaceDriver, width: w, height: 900})
			if res["search"] != "?workspace=work" {
				t.Fatalf("the chip loaded %v", res["search"])
			}
			cards := fmt.Sprint(res["cards"])
			if !strings.Contains(cards, "l532ed4 work") || strings.Contains(cards, "oss") {
				t.Errorf("work's board shows %s", cards)
			}
			for _, c := range res["cards"].([]any) {
				if !strings.HasSuffix(c.(string), " work") {
					t.Errorf("card %s names no workspace", c)
				}
			}
			if got := fmt.Sprint(res["rows"]); got != "[work]" {
				t.Errorf("the folded rows name %s, want only work's closed lane", got)
			}
			if got := fmt.Sprint(res["current"]); got != "[work All All]" {
				t.Errorf("the marked chips are %s", got)
			}
			if f := res["faces"].(float64); w == 1280 && f > 3 {
				t.Errorf("a face takes %v lines", f)
			}
			if res["over"] != 0.0 {
				t.Errorf("the page scrolls sideways by %v px", res["over"])
			}
			if len(console) > 0 {
				t.Errorf("Chrome's console:\n%s", strings.Join(console, "\n"))
			}
		})
	}
}

// closedLanes adds a closed lane to each workspace, for the folded list
// under the board.
func (f *fixture) closedLanes() {
	f.t.Helper()
	for _, name := range []string{"work", "oss"} {
		f.lane(f.s.DB, "lc"+name+"01", "closed", func(l *store.Lane) {
			l.Title, l.Repo, l.UpdatedAt = "Closed in "+name, "/src/"+name, now-90000
		})
		f.exec(`UPDATE lanes SET workspace_id = (SELECT id FROM workspaces WHERE name = ?) WHERE id = ?`, name, "lc"+name+"01")
	}
}

// Memory shows the whole kernel and offers no workspace chips, so it
// ignores ?workspace= and the tab link to it never carries it.
func TestWorkspaceFilterOffMemory(t *testing.T) {
	r := workspaceRig(t)
	lanes := r.page("/lanes?workspace=work")
	for _, want := range []string{`<a href="/memory">Memory`, `<a href="/lanes?workspace=work" aria-current="page">Lanes`} {
		if !strings.Contains(lanes, want) {
			t.Errorf("work's board lacks the tab link %s", want)
		}
	}
	if got, want := r.page("/memory?workspace=work"), r.page("/memory"); got != want {
		t.Error("/memory changes with ?workspace=work")
	}
}

// ossOverBudget puts oss's workspace notes over their memory budget.
func (f *fixture) ossOverBudget() {
	f.t.Helper()
	w, err := store.WorkspaceByName(f.s.DB, "oss")
	if err != nil {
		f.t.Fatal(err)
	}
	for i := 0; i < 15; i++ {
		if _, err := memory.Add(f.s.DB, now, memory.Note{Scope: memory.Workspace, WorkspaceID: w.ID,
			Text: strings.Repeat(string(rune('a'+i)), 900)}); err != nil {
			f.t.Fatal(err)
		}
	}
}

// A workspace's memory_budget item has no lane but belongs to that
// workspace, so another workspace's view leaves out its item, as ak
// attention -workspace does. Decisions shows no card for it on any view.
func TestWorkspaceMemoryBudget(t *testing.T) {
	r := workspaceRig(t, (*fixture).ossOverBudget)
	for _, path := range []string{"/", "/?workspace=oss", "/?workspace=work"} {
		if strings.Contains(r.page(path), `id="memory_budget:`) {
			t.Errorf("%s shows a memory_budget card", path)
		}
	}
	snap := r.srv.live.snap
	count := func(s *Snapshot) (n int) {
		for _, it := range s.Items {
			if it.Memory != nil {
				n++
			}
		}
		return n
	}
	work, _ := snap.In("work")
	oss, _ := snap.In("oss")
	if count(snap) != 1 || count(oss) != 1 || count(work) != 0 {
		t.Errorf("memory_budget items: all %d, oss %d, work %d, want 1, 1, 0", count(snap), count(oss), count(work))
	}
}

// notifyFailed adds a failed note for one of work's lanes and one for an
// item with no lane or workspace.
func (f *fixture) notifyFailed() {
	f.t.Helper()
	var lane string
	var ws int64
	if err := f.s.DB.QueryRow(`SELECT id, workspace_id FROM lanes WHERE repo = '/src/data-pipelines' LIMIT 1`).
		Scan(&lane, &ws); err != nil {
		f.t.Fatal(err)
	}
	for _, r := range []store.OutboxRow{
		{Key: "work-note", LaneID: lane, WorkspaceID: ws, Kind: "question", Body: "{}", State: store.NotePending},
		{Key: "laneless-note", Kind: "dead", Body: "{}", State: store.NotePending},
	} {
		if _, _, err := store.EnqueueNote(f.s.DB, now, r); err != nil {
			f.t.Fatal(err)
		}
	}
	f.exec(`UPDATE outbox SET state = 'failed', attempts = 6, last_error = 'exit status 1'`)
}

// A notify_failed card shows in its note's workspace, and a laneless
// note's card in every workspace, as its item does.
func TestWorkspaceNotifyFailed(t *testing.T) {
	r := workspaceRig(t, (*fixture).notifyFailed)
	snap := r.srv.live.snap
	count := func(s *Snapshot) (items, cards int) {
		for _, it := range s.Items {
			if it.Outbox != nil {
				items++
			}
		}
		for _, d := range s.Decisions {
			if d.Note != nil {
				cards++
			}
		}
		return items, cards
	}
	work, _ := snap.In("work")
	oss, _ := snap.In("oss")
	for _, c := range []struct {
		name string
		s    *Snapshot
		want int
	}{{"all", snap, 2}, {"work", work, 2}, {"oss", oss, 1}} {
		if items, cards := count(c.s); items != c.want || cards != c.want {
			t.Errorf("%s: %d notify_failed items and %d cards, want %d of each", c.name, items, cards, c.want)
		}
	}
}

// The Decisions page shows each workspace's attention budget under its
// hello line, with n/cap where the user set a cap, and a workspace's view
// shows only its own.
func TestWorkspaceBudgetLine(t *testing.T) {
	r := workspaceRig(t, func(f *fixture) {
		f.exec(`UPDATE workspaces SET max_open_prs = 15, max_wait = 86400 WHERE name = 'oss'`)
	})
	all := r.page("/")
	for _, ws := range []string{"default", "work", "oss"} {
		if !strings.Contains(all, `<p class="small attn-budget">attention budget, workspace `+ws+": ") {
			t.Errorf("the whole page has no budget line for %s", ws)
		}
	}
	oss := r.page("/?workspace=oss")
	line := regexp.MustCompile(`<p class="small attn-budget">attention budget, workspace oss: [^<]*/15 open PRs, ` +
		`oldest wait [^<]*/24h</p>`)
	if !line.MatchString(oss) || strings.Contains(oss, "workspace work:") || strings.Contains(oss, "workspace default:") {
		t.Errorf("oss's page budget lines: %q", regexp.MustCompile(`attention budget[^<]*`).FindAllString(oss, -1))
	}
}

// The cards keep supervisor.Rank's order of the snapshot's items.
func TestDecisionsKeepRank(t *testing.T) {
	f := newFixture(t)
	f.demo()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	at := map[string]int{}
	for i, it := range snap.Items {
		at[it.Key] = i
	}
	last, n := -1, 0
	for _, d := range snap.Decisions {
		i, ok := at[d.Key]
		if !ok {
			continue // a decision doc's card, which no item lists
		}
		if i < last {
			t.Fatalf("card %s comes after item %d but is item %d", d.Key, last, i)
		}
		last, n = i, n+1
	}
	if n < 5 {
		t.Fatalf("only %d cards to compare", n)
	}
}
