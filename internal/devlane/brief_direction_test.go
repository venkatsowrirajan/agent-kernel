package devlane

import (
	"strings"
	"testing"

	"github.com/venkata91/agent-kernel/internal/store"
)

// Messages and answers interleave in the order the captain gave them, long
// texts are cut, and the oldest items go first when the whole is too long.
func TestDirection(t *testing.T) {
	t.Parallel()
	if d := Direction(nil, nil, FitsIn(1000)); d != "" {
		t.Fatalf("no direction: %q", d)
	}
	ms := []store.Message{{Seq: 1, Text: "first", CreatedAt: 10}, {Seq: 2, Text: strings.Repeat("x", 9000), CreatedAt: 30}}
	ds := []store.Decision{{Question: "which?", Answer: "this one", AnsweredAt: 20, AfterMessage: 1},
		{Question: "judged?", Answer: "yes", AnsweredAt: 40, VerdictID: 7, AfterMessage: 2}}
	d := Direction(ds, ms, FitsIn(100000))
	first, which, long, judged := strings.Index(d, "message 1:\nfirst"), strings.Index(d, "which?\nThe captain answered:\nthis one"),
		strings.Index(d, "message 2:"), strings.Index(d, "The kernel's judge answered, with the worker's own option:\nyes")
	if !(first >= 0 && first < which && which < long && long < judged) || strings.Contains(d, strings.Repeat("x", MaxDirectionItem+1)) {
		t.Fatalf("direction:\n%s", d)
	}
	d = Direction(ds, ms, FitsIn(200))
	if !strings.HasPrefix(d, "(3 earlier items not shown)\n\n") || !strings.HasSuffix(d, "yes") {
		t.Fatalf("cut direction:\n%s", d)
	}
}

// An answer and a later message in the same second keep their order, by the
// message the answer came after, not the clock. An answer recorded before
// that was kept falls back to the clock.
func TestDirectionSameSecond(t *testing.T) {
	t.Parallel()
	ms := []store.Message{{Seq: 1, Text: "keep the table", CreatedAt: 10}, {Seq: 2, Text: "drop the table", CreatedAt: 10}}
	ds := []store.Decision{{Question: "table?", Answer: "keep it", AnsweredAt: 10, AfterMessage: 1}}
	d := Direction(ds, ms, FitsIn(100000))
	if !(strings.Index(d, "keep the table") < strings.Index(d, "keep it") && strings.Index(d, "keep it") < strings.Index(d, "drop the table")) {
		t.Fatalf("direction:\n%s", d)
	}
	ds[0].AfterMessage, ds[0].AnsweredAt = -1, 5
	d = Direction(ds, ms, FitsIn(100000))
	if !(strings.Index(d, "keep it") < strings.Index(d, "keep the table")) {
		t.Fatalf("legacy direction:\n%s", d)
	}
}

// A newest item too long on its own is cut to fit, the question before the
// answer, so the answer survives.
func TestDirectionCutsQuestionFirst(t *testing.T) {
	t.Parallel()
	ds := []store.Decision{{Question: strings.Repeat("q", 4000), Answer: strings.Repeat("a", 3990) + " the end", AfterMessage: 0}}
	d := Direction(ds, nil, FitsIn(5000))
	if len(d) > 5000 || !strings.HasSuffix(d, " the end") {
		t.Fatalf("direction of %d bytes:\n%s", len(d), d)
	}
}
