package claude

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
)

// dialogScreen is the trust dialog as 2.1.351 drew it in a lost launch.
func dialogScreen(dir string) string {
	return "\n" + strings.Repeat("─", 80) + "\n Trust this repository?\n\n /home/coder/git/agent-kernel\n" +
		" Opened from " + dir + "\n\n Files here can run code without asking. Learn more\n\n" +
		" ❯ No, exit\n   Yes, I trust this repository\n\n enter to confirm · esc to cancel"
}

// keyBackend shows screen and records the keys sent.
type keyBackend struct {
	recBackend
	screen string
	keys   *[]string
}

func (b keyBackend) Capture(string, int) (string, error) { return b.screen, nil }
func (b keyBackend) Keys(_ string, keys ...string) error {
	*b.keys = append(*b.keys, keys...)
	return nil
}

func TestTrustDialog(t *testing.T) {
	a := &Adapter{}
	if dir, ok := a.TrustDialog(dialogScreen("/w/l1")); !ok || dir != "/w/l1" {
		t.Fatalf("dialog: %q %v", dir, ok)
	}
	if _, ok := a.TrustDialog("Opened from /w/l1\n❯ "); ok {
		t.Fatal("matched a screen without the dialog")
	}
	two := dialogScreen("/w/l1") + "\n Opened from /w/l2"
	if dir, ok := a.TrustDialog(two); !ok || dir != "" {
		t.Fatalf("two paths: %q %v", dir, ok)
	}
}

// Another Claude Code saves its copy of the store over the entry Prepare
// confirmed, so the dialog shows. AnswerTrust records trust again and picks
// "Yes", but only for the run's own worktree.
func TestAnswerTrust(t *testing.T) {
	trustKeyGap = 0
	_, wt := scratch(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	store := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".claude.json")
	var keys, calls []string
	b := keyBackend{recBackend: recBackend{"hc", &calls}, keys: &keys}
	a := &Adapter{Bin: "/bin/true", Backend: b}
	spec := adapter.LaunchSpec{LaneID: "l1", Incarnation: 1, Worktree: wt, RunDir: filepath.Join(t.TempDir(), "run"),
		SessionName: "ak-l1-1", Prompt: "Do it.", HarnessSessionID: "s"}
	if err := a.Prepare(spec); err != nil {
		t.Fatal(err)
	}
	if !trusted(store, wt) {
		t.Fatal("Prepare did not trust the worktree")
	}
	// The concurrent writer.
	os.WriteFile(store, []byte(storeFixture), 0o600)
	h := adapter.Handle{SessionName: spec.SessionName}

	repo := filepath.Dir(wt)
	for _, dir := range []string{repo, filepath.Join(wt, "sub"), wt + "x", ""} {
		if err := a.AnswerTrust(h, dir); err == nil || len(keys) != 0 || trusted(store, wt) {
			t.Fatalf("answered a dialog for %q: %v, keys %v", dir, err, keys)
		}
	}
	if err := a.AnswerTrust(adapter.Handle{SessionName: "ak-other-1"}, wt); err == nil || len(keys) != 0 {
		t.Fatalf("answered for a session it did not prepare: %v", err)
	}

	b.screen = dialogScreen(wt)
	a.Backend = b
	dir, ok := a.TrustDialog(a.Capture(h))
	if !ok {
		t.Fatal("no dialog")
	}
	if err := a.AnswerTrust(h, dir); err != nil {
		t.Fatal(err)
	}
	if !trusted(store, wt) || !slices.Equal(keys, []string{"Down", "Enter"}) {
		t.Fatalf("trusted %v, keys %v", trusted(store, wt), keys)
	}
	if got, _ := os.ReadFile(store); !strings.Contains(string(got), `"/elsewhere"`) {
		t.Fatal("the writer's other entries were lost")
	}

	// Once the run ends, its session is no longer answered for.
	if err := a.Exit(adapter.Handle{SessionName: spec.SessionName, PID: 1 << 30, PIDStart: "x"}, 0); err != nil {
		t.Fatal(err)
	}
	keys = keys[:0]
	if err := a.AnswerTrust(h, wt); err == nil || len(keys) != 0 {
		t.Fatalf("answered after exit: %v", err)
	}
}
