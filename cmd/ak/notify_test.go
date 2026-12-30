package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// ak notify resend ID queues a resend_note command for the note, and a
// malformed call prints the usage.
func TestNotifyResendCLI(t *testing.T) {
	home := t.TempDir()
	s, err := store.Open(supervisor.DBPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	env := []string{"AK_HOME=" + home}
	if _, stderr, code := ak(t, env, "", "notify", "resend", "7"); code != 0 ||
		!strings.Contains(stderr, "waits for `ak supervise`") {
		t.Fatalf("resend: code %d %s", code, stderr)
	}
	evs, err := store.ListEvents(s.DB, "", "", 5)
	if err != nil || len(evs) != 1 || evs[0].Type != "captain."+supervisor.CmdResendNote {
		t.Fatalf("events %+v, %v", evs, err)
	}
	var c supervisor.Command
	if err := json.Unmarshal(evs[0].Payload, &c); err != nil || c.Note != 7 {
		t.Fatalf("payload %s, %v", evs[0].Payload, err)
	}
	for _, args := range [][]string{{"notify"}, {"notify", "resend"}, {"notify", "resend", "x"}, {"notify", "send", "1"}} {
		if _, stderr, code := ak(t, env, "", args...); code == 0 || !strings.Contains(stderr, "usage: ak notify resend") {
			t.Fatalf("%v: code %d %s", args, code, stderr)
		}
	}
	if out, _, _ := ak(t, env, "", "help"); !strings.Contains(out, "notify resend NOTE") {
		t.Fatalf("help:\n%s", out)
	}
}
