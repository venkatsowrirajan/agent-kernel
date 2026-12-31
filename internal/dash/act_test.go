package dash

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// Every button is a command whose lane.Table rule from the lane's state has
// actor Captain, or is steer, in every state and park reason, with and
// without a PR, a question or an open gate.
func TestButtonsFollowLaneTable(t *testing.T) {
	events := map[string]lane.Event{ActAnswer: lane.Answer}
	for _, c := range laneCmds {
		events[c.kind] = c.ev
	}
	states := []lane.State{lane.Queued, lane.Running, lane.Parked, lane.Verifying, lane.Following, lane.Done,
		lane.Failed, lane.Cancelled, lane.Closed}
	reasons := []string{"", lane.ReasonDecision, lane.ReasonBlocked, lane.ReasonPaused, lane.ReasonStale, lane.ReasonFollow}
	seen := map[string]bool{}
	for _, s := range states {
		for _, reason := range reasons {
			for variant := range 8 {
				v := &supervisor.LaneView{}
				v.ID, v.State, v.ParkedReason = "l1", string(s), reason
				if variant&1 != 0 {
					v.PRURL = "https://github.com/o/r/pull/1"
				}
				if variant&2 != 0 {
					v.Questions = []store.Decision{{ID: 1, Question: "q"}}
				}
				if variant&4 != 0 {
					v.SizeGate.Pending = true
				}
				for _, k := range buttons(v) {
					seen[k] = true
					if k == ActSteer {
						continue
					}
					ev, ok := events[k]
					if !ok || !captainRule(s, ev) {
						t.Errorf("%s/%s variant %d: button %s has no captain rule", s, reason, variant, k)
					}
				}
			}
		}
	}
	for k := range pageKinds {
		// Redrive and mark_sent name an event, not a lane.
		// post_review names a review lane, whose draft review's card offers it.
		if k != ActRedrive && k != ActMarkSent && k != ActPostReview && !seen[k] {
			t.Errorf("no lane ever shows %s", k)
		}
	}
	review := &supervisor.LaneView{}
	review.State, review.ReviewOf = string(lane.Running), "l2"
	if b := buttons(review); b != nil {
		t.Errorf("a review lane shows %v", b)
	}
}

// The buttons each state shows, as usage.md's Dashboard section lists them.
func TestButtonsTable(t *testing.T) {
	pr := "https://github.com/o/r/pull/1"
	for _, c := range []struct {
		state, reason, pr string
		question, gate    bool
		want              []string
	}{
		{state: "queued", want: []string{"steer", "pause", "cancel", "discard"}},
		{state: "running", want: []string{"steer", "pause", "cancel"}},
		{state: "parked", reason: lane.ReasonDecision, question: true,
			want: []string{"answer", "steer", "cancel", "discard"}},
		{state: "parked", reason: lane.ReasonDecision, question: true, gate: true,
			want: []string{"answer", "cancel", "discard"}},
		{state: "parked", reason: lane.ReasonPaused, want: []string{"steer", "resume", "cancel", "discard"}},
		{state: "parked", reason: lane.ReasonFollow, pr: pr,
			want: []string{"steer", "follow", "unfollow", "cancel", "discard"}},
		{state: "verifying", want: []string{"steer", "cancel"}},
		{state: "following", pr: pr, want: []string{"steer", "unfollow", "discard"}},
		{state: "done", pr: pr, want: []string{"follow", "discard"}},
		{state: "done", want: []string{"discard"}},
		{state: "failed", want: []string{"steer", "retry", "discard"}},
		{state: "cancelled", want: []string{"steer", "retry", "discard"}},
		{state: "closed"},
	} {
		v := &supervisor.LaneView{}
		v.State, v.ParkedReason, v.PRURL, v.ReviewCycle.Pending = c.state, c.reason, c.pr, c.gate
		if c.question {
			v.Questions = []store.Decision{{ID: 1}}
		}
		if got := buttons(v); !slices.Equal(got, c.want) {
			t.Errorf("%s/%s pr=%v question=%v gate=%v: %v, want %v", c.state, c.reason, c.pr != "", c.question,
				c.gate, got, c.want)
		}
	}
}

// actRig serves a real ak.db whose lane actions go through
// supervisor.SendDash, as ak dash wires them.
type actRig struct {
	*rig
	f     *fixture
	sends int
}

func newActRig(t *testing.T, guards bool) *actRig {
	t.Helper()
	f := newFixture(t)
	r := &actRig{rig: newRig(t), f: f}
	r.srv.cfg.DB = f.path
	r.srv.cfg.Send = func(now int64, kind, laneID, nonce string, c supervisor.Command) (int64, bool, error) {
		r.sends++
		return supervisor.SendDash(f.s, now, kind, laneID, nonce, c)
	}
	t.Cleanup(r.srv.close)
	if guards {
		f.guards()
	} else if _, err := store.BumpEpoch(f.s.DB, store.Leader{PID: 1, PIDStart: "a", Host: "h"}); err != nil {
		t.Fatal(err)
	}
	return r
}

// guards records a leader that checks the dashboard's guards.
func (f *fixture) guards() {
	f.t.Helper()
	epoch, err := store.BumpEpoch(f.s.DB, store.Leader{PID: 1, PIDStart: "a", Host: "h"})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := store.SetMeta(f.s.DB, store.DashGuardsMeta, fmt.Sprintf("%d:%d", epoch,
		supervisor.DashGuardsVersion)); err != nil {
		f.t.Fatal(err)
	}
}

// asking adds a lane parked on a worker question with two options.
func (r *actRig) asking(id string) *store.Lane {
	r.t.Helper()
	l := r.f.lane(r.f.s.DB, id, string(lane.Parked), func(l *store.Lane) { l.ParkedReason = lane.ReasonDecision })
	r.f.moved(id, "running", "parked", now-60)
	if err := store.InsertDecision(r.f.s.DB, &store.Decision{LaneID: id, Question: "Which API?",
		Options: []string{"v1", "v2 " + hostile}, CreatedAt: now - 60}); err != nil {
		r.t.Fatal(err)
	}
	return l
}

// decisions refreshes the snapshot, as Run would, and renders Decisions.
func (r *actRig) decisions() string {
	r.t.Helper()
	r.srv.refresh(r.t.Context(), true)
	if err := r.srv.live.err; err != nil {
		r.t.Fatal(err)
	}
	return r.page("/")
}

// form is a card's action form's guards, as the page reads them.
func form(t *testing.T, page, key string) url.Values {
	t.Helper()
	m := regexp.MustCompile(`<form class="acts" data-key="` + regexp.QuoteMeta(key) +
		`" data-lane="(\w+)" data-at-move="(\d+)" data-decision="(\d+)" hidden>`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no action form for %s:\n%s", key, page)
	}
	return url.Values{"lane": {m[1]}, "at_move": {m[2]}, "decision": {m[3]}}
}

func (r *actRig) act(form url.Values, kind, nonce string, more ...string) *http.Response {
	r.t.Helper()
	v := withKind(form, kind, more...)
	v.Set("nonce", nonce)
	return r.do(req{method: "POST", path: "/lanes/act", form: v}).Result()
}

func (r *actRig) events() []store.Event {
	r.t.Helper()
	es, err := store.ListEvents(r.f.s.DB, "", "", 100)
	if err != nil {
		r.t.Fatal(err)
	}
	return es
}

const nonce = "0123456789abcdef0123"

// An answer from the page carries the question and the move its card
// showed, picks the option by its place, never its text, and lands on its
// event's status.
func TestLaneActionSendsCardGuards(t *testing.T) {
	r := newActRig(t, true)
	l := r.asking("l1")
	page := r.decisions()
	if !strings.Contains(page, `data-act="on"`) || strings.Contains(page, `id="guards"`) {
		t.Fatal("buttons off with a leader that checks the guards")
	}
	key := "question:" + l.ID
	if i := strings.Index(page, `id="question:`); i >= 0 {
		key = page[i+4 : i+4+strings.Index(page[i+4:], `"`)]
	}
	g := form(t, page, key)
	if !strings.Contains(page, `<input type="radio" name="pick-question:1" value="2" disabled><span class="words">v2 &lt;script&gt;alert(1)&lt;/script&gt;`) {
		t.Errorf("the worker's option isn't offered by its place, labelled with its escaped text:\n%s", page)
	}
	resp := r.act(g, ActAnswer, nonce, "pick", "2")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST: %d", resp.StatusCode)
	}
	es := r.events()
	if len(es) != 1 || resp.Header.Get("Location") != "/events/"+strconv.FormatInt(es[0].ID, 10) {
		t.Fatalf("events %+v, location %q", es, resp.Header.Get("Location"))
	}
	e := es[0]
	at, _ := strconv.ParseInt(g.Get("at_move"), 10, 64)
	if e.Source != supervisor.SourceDash || e.Type != "captain.answer" || e.LaneID != l.ID ||
		e.DedupKey != "dash:answer:l1:"+nonce || !strings.Contains(string(e.Payload), `"decision":`+g.Get("decision")) ||
		!strings.Contains(string(e.Payload), fmt.Sprintf(`"at_move":%d`, at)) || at == 0 ||
		!strings.Contains(string(e.Payload), `"answer":"v2 \u003cscript\u003e`) {
		t.Fatalf("event %+v %s", e, e.Payload)
	}
	// No supervisor runs, so it queues.
	ev := r.page("/events/" + strconv.FormatInt(e.ID, 10))
	if !strings.Contains(ev, `data-state="queued"`) || !strings.Contains(ev, "No supervisor runs") {
		t.Errorf("event page: %s", ev)
	}
	r.leader.Store(true)
	r.srv.Poll()
	if ev := r.page("/events/" + strconv.FormatInt(e.ID, 10)); !strings.Contains(ev, `data-state="pending"`) {
		t.Errorf("event page with a supervisor: %s", ev)
	}
	// A typed answer goes as typed, and a pick that isn't an option is refused.
	if resp := r.act(g, ActAnswer, nonce+"x", "text", "use v1"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("typed answer: %d", resp.StatusCode)
	}
	if es := r.events(); len(es) != 2 || !strings.Contains(string(es[0].Payload), `"answer":"use v1"`) {
		t.Fatalf("typed answer: %+v", es)
	}
	if resp := r.act(g, ActAnswer, nonce+"y", "pick", "3"); resp.StatusCode != http.StatusConflict {
		t.Fatalf("pick 3: %d", resp.StatusCode)
	}
}

// Two quick clicks and a retry carry one nonce, and make one event.
func TestLaneActionOneEvent(t *testing.T) {
	r := newActRig(t, true)
	r.f.lane(r.f.s.DB, "l1", string(lane.Running), nil)
	r.f.moved("l1", "queued", "running", now-60)
	r.decisions()
	g := url.Values{"lane": {"l1"}, "at_move": {strconv.FormatInt(lastMove(t, r.f, "l1"), 10)}}
	var at []string
	for range 3 {
		resp := r.act(g, ActPause, nonce)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("POST: %d", resp.StatusCode)
		}
		at = append(at, resp.Header.Get("Location"))
	}
	// The retries find the event before Send, and SendDash's own dedup is
	// the backstop for two tries that race.
	if es := r.events(); len(es) != 1 || r.sends != 1 || at[0] != at[1] || at[1] != at[2] {
		t.Fatalf("%d sends made events %+v, locations %v", r.sends, es, at)
	}
}

// A wrong secret, Host or Origin gets 403 and inserts nothing, and so does
// a server whose leader doesn't check the guards.
func TestLaneActionRefusals(t *testing.T) {
	r := newActRig(t, true)
	r.f.lane(r.f.s.DB, "l1", string(lane.Failed), nil)
	r.f.moved("l1", "running", "failed", now-60)
	r.decisions()
	at := strconv.FormatInt(lastMove(t, r.f, "l1"), 10)
	v := url.Values{"kind": {ActRetry}, "lane": {"l1"}, "at_move": {at}, "nonce": {nonce}}
	for _, q := range []req{
		{name: "no secret", secret: "-"},
		{name: "wrong secret", secret: "nope"},
		{name: "no cookie", cookie: "-"},
		{name: "no origin", origin: "-"},
		{name: "foreign origin", origin: "http://evil.example"},
		{name: "rebound host", host: "evil.example:" + strconv.Itoa(port), origin: "http://evil.example:" + strconv.Itoa(port)},
	} {
		q.method, q.path, q.form = "POST", "/lanes/act", v
		if w := r.do(q); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", q.name, w.Code)
		}
	}
	if r.sends != 0 || len(r.events()) != 0 {
		t.Fatalf("%d sends, events %+v", r.sends, r.events())
	}
	// Discard needs the lane id typed.
	for _, typed := range []string{"", "l2"} {
		resp := r.act(url.Values{"lane": {"l1"}, "at_move": {at}}, ActDiscard, nonce, "confirm", typed)
		if resp.StatusCode != http.StatusConflict {
			t.Errorf("discard typed %q: %d", typed, resp.StatusCode)
		}
	}
	if r.sends != 0 {
		t.Fatalf("%d sends", r.sends)
	}
	if resp := r.act(url.Values{"lane": {"l1"}, "at_move": {at}}, ActDiscard, nonce, "confirm", "l1"); resp.StatusCode !=
		http.StatusSeeOther {
		t.Fatalf("discard: %d", resp.StatusCode)
	}
	// SendDash's own refusals answer 409 and insert nothing.
	n := len(r.events())
	for name, f := range map[string]url.Values{
		"no move":    {"kind": {ActRetry}, "lane": {"l1"}, "nonce": {nonce + "b"}},
		"short":      {"kind": {ActRetry}, "lane": {"l1"}, "at_move": {at}, "nonce": {"short"}},
		"empty note": {"kind": {ActSteer}, "lane": {"l1"}, "at_move": {at}, "nonce": {nonce + "c"}, "text": {"  "}},
	} {
		if w := r.do(req{method: "POST", path: "/lanes/act", form: f}); w.Code != http.StatusConflict {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if len(r.events()) != n {
		t.Fatal("a refused action inserted an event")
	}
	for name, f := range map[string]url.Values{
		"unknown kind": {"kind": {"cleanup"}, "lane": {"l1"}, "at_move": {at}, "nonce": {nonce}},
		"bad move":     {"kind": {ActRetry}, "lane": {"l1"}, "at_move": {"x"}, "nonce": {nonce}},
	} {
		if w := r.do(req{method: "POST", path: "/lanes/act", form: f}); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
}

func lastMove(t *testing.T, f *fixture, id string) int64 {
	t.Helper()
	at, err := store.LastMove(f.s.DB, id)
	if err != nil || at == 0 {
		t.Fatal(at, err)
	}
	return at
}

// A leader that doesn't check the dashboard's guards, an old one that
// wrote them for an earlier epoch, or none at all turns every lane button
// off with the dark banner, and the server refuses the action too.
func TestOldLeaderTurnsButtonsOff(t *testing.T) {
	for name, setup := range map[string]func(*actRig){
		"never wrote": func(*actRig) {},
		"older epoch": func(r *actRig) {
			if err := store.SetMeta(r.f.s.DB, store.DashGuardsMeta, "0:1"); err != nil {
				t.Fatal(err)
			}
		},
		"no leader": func(r *actRig) { r.f.exec(`DELETE FROM leader`) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newActRig(t, false)
			setup(r)
			r.asking("l1")
			page := r.decisions()
			if !strings.Contains(page, `data-act="off"`) || !strings.Contains(page, `<div class="banner off" id="guards">`) ||
				!strings.Contains(page, "Lane buttons are off.") {
				t.Fatalf("buttons on or no banner:\n%s", page)
			}
			at := strconv.FormatInt(lastMove(t, r.f, "l1"), 10)
			resp := r.act(url.Values{"lane": {"l1"}, "at_move": {at}}, ActCancel, nonce)
			if resp.StatusCode != http.StatusConflict || r.sends != 0 {
				t.Fatalf("cancel with buttons off: %d, %d sends", resp.StatusCode, r.sends)
			}
		})
	}
}

// The event page says what became of a dashboard event, quoting any reason,
// since a refusal can quote the question it refused an answer to.
func TestEventView(t *testing.T) {
	for _, c := range []struct {
		e      store.Event
		leader bool
		state  string
		lead   string
		quote  string
	}{
		{store.Event{ID: 7, Status: "pending"}, true, EvPending, "Sent as event 7. Waiting for the supervisor to apply it.", ""},
		{store.Event{ID: 7, Status: "claimed"}, true, EvPending, "Sent as event 7.", ""},
		{store.Event{ID: 7, Status: "pending"}, false, EvQueued, "Queued as event 7. No supervisor runs", ""},
		{store.Event{ID: 7, Status: "done", Result: "applied"}, true, EvApplied, "Done. The supervisor applied event 7.", ""},
		{store.Event{ID: 7, Status: "done", Result: "rejected: lane l1's question 3 is no longer open, and it now asks question 4"},
			false, EvRefused, "Not done. The supervisor refused event 7.",
			"lane l1's question 3 is no longer open, and it now asks question 4"},
		{store.Event{ID: 7, Status: "done", Result: "ignored: already paused"}, true, EvIgnored, "Event 7 changed nothing.",
			"already paused"},
		{store.Event{ID: 7, Status: "dead", LastError: hostile}, true, EvFailed, "Event 7 failed after its retries.", hostile},
	} {
		v := eventView(&c.e, c.leader)
		if v.State != c.state || !strings.HasPrefix(v.Text.Kernel, c.lead) || v.Text.Quote != c.quote ||
			v.Final() != (c.state != EvPending && c.state != EvQueued) {
			t.Errorf("%+v: %+v", c.e, v)
		}
	}
}

// Only the dashboard's own events show, and an unknown one is 404.
func TestEventPageOnlyDash(t *testing.T) {
	r := newActRig(t, true)
	r.decisions()
	id, _, err := store.InsertEvent(r.f.s.DB, now, store.NewEvent{Source: "captain", Type: "captain.pause",
		LaneID: "l1", DedupKey: "captain:x", Payload: supervisor.Command{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/events/" + strconv.FormatInt(id, 10), "/events/999", "/events/x"} {
		if w := r.do(req{method: "GET", path: p}); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

// Follow, unfollow and redrive each post the command, payload and dedup key
// the kernel expects: unfollow is follow with follow off, and a redrive
// names only its event, as redrive_lane sends it.
func TestLaneActionKinds(t *testing.T) {
	r := newActRig(t, true)
	pr := func(l *store.Lane) { l.PRURL = "https://github.com/o/r/pull/1" }
	r.f.lane(r.f.s.DB, "l1", string(lane.Done), pr)
	r.f.moved("l1", "verifying", "done", now-60)
	r.f.lane(r.f.s.DB, "l2", string(lane.Following), pr)
	r.f.moved("l2", "verifying", "following", now-60)
	r.f.lane(r.f.s.DB, "l3", string(lane.Verifying), nil)
	r.f.moved("l3", "running", "verifying", now-60)
	r.f.dead("l3", 0, "kernel.checked")
	dead := r.events()[0].ID
	r.decisions()
	at := func(id string) string { return strconv.FormatInt(lastMove(t, r.f, id), 10) }
	for _, c := range []struct {
		kind, lane, event  string
		typ, dedup, laneID string
		payload            string
	}{
		{kind: ActFollow, lane: "l1", typ: "captain.follow", dedup: "dash:follow:l1:" + nonce, laneID: "l1",
			payload: fmt.Sprintf(`{"follow":"on","at_move":%s}`, at("l1"))},
		{kind: ActUnfollow, lane: "l2", typ: "captain.follow", dedup: "dash:follow:l2:" + nonce, laneID: "l2",
			payload: fmt.Sprintf(`{"follow":"off","at_move":%s}`, at("l2"))},
		{kind: ActRedrive, lane: "l3", event: strconv.FormatInt(dead, 10), typ: "captain.redrive",
			dedup: "dash:redrive::" + nonce, payload: fmt.Sprintf(`{"event":%d}`, dead)},
	} {
		g := url.Values{"lane": {c.lane}, "at_move": {at(c.lane)}}
		if c.event != "" {
			g.Set("event", c.event)
		}
		if resp := r.act(g, c.kind, nonce); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("%s: %d", c.kind, resp.StatusCode)
		}
		e := r.events()[0]
		if e.Type != c.typ || e.DedupKey != c.dedup || e.LaneID != c.laneID || e.Source != supervisor.SourceDash ||
			string(e.Payload) != c.payload {
			t.Errorf("%s: event %s %s lane %q payload %s, want %s %s lane %q payload %s", c.kind, e.Type, e.DedupKey,
				e.LaneID, e.Payload, c.typ, c.dedup, c.laneID, c.payload)
		}
	}
}

// A pick names an option of the lane's own question. A question of
// another lane is refused and inserts nothing.
func TestLaneActionPickOtherLane(t *testing.T) {
	r := newActRig(t, true)
	r.asking("l1")
	r.asking("l2")
	r.decisions()
	q, err := store.Decisions(r.f.s.DB, "l1", true)
	if err != nil || len(q) != 1 {
		t.Fatal(q, err)
	}
	g := url.Values{"lane": {"l2"}, "at_move": {strconv.FormatInt(lastMove(t, r.f, "l2"), 10)},
		"decision": {strconv.FormatInt(q[0].ID, 10)}}
	w := r.do(req{method: "POST", path: "/lanes/act", form: withKind(g, ActAnswer, "pick", "1")})
	if w.Code != http.StatusConflict || w.Body.String() != fmt.Sprintf("Not sent: lane l2 has no question %d", q[0].ID) {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	if r.sends != 0 || len(r.events()) != 0 {
		t.Fatalf("%d sends, events %+v", r.sends, r.events())
	}
}

// A form over MaxActionBody is refused with the limit named, and inserts
// nothing.
func TestLaneActionTooLong(t *testing.T) {
	r := newActRig(t, true)
	r.f.lane(r.f.s.DB, "l1", string(lane.Running), nil)
	r.f.moved("l1", "queued", "running", now-60)
	r.decisions()
	g := url.Values{"lane": {"l1"}, "at_move": {strconv.FormatInt(lastMove(t, r.f, "l1"), 10)}}
	w := r.do(req{method: "POST", path: "/lanes/act",
		form: withKind(g, ActSteer, "text", strings.Repeat("x", MaxActionBody))})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "at most 16 KiB") {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	if r.sends != 0 || len(r.events()) != 0 {
		t.Fatalf("%d sends, events %+v", r.sends, r.events())
	}
}

func withKind(form url.Values, kind string, more ...string) url.Values {
	v := url.Values{"kind": {kind}, "nonce": {nonce}}
	for k, vs := range form {
		v[k] = vs
	}
	for i := 0; i+1 < len(more); i += 2 {
		v.Set(more[i], more[i+1])
	}
	return v
}

// A retry after a lost reply finds the event its first try made, even when
// a refusal would now stop a new action, such as the buttons going off.
func TestLaneActionRetryFindsEvent(t *testing.T) {
	r := newActRig(t, true)
	r.f.lane(r.f.s.DB, "l1", string(lane.Failed), nil)
	r.f.moved("l1", "running", "failed", now-60)
	r.decisions()
	g := url.Values{"lane": {"l1"}, "at_move": {strconv.FormatInt(lastMove(t, r.f, "l1"), 10)}}
	first := r.act(g, ActRetry, nonce)
	if first.StatusCode != http.StatusSeeOther {
		t.Fatalf("first try: %d", first.StatusCode)
	}
	r.f.exec(`DELETE FROM meta WHERE key = ?`, store.DashGuardsMeta)
	if page := r.decisions(); !strings.Contains(page, `data-act="off"`) {
		t.Fatal("buttons still on")
	}
	again := r.act(g, ActRetry, nonce)
	if again.StatusCode != http.StatusSeeOther || again.Header.Get("Location") != first.Header.Get("Location") {
		t.Fatalf("retry: %d to %q, want 303 to %q", again.StatusCode, again.Header.Get("Location"),
			first.Header.Get("Location"))
	}
	// A new action is still refused while the buttons are off.
	if resp := r.act(g, ActRetry, nonce+"x"); resp.StatusCode != http.StatusConflict {
		t.Fatalf("new action: %d", resp.StatusCode)
	}
	if es := r.events(); len(es) != 1 || r.sends != 1 {
		t.Fatalf("%d sends, events %+v", r.sends, es)
	}
}

// TestLaneActionRetryAfterReadFails: once a failed read drops the read
// handle, a retry still finds its event through the write handle, and when
// neither handle can say, the reply isn't a refusal, so the page keeps the
// nonce.
func TestLaneActionRetryAfterReadFails(t *testing.T) {
	r := newActRig(t, true)
	r.srv.cfg.Write = r.f.s.Tx
	r.f.lane(r.f.s.DB, "l1", string(lane.Failed), nil)
	r.f.moved("l1", "running", "failed", now-60)
	r.decisions()
	g := url.Values{"lane": {"l1"}, "at_move": {strconv.FormatInt(lastMove(t, r.f, "l1"), 10)}}
	first := r.act(g, ActRetry, nonce)
	if first.StatusCode != http.StatusSeeOther {
		t.Fatalf("first try: %d", first.StatusCode)
	}
	r.srv.readFailed(t.Context(), errors.New("disk on fire"))
	if ro, _ := r.srv.reader(); ro != nil {
		t.Fatal("read handle kept")
	}
	again := r.act(g, ActRetry, nonce)
	if again.StatusCode != http.StatusSeeOther || again.Header.Get("Location") != first.Header.Get("Location") {
		t.Fatalf("retry: %d to %q, want 303 to %q", again.StatusCode, again.Header.Get("Location"),
			first.Header.Get("Location"))
	}
	if resp := r.act(g, ActRetry, nonce+"x"); resp.StatusCode != http.StatusConflict {
		t.Fatalf("new action: %d", resp.StatusCode)
	}
	r.srv.cfg.Write = func(func(*sql.Tx) error) error { return errors.New("locked") }
	resp := r.act(g, ActRetry, nonce)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("unchecked retry: %d, want 500", resp.StatusCode)
	}
	if es := r.events(); len(es) != 1 || r.sends != 1 {
		t.Fatalf("%d sends, events %+v", r.sends, es)
	}
}
