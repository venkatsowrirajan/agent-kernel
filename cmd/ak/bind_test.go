package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// claudeSession is a Claude Code session's environment for its captain MCP
// server and hooks: session id, project dir and AK_WORKSPACE.
func claudeSession(d *demo, id, dir, workspace string) []string {
	return append(append([]string{}, d.env...), "CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID="+id, "CLAUDE_PROJECT_DIR="+dir,
		"AK_WORKSPACE="+workspace, "COPILOT_SESSION_CWD=", "COPILOT_AGENT_SESSION_ID=", "COPILOT_CLI=")
}

// boundName is the workspace captain_sessions says session id is bound to.
func boundName(t *testing.T, d *demo, id string) string {
	t.Helper()
	s, err := store.OpenReadOnly(supervisor.DBPath(d.home))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var name string
	err = s.DB.QueryRow(`SELECT COALESCE(w.name, '') FROM captain_sessions c LEFT JOIN workspaces w ON w.id = c.workspace_id
		WHERE c.harness_session_id = ?`, id).Scan(&name)
	if err != nil {
		t.Fatalf("session %s: %v", id, err)
	}
	return name
}

// banner is the SessionStart hook's banner for a captain session id in dir.
func banner(t *testing.T, d *demo, id, dir, workspace string) string {
	t.Helper()
	cmd := exec.Command(d.bin, "session-context")
	cmd.Env = claudeSession(d, "", dir, workspace)
	cmd.Stdin = strings.NewReader(fmt.Sprintf(`{"session_id":%q,"cwd":%q,"agent_type":"agent-kernel:captain","source":"startup"}`,
		id, dir))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("session-context: %v", err)
	}
	var m struct{ SystemMessage string }
	if err := json.Unmarshal(bytes.TrimSpace(out), &m); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return m.SystemMessage
}

// Two captain MCP servers asking for the same workspace on one ak.db: the
// second is refused, naming the first, until the first's process dies. A
// session dir under a workspace's dirs binds it, and the SessionStart banner
// names the workspace.
func TestMCPCaptainBindWorkspace(t *testing.T) {
	d := newDemo(t)
	src, git := filepath.Join(d.tmp, "src"), filepath.Join(d.tmp, "git")
	for _, dir := range []string{src, git} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	d.run(d.bin, "workspace", "add", "work", "-dirs", src)
	d.run(d.bin, "workspace", "add", "oss", "-dirs", git)

	if b := banner(t, d, "first", d.tmp, "work"); !strings.HasSuffix(b, " Workspace: work.") {
		t.Fatalf("banner before binding: %q", b)
	}
	first := startCaptainEnv(t, d, claudeSession(d, "first", d.tmp, "work"), "-no-autostart")
	if out, _ := first.tool("whoami", nil); !strings.Contains(out, "captain session: claude-code first") ||
		!strings.Contains(out, "serves workspace work (from AK_WORKSPACE)") {
		t.Fatalf("first whoami:\n%s", out)
	}
	if got := boundName(t, d, "first"); got != "work" {
		t.Fatalf("captain_sessions binds first to %q", got)
	}

	second := startCaptainEnv(t, d, claudeSession(d, "second", d.tmp, "work"), "-no-autostart")
	held := fmt.Sprintf("workspace work is bound to another live captain session: claude-code session first, pid %d, in %s",
		first.cmd.Process.Pid, d.tmp)
	if out, _ := second.tool("whoami", nil); !strings.Contains(out, "isn't bound") || !strings.Contains(out, held) {
		t.Fatalf("second whoami:\n%s", out)
	}
	if b := banner(t, d, "second", d.tmp, "work"); !strings.Contains(b, "Workspace: none, since work is held") {
		t.Fatalf("banner for a held workspace: %q", b)
	}
	if out, isErr := second.tool("bind_workspace", map[string]any{"name": "work"}); !isErr || !strings.Contains(out, held) {
		t.Fatalf("bind_workspace work: %v\n%s", isErr, out)
	}
	if boundName(t, d, "first") != "work" || boundName(t, d, "second") != "" {
		t.Fatal("a refused bind changed a binding")
	}

	// The first server dies: a third session binds work with no manual step.
	first.cmd.Process.Kill()
	first.cmd.Wait()
	third := startCaptainEnv(t, d, claudeSession(d, "third", d.tmp, "work"), "-no-autostart")
	if out, _ := third.tool("whoami", nil); !strings.Contains(out, "serves workspace work") {
		t.Fatalf("third whoami:\n%s", out)
	}
	if boundName(t, d, "third") != "work" || boundName(t, d, "first") != "" {
		t.Fatal("the dead session's binding wasn't released")
	}

	// A session dir under ~/git binds oss, and -workspace outranks it.
	dir := startCaptainEnv(t, d, claudeSession(d, "dir", filepath.Join(git, "app"), ""), "-no-autostart")
	if out, _ := dir.tool("whoami", nil); !strings.Contains(out, "serves workspace oss (from its directory "+git) {
		t.Fatalf("dir whoami:\n%s", out)
	}
	flag := startCaptainEnv(t, d, claudeSession(d, "flag", src, ""), "-no-autostart", "-workspace", "default")
	if out, _ := flag.tool("whoami", nil); !strings.Contains(out, "isn't bound to a workspace") {
		t.Fatalf("-workspace default whoami:\n%s", out)
	}
}
