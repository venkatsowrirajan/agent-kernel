package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// Shared harness for the process-level chaos and load tests: many lanes on
// the real binary over tmux with demo/fake-claude and demo/fake-gh, and the
// invariants every run must end with. AK_SOAK=1 runs the long variants;
// scripts/soak runs them under -race.

func soak() bool { return os.Getenv("AK_SOAK") == "1" }

// knob reads a positive int from env, else def (soak when AK_SOAK=1).
func knob(t *testing.T, name string, def, soakDef int) int {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		if soak() {
			return soakDef
		}
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		t.Fatalf("%s: want a positive whole number, got %q", name, v)
	}
	return n
}

// seed reads name, or picks one and says how to replay it if the test fails.
func seed(t *testing.T, name string) *rand.Rand {
	t.Helper()
	s, err := strconv.ParseUint(os.Getenv(name), 10, 64)
	if err != nil {
		s = uint64(time.Now().UnixNano())
	}
	t.Logf("seed %d", s)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("replay with %s%s=%d go test%s ./cmd/ak -run '^%s$' -v", replayEnv(), name, s, map[bool]string{true: " -race"}[raceEnabled], t.Name())
		}
	})
	return rand.New(rand.NewPCG(s, s))
}

// replayEnv is the AK_SOAK and knob settings that sized this run.
func replayEnv() string {
	var b strings.Builder
	for _, k := range []string{"AK_SOAK", "AK_CHAOS_LANES", "AK_CHAOS_KILLS", "AK_LOAD_LANES", "AK_LOAD_MAX_LIVE"} {
		if v := os.Getenv(k); v != "" {
			fmt.Fprintf(&b, "%s=%s ", k, v)
		}
	}
	return b.String()
}

// fleet is a demo home driven by many lanes at once.
type fleet struct {
	*demo
	t   *testing.T
	s   *store.Store
	log syncBuf // every supervisor's output, in order

	mu         sync.Mutex
	sv         *exec.Cmd
	exited     chan struct{} // closed when sv has been reaped
	own        *syncBuf      // sv's output
	starts     int
	lateKills  int // starts lost to TestExitKillsLateSession's bug
	violations []string
}

// fleetRepo is the GitHub repo fake-gh opens a fleet's PRs in.
const fleetRepo = "ak-test/fleet"

func newFleet(t *testing.T) *fleet {
	t.Helper()
	needTmux(t)
	// PR URLs the kernel can parse, so it reads a lane's PR as a real
	// following lane, or a delivery retry, does.
	d := newDemo(t, "FAKE_GH_REPO="+fleetRepo)
	// The origin's reflog counts the pushes that moved each lane branch.
	d.run("git", "-C", d.origin, "config", "core.logAllRefUpdates", "always")
	os.MkdirAll(d.home, 0o700)
	s, err := store.Open(supervisor.DBPath(d.home))
	if err != nil {
		t.Fatal(err)
	}
	f := &fleet{demo: d, t: t, s: s}
	t.Cleanup(func() {
		f.stop(syscall.SIGTERM)
		s.Close()
		if t.Failed() {
			t.Logf("supervisor logs:\n%s", tail(f.log.String(), 400))
		}
	})
	return f
}

func tail(s string, lines int) string {
	l := strings.Split(s, "\n")
	if len(l) > lines {
		l = append([]string{fmt.Sprintf("... %d lines cut ...", len(l)-lines)}, l[len(l)-lines:]...)
	}
	return strings.Join(l, "\n")
}

// violate records a broken invariant without stopping the test, so one run
// reports all of them.
func (f *fleet) violate(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.violations = append(f.violations, fmt.Sprintf(format, args...))
}

func (f *fleet) report() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, v := range f.violations {
		f.t.Error(v)
	}
}

// lateSession is how a start lost to TestExitKillsLateSession's bug ends.
const lateSession = "still exists after kill: kill reported success"

// start runs a supervisor and waits until it leads the home. A start that
// fails on the known reconcile race is tried again, as whoever restarts the
// supervisor would, and counted.
func (f *fleet) start(args ...string) {
	f.t.Helper()
	for tries := 1; ; tries++ {
		out, ok := f.try(args)
		if ok {
			return
		}
		if !strings.Contains(out, lateSession) || tries == 3 {
			f.t.Fatalf("supervisor did not start:\n%s", out)
		}
		f.mu.Lock()
		f.lateKills++
		f.mu.Unlock()
		f.t.Logf("supervisor start lost to the TestExitKillsLateSession bug; starting again")
	}
}

func (f *fleet) try(args []string) (string, bool) {
	f.mu.Lock()
	f.starts++
	n := f.starts
	f.mu.Unlock()
	var own syncBuf
	sv := exec.Command(f.bin, append([]string{"supervise", "-interval", "200ms"}, args...)...)
	w := &prefixed{n: n, own: &own, all: &f.log}
	sv.Env, sv.Stdout, sv.Stderr = f.env, w, w
	if err := sv.Start(); err != nil {
		f.t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { sv.Wait(); close(exited) }()
	f.mu.Lock()
	f.sv, f.exited, f.own = sv, exited, &own
	f.mu.Unlock()
	deadline := time.After(30 * time.Second)
	for !strings.Contains(own.String(), "supervising") {
		select {
		case <-exited:
			f.mu.Lock()
			f.sv = nil
			f.mu.Unlock()
			return own.String(), false
		case <-deadline:
			f.stop(syscall.SIGKILL)
			return own.String() + "\n(not supervising after 30s)", false
		case <-time.After(20 * time.Millisecond):
		}
	}
	return "", true
}

// delivering counts the deliveries the running supervisor has started.
func (f *fleet) delivering() int {
	f.mu.Lock()
	own := f.own
	f.mu.Unlock()
	if own == nil {
		return 0
	}
	return strings.Count(own.String(), ": delivering\n")
}

// stop signals the running supervisor and reaps it.
func (f *fleet) stop(sig syscall.Signal) {
	f.mu.Lock()
	sv, exited := f.sv, f.exited
	f.sv = nil
	f.mu.Unlock()
	if sv == nil {
		return
	}
	sv.Process.Signal(sig)
	<-exited
}

// prefixed tags each supervisor's lines with its start number.
type prefixed struct {
	n        int
	own, all *syncBuf
	mu       sync.Mutex
	partial  bytes.Buffer
}

func (p *prefixed) Write(b []byte) (int, error) {
	p.own.Write(b)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.partial.Write(b)
	for {
		line, err := p.partial.ReadString('\n')
		if err != nil {
			p.partial.Reset()
			p.partial.WriteString(line)
			return len(b), nil
		}
		fmt.Fprintf(p.all, "[sv%d] %s", p.n, line)
	}
}

// ak runs the binary; out is stdout, and err is set on a nonzero exit, with
// stderr.
func (f *fleet) ak(args ...string) (string, error) {
	c := exec.Command(f.bin, args...)
	c.Env = f.env
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return out.String(), fmt.Errorf("ak %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	if strings.Contains(errb.String(), " still ") {
		return out.String(), fmt.Errorf("ak %s: no verdict: %s", strings.Join(args, " "), strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// submit queues a lane and returns its id. A submit with no supervisor
// running queues it for the next one.
func (f *fleet) submit(args ...string) string {
	f.t.Helper()
	out, err := f.ak(append([]string{"submit", "-repo", f.repo}, args...)...)
	id := strings.Fields(out + " ")[0]
	if !strings.HasPrefix(id, "l") {
		f.t.Fatalf("submit %v: %q %v", args, out, err)
	}
	if err != nil {
		f.violate("submit %s: %v", id, err)
	}
	return id
}

// lanes is safe off the test goroutine: an error is a violation.
func (f *fleet) lanes() map[string]store.Lane {
	ls, err := store.ListLanes(f.s.DB, "")
	if err != nil {
		f.violate("list lanes: %v", err)
	}
	m := map[string]store.Lane{}
	for _, l := range ls {
		m[l.ID] = l
	}
	return m
}

func stateOf(l store.Lane) string {
	if l.ParkedReason != "" {
		return l.State + "/" + l.ParkedReason
	}
	return l.State
}

// census counts lanes by state, for logs.
func census(ls map[string]store.Lane) string {
	n := map[string]int{}
	for _, l := range ls {
		n[stateOf(l)]++
	}
	var keys []string
	for k := range n {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%d ", k, n[k])
	}
	return strings.TrimSpace(b.String())
}

// settle waits until no lane can move without the captain: each is done,
// failed, cancelled or closed, or parked for something other than an open
// question or a pause (answer and resume, the caller's job, settle those).
// It also waits for the supervisor to handle every event that is ready: a
// lane that starts following queues its PR review at once, and a supervisor
// stopped before it claims that would leave it pending.
func (f *fleet) settle(ids []string, timeout time.Duration) map[string]store.Lane {
	f.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		ls := f.lanes()
		moving := 0
		for _, id := range ids {
			switch l := ls[id]; l.State {
			case "done", "following", "failed", "cancelled", "closed":
			case "parked":
				if l.ParkedReason == "decision" || l.ParkedReason == "paused" {
					moving++
				}
			default:
				moving++
			}
		}
		ready := f.readyEvents()
		if moving == 0 && ready == 0 {
			return ls
		}
		if time.Now().After(deadline) {
			f.violate("lanes still moving after %v: %s; %d events ready or claimed", timeout, census(ls), ready)
			return ls
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// readyEvents counts the events the supervisor has claimed or could claim
// now.
func (f *fleet) readyEvents() int {
	var n int
	if err := f.s.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE status = 'claimed' OR
		(status = 'pending' AND available_at <= ?)`, time.Now().Unix()).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// want is what a lane must end as.
type want struct {
	states  []string // allowed final states (state or state/reason)
	deliver string   // pr, push or "" (none)
}

// checkInvariants checks what the kernel promises after any mix of crashes
// and concurrent commands, once the lanes have settled and the supervisor is
// stopped:
//   - each lane ends in an allowed state;
//   - a delivered lane's branch was pushed by exactly one ref update, and a
//     pr lane has exactly one PR, recorded as the lane's; a lane that did not
//     deliver has neither, and no two lanes share a PR;
//   - no event is left claimed or dead, nor ready and pending;
//   - no effect is duplicated, and none is left at intent on a done lane (a
//     delivery cut short, by a cancel say, may leave one; nothing reads it);
//   - no process carries a run's AK_TOKEN, and no tmux session is left.
func (f *fleet) checkInvariants(wants map[string]want) {
	t := f.t
	t.Helper()
	ls := f.lanes()
	prs := map[string]string{}
	for id, w := range wants {
		l, ok := ls[id]
		if !ok {
			f.violate("lane %s missing", id)
			continue
		}
		if st := stateOf(l); !contains(w.states, st) && !contains(w.states, l.State) {
			f.violate("lane %s is %s (%s), want one of %v", id, st, l.OutcomeReason, w.states)
		}
		updates := f.refUpdates(l.Branch)
		pr := f.pr(strings.ReplaceAll(l.Branch, "/", "_"))
		delivered := (l.State == "done" || l.State == "following") && w.deliver != ""
		switch {
		case delivered && updates != 1:
			f.violate("lane %s (deliver %s): %d ref updates of %s on origin, want 1", id, w.deliver, updates, l.Branch)
		case !delivered && updates > 1:
			f.violate("lane %s (%s): %d ref updates of %s on origin, want at most 1", id, l.State, updates, l.Branch)
		}
		switch {
		case delivered && w.deliver == "pr" && (pr == "" || l.PRURL != pr):
			f.violate("lane %s: PR URL %q, fake-gh opened %q", id, l.PRURL, pr)
		case w.deliver != "pr" && pr != "":
			f.violate("lane %s (deliver %q): opened PR %s", id, w.deliver, pr)
		case l.PRURL != "" && l.PRURL != pr:
			f.violate("lane %s (%s): PR URL %q, fake-gh opened %q", id, l.State, l.PRURL, pr)
		}
		if n := f.prCreates(l.Branch); n > 1 {
			f.t.Logf("lane %s: %d pr create calls (all but one refused)", id, n)
		}
		if l.PRURL != "" {
			if other, dup := prs[l.PRURL]; dup {
				f.violate("lanes %s and %s share PR %s", other, id, l.PRURL)
			}
			prs[l.PRURL] = id
		}
	}

	rows, err := f.s.DB.Query(`SELECT id, type, lane_id, status, attempts, last_error FROM events
		WHERE status IN ('claimed', 'dead') OR (status = 'pending' AND available_at <= ?)`, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		var typ, laneID, status, lastErr string
		var attempts int
		rows.Scan(&id, &typ, &laneID, &status, &attempts, &lastErr)
		f.violate("event %d %s (lane %s) left %s after %d attempts: %s", id, typ, laneID, status, attempts, lastErr)
	}
	rows.Close()

	rows, err = f.s.DB.Query(`SELECT e.lane_id, e.kind, e.status, COUNT(*) FROM effects e JOIN lanes l ON l.id = e.lane_id
		WHERE l.state IN ('done', 'following', 'failed', 'cancelled', 'closed', 'parked')
		GROUP BY e.lane_id, e.kind, e.status
		HAVING (e.status = 'intent' AND l.state IN ('done', 'following')) OR (e.kind IN ('push', 'pr') AND e.status = 'done' AND COUNT(*) > 1)`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var laneID, kind, status string
		var n int
		rows.Scan(&laneID, &kind, &status, &n)
		f.violate("lane %s: %d %s effects at %s", laneID, n, kind, status)
	}
	rows.Close()

	f.checkLeftovers()
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// refUpdates counts the origin reflog entries of branch.
func (f *fleet) refUpdates(branch string) int {
	b, err := os.ReadFile(filepath.Join(f.origin, "logs", "refs", "heads", branch))
	if err != nil {
		return 0
	}
	return strings.Count(string(b), "\n")
}

// pr returns the URL of the PR fake-gh opened for a head key, or "". Like
// GitHub, fake-gh refuses a second PR for a head, so a lane can't get two;
// what can go wrong is a lane recording a PR that isn't its own.
func (f *fleet) pr(key string) string {
	b, err := os.ReadFile(filepath.Join(f.tmp, "gh", "prs", key))
	if err != nil {
		return ""
	}
	return "https://github.com/" + fleetRepo + "/pull/" + strings.Fields(string(b) + " ")[0]
}

// prCreates counts the `gh pr create` calls for head, refused ones included.
// More than one means a delivery created without finding the PR first, or
// raced an orphaned call (docs/safety.md#known-gaps).
func (f *fleet) prCreates(head string) int {
	b, _ := os.ReadFile(filepath.Join(f.tmp, "gh", "calls.log"))
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "pr create ") && strings.Contains(line, "--head "+head+" ") {
			n++
		}
	}
	return n
}

// checkLeftovers waits briefly for leftover workers and sessions to go, then
// reports any: a process whose environment carries one of the home's run
// tokens, and a tmux session on the home's socket.
func (f *fleet) checkLeftovers() {
	tokens := map[string]bool{}
	rows, err := f.s.DB.Query(`SELECT token FROM runs`)
	if err != nil {
		f.t.Fatal(err)
	}
	for rows.Next() {
		var tok string
		rows.Scan(&tok)
		tokens[tok] = true
	}
	rows.Close()
	var procs, sessions string
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		procs, sessions = tokenProcs(tokens), ""
		out, err := exec.Command("tmux", "-L", homeTag(f.home), "list-sessions", "-F", "#S").Output()
		if err == nil {
			sessions = strings.TrimSpace(string(out))
		}
		if procs == "" && sessions == "" || time.Now().After(deadline) {
			break
		}
	}
	if procs != "" {
		f.violate("processes outlive their runs:\n%s", procs)
	}
	if sessions != "" {
		f.violate("tmux sessions left: %s", sessions)
	}
}

// tokenProcs lists the processes whose environment holds AK_TOKEN set to one
// of tokens. It finds none where there is no /proc.
func tokenProcs(tokens map[string]bool) string {
	if runtime.GOOS != "linux" {
		return ""
	}
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	var b strings.Builder
	for _, d := range dirs {
		env, err := os.ReadFile(filepath.Join(d, "environ"))
		if err != nil {
			continue
		}
		for _, kv := range bytes.Split(env, []byte{0}) {
			if tok, ok := bytes.CutPrefix(kv, []byte("AK_TOKEN=")); ok && tokens[string(tok)] {
				cmd, _ := os.ReadFile(filepath.Join(d, "cmdline"))
				fmt.Fprintf(&b, "  pid %s: %s\n", filepath.Base(d), bytes.ReplaceAll(bytes.TrimRight(cmd, "\x00"), []byte{0}, []byte{' '}))
			}
		}
	}
	return b.String()
}

// captainClient is one `ak mcp-captain` over stdio. It never starts a
// supervisor: the tests own the supervisor's life.
type captainClient struct {
	cs *mcp.ClientSession
}

func (f *fleet) captain() *captainClient {
	f.t.Helper()
	cmd := exec.Command(f.bin, "mcp-captain", "-no-autostart")
	cmd.Env, cmd.Dir = f.env, f.repo
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "fleet"}, nil).Connect(context.Background(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { cs.Close() })
	return &captainClient{cs: cs}
}

// call runs a tool; err is set for a tool error, with its text.
func (c *captainClient) call(name string, args map[string]any) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := c.cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	var text string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	if res.IsError {
		return text, fmt.Errorf("%s: %s", name, text)
	}
	if strings.Contains(text, " is still ") {
		return text, fmt.Errorf("%s: no verdict: %s", name, text)
	}
	return text, nil
}

// refused reports whether err is the kernel refusing a command, which a
// command racing a lane's own progress may be.
func refused(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "rejected: ") || strings.Contains(err.Error(), "refused by the kernel"))
}

// TestFleetInvariantsCatchFaults plants each fault checkInvariants looks for
// on a delivered lane and checks that it reports every one, so a clean chaos
// or load run means something.
func TestFleetInvariantsCatchFaults(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the real binary")
	}
	f := newFleet(t)
	f.start()
	ids := []string{f.submit("add a greeting file"), f.submit("add a greeting file")}
	f.settle(ids, time.Minute)
	f.stop(syscall.SIGTERM)
	a, b := f.lanes()[ids[0]], f.lanes()[ids[1]]
	if a.State != "following" || b.State != "following" {
		t.Fatalf("lanes are %s and %s, want following", stateOf(a), stateOf(b))
	}

	// A second push of a's branch, and b claiming a's PR.
	sha := strings.TrimSpace(f.run("git", "-C", f.origin, "commit-tree", a.Branch+"^{tree}", "-p", a.Branch, "-m", "again"))
	f.run("git", "-C", f.origin, "update-ref", "refs/heads/"+a.Branch, sha)
	for _, q := range []string{
		`UPDATE lanes SET pr_url = '` + a.PRURL + `' WHERE id = '` + b.ID + `'`,
		`UPDATE events SET status = 'claimed' WHERE id = (SELECT MAX(id) FROM events)`,
		`UPDATE effects SET status = 'intent' WHERE lane_id = '` + a.ID + `' AND kind = 'pr'`,
	} {
		if _, err := f.s.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// A worker outliving its run, and its session.
	var tok string
	f.s.DB.QueryRow(`SELECT token FROM runs LIMIT 1`).Scan(&tok)
	orphan := exec.Command("sleep", "60")
	orphan.Env = append(os.Environ(), "AK_TOKEN="+tok)
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { orphan.Process.Kill(); orphan.Wait() }()
	f.run("tmux", "-L", homeTag(f.home), "new-session", "-d", "-s", "stray", "sleep 60")

	f.checkInvariants(map[string]want{a.ID: {states: []string{"following"}, deliver: "pr"}, b.ID: {states: []string{"following"}, deliver: "pr"}})
	got := strings.Join(f.violations, "\n")
	for _, w := range []string{
		"2 ref updates of " + a.Branch,
		"lane " + b.ID + ": PR URL",
		"share PR " + a.PRURL,
		"left claimed",
		"lane " + a.ID + ": 1 pr effects at intent",
		"pid ",
		"tmux sessions left: stray",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("no violation mentions %q; got:\n%s", w, got)
		}
	}
}

// TestFleetRedeliversToRecordedPR steers a lane that already follows its PR,
// as TestLoadLanes does when a steer sent to a running lane lands after it
// delivered. The follow-up round's delivery reads the recorded PR before it
// pushes, so fake-gh must answer that read, and the lane must deliver to the
// same PR without opening another.
func TestFleetRedeliversToRecordedPR(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the real binary")
	}
	f := newFleet(t)
	f.start()
	id := f.submit("add a greeting file")
	l := f.settle([]string{id}, time.Minute)[id]
	if l.State != "following" || l.PRURL == "" {
		t.Fatalf("lane %s is %s with PR %q, want following a PR", id, stateOf(l), l.PRURL)
	}
	pr := l.PRURL

	if _, err := f.ak("steer", id, "howdy"); err != nil {
		t.Fatal(err)
	}
	// The steer moves the lane off following at once; wait for it to come back.
	l = f.settle([]string{id}, time.Minute)[id]
	f.stop(syscall.SIGTERM)
	var delivered int
	f.s.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE lane_id = ? AND type = 'kernel.deliver' AND status = 'done'`, id).Scan(&delivered)
	if delivered != 2 {
		t.Errorf("lane %s: %d kernel.deliver events done, want 2", id, delivered)
	}
	if l.PRURL != pr {
		t.Errorf("lane %s: PR URL %q after the round, want %q", id, l.PRURL, pr)
	}
	calls, _ := os.ReadFile(filepath.Join(f.tmp, "gh", "calls.log"))
	if want := "repos/" + fleetRepo + "/pulls/" + pr[strings.LastIndex(pr, "/")+1:] + "\n"; !strings.Contains(string(calls), want) {
		t.Errorf("fake-gh never read the PR (%s); calls:\n%s", strings.TrimSpace(want), calls)
	}
	f.checkInvariants(map[string]want{id: {states: []string{"following"}, deliver: "pr"}})
	f.report()
}

// TestFleetPRReviewItems follows a PR through new heads and report-lane
// reviews and checks the review-state items: a settled head with no review
// raises one item, once, that a supervisor restart keeps; a review at that
// head clears it; a finished review stays an item until its lane is cleaned
// up; and a merge clears the rest.
func TestFleetPRReviewItems(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the real binary")
	}
	f := newFleet(t)
	f.start("-follow-every", "1s")
	id := f.submit("add a greeting file FAKE BUMP")
	l := f.settle([]string{id}, time.Minute)[id]
	if l.State != "following" || l.PRURL == "" {
		t.Fatalf("lane %s is %s with PR %q, want following a PR", id, stateOf(l), l.PRURL)
	}
	num := l.PRURL[strings.LastIndex(l.PRURL, "/")+1:]
	head := func() string {
		return strings.TrimSpace(f.run("git", "-C", f.origin, "rev-parse", "refs/heads/"+l.Branch))
	}
	type item struct{ key, kind, text string }
	items := func() map[string]item {
		var att struct{ Items []supervisor.Note }
		out, err := f.ak("attention", "-json")
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(out), &att); err != nil {
			t.Fatalf("attention -json: %v\n%s", err, out)
		}
		m := map[string]item{}
		for _, n := range att.Items {
			if n.Lane == id && (n.Kind == supervisor.AttnUnreviewedHead || n.Kind == supervisor.AttnReviewUnacted) {
				m[n.Kind] = item{kind: n.Kind, text: n.Text}
			}
		}
		return m
	}
	// recorded lists the unreviewed-head items recorded for the lane, oldest
	// first. Attention dedupes by key, so an item raised again on a later
	// poll shows here only if its key changed.
	recorded := func() []string {
		rows, err := f.s.DB.Query(`SELECT key FROM attention WHERE key LIKE ? ORDER BY id`,
			supervisor.AttnUnreviewedHead+":"+id+":%")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var keys []string
		for rows.Next() {
			var k string
			rows.Scan(&k)
			keys = append(keys, k)
		}
		return keys
	}
	waitFor := func(what string, ok func(map[string]item) bool) map[string]item {
		t.Helper()
		deadline := time.Now().Add(time.Minute)
		for {
			m := items()
			if ok(m) {
				return m
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: never happened; items %+v; lanes %s", what, m, census(f.lanes()))
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	// review runs a report lane on the PR at its current head, as GitHub's
	// refs/pull/N/head would show it.
	review := func() string {
		t.Helper()
		f.run("git", "-C", f.origin, "update-ref", "refs/pull/"+num+"/head", head())
		rid := f.submit("-kind", "report", "-pr", num, "review the PR")
		if r := f.settle([]string{rid}, time.Minute)[rid]; r.State != "done" || r.StartAt != head() {
			t.Fatalf("review lane %s is %s at %q, want done at %s", rid, stateOf(r), r.StartAt, head())
		}
		return rid
	}
	// fixRound steers the lane, whose worker then pushes a new head.
	fixRound := func() string {
		t.Helper()
		before := head()
		if _, err := f.ak("steer", id, "another round"); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(time.Minute)
		for head() == before || f.lanes()[id].State != "following" {
			if time.Now().After(deadline) {
				t.Fatalf("no new head after the steer; lanes %s", census(f.lanes()))
			}
			time.Sleep(200 * time.Millisecond)
		}
		return head()
	}

	// Never reviewed: the delivered head gets an item.
	h1 := head()
	waitFor("item for the unreviewed delivered head", func(m map[string]item) bool {
		return strings.Contains(m[supervisor.AttnUnreviewedHead].text, "head "+h1[:7]+" has no review (never reviewed)")
	})
	// A review at that head clears it, and the finished review stays. The
	// fake review's report has no verdict block, so the item says so.
	r1 := review()
	m := waitFor("review of the head is an item", func(m map[string]item) bool {
		_, unreviewed := m[supervisor.AttnUnreviewedHead]
		return !unreviewed && strings.Contains(m[supervisor.AttnReviewUnacted].text,
			"PR "+num+": "+supervisor.NoVerdictWords+" for "+h1[:12]+" (lane "+r1+": ")
	})

	// (a) A new head after the review: one item, never repeated.
	h2 := fixRound()
	m = waitFor("item for the new head", func(m map[string]item) bool {
		return strings.Contains(m[supervisor.AttnUnreviewedHead].text,
			"head "+h2[:7]+" has no review (last review at "+h1[:7]+")")
	})
	if _, ok := m[supervisor.AttnReviewUnacted]; ok {
		t.Errorf("the old head's review is still an item after the PR moved on: %+v", m)
	}
	key := supervisor.AttnUnreviewedHead + ":" + id + ":" + h2
	time.Sleep(3 * time.Second) // a few more polls
	want := []string{supervisor.AttnUnreviewedHead + ":" + id + ":" + h1, key}
	if got := recorded(); !slices.Equal(got, want) {
		t.Errorf("unreviewed-head items recorded %q, want one per head: %q", got, want)
	}
	var first int64
	f.s.DB.QueryRow(`SELECT id FROM attention WHERE key = ?`, key).Scan(&first)

	// (c) A restart keeps the item, as the same record.
	f.stop(syscall.SIGTERM)
	f.start("-follow-every", "1s")
	time.Sleep(2 * time.Second)
	if _, ok := items()[supervisor.AttnUnreviewedHead]; !ok {
		t.Errorf("the item is gone after a restart")
	}
	var again int64
	f.s.DB.QueryRow(`SELECT id FROM attention WHERE key = ?`, key).Scan(&again)
	if got := recorded(); again != first || !slices.Equal(got, want) {
		t.Errorf("after the restart item %s is record %d, want %d, and the items are %q, want %q", key, again, first,
			got, want)
	}

	// (b) A review at the new head clears it. (e) That review stays an item
	// until its lane is cleaned up.
	r2 := review()
	waitFor("review at the new head clears the item", func(m map[string]item) bool {
		_, unreviewed := m[supervisor.AttnUnreviewedHead]
		return !unreviewed && strings.Contains(m[supervisor.AttnReviewUnacted].text, "(lane "+r2+": ")
	})
	time.Sleep(2 * time.Second)
	if _, ok := items()[supervisor.AttnReviewUnacted]; !ok {
		t.Errorf("the unhandled review stopped being an item before its cleanup")
	}
	if _, err := f.ak("cleanup", r2); err != nil {
		t.Fatal(err)
	}
	waitFor("cleanup clears the review item", func(m map[string]item) bool { return len(m) == 0 })
	if l := f.lanes()[r2]; l.State != "closed" {
		t.Fatalf("review lane %s is %s after cleanup", r2, stateOf(l))
	}
	// A cleaned-up review still counts as the head's review.
	time.Sleep(2 * time.Second)
	if m := items(); len(m) != 0 {
		t.Errorf("items after the review's cleanup: %+v", m)
	}

	// (d) A merge clears an open item.
	h3 := fixRound()
	waitFor("item for the third head", func(m map[string]item) bool {
		return strings.Contains(m[supervisor.AttnUnreviewedHead].text, "head "+h3[:7]+" has no review")
	})
	rec := filepath.Join(f.tmp, "gh", "prs", strings.ReplaceAll(l.Branch, "/", "_"))
	if err := os.WriteFile(rec, []byte(num+" MERGED\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor("the merge clears the item", func(m map[string]item) bool { return len(m) == 0 })
	f.report()
}
