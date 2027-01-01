package muse

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/session"
	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.ScrubGit()
	os.Exit(testenv.WithTmux(m))
}

func TestMuseHarness(t *testing.T) {
	a := &Adapter{}
	if a.Name() != "muse" || a.Binary() != "muse" {
		t.Errorf("Name %q Binary %q", a.Name(), a.Binary())
	}
	for out, want := range map[string]string{"Muse Code 0.1.0 (0.1.0-R708.1)\n": "0.1.0",
		"update available\nMuse Code 0.1.3 (0.1.3-R800.2)\n": "0.1.3", "": "", "Muse Code\n": ""} {
		if got := ParseVersion([]byte(out)); got != want {
			t.Errorf("ParseVersion(%q) = %q, want %q", out, got, want)
		}
	}
	if !a.Verified("0.1.0") || a.Verified("0.1.1") {
		t.Error("Verified should accept 0.1.0 only")
	}
	// Muse updates itself hourly, so a newer 0.1 patch runs with a warning.
	if v, ok := a.NewerPatch("0.1.7"); !ok || v != "0.1.0" {
		t.Errorf("NewerPatch(0.1.7) = %q %v", v, ok)
	}
	if _, ok := a.NewerPatch("0.2.0"); ok {
		t.Error("0.2.0 counted as a newer patch")
	}
	c := a.Caps()
	if c.HookLiveness || !c.CanResume || !c.CanInterrupt || !c.PickModel || !c.PickReasoningEffort ||
		c.NoBuiltinTools || c.LoadSkills || c.NeedsTrustPrep {
		t.Errorf("Caps = %+v", c)
	}
	if why := c.Refuses(adapter.LaunchSpec{Model: "m", ReasoningEffort: "high"}); why != "" {
		t.Errorf("refused a model and effort: %s", why)
	}
}

func TestLaunchScript(t *testing.T) {
	a := &Adapter{Bin: "/bin/muse"}
	s := adapter.LaunchSpec{LaneID: "l1", RunDir: "/r", Worktree: "/w", Model: "muse-spark", ReasoningEffort: "max"}
	b := binding{Config: "/c", Data: "/d"}
	fresh := a.launchScript(s, b)
	for _, want := range []string{
		"export XDG_CONFIG_HOME='/c' XDG_DATA_HOME='/d' MUSE_EXPERIMENTAL_FOREIGN_PERSONAL_CONTEXT_KILL=on\n",
		`exec '/bin/muse' --yolo --model 'muse-spark' --reasoning-effort 'ultra' "$(cat '/r/prompt.md')"` + "\n",
	} {
		if !strings.Contains(fresh, want) {
			t.Errorf("fresh script lacks %q:\n%s", want, fresh)
		}
	}
	if strings.Contains(fresh, "--no-session-log") {
		t.Error("the session log is muse's only liveness source")
	}
	b.Resume = "629b3bc1-5dd7-4a0d-a901-69701850922c"
	s.Model, s.ReasoningEffort = "", "high"
	resumed := a.launchScript(s, b)
	if want := "exec '/bin/muse' resume '629b3bc1-5dd7-4a0d-a901-69701850922c' --yolo --reasoning-effort 'high'\n"; !strings.Contains(resumed, want) {
		t.Errorf("resumed script lacks %q:\n%s", want, resumed)
	}
}

func TestLogin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("META_API_KEY", "")
	a := &Adapter{}
	if l := a.CheckLogin(); l.State != adapter.LoginMissing || !strings.Contains(l.Detail, "muse login") {
		t.Fatalf("no credential: %+v", l)
	}
	t.Setenv("META_API_KEY", "k")
	if l := a.CheckLogin(); l.State != adapter.LoginOK {
		t.Fatalf("key: %+v", l)
	}
	// A key the workers don't get doesn't count.
	if l := (&Adapter{Pass: []string{"HTTPS_PROXY"}}).CheckLogin(); l.State != adapter.LoginMissing {
		t.Fatalf("withheld key: %+v", l)
	}
	t.Setenv("META_API_KEY", "")
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	os.MkdirAll(filepath.Join(cfg, "muse"), 0o700)
	os.WriteFile(filepath.Join(cfg, "muse", "auth.json"), []byte("{}"), 0o600)
	if l := a.CheckLogin(); l.State != adapter.LoginOK || strings.Contains(l.Detail, "{}") {
		t.Fatalf("stored: %+v", l)
	}

	screen := "  Sign in at this page:\n    https://auth.meta.com/oauth/device/?code=DGXZ-NRPR\n  Waiting for approval…\n  Esc cancel\n"
	if why, ok := a.LoginScreen(screen); !ok || !strings.HasPrefix(why, "worker not logged in: ") {
		t.Fatalf("login screen: %q %v", why, ok)
	}
	if _, ok := a.LoginScreen("⟩ \n"); ok {
		t.Fatal("a composer read as a login screen")
	}
}

func TestInterrupt(t *testing.T) {
	var calls []string
	a := &Adapter{Backend: recBackend{&calls}}
	if err := a.Interrupt(adapter.Handle{SessionName: "s"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "keys:s:Escape,keys:s:C-u" {
		t.Fatalf("calls %q", calls)
	}
}

type recBackend struct{ calls *[]string }

func (b recBackend) Name() string                    { return "tmux" }
func (b recBackend) Start(session.Spec) (int, error) { return 0, nil }
func (b recBackend) Has(string) bool                 { return false }
func (b recBackend) List() ([]string, error)         { return nil, nil }
func (b recBackend) Send(string, string) error       { return nil }
func (b recBackend) Keys(n string, k ...string) error {
	*b.calls = append(*b.calls, "keys:"+n+":"+strings.Join(k, "+"))
	return nil
}
func (b recBackend) Capture(string, int) (string, error) { return "", nil }
func (b recBackend) Kill(string) error                   { return nil }
func (b recBackend) Attach(string) string                { return "" }

// fakeMuse records how it was started and writes a session log the way muse
// does. A fresh session logs its workspace, then runs the brief as a turn:
// open until the test creates idle in the run dir. muse resume <uuid>
// appends to that session's log and waits at the composer. Each line typed
// is another turn.
const fakeMuse = `#!/bin/bash
if [ "$1" = --version ]; then echo "Muse Code 0.1.0 (0.1.0-R708.1)"; exit 0; fi
for a in "$@"; do printf '%s\n' "$a"; done > "$AK_RUN_DIR/args"
pwd > "$AK_RUN_DIR/cwd"
echo "token=$AK_TOKEN lane=$AK_LANE bin=$AK_BIN kill=$MUSE_EXPERIMENTAL_FOREIGN_PERSONAL_CONTEXT_KILL key=${META_API_KEY-unset} claudecode=${CLAUDECODE-unset} data=$XDG_DATA_HOME" > "$AK_RUN_DIR/env"
if [ "$1" = resume ]; then
  log=$(echo "$XDG_DATA_HOME"/muse/sessions/*/*/*/"$2"/session.jsonl)
else
  id=$(printf '%08x-0000-4000-8000-%012x' $$ $RANDOM)
  d="$XDG_DATA_HOME/muse/sessions/$(date +%Y/%m/%d)/$id"
  mkdir -p "$d/subagent/child"
  log="$d/session.jsonl"
  printf '{"payload_type":"runtime.session.metadata","payload":{"kind":"metadata","record":{"workspace_root":"%s"}}}\n' "$PWD" > "$log"
  # A sub-agent's own run never closes; it must not count.
  printf '{"payload":{"kind":"run","run_id":"sub","event":{"kind":"started"}}}\n' > "$d/subagent/child/session.jsonl"
fi
n=0
turn() {
  n=$((n+1)); rid="run-$$-$n"
  rm -f "$AK_RUN_DIR/idle"
  printf '{"payload":{"kind":"run","run_id":"%s","event":{"kind":"started","prompt":"x"}}}\n' "$rid" >> "$log"
  until [ -e "$AK_RUN_DIR/idle" ]; do sleep 0.05; done
  printf '{"payload_type":"tool_batch.effect.started","payload":{"kind":"effect","event":{"kind":"started"},"record":{"kind":"terminal"}}}\n' >> "$log"
  printf '{"payload":{"kind":"run","run_id":"%s","event":{"kind":"terminal","terminal":"completed"}}}\n' "$rid" >> "$log"
}
[ "$1" = resume ] || turn
printf '\033[2J\033[H⟩ \n'
while read -r line; do
  printf '%s\n' "$line" >> "$AK_RUN_DIR/sent"
  turn
done
`

type fakeEnv struct {
	a    *Adapter
	wt   string
	data string
	lane string // the lane's dir, which holds its run dirs
}

func newFake(t *testing.T) *fakeEnv {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	wt := filepath.Join(tmp, "wt")
	os.MkdirAll(wt, 0o700)
	t.Setenv("HOME", filepath.Join(tmp, "home"))
	t.Setenv("XDG_CONFIG_HOME", "")
	data := filepath.Join(tmp, "data")
	t.Setenv("XDG_DATA_HOME", data)
	bin := filepath.Join(tmp, "muse")
	os.WriteFile(bin, []byte(fakeMuse), 0o755)
	tm := session.Tmux{Socket: fmt.Sprintf("ak-muse-test-%d-%s", os.Getpid(), t.Name())}
	testenv.CleanupTmux(t, tm.Socket)
	return &fakeEnv{a: &Adapter{Backend: tm, Bin: bin, ReadyWait: 10 * time.Second}, wt: wt, data: data,
		lane: filepath.Join(tmp, "runs", "l1")}
}

func (f *fakeEnv) spec(t *testing.T, inc int) adapter.LaunchSpec {
	return adapter.LaunchSpec{LaneID: "l1", Incarnation: inc, Token: fmt.Sprintf("tok'%d-%s", os.Getpid(), t.Name()), Worktree: f.wt,
		RunDir: filepath.Join(f.lane, fmt.Sprint(inc)), SessionName: fmt.Sprintf("ak-l1-%d", inc),
		Prompt: "Do it.\nIt's \"quoted\" $(not run)", HarnessSessionID: "kernel-sid", AKBin: "/x/ak", AKHome: "/x/home"}
}

// waitLog polls LogState until it reports want.
func (f *fakeEnv) waitLog(t *testing.T, runDir, want string) string {
	t.Helper()
	for i := 0; i < 200; i++ {
		if state, mark := f.a.LogState(adapter.Handle{}, runDir); state == want {
			return mark
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("log never showed %q", want)
	return ""
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(dir, name))
	return string(b)
}

// A fresh run starts muse with the brief on its command line and the kill
// switch set, and its turns show in LogState. A relaunch resumes the muse
// session the first run was bound to and types it a pointer to the brief.
func TestLaunchAndResumeWithTmux(t *testing.T) {
	f := newFake(t)
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("META_API_KEY", "secret 'k'")
	if v, err := f.a.Version(); err != nil || v != "0.1.0" {
		t.Fatalf("version %q %v", v, err)
	}
	spec := f.spec(t, 1)
	spec.Model, spec.ReasoningEffort = "muse-spark", "xhigh"
	if err := f.a.Prepare(spec); err != nil {
		t.Fatal(err)
	}
	if state, _ := f.a.LogState(adapter.Handle{}, spec.RunDir); state != "" {
		t.Fatalf("state %q before launch", state)
	}
	h, err := f.a.Launch(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.a.Exit(h, 3*time.Second) })
	run := spec.RunDir
	busy := f.waitLog(t, run, adapter.HookBusy)
	if got, want := read(t, run, "args"), "--yolo\n--model\nmuse-spark\n--reasoning-effort\nxhigh\n"+spec.Prompt+"\n"; got != want {
		t.Fatalf("args:\n%s\nwant:\n%s", got, want)
	}
	if got, want := read(t, run, "env"), "token="+spec.Token+" lane=l1 bin=/x/ak kill=on key=secret 'k' claudecode=unset data="+f.data+"\n"; got != want {
		t.Fatalf("env %q, want %q", got, want)
	}
	if got := strings.TrimSpace(read(t, run, "cwd")); got != f.wt {
		t.Fatalf("cwd %q", got)
	}
	if strings.Contains(read(t, run, "launch.sh"), "secret") {
		t.Fatal("launch.sh holds the key")
	}
	os.WriteFile(filepath.Join(run, "idle"), nil, 0o600)
	if idle := f.waitLog(t, run, adapter.HookIdle); idle == busy {
		t.Fatal("the mark did not move as the log grew")
	}
	b, _ := readBinding(run)
	sid := filepath.Base(filepath.Dir(b.Log))
	if !uuidRE.MatchString(sid) || b.Session != "kernel-sid" {
		t.Fatalf("binding %+v", b)
	}
	if err := f.a.Send(h, "a nudge"); err != nil {
		t.Fatal(err)
	}
	f.waitLog(t, run, adapter.HookBusy)
	if err := f.a.Exit(h, 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if proc.Alive(h.PID, h.PIDStart) {
		t.Fatal("still alive after Exit")
	}

	spec2 := f.spec(t, 2)
	spec2.Resume = true
	if err := f.a.Prepare(spec2); err != nil {
		t.Fatal(err)
	}
	// The kill left run 1's second turn open, which must not read as busy.
	if state, _ := f.a.LogState(adapter.Handle{}, spec2.RunDir); state != "" {
		t.Fatalf("resumed run reads %q before it starts", state)
	}
	h2, err := f.a.Launch(spec2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.a.Exit(h2, 3*time.Second) })
	if got := read(t, spec2.RunDir, "args"); got != "resume\n"+sid+"\n--yolo\n" {
		t.Fatalf("resume args %q", got)
	}
	// The typed brief is the resumed session's first turn.
	f.waitLog(t, spec2.RunDir, adapter.HookBusy)
	for i := 0; i < 100 && read(t, spec2.RunDir, "sent") == ""; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if got := read(t, spec2.RunDir, "sent"); !strings.Contains(got, filepath.Join(spec2.RunDir, "prompt.md")) {
		t.Fatalf("sent %q", got)
	}
	if b2, _ := readBinding(spec2.RunDir); b2.Log != b.Log {
		t.Fatalf("resumed run bound %q, want %q", b2.Log, b.Log)
	}
}

// A resume with no earlier bound log starts a fresh session from the brief.
func TestResumeWithoutLogStartsFresh(t *testing.T) {
	f := newFake(t)
	spec := f.spec(t, 2)
	spec.Resume = true
	if err := f.a.Prepare(spec); err != nil {
		t.Fatal(err)
	}
	if s := read(t, spec.RunDir, "launch.sh"); strings.Contains(s, " resume ") || !strings.Contains(s, "prompt.md") {
		t.Fatalf("script:\n%s", s)
	}
}
