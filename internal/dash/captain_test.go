package dash

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// progress audits a worker's progress note on lane id at at, against the
// lane's current run, as the supervisor does.
func (f *fixture) progress(id, note string, at int64) {
	f.t.Helper()
	var run int64
	if err := f.s.DB.QueryRow(`SELECT current_run_id FROM lanes WHERE id = ?`, id).Scan(&run); err != nil {
		f.t.Fatal(err)
	}
	if err := store.Audit(f.s.DB, store.AuditRow{At: at, Actor: string(lane.Worker), LaneID: id, RunID: run,
		Action: string(lane.Progress), Before: "running", After: "running", Detail: note}); err != nil {
		f.t.Fatal(err)
	}
}

// A progress note from an earlier run neither shows on the Running now card nor
// makes a just-started run look quiet: after a retry the new run has said
// nothing yet, and its own start is what the rule counts from.
func TestTellIgnoresEarlierRunsNote(t *testing.T) {
	f := newFixture(t)
	l := f.lane(f.s.DB, "l1", string(lane.Running), nil)
	f.moved(l.ID, "queued", "running", now-60)
	old := &store.Run{LaneID: l.ID, Incarnation: 0, Token: "tok-old", Adapter: "stub", Phase: store.PhaseLive,
		StartedAt: now - 7200}
	if err := store.InsertRun(f.s.DB, old); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE lanes SET current_run_id = ? WHERE id = ?`, old.ID, l.ID)
	f.progress(l.ID, "the old run's note", now-7000)
	f.run(l, "busy", now-60) // the retry's run is current now
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	cv := snap.Captain(true)
	if len(cv.Running) != 1 {
		t.Fatalf("%d Running now cards, want l1's", len(cv.Running))
	}
	c := cv.Running[0]
	if suggested := slices.ContainsFunc(c.Choices, func(ch Choice) bool { return ch.By != "" }); c.Last != nil || suggested {
		t.Errorf("after a retry: last note %+v, suggested %v; want no note and nothing suggested", c.Last, suggested)
	}
	// The new run's own note shows.
	f.progress(l.ID, "the new run's note", now-30)
	if snap, err = Collect(context.Background(), f.reader(), now, stale); err != nil {
		t.Fatal(err)
	}
	if c := snap.Captain(true).Running[0]; c.Last == nil || c.Last.Note != "the new run's note" {
		t.Errorf("the current run's note: %+v", c.Last)
	}
}

// captain adds what Decisions' Running now and Sent from here show beyond the demo: a running lane
// whose last progress note is hostile, and a steer from the page that the
// supervisor refused with a hostile reason.
func (f *fixture) captain() {
	f.t.Helper()
	for _, name := range []string{"agent-kernel", "corpus-lens", "yolo"} {
		if err := store.InsertRepo(f.s.DB, &store.Repo{Name: name, Path: "/src/" + name, CreatedAt: now}); err != nil {
			f.t.Fatal(err)
		}
	}
	l := f.lane(f.s.DB, "l7a11c0", string(lane.Running), func(l *store.Lane) {
		l.Title, l.Repo, l.Harness = "Fix the flaky upload test", "/src/yolo", "claude"
	})
	f.moved(l.ID, "queued", "running", now-1440)
	f.run(l, "busy", now-1440)
	f.progress(l.ID, "Rerunning the upload test "+hostile, now-840)
	id, _, err := supervisor.SendDash(f.s, now-30, supervisor.CmdSteer, l.ID, "0123456789abcdef", supervisor.Command{
		Text: "stop after 20 runs " + hostile, AtMove: 1})
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec(`UPDATE events SET status = 'done', result = ?, done_at = ? WHERE id = ?`,
		"rejected: lane l7a11c0 moved since you looked "+hostile, now-20, id)
}

// captainRig serves Decisions over the demo store with captain's lanes.
func captainRig(t *testing.T) (*rig, *fixture) {
	t.Helper()
	f := newFixture(t)
	f.demo()
	f.captain()
	r := newRig(t)
	r.leader.Store(true)
	r.srv.Poll()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	return r, f
}

var (
	untrustedBlock = regexp.MustCompile(`(?s)<blockquote class="untrusted[^"]*" data-who="[^"]*">.*?</blockquote>`)
	// workerOpts is a form's worker options: their text, escaped, as radio
	// labels under a legend that says whose words they are.
	workerOpts = regexp.MustCompile(`(?s)<fieldset class="[^"]+"><legend>The worker's options</legend>.*?</fieldset>`)
	keyCard    = regexp.MustCompile(`(?s)<article class="card[^"]*" id="([^"]+)".*?</article>`)
)

// Worker text in a question, a progress note and a refused steer renders
// escaped inside blockquote.untrusted, its options escaped as the labels
// of a fieldset whose legend names them the worker's, and never in a
// kernel line, another choice or an attribute.
func TestCaptainQuotesWorkerText(t *testing.T) {
	r, _ := captainRig(t)
	page := r.page("/")
	main := page[strings.Index(page, `<main`):strings.Index(page, `</main>`)]
	if strings.Contains(main, "<script>") || strings.Contains(main, "\x1b") {
		t.Fatal("raw hostile text on the page")
	}
	esc := html.EscapeString("<script>alert(1)</script>")
	quotes := untrustedBlock.FindAllString(main, -1)
	for _, want := range []string{"Upstream changed the policy. ", "Rerunning the upload test ",
		"lane l7a11c0 moved since you looked "} {
		if !slices.ContainsFunc(quotes, func(q string) bool { return strings.Contains(q, html.EscapeString(want)+esc) }) {
			t.Errorf("%q isn't quoted escaped in a blockquote.untrusted", want)
		}
	}
	if rest := workerOpts.ReplaceAllString(untrustedBlock.ReplaceAllString(main, ""), ""); strings.Contains(rest, esc) {
		i := strings.Index(rest, esc)
		t.Errorf("hostile text outside a quote: %s", rest[max(0, i-300):i+len(esc)])
	}
	// A worker's question leads with its first line, labelled as the worker's.
	if !strings.Contains(main, `<blockquote class="untrusted ask" data-who="The worker asks">Upstream changed the policy. `+esc) {
		t.Error("the worker's question doesn't lead with its first line under The worker asks")
	}
	// The choices are the options' own words, and the numbered list in the
	// quote is only for a page with scripts off, where the form stays hidden.
	if !slices.ContainsFunc(workerOpts.FindAllString(main, -1), func(f string) bool {
		return strings.Contains(f, `value="2" disabled><span>Take upstream&#39;s timestamp policy `+esc)
	}) {
		t.Error("the question's choices aren't its options' escaped text under the worker's legend")
	}
	if strings.Contains(main, "Option 2") || !strings.Contains(main, `<blockquote class="untrusted prose nojs" data-who="The worker's options"><ol class="wopts">`) {
		t.Error("the choices still number the options, or the numbered list shows with scripts on")
	}
}

// The suggested note follows its one rule: a running worker with no note for
// QuietNote, from its last note or its run's start. With no rule matching,
// no note is marked.
func TestTellSuggestedNote(t *testing.T) {
	run := func(started int64) *supervisor.LaneView {
		return view("l1", lane.Running, func(v *supervisor.LaneView) { v.Run = &store.Run{StartedAt: started} })
	}
	cases := []struct {
		name    string
		v       *supervisor.LaneView
		last    *Progress
		suggest bool
	}{
		{"note 14m ago", run(now - 3600), &Progress{At: now - QuietNote}, true},
		{"note 13m ago", run(now - 3600), &Progress{At: now - QuietNote + 60}, false},
		{"no note, run 20m", run(now - 1200), nil, true},
		{"no note, run 5m", run(now - 300), nil, false},
		{"no note, no run", view("l1", lane.Running, nil), nil, false},
		{"verifying, quiet", view("l1", lane.Verifying, nil), &Progress{At: now - 7200}, false},
		{"following, quiet", view("l1", lane.Following, nil), &Progress{At: now - 7200}, false},
	}
	for _, c := range cases {
		s := &Snapshot{Now: now, Cap: captainRead{Progress: map[string]Progress{}, Moved: map[string][2]int64{}}}
		if c.last != nil {
			s.Cap.Progress["l1"] = *c.last
		}
		card := s.tellCard(c.v)
		var marked []string
		for _, ch := range card.Choices {
			if ch.By != "" {
				marked = append(marked, ch.By+":"+ch.Label)
			}
		}
		want := []string(nil)
		if c.suggest {
			want = []string{"suggested:" + tellNotes[lane.Running][0]}
		}
		if !slices.Equal(marked, want) {
			t.Errorf("%s: marked %q; want %q", c.name, marked, want)
		}
		for i, ch := range card.Choices {
			if ch.Note != tellNotes[lane.State(c.v.State)][i] {
				t.Errorf("%s: choice %d sends %q, not the kernel's fixed note", c.name, i, ch.Note)
			}
		}
	}
}

// A card with the Captain-style form has exactly one primary button. A
// recommended choice is labelled but nothing starts checked, not even a
// kernel or judge pick (act.go's Picks), so one tap can't send an answer
// or a note you didn't pick.
func TestCaptainCardsOnePrimary(t *testing.T) {
	r, _ := captainRig(t)
	page := r.page("/")
	cards := keyCard.FindAllStringSubmatch(page, -1)
	if len(cards) < 8 {
		t.Fatalf("%d cards, want the demo's", len(cards))
	}
	choices := 0
	for _, c := range cards {
		if !strings.Contains(c[0], `<fieldset class="choices">`) {
			continue
		}
		choices++
		if n := strings.Count(c[0], `class="btn primary big"`); n != strings.Count(c[0], `<fieldset class="choices">`) {
			t.Errorf("%s: %d primary buttons", c[1], n)
		}
		if strings.Contains(c[0], " checked") {
			t.Errorf("%s: a choice starts checked", c[1])
		}
	}
	if choices < 4 {
		t.Errorf("%d cards with the Captain-style form, want the questions' and the live lanes'", choices)
	}
	if !strings.Contains(page, `<label class="pick rec"><input type="radio" name="pick-question:1" value="1" disabled><span>Keep your ruling: exact submitter equality</span><em>worker&#39;s pick</em>`) {
		t.Error("the worker's pick isn't labelled")
	}
	if !strings.Contains(page, `data-note="Say where you are, then keep going." disabled><span>Say where you are, then keep going.</span><em>suggested</em>`) {
		t.Error("the quiet worker's note isn't suggested")
	}
}

// The page offers exactly the buttons lane.Table allows: a Running now
// card sends a note plus each of buttons' commands but discard, and any
// other card sends none buttons doesn't list.
func TestCaptainButtonsFollowLaneTable(t *testing.T) {
	r, f := captainRig(t)
	page := r.page("/")
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	lanes := map[string]*supervisor.LaneView{}
	for i := range snap.Lanes {
		lanes[snap.Lanes[i].ID] = &snap.Lanes[i]
	}
	kinds := regexp.MustCompile(`data-kind="(\w+)"`)
	laneOf := regexp.MustCompile(`data-lane="(\w+)"`)
	tells := 0
	for _, c := range keyCard.FindAllStringSubmatch(page, -1) {
		lm := laneOf.FindStringSubmatch(c[0])
		if lm == nil || strings.HasPrefix(c[1], "dead:") || strings.HasPrefix(c[1], "lane:") {
			continue // a PR to open, or a dead event's redrive
		}
		allowed := buttons(lanes[lm[1]])
		var got []string
		for _, k := range kinds.FindAllStringSubmatch(c[0], -1) {
			got = append(got, k[1])
		}
		if strings.HasPrefix(c[1], "tell:") {
			tells++
			want := slices.DeleteFunc(slices.Clone(allowed), func(k string) bool { return k == ActDiscard })
			if !slices.Equal(got, want) {
				t.Errorf("%s: buttons %v, want %v", c[1], got, want)
			}
			continue
		}
		for _, k := range got {
			if !slices.Contains(allowed, k) {
				t.Errorf("%s offers %s, which its lane's state doesn't allow (%v)", c[1], k, allowed)
			}
		}
	}
	if tells != 3 {
		t.Errorf("%d Running now cards, want the running, verifying and following lanes", tells)
	}
	// The running lane comes first, then verifying, then following.
	if a, b, c := strings.Index(page, `id="tell:l7a11c0"`), strings.Index(page, `id="tell:l1b7c35"`),
		strings.Index(page, `id="tell:l2bfefd"`); a >= b || b >= c {
		t.Errorf("Running now order: running %d, verifying %d, following %d", a, b, c)
	}
}

// The page's sections come in the plan's order: Needs you, Ready for
// you, Running now, Tidy-up and Sent from here. Needs you takes the
// Decision model's order, and only its first card starts open.
func TestCaptainNeedsOrder(t *testing.T) {
	r, _ := captainRig(t)
	page := r.page("/")
	var at []int
	for _, id := range []string{`id="g-blocking"`, `id="g-ready"`, `id="g-running"`, `id="g-housekeeping"`, `id="g-sent"`} {
		at = append(at, strings.Index(page, id))
	}
	if !slices.IsSorted(at) || at[0] < 0 {
		t.Errorf("section order: %v", at)
	}
	needs := page[strings.Index(page, `aria-labelledby="g-blocking"`):strings.Index(page, `aria-labelledby="g-ready"`)]
	var got []string
	for _, c := range keyCard.FindAllStringSubmatch(needs, -1) {
		got = append(got, c[1])
	}
	want := []string{"question:1", "dead:1:99960"}
	if !slices.Equal(got, want) {
		t.Errorf("Needs you: %v, want %v", got, want)
	}
	if n := strings.Count(page, "<details open>"); n != 1 || !strings.HasPrefix(keyCard.FindString(needs)[strings.Index(keyCard.FindString(needs), ">")+1:], "\n<details open>") {
		t.Errorf("%d cards start open, want only Needs you's first", n)
	}
	for _, fold := range []string{`<details class="fold blue" id="fold-running">`, `<details class="fold" id="fold-housekeeping">`,
		`<details class="fold recent" id="recent">`} {
		if !strings.Contains(page, fold) {
			t.Errorf("%s isn't a folded section", fold)
		}
	}
}

// Sent from here lists the page's own events, newest first, with the
// status and the kernel's reason for a refusal. The status line says when
// no captain is connected, and when one was last seen.
func TestCaptainRecentAndStatus(t *testing.T) {
	r, f := captainRig(t)
	page := r.page("/")
	for _, want := range []string{
		`Sent from here <span class="count calm">1</span>`,
		`<li class="refused"><div class="line"><span class="t">Sent a note to l7a11c0</span><span class="m">refused · `,
		`<p class="lead">Not done. The supervisor refused event `,
		`<span class="dot off"></span>No captain connected</p>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the tab lacks %q", want)
		}
	}
	if err := store.TouchCaptainSession(f.s.DB, store.CaptainSession{Harness: "claude", SessionID: "s1", PID: 1},
		now-180); err != nil {
		t.Fatal(err)
	}
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	if page := r.page("/"); !strings.Contains(page,
		`No captain connected · last seen <span class="age" data-at="99820">3m</span> ago`) {
		t.Error("the status line doesn't say when the captain was last seen")
	}
}

// Before the first read the page says so and renders no section.
func TestCaptainBeforeFirstRead(t *testing.T) {
	r := newRig(t)
	page := r.page("/")
	if !strings.Contains(page, "Reading ak.db.") || strings.Contains(page, `class="fold`) || strings.Contains(page, `id="g-`) {
		t.Errorf("before the first read:\n%s", page)
	}
}

// A recommended choice is labelled by who recommended it: the judge's pick
// or the kernel rule's pick. It isn't checked: the template checks nothing.
func TestNeedsCardPickNames(t *testing.T) {
	for _, c := range []struct{ by, want string }{{RecJudge, "judge's pick"}, {RecKernel, "kernel rule's pick"}} {
		card := Card{Decision: Decision{Key: "question:1", Kind: supervisor.AttnQuestion, Lane: "l1", Rec: 1, RecBy: c.by,
			Options: []Option{{Action: Action{Kind: ActAnswer, Answer: "a"}}, {Action: Action{Kind: ActAnswer, Answer: "b"}}}}}
		cc, ok := needsCard(card)
		if !ok || len(cc.Choices) != 2 {
			t.Fatalf("%s: card %v, choices %+v", c.by, ok, cc.Choices)
		}
		if got := cc.Choices[1]; got.By != c.want || cc.Choices[0].By != "" {
			t.Errorf("%s: choices %+v, want option 2 labelled %q", c.by, cc.Choices, c.want)
		}
	}
}

// A merge card keeps the Decisions body even on a followed lane, whose
// note box would otherwise make it a Captain-style card: Send note and
// Later would take the place of the merge rule's facts.
func TestMergeCardKeepsDecisionsBody(t *testing.T) {
	for _, s := range []lane.State{lane.Done, lane.Following} {
		v := view("m", s, nil)
		d := build(t, supervisor.AttentionItem{Key: "merge_ready:1", Kind: supervisor.AttnMergeReady, Lane: v,
			Judge: &supervisor.JudgeItem{Lead: "green"}})["merge_ready:1"]
		c := Card{Decision: d, L: v}
		if s == lane.Following && c.Form() == nil {
			t.Fatalf("%s: no form, so the test proves nothing", s)
		}
		if cc := c.Cap(); cc != nil {
			t.Errorf("%s: merge card renders Captain-style: %+v", s, cc)
		}
	}
}

// With more than one workspace each card names its lane's, Running now
// cards too, and every Decisions card carries the version Later keys on.
func TestCaptainWorkspaceAndVersion(t *testing.T) {
	r, f := captainRig(t)
	f.workspaces()
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	page := r.page("/")
	for _, c := range keyCard.FindAllStringSubmatch(page, -1) {
		if strings.HasPrefix(c[1], "memory:") {
			continue // a memory note has no lane
		}
		if !strings.Contains(c[0], `<span class="s"><span class="ws">`) {
			t.Errorf("%s: no workspace chip", c[1])
		}
	}
	if !strings.Contains(page, `<article class="card red" id="question:1" data-version="1" `) ||
		!strings.Contains(page, `<span class="ws">oss</span><span class="chip-s">Running</span>`) {
		t.Error("a card lacks its version, or a Running now chip its workspace")
	}
}

// "What's behind this" replaces Details: folded, it lists the PR with its
// read age, the lane linked to the board with its state, and the risk,
// and leaves out a row with nothing to say. A long question shows its
// first block on the card, and the whole of it, escaped, in the fold.
func TestCaptainBehind(t *testing.T) {
	r, f := captainRig(t)
	long := "Which ownership rule should the rebase follow?\n\n" + strings.Repeat("Upstream changed the policy. ", 15) + hostile
	f.exec(`UPDATE decisions SET question = ? WHERE id = 1`, long)
	snap, err := Collect(context.Background(), f.reader(), now, stale)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.live.snap = snap
	page := r.page("/")
	if q := keyCard.FindString(page); strings.Contains(page, ">Details<") || strings.Contains(page, `class="why" open`) || strings.Contains(q, "Read the rest") {
		t.Error("a card still has Details, starts its fold open, or folds its question inline")
	}
	behind := regexp.MustCompile(`(?s)<details class="why" id="why:([^"]+)"><summary>What's behind this</summary>(.*?)</details>`)
	folds := map[string]string{}
	for _, m := range behind.FindAllStringSubmatch(page, -1) {
		folds[m[1]] = m[2]
	}
	q := folds["question:1"]
	for _, want := range []string{
		fmt.Sprintf(`<dt>PR</dt><dd><a href="https://github.com/o/r/pull/12119" rel="noreferrer">PR #12119</a> · <span class="read">PR read <span class="age" data-at="%d">1m</span> ago</span></dd>`, now-60),
		`<dt>Lane</dt><dd><a href="/lanes#l532ed4" class="id">l532ed4</a> · mai-data-pipelines · claude · parked</dd>`,
		`<dt>Change risk</dt><dd>Medium.`,
		`<blockquote class="untrusted prose" data-who="the worker's full question"><p>Which ownership rule should the rebase follow?</p><p>Upstream changed the policy.`,
		html.EscapeString("<script>alert(1)</script>") + " [x](javascript:alert(1)) ␛[31mred</p></blockquote>",
	} {
		if !strings.Contains(q, want) {
			t.Errorf("question:1's fold lacks %q:\n%s", want, q)
		}
	}
	if !strings.Contains(page, `<blockquote class="untrusted ask" data-who="The worker asks">Which ownership rule should the rebase follow?</blockquote>`) {
		t.Error("the card doesn't lead with the question's first line")
	}
	if got := folds["merge_ready:1"]; !strings.Contains(got, " · CI is green on 3f9c1e2 · ") {
		t.Errorf("the merge card's PR row lacks CI:\n%s", got)
	}
	// A running lane's Tell card has no PR, event, risk or question to show.
	if got := folds["tell:l7a11c0"]; got != `<dl class="kv"><dt>Lane</dt><dd><a href="/lanes#l7a11c0" class="id">l7a11c0</a> · yolo · claude · running</dd>
</dl>` {
		t.Errorf("a running lane's fold:\n%s", got)
	}
}

// The Captain tab merged into Decisions: /captain sends old links and
// bookmarks to /, its query kept, and the header no longer has the tab.
func TestCaptainRedirects(t *testing.T) {
	r := newRig(t)
	w := r.do(req{method: "GET", path: "/captain?workspace=mai"})
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/?workspace=mai" {
		t.Errorf("GET /captain: %d to %q", w.Code, w.Header().Get("Location"))
	}
	if tabAt("/captain") != nil {
		t.Error("/captain still serves a tab")
	}
}
