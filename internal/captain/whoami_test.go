package captain

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/bearings"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func TestDetectCaptain(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want store.CaptainSession
	}{
		{"copilot", map[string]string{"COPILOT_AGENT_SESSION_ID": "0f1e-2d3c", "COPILOT_SESSION_CWD": "/home/u/proj"},
			store.CaptainSession{Harness: "copilot", SessionID: "0f1e-2d3c", Cwd: "/home/u/proj"}},
		{"claude code", map[string]string{"CLAUDECODE": "1", "CLAUDE_CODE_SESSION_ID": "8147d887",
			"CLAUDE_PROJECT_DIR": "/home/u/proj"},
			store.CaptainSession{Harness: "claude-code", SessionID: "8147d887", Cwd: "/home/u/proj"}},
		{"copilot bash tool shell", map[string]string{"COPILOT_CLI": "1", "COPILOT_AGENT_SESSION_ID": "0f1e-2d3c"},
			store.CaptainSession{Harness: "unknown", Cwd: "/wd"}},
		{"unsafe id", map[string]string{"COPILOT_AGENT_SESSION_ID": "x; rm -rf ~", "COPILOT_SESSION_CWD": "/a\n/b"},
			store.CaptainSession{Harness: "copilot", Cwd: "/wd"}},
		{"nested", map[string]string{"COPILOT_AGENT_SESSION_ID": "outer", "COPILOT_SESSION_CWD": "/o",
			"CLAUDE_CODE_SESSION_ID": "inner"},
			store.CaptainSession{Harness: "unknown", Cwd: "/wd"}},
		{"no harness", map[string]string{}, store.CaptainSession{Harness: "unknown", Cwd: "/wd"}},
	} {
		if got := DetectCaptain(func(k string) string { return tc.env[k] }, "/wd"); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestCaptainSessionRecordedAndShown(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := int64(1000)
	svc := &Service{S: s, Home: t.TempDir(), Clock: func() int64 { return now },
		Captain: &store.CaptainSession{Harness: "copilot", SessionID: "abc-123", Cwd: "/home/u/it's", PID: 7}}
	c := connect(t, svc)
	if cs, _ := store.LatestCaptainSession(s.DB); cs != nil {
		t.Fatalf("recorded before any tool call: %+v", cs)
	}
	c.ok("set_mode", map[string]any{"mode": "away", "instructions": "Answer lint questions."})
	if p, _ := store.GetPresence(s.DB, 0); p.Session != "copilot:abc-123" {
		t.Fatalf("away session %q, want the harness id", p.Session)
	}
	now = 1300
	c.ok("set_mode", map[string]any{"mode": "present"})
	cs, err := store.LatestCaptainSession(s.DB)
	if err != nil || cs == nil || cs.BoundAt != 1000 || cs.SeenAt != 1300 {
		t.Fatalf("captain session not touched per call: %+v %v", cs, err)
	}
	resume := `Resume it with: cd '/home/u/it'\''s' && copilot --resume abc-123`
	b, err := svc.Bearings("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if out := bearings.Format(b); !strings.Contains(out, "Captain session: copilot abc-123 in /home/u/it's, last seen 0s ago. "+resume) {
		t.Fatalf("bearings:\n%s", out)
	}
	if out, err := svc.CatchUpText("", true, ""); err != nil || !strings.Contains(out, resume) {
		t.Fatalf("catch-up: %v\n%s", err, out)
	}
	now = 1300 + touchEvery - 1
	c.ok("set_mode", nil)
	if cs, _ := store.LatestCaptainSession(s.DB); cs.SeenAt != 1300 {
		t.Fatalf("touched again within %ds: %+v", touchEvery, cs)
	}
}

func TestCaptainSessionWithoutID(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	svc := &Service{S: s, Home: t.TempDir(), Clock: func() int64 { return 100 },
		Captain: &store.CaptainSession{Harness: "unknown", Cwd: "/wd", PID: 7}}
	c := connect(t, svc)
	c.ok("set_mode", map[string]any{"mode": "away", "instructions": "Answer lint questions."})
	if p, _ := store.GetPresence(s.DB, 0); !strings.HasPrefix(p.Session, "mcp:") {
		t.Fatalf("away session %q, want the mcp fallback", p.Session)
	}
	b, err := svc.Bearings("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	out := bearings.Format(b)
	if !strings.Contains(out, "Captain session: unknown harness in /wd, last seen 0s ago. Its session id is unknown, so it can't be resumed by id.") ||
		strings.Contains(out, "--resume") || b.Captain.Resume != "" {
		t.Fatalf("bearings:\n%s", out)
	}
}
