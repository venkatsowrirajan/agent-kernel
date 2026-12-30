package captain

import (
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// A note the notify command failed to send shows in needs_attention and in
// catch_up with what it was about, its last error and the step to tell the
// user in chat.
func TestNotifyFailedItem(t *testing.T) {
	home, _, s := kernel(t)
	svc := &Service{S: s, Home: home}
	c := connect(t, svc)
	_, _, err := store.EnqueueNote(s.DB, svc.now(), store.OutboxRow{Key: "question:l1:1", AttentionID: 7,
		LaneID: "l1", Kind: supervisor.AttnQuestion, Body: `{"kind":"question","title":"Fix the parser","text":"which?"}`,
		State: store.NotePending})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE outbox SET state = 'failed', attempts = 6, last_error = 'exit status 3'`); err != nil {
		t.Fatal(err)
	}
	lead := `failed 6 time(s) to send note 1, the question item 7 ("Fix the parser")`
	next := "tell the user in chat what the note said"
	c.ok("needs_attention", nil, "notify: ", lead, "exit status 3", next)
	out, err := svc.CatchUpText("", true, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{lead, "exit status 3", next} {
		if !strings.Contains(out, want) {
			t.Errorf("catch_up lacks %q:\n%s", want, out)
		}
	}
}
