package dash

import (
	"fmt"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// outboxDriver finds an Outbox effect's card, its action form and buttons.
const outboxDriver = `
function card(id) { return document.getElementById("effect-" + id); }
function oform(id) { return card(id).querySelector("form.acts"); }
function obtn(id, kind) { return oform(id).querySelector('button[data-kind="' + kind + '"]'); }
function omsg(id) { return oform(id).querySelector(".actmsg").textContent.trim(); }
`

// outboxRig is a real ak.db with lane l3 following its PR, a thread reply
// stuck at intent behind its dead event, and a finished push.
func outboxRig(t *testing.T) (r *actRig, stuck, done, dead int64) {
	t.Helper()
	r = newActRig(t, true)
	db := r.f.s.DB
	r.f.lane(db, "l3", string(lane.Following), nil)
	r.f.dead("l3", 0, "kernel.thread_reply")
	if err := db.QueryRow(`SELECT id FROM events WHERE status = 'dead'`).Scan(&dead); err != nil {
		t.Fatal(err)
	}
	e, err := store.EnsureEffect(db, now-100, "l3", "thread_reply", "dead:l3:kernel.thread_reply")
	if err != nil {
		t.Fatal(err)
	}
	p, err := store.EnsureEffect(db, now-200, "l3", "push", "push:l3")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishEffect(db, now-150, p.ID, "done", "abc1234", ""); err != nil {
		t.Fatal(err)
	}
	return r, e.ID, p.ID, dead
}

// TestOutboxInBrowser runs the Admin outbox in headless Chrome, one subtest
// per behaviour below.
func TestOutboxInBrowser(t *testing.T) {
	chrome(t)
	t.Run("finished fold", outboxFinishedFold)
	t.Run("nothing sends without a click", outboxNoSendUnasked)
	t.Run("send again", outboxSendAgain)
	t.Run("mark as sent", outboxMarkSent)
}

// A finished effect starts hidden under Show finished, which counts it,
// and a click shows it. The stuck reply shows, its two actions on.
func outboxFinishedFold(t *testing.T) {
	r, stuck, done, _ := outboxRig(t)
	res := r.visit(t, visit{path: "/admin", drive: outboxDriver + fmt.Sprintf(`
await until(function () { return !obtn(%[1]d, "redrive").disabled; }, 5000);
var fold = document.getElementById("outbox-done"), before = card(%[2]d).checkVisibility();
fold.querySelector("summary").click();
done({ label: fold.querySelector("summary").textContent, before: before, after: card(%[2]d).checkVisibility(),
  stuck: card(%[1]d).checkVisibility(), acts: Array.prototype.map.call(oform(%[1]d).querySelectorAll("button"),
    function (b) { return b.textContent + (b.disabled ? " off" : ""); }), forms: document.querySelectorAll("#outbox form.acts").length });
`, stuck, done)})
	if res["label"] != "Show finished · 1" || res["before"] != false || res["after"] != true || res["stuck"] != true {
		t.Errorf("the finished fold: %v", res)
	}
	if fmt.Sprint(res["acts"]) != "[Send again Mark as sent]" || res["forms"] != 1.0 {
		t.Errorf("the stuck reply offers %v in %v forms, want Send again and Mark as sent in 1", res["acts"], res["forms"])
	}
}

// Opening the page, refetching it and opening the card sends nothing: an
// effect whose outcome is unknown waits for your click.
func outboxNoSendUnasked(t *testing.T) {
	r, stuck, _, _ := outboxRig(t)
	r.visit(t, visit{path: "/admin", drive: outboxDriver + fmt.Sprintf(`
await until(function () { return !obtn(%[1]d, "redrive").disabled; }, 5000);
card(%[1]d).querySelector("details").open = true;
await step("bump"); await wait(1500);
done({});
`, stuck)})
	if es := r.events(); r.sends != 0 || len(es) != 1 || es[0].Status != "dead" {
		t.Fatalf("%d sends, events %+v; want none sent and the dead event left alone", r.sends, es)
	}
}

// Send again redrives the effect's dead event, once, and nothing else.
func outboxSendAgain(t *testing.T) {
	r, stuck, _, dead := outboxRig(t)
	res := r.visit(t, visit{path: "/admin", drive: outboxDriver + fmt.Sprintf(`
await until(function () { return !obtn(%[1]d, "redrive").disabled; }, 5000);
obtn(%[1]d, "redrive").click();
await until(function () { return /Queued as event/.test(omsg(%[1]d)); }, 3000);
done({ said: omsg(%[1]d), off: obtn(%[1]d, "mark_sent").disabled });
`, stuck)})
	es := r.events()
	if r.sends != 1 || len(es) != 2 || es[0].Type != "captain.redrive" || es[0].Source != "dash" ||
		!strings.Contains(string(es[0].Payload), fmt.Sprintf(`"event":%d`, dead)) || es[0].LaneID != "" {
		t.Fatalf("events %+v", es)
	}
	if res["off"] != true {
		t.Error("Mark as sent stays on while Send again is pending")
	}
}

// Mark as sent sends the kernel's mark_sent with the effect and its dead
// event, and no redrive.
func outboxMarkSent(t *testing.T) {
	r, stuck, _, dead := outboxRig(t)
	r.visit(t, visit{path: "/admin", drive: outboxDriver + fmt.Sprintf(`
await until(function () { return !obtn(%[1]d, "mark_sent").disabled; }, 5000);
obtn(%[1]d, "mark_sent").click();
await until(function () { return /Queued as event/.test(omsg(%[1]d)); }, 3000);
done({});
`, stuck)})
	es := r.events()
	want := fmt.Sprintf(`"event":%d,"effect":%d`, dead, stuck)
	if r.sends != 1 || len(es) != 2 || es[0].Type != "captain.mark_sent" || !strings.Contains(string(es[0].Payload), want) {
		t.Fatalf("events %+v, want a mark_sent carrying %s", es, want)
	}
}
