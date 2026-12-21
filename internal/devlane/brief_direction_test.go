package devlane

import (
	"strings"
	"testing"

	"github.com/venkata91/agent-kernel/internal/store"
)

// Messages and answers interleave by when the captain gave them, long texts
// are cut, and the oldest items go first when the whole is over its limit.
func TestDirection(t *testing.T) {
	t.Parallel()
	if d := Direction(nil, nil, 1000); d != "" {
		t.Fatalf("no direction: %q", d)
	}
	ms := []store.Message{{Seq: 1, Text: "first", CreatedAt: 10}, {Seq: 2, Text: strings.Repeat("x", 9000), CreatedAt: 30}}
	ds := []store.Decision{{Question: "which?", Answer: "this one", AnsweredAt: 20},
		{Question: "judged?", Answer: "yes", AnsweredAt: 40, VerdictID: 7}}
	d := Direction(ds, ms, 100000)
	first, which, long, judged := strings.Index(d, "message 1:\nfirst"), strings.Index(d, "which?\nThe captain answered:\nthis one"),
		strings.Index(d, "message 2:"), strings.Index(d, "The kernel's judge answered, with the worker's own option:\nyes")
	if !(first >= 0 && first < which && which < long && long < judged) || strings.Contains(d, strings.Repeat("x", MaxDirectionItem+1)) {
		t.Fatalf("direction:\n%s", d)
	}
	d = Direction(ds, ms, 200)
	if !strings.HasPrefix(d, "(3 earlier items not shown)\n\n") || !strings.HasSuffix(d, "yes") {
		t.Fatalf("cut direction:\n%s", d)
	}
}
