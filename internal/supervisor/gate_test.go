package supervisor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// Each check holds only past its limit, a value at the limit passes, and a
// check that is off or has nothing to read passes.
func TestGateHold(t *testing.T) {
	g := Gate{MaxLoad: 0.8, MinMemGB: 4, MinDiskGB: 5, MaxIOWait: 50}
	ok := Resources{Load1: 1, CPUs: 10, MemAvail: 8 * gib, DiskFree: 8 * gib, IOWait: 10}
	with := func(f func(*Resources)) Resources { r := ok; f(&r); return r }
	for _, c := range []struct {
		name string
		g    Gate
		r    Resources
		want string
	}{
		{"all fine", g, ok, ""},
		{"load at limit", g, with(func(r *Resources) { r.Load1 = 8 }), ""},
		{"load over", g, with(func(r *Resources) { r.Load1 = 8.05 }), "load 8.1 > 8.0"},
		{"load over, unknown cpus", g, with(func(r *Resources) { r.Load1, r.CPUs = 80, 0 }), ""},
		{"load unknown", g, with(func(r *Resources) { r.Load1 = -1 }), ""},
		{"load check off", Gate{MinMemGB: 4}, with(func(r *Resources) { r.Load1 = 80 }), ""},
		{"memory at floor", g, with(func(r *Resources) { r.MemAvail = 4 * gib }), ""},
		{"memory under", g, with(func(r *Resources) { r.MemAvail = 4*gib - 1 }), "memory 4.0 GiB available < 4.0 GiB"},
		{"memory empty", g, with(func(r *Resources) { r.MemAvail = 0 }), "memory 0.0 GiB available < 4.0 GiB"},
		{"memory unknown", g, with(func(r *Resources) { r.MemAvail = -1 }), ""},
		{"memory check off", Gate{MaxLoad: 0.8}, with(func(r *Resources) { r.MemAvail = 0 }), ""},
		{"disk at floor", g, with(func(r *Resources) { r.DiskFree = 5 * gib }), ""},
		{"disk under", g, with(func(r *Resources) { r.DiskFree = 2 * gib }), "disk 2.0 GiB free < 5.0 GiB"},
		{"disk empty", g, with(func(r *Resources) { r.DiskFree = 0 }), "disk 0.0 GiB free < 5.0 GiB"},
		{"disk unknown", g, with(func(r *Resources) { r.DiskFree = -1 }), ""},
		{"disk check off", Gate{MaxLoad: 0.8}, with(func(r *Resources) { r.DiskFree = 0 }), ""},
		{"iowait at limit", g, with(func(r *Resources) { r.IOWait = 50 }), ""},
		{"iowait over", g, with(func(r *Resources) { r.IOWait = 62 }), "iowait 62% > 50%"},
		{"iowait none known", g, with(func(r *Resources) { r.IOWait = -1 }), ""},
		{"iowait zero", g, with(func(r *Resources) { r.IOWait = 0 }), ""},
		{"iowait check off", Gate{MaxLoad: 0.8}, with(func(r *Resources) { r.IOWait = 100 }), ""},
		{"load first", g, Resources{Load1: 99, CPUs: 10, IOWait: 99}, "load 99.0 > 8.0"},
		{"nothing known", g, Unknown, ""},
		{"zero gate", Gate{}, Resources{Load1: 99, CPUs: 1, IOWait: 99}, ""},
	} {
		if got := c.g.Hold(c.r); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if (LaunchHold{}).Text() != "" {
		t.Error("an empty record says the cap is reached")
	}
	if h := (LaunchHold{Checks: []string{"l1"}}); h.ChecksText("l1") != "" {
		t.Error("checks held with no reason")
	}
	if (Gate{}).On() || !(Gate{MaxIOWait: 1}).On() || !DefaultGate.On() {
		t.Error("On")
	}
}

func TestGateFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if g, err := GateFromEnv(env(nil)); err != nil || g != DefaultGate {
		t.Fatalf("unset: %+v %v", g, err)
	}
	if DefaultGate != (Gate{MaxLoad: 0.8, MinMemGB: 4, MinDiskGB: 5, MaxIOWait: 50}) {
		t.Fatalf("defaults %+v", DefaultGate)
	}
	g, err := GateFromEnv(env(map[string]string{"AK_LAUNCH_MAX_LOAD": " 1.5 ", "AK_LAUNCH_MIN_MEM_GB": "0",
		"AK_LAUNCH_MIN_DISK_GB": "20", "AK_LAUNCH_MAX_IOWAIT": "30"}))
	if err != nil || g != (Gate{MaxLoad: 1.5, MinDiskGB: 20, MaxIOWait: 30}) {
		t.Fatalf("set: %+v %v", g, err)
	}
	for _, v := range []string{"-1", "lots", "NaN", "Inf"} {
		g, err := GateFromEnv(env(map[string]string{"AK_LAUNCH_MIN_DISK_GB": v, "AK_LAUNCH_MAX_LOAD": "2"}))
		if want := fmt.Sprintf("AK_LAUNCH_MIN_DISK_GB: want a number, 0 or more, got %q", v); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", v, err, want)
		}
		if g.MinDiskGB != DefaultGate.MinDiskGB || g.MaxLoad != 2 {
			t.Errorf("%s: %+v", v, g)
		}
	}
	// Each variable is in the fingerprint at its default.
	for _, s := range GateSettings {
		found := false
		for _, f := range FingerprintSettings {
			found = found || f == s
		}
		if !found {
			t.Errorf("%s is not in the fingerprint", s.Name)
		}
	}
	if GateSettings[0].Default != "0.8" || GateSettings[3].Default != "50" {
		t.Fatalf("settings %+v", GateSettings)
	}
}

// The reader takes the load, CPUs, MemAvailable and the I/O wait between two
// reads from /proc and /sys, and gives -1 for what it can't read.
func TestProcResources(t *testing.T) {
	root := t.TempDir()
	put := func(name, body string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("proc/loadavg", "85.03 66.11 60.77 133/10652 2794711\n")
	put("sys/devices/system/cpu/online", "0-3,8-11,16\n")
	put("proc/meminfo", "MemTotal:       396222876 kB\nMemFree: 1 kB\nMemAvailable:    2097152 kB\n")
	put("proc/stat", "cpu  100 0 100 700 100 0 0 0 50 0\ncpu0 1 2 3\n")
	p := &procResources{root: root, dir: filepath.Join(root, "worktrees", "none")}
	r := p.Read()
	if r.Load1 != 85.03 || r.CPUs != 9 || r.MemAvail != 2*gib || r.IOWait != -1 || r.DiskFree <= 0 {
		t.Fatalf("first read %+v", r)
	}
	// 1000 more ticks of CPU time, 300 of them waiting on I/O.
	put("proc/stat", "cpu  250 0 150 1200 400 0 0 0 99 99\n")
	if r = p.Read(); r.IOWait != 30 {
		t.Fatalf("second read %+v", r)
	}
	// No time passed: nothing to say.
	if r = p.Read(); r.IOWait != -1 {
		t.Fatalf("same counters read %+v", r)
	}
	// An I/O wait count that went back says nothing.
	put("proc/stat", "cpu  450 0 150 1200 300 0 0 0 0 0\n")
	if r = p.Read(); r.IOWait != -1 {
		t.Fatalf("iowait went back, read %+v", r)
	}
	// Counters that went back (a reset) say nothing.
	put("proc/stat", "cpu  1 0 1 1 1 0 0 0\n")
	if r = p.Read(); r.IOWait != -1 {
		t.Fatalf("reset read %+v", r)
	}
	for _, online := range []string{"", "x", "3-1", "1-x"} {
		put("sys/devices/system/cpu/online", online)
		if n := p.cpus(); n < 1 || online != "" && n == 9 {
			t.Errorf("online %q: %d cpus", online, n)
		}
	}
	for _, m := range []string{"MemAvailable: 12 MB\n", "MemAvailable:\n", "MemAvailable: x kB\n", "MemAvailable: -5 kB\n"} {
		put("proc/meminfo", m)
		if r = p.Read(); r.MemAvail != -1 {
			t.Fatalf("meminfo %q read as %d", m, r.MemAvail)
		}
	}

	// Nothing to read: the gate has nothing to go on but the cap.
	gone := &procResources{root: filepath.Join(root, "none"), dir: filepath.Join(root, "none")}
	if r := gone.Read(); r.Load1 != -1 || r.CPUs != 0 || r.MemAvail != -1 || r.IOWait != -1 || DefaultGate.Hold(r) != "" {
		t.Fatalf("unreadable /proc: %+v", r)
	}
	if existing(filepath.Join(root, "a", "b")) != root {
		t.Fatal("existing")
	}
}

// fakeRes is a host whose sample a test sets, counting reads.
type fakeRes struct {
	mu    sync.Mutex
	r     Resources
	reads int
}

func (f *fakeRes) Read() Resources {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.r
}

func (f *fakeRes) set(load float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.r = Resources{Load1: load, CPUs: 4, MemAvail: -1, DiskFree: -1, IOWait: -1}
}

func (f *fakeRes) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func gateEnv(t *testing.T, maxLive int, tweak func(*Config)) (*env, *fakeRes) {
	res := &fakeRes{}
	res.set(1)
	e := newEnv(t, hooked, func(c *Config) {
		c.MaxLive, c.Gate, c.Resources = maxLive, Gate{MaxLoad: 0.5}, res
		if tweak != nil {
			tweak(c)
		}
	})
	return e, res
}

func (e *env) hold() LaunchHold {
	e.t.Helper()
	h, known, err := ReadLaunchHold(e.sv.S.DB)
	if err != nil || !known {
		e.t.Fatalf("launch hold %+v known %v: %v", h, known, err)
	}
	return h
}

func (e *env) view(id string) LaneView {
	e.t.Helper()
	views, err := Status(e.sv.S, e.clk.Now(), DefaultBusyStale)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, v := range views {
		if v.ID == id {
			return v
		}
	}
	e.t.Fatalf("no lane %s", id)
	return LaneView{}
}

// A busy host holds queued lanes back below the cap, but never the first,
// and the cap still holds once the host has room. The host is read at most
// once a tick, and not at all while the cap holds.
func TestLaunchGate(t *testing.T) {
	parallelForgeTest(t)
	e, res := gateEnv(t, 3, nil)
	res.set(4) // 4 on 4 CPUs, over the 2.0 the gate allows
	ids := []string{e.submit("a"), e.submit("b"), e.submit("c")}
	e.tick()
	e.launches(1)
	if n := res.count(); n != 1 {
		t.Fatalf("%d host reads in one tick, want 1", n)
	}
	if h := e.hold(); h.Live != 1 || h.Max != 3 || h.Held != "load 4.0 > 2.0" || h.Text() != "held: load 4.0 > 2.0" {
		t.Fatalf("hold %+v", h)
	}
	var queued []string
	for _, id := range ids {
		if e.lane(id).State == "queued" {
			queued = append(queued, id)
		}
	}
	if len(queued) != 2 {
		t.Fatalf("queued %v", queued)
	}
	if v := e.view(queued[0]); v.Activity != "held: load 4.0 > 2.0" || v.LaunchHold != v.Activity || !v.LaunchKnown {
		t.Fatalf("view %+v", v)
	}

	res.set(2) // at the limit
	e.tick()
	e.launches(3)
	if n := res.count(); n != 2 {
		t.Fatalf("%d host reads after two ticks, want 2", n)
	}
	if h := e.hold(); h.Live != 3 || h.Held != "" || h.Text() != "cap reached (3/3 live)" {
		t.Fatalf("hold %+v", h)
	}
	d := e.submit("d")
	e.tick()
	e.launches(3)
	if n := res.count(); n != 2 {
		t.Fatalf("the host was read while the cap held: %d reads", n)
	}
	if v := e.view(d); v.Activity != "cap reached (3/3 live)" || v.LaunchHold != v.Activity {
		t.Fatalf("view %+v", v)
	}
}

// With nothing running the gate lets a lane start however busy the host,
// and with /proc unreadable only the cap holds.
func TestLaunchGateFallsBackToCap(t *testing.T) {
	parallelForgeTest(t)
	e, res := gateEnv(t, 2, nil)
	res.mu.Lock()
	res.r = Unknown
	res.mu.Unlock()
	a, b, c := e.submit("a"), e.submit("b"), e.submit("c")
	e.tick()
	e.launches(2)
	if h := e.hold(); h.Held != "" || h.Live != 2 || h.Text() != "cap reached (2/2 live)" {
		t.Fatalf("hold %+v", h)
	}
	for _, id := range []string{a, b, c} {
		if l := e.lane(id); l.State == "queued" {
			if v := e.view(id); v.Activity != "cap reached (2/2 live)" {
				t.Fatalf("view %+v", v)
			}
		}
	}
}

// A lane whose worktree is being made already holds its slot, so the gate
// doesn't stop it launching once the worktree is ready.
func TestLaunchGateSparesPreparedLane(t *testing.T) {
	e, res := gateEnv(t, 3, func(c *Config) { c.PrepWait = 10 * time.Millisecond })
	release := e.release()
	e.sv.beforePrep = func(ctx context.Context, _ string) {
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	res.set(40)
	a, b := e.submitQueued("a"), e.submitQueued("b")
	e.tick()
	e.launches(0)
	if e.sv.preps[a] == nil {
		a, b = b, a // either may go first
	}
	if e.sv.preps[a] == nil || e.sv.preps[b] != nil || len(e.sv.preps) != 1 {
		t.Fatalf("preps %v, want one", e.sv.preps)
	}
	if v := e.view(b); v.Activity != "held: load 40.0 > 2.0" {
		t.Fatalf("view %+v", v)
	}
	e.unblock(release)
	<-e.sv.preps[a].done
	e.tick()
	e.launches(1)
	e.want(a, "running")
	e.want(b, "queued")
}

// A verifying lane's worker has ended, so it holds no launch slot, but its
// checks load the host. The gate holds them back while anything else runs,
// and the lane says so.
func TestChecksGate(t *testing.T) {
	parallelForgeTest(t)
	e, res := gateEnv(t, 3, nil)
	e.repoChecks(devlane.RepoConfig{Checks: []string{"true"}})
	a, b := e.submit("a"), e.submit("b")
	e.tick()
	runs := e.launches(2)
	ra := e.ad.Launches()[0]
	if ra.Spec.LaneID != a {
		ra = runs
	}
	res.set(40)
	e.commit(ra, "a.txt")
	e.declare(ra, worker.Declaration{Kind: worker.Complete})
	e.tick()
	e.tick()
	e.want(a, "verifying")
	unended, err := store.UnendedRuns(e.sv.S.DB)
	if err != nil || len(unended) != 1 || unended[0].LaneID != b {
		t.Fatalf("unended runs %+v: %v", unended, err)
	}
	if e.sv.checks[a] != nil {
		t.Fatal("checks started on a busy host while lane b runs")
	}
	h := e.hold()
	if h.ChecksText(a) != "checks held: load 40.0 > 2.0" || h.ChecksText(b) != "" {
		t.Fatalf("hold %+v", h)
	}
	if v := e.view(a); v.Activity != "checks held: load 40.0 > 2.0" || v.LaunchHold != v.Activity {
		t.Fatalf("view %+v", v)
	}
	if v := e.view(b); v.LaunchHold != "" {
		t.Fatalf("running lane's view %+v", v)
	}

	res.set(1)
	e.tick()
	e.sv.checksMu.Lock()
	started := e.sv.checks[a] != nil
	e.sv.checksMu.Unlock()
	if !started {
		t.Fatal("checks didn't start once the host had room")
	}
	if h := e.hold(); h.ChecksText(a) != "" {
		t.Fatalf("hold %+v", h)
	}
	if v := e.view(a); v.Activity != "running checks" {
		t.Fatalf("view %+v", v)
	}
	e.waitChecks()
}

// With nothing else running, one lane's checks start however busy the
// host, and the next lane's wait. Running checks then hold back a queued
// lane too, though they take no slot.
func TestChecksGateFirstFree(t *testing.T) {
	parallelForgeTest(t)
	e, res := gateEnv(t, 3, nil)
	release := filepath.Join(e.tmp, "release")
	e.repoChecks(devlane.RepoConfig{Checks: []string{"until [ -e " + release + " ]; do sleep 0.01; done"}})
	t.Cleanup(func() { os.WriteFile(release, nil, 0o644) })
	ids := []string{e.submit("a"), e.submit("b")}
	e.tick()
	e.launches(2)
	res.set(40)
	for _, r := range e.ad.Launches() {
		e.commit(r, r.Spec.LaneID+".txt")
		e.declare(r, worker.Declaration{Kind: worker.Complete})
	}
	for i := 0; i < 5 && (e.lane(ids[0]).State == "running" || e.lane(ids[1]).State == "running"); i++ {
		e.tick()
	}
	e.tick()
	e.sv.checksMu.Lock()
	n := len(e.sv.checks)
	e.sv.checksMu.Unlock()
	if n != 1 {
		t.Fatalf("%d lanes' checks started on a busy host, want the first only: %+v", n, e.hold())
	}
	if h := e.hold(); len(h.Checks) != 1 || h.ChecksHeld != "load 40.0 > 2.0" {
		t.Fatalf("hold %+v", h)
	}
	c := e.submit("c")
	e.tick()
	e.want(c, "queued")
	if v := e.view(c); v.Activity != "held: load 40.0 > 2.0" {
		t.Fatalf("view %+v", v)
	}
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e.waitChecks()
}
