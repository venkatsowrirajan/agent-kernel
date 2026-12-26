package claude

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/term"
	"github.com/venkatsowrirajan/agent-kernel/internal/session"
)

// dialogScreen is a linked worktree's trust dialog as 2.1.358 draws it.
func dialogScreen(dir string) string {
	return dialog("Trust this repository?", " Opened from "+dir+"\n", "Yes, I trust this repository")
}

func dialog(title, opened, yes string) string {
	return "\n" + strings.Repeat("─", 80) + "\n " + title + "\n\n /home/coder/git/agent-kernel\n" + opened +
		"\n Files here can run code without asking. Learn more\n\n ❯ No, exit\n   " + yes +
		"\n\n enter to confirm · esc to cancel"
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
	// Yes already picked, as the screen reads between the two keys.
	picked := strings.Replace(strings.Replace(dialogScreen("/w/l1"), "❯ No", "  No", 1), "   Yes", " ❯ Yes", 1)
	if dir, ok := a.TrustDialog(picked); !ok || dir != "/w/l1" {
		t.Fatalf("Yes selected: %q %v", dir, ok)
	}
	if dir, ok := a.TrustDialog("Opened from /w/l1\n❯ "); ok || dir != "" {
		t.Fatal("matched a screen without the dialog")
	}
	opened := " Opened from /w/l1\n"
	// Trust dialogs the kernel sees but doesn't answer: each names "".
	for name, screen := range map[string]string{
		"two paths": dialogScreen("/w/l1") + "\n Opened from /w/l2",
		"home folder": dialog("Trust this repository and your home folder?", opened,
			"Yes, I trust this repository and my home folder"),
		"home folder title": dialog("Trust this repository and your home folder?", opened,
			"Yes, I trust this repository"),
		"home folder yes": dialog("Trust this repository?", opened, "Yes, I trust this repository and my home folder"),
		"every worktree":  dialog("Trust every worktree listed?", opened, "Yes, I trust every worktree listed"),
		"plain folder":    dialog("Trust this folder?", "", "Yes, I trust this folder"),
		"title only":      dialog("Trust this repository?", opened, "Yes"),
		"yes only":        dialog("Trust it?", opened, "Yes, I trust this repository"),
		"opened mid-line": dialog("Trust this repository?", " Files Opened from /w/l1\n",
			"Yes, I trust this repository"),
		"no opened line": dialog("Trust this repository?", "", "Yes, I trust this repository"),
	} {
		if dir, ok := a.TrustDialog(screen); !ok || dir != "" {
			t.Errorf("%s: %q %v", name, dir, ok)
		}
	}
}

// Another Claude Code saves its copy of the store over the entry Prepare
// confirmed, so the dialog shows. Retrust records the run's own worktree
// again, never the primary checkout the dialog lists above it, and sends no
// key.
func TestRetrust(t *testing.T) {
	repo, wt := scratch(t)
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

	for _, dir := range []string{repo, filepath.Join(wt, "sub"), wt + "x", ""} {
		if err := a.Retrust(h, dir); err == nil || trusted(store, wt) || trusted(store, dir) {
			t.Fatalf("retrusted for a dialog naming %q: %v", dir, err)
		}
	}
	if err := a.Retrust(adapter.Handle{SessionName: "ak-other-1"}, wt); err == nil || trusted(store, wt) {
		t.Fatalf("retrusted a session it did not prepare: %v", err)
	}

	b.screen = dialog("Trust this repository?", " Opened from "+wt+"\n", "Yes, I trust this repository")
	b.screen = strings.Replace(b.screen, "/home/coder/git/agent-kernel", repo, 1)
	a.Backend = b
	dir, ok := a.TrustDialog(a.Capture(h))
	if !ok || dir != wt {
		t.Fatalf("dialog names %q %v", dir, ok)
	}
	if err := a.Retrust(h, dir); err != nil {
		t.Fatal(err)
	}
	if !trusted(store, wt) || trusted(store, repo) {
		t.Fatalf("worktree trusted %v, primary checkout trusted %v", trusted(store, wt), trusted(store, repo))
	}
	if got, _ := os.ReadFile(store); !strings.Contains(string(got), `"/elsewhere"`) {
		t.Fatal("the writer's other entries were lost")
	}

	// Once the run ends, even through a failed Exit, its session is no
	// longer retrusted.
	a.Backend = killBackend{recBackend: b.recBackend, killErr: errors.New("stuck"), stuck: true}
	a.Exit(adapter.Handle{SessionName: spec.SessionName}, 0)
	os.WriteFile(store, []byte(storeFixture), 0o600)
	if err := a.Retrust(h, wt); err == nil || trusted(store, wt) {
		t.Fatalf("retrusted after exit: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("sent keys %v", keys)
	}
}

// A judge's work dir is trusted before launch but never retrusted: its
// dialog is "Trust this folder?", which TrustDialog doesn't recognise.
func TestRetrustJudge(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	a := &Adapter{Bin: "/bin/true"}
	spec := judgeSpec(t)
	spec.SessionName = "ak-j-1"
	if err := a.Prepare(spec); err != nil {
		t.Fatal(err)
	}
	if err := a.Retrust(adapter.Handle{SessionName: spec.SessionName}, spec.Worktree); err == nil {
		t.Fatal("retrusted a judge's work dir")
	}
}

// Entries Exit never cleared age out at the next Prepare.
func TestPreparedAgesOut(t *testing.T) {
	a := &Adapter{}
	now := time.Now()
	a.setPrepared("old", &prepared{at: now.Add(-2 * preparedFor)})
	a.setPrepared("new", &prepared{at: now})
	if _, ok := a.trusts["old"]; ok || len(a.trusts) != 1 {
		t.Fatalf("trusts %v", a.trusts)
	}
}

// startBackend fails Start, or with dead set, takes the environment and
// returns a pid that has already exited.
type startBackend struct {
	recBackend
	dead bool
	t    *testing.T
}

func (b startBackend) Start(s session.Spec) (int, error) {
	if !b.dead {
		return 0, errors.New("no session")
	}
	f, err := os.OpenFile(filepath.Join(filepath.Dir(s.Argv[1]), term.EnvPipe), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, err
	}
	b.t.Cleanup(func() { f.Close() })
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		return 0, err
	}
	return cmd.Process.Pid, nil
}

// A launch that fails after Prepare forgets what Prepare trusted.
func TestLaunchFailureForgetsTrust(t *testing.T) {
	_, wt := scratch(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	for _, dead := range []bool{false, true} {
		var calls []string
		a := &Adapter{Bin: "/bin/true", Backend: startBackend{recBackend{"hc", &calls}, dead, t}, EnvTimeout: time.Second}
		spec := adapter.LaunchSpec{LaneID: "l1", Incarnation: 1, Worktree: wt, RunDir: filepath.Join(t.TempDir(), "run"),
			SessionName: "ak-l1-1", Prompt: "Do it.", HarnessSessionID: "s"}
		if err := a.Prepare(spec); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Launch(spec); err == nil {
			t.Fatalf("dead=%v: launched", dead)
		}
		if err := a.Retrust(adapter.Handle{SessionName: spec.SessionName}, wt); err == nil {
			t.Fatalf("dead=%v: retrusted after a failed launch", dead)
		}
	}
}
